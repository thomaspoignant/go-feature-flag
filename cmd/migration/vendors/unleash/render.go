package unleash

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
)

// The version of the documents sent by the Unleash server.
const documentVersion = 2

type renderedDocument struct {
	Version  int               `json:"version"`
	Features []map[string]any  `json:"features"`
	Query    map[string]any    `json:"query"`
	Segments []renderedSegment `json:"segments"`
}

type renderedSegment struct {
	ID          int                  `json:"id"`
	Name        string               `json:"name,omitempty"`
	Constraints []renderedConstraint `json:"constraints"`
}

type renderedConstraint struct {
	ContextName     string   `json:"contextName"`
	Operator        string   `json:"operator"`
	Values          []string `json:"values"`
	Value           *string  `json:"value,omitempty"`
	CaseInsensitive bool     `json:"caseInsensitive"`
	Inverted        bool     `json:"inverted"`
}

// Render writes the document of GET /api/client/features.
func (Vendor) Render(file *flagfile.File) ([]byte, error) {
	file, err := dialect{}.Resolve(file)
	if err != nil {
		return nil, err
	}
	// What the service itself refuses must not reach the SDKs either.
	if _, err := engine.New(file, dialect{}); err != nil {
		return nil, err
	}
	doc := renderedDocument{
		Version: documentVersion, Features: make([]map[string]any, 0, len(file.Flags)),
		Query: map[string]any{"inlineSegmentConstraints": false}, Segments: []renderedSegment{},
	}
	if file.Source.Environment != "" {
		doc.Query["environment"] = file.Source.Environment
	}
	for key, s := range file.Segments {
		rs, err := renderSegment(key, s)
		if err != nil {
			return nil, fmt.Errorf("segment %q: %w", key, err)
		}
		doc.Segments = append(doc.Segments, rs)
	}
	slices.SortFunc(doc.Segments, func(a, b renderedSegment) int { return a.ID - b.ID })
	for _, name := range slices.Sorted(maps.Keys(file.Flags)) {
		f, err := renderFlag(name, file.Flags[name])
		if err != nil {
			return nil, fmt.Errorf("flag %q: %w", name, err)
		}
		doc.Features = append(doc.Features, f)
	}
	return json.Marshal(doc)
}

func renderSegment(key string, s *flagfile.Segment) (renderedSegment, error) {
	id, err := segmentID(key)
	if err != nil {
		return renderedSegment{}, err
	}
	if err := checkSegmentID(key); err != nil && (s == nil || s.Extra[extraNotSupported] != err.Error()) {
		return renderedSegment{}, err
	}
	if s == nil || len(s.Rules) != 1 || s.Rules[0].Exclude {
		return renderedSegment{}, errors.New("an Unleash segment has exactly one rule, which includes users")
	}
	conditions, err := flatten(s.Rules[0].If)
	if err != nil {
		return renderedSegment{}, err
	}
	out := renderedSegment{ID: id, Name: s.Name}
	out.Constraints, err = renderConstraints(conditions)
	return out, err
}

// segmentID reads the key of a segment. "07" would be another segment here and the same one in the SDKs.
func segmentID(key string) (int, error) {
	id, err := strconv.Atoi(key)
	if err != nil || strconv.Itoa(id) != key {
		return 0, fmt.Errorf("the key of an Unleash segment must be a number, got %q", key)
	}
	return id, nil
}

// checkSegmentID exists because the SDKs written in Rust read 32 bits.
func checkSegmentID(key string) error {
	if _, err := strconv.ParseInt(key, 10, 32); err != nil {
		return fmt.Errorf("the key %s of the segment is too big", key)
	}
	return nil
}

// flatten lists the conditions that must all be true.
func flatten(c *flagfile.Condition) ([]flagfile.Condition, error) {
	switch {
	case c == nil:
		return nil, nil
	case c.Op != "":
		return []flagfile.Condition{*c}, nil
	case c.Not != nil && isConstraint(c.Not.Op):
		inverted := *c.Not
		inverted.Negate = !inverted.Negate
		return []flagfile.Condition{inverted}, nil
	case c.Not != nil:
		return nil, errors.New(`"not" can only be used on a constraint`)
	case len(c.Any) > 0:
		return nil, errors.New(`there is no "any" condition in Unleash, use one rule for each case`)
	}
	var out []flagfile.Condition
	for i := range c.All {
		list, err := flatten(&c.All[i])
		if err != nil {
			return nil, err
		}
		out = append(out, list...)
	}
	return out, nil
}

func isConstraint(op string) bool {
	switch op {
	case "", condSegment, condRollout, condUsers, condAddresses, condHosts, condCustom:
		return false
	}
	return true
}

func renderConstraints(conditions []flagfile.Condition) ([]renderedConstraint, error) {
	out := make([]renderedConstraint, 0, len(conditions))
	for i := range conditions {
		c := &conditions[i]
		if !isConstraint(c.Op) {
			return nil, fmt.Errorf("the condition %q cannot be used here", c.Op)
		}
		values, err := texts(c.Values)
		if err != nil {
			return nil, err
		}
		rc := renderedConstraint{
			ContextName: c.Attribute, Operator: c.Op, CaseInsensitive: caseInsensitive(c), Inverted: c.Negate,
		}
		if listOperator(c.Op) {
			rc.Values = values
			if v, ok := text(c.Extra["value"]); ok {
				rc.Value = &v
			}
		} else {
			if len(values) > 1 {
				return nil, fmt.Errorf("%s expects one value, got %d", c.Op, len(values))
			}
			rc.Value = flagfile.Ptr(strings.Join(values, ""))
			list, _ := c.Extra["values"].([]any)
			if rc.Values, err = texts(list); err != nil {
				return nil, err
			}
		}
		out = append(out, rc)
	}
	return out, nil
}

func isVariation(name *string, want string) bool { return name != nil && *name == want }

func renderFlag(name string, f *flagfile.Flag) (map[string]any, error) {
	if f == nil {
		return nil, errors.New("the flag is empty")
	}
	if err := checkVariations(f); err != nil {
		return nil, err
	}
	if err := checkFields(flagFields, f.Extra); err != nil {
		return nil, err
	}
	out := map[string]any{extraImpression: false}
	maps.Copy(out, f.Extra)
	for _, k := range metadataFields {
		if v, ok := f.Metadata[k]; ok {
			if err := checkField(flagFields, k, v); err != nil {
				return nil, fmt.Errorf("metadata: %w", err)
			}
			out[k] = v
		}
	}
	out[keyName], out[keyEnabled] = name, !f.Disable || !isVariation(f.OffVariation, variationDisabled)

	r := &flagRenderer{name: name, flag: f, strategies: []map[string]any{}}
	for i := range f.Targeting {
		if err := r.add(&f.Targeting[i]); err != nil {
			return nil, fmt.Errorf("rule %d: %w", i+1, err)
		}
	}
	on, err := r.addDefault()
	if err != nil {
		return nil, err
	}
	if !on {
		out[keyEnabled] = false
	}
	if err := r.pushVariants(); err != nil {
		return nil, err
	}
	variants, err := r.renderVariants(r.own, true)
	if err != nil {
		return nil, err
	}
	out["variants"] = variants
	for _, s := range r.strategies {
		if s["variants"] == nil {
			s["variants"] = []any{}
		}
	}
	out["strategies"] = r.strategies
	if len(f.Requires) > 0 {
		if out["dependencies"], err = renderDependencies(f.Requires); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// addDefault writes what the users who match no rule get. It returns false when the flag is off for everybody.
func (r *flagRenderer) addDefault() (bool, error) {
	def, alone := r.flag.DefaultRule, len(r.flag.Targeting) == 0
	// Without a default rule, or when it gives "disabled", the users who match no rule do not get the flag.
	if def == nil || (def.Split == nil && isVariation(def.Variation, variationDisabled)) {
		return !alone, nil // a flag without a strategy would be on for everybody
	}
	if def.If != nil {
		return false, errors.New("the default rule cannot have a condition")
	}
	if err := r.add(&flagfile.Rule{Kind: strategyAll, Variation: def.Variation, Split: def.Split}); err != nil {
		return false, fmt.Errorf("default rule: %w", err)
	}
	if alone && r.strategies[0]["variants"] == nil {
		r.strategies, r.plain, r.users = r.strategies[:0], nil, nil
	}
	return true, nil
}

func checkVariations(f *flagfile.Flag) error {
	check := func(name string) error {
		if _, ok := f.Variations[name]; !ok {
			return fmt.Errorf("the variation %q does not exist", name)
		}
		return nil
	}
	// Without offVariation, a flag whose requirements are not met has no value, which is off too.
	if f.OffVariation != nil && *f.OffVariation != variationDisabled && len(f.Requires) > 0 {
		return fmt.Errorf("the offVariation of an Unleash flag with requirements must be %q", variationDisabled)
	}
	for name, want := range map[string]bool{variationDisabled: false, variationEnabled: true} {
		if err := check(name); err != nil {
			return err
		}
		if !reflect.DeepEqual(f.Variations[name], map[string]any{keyEnabled: want}) {
			return fmt.Errorf("the variation %q cannot be changed", name)
		}
	}
	rules := slices.Clone(f.Targeting)
	if f.DefaultRule != nil {
		rules = append(rules, *f.DefaultRule)
	}
	for _, r := range rules {
		if r.OnMiss != flagfile.OnMissNext {
			return errors.New(`"onMiss" does not exist in Unleash`)
		}
		if (r.Variation == nil) == (r.Split == nil) {
			return errors.New("a rule needs either a variation or a split")
		}
		if r.Variation != nil {
			if err := check(*r.Variation); err != nil {
				return err
			}
			continue
		}
		for _, b := range r.Split.Buckets {
			if err := check(b.Variation); err != nil {
				return err
			}
		}
	}
	return nil
}

func renderDependencies(requires []flagfile.Requirement) ([]nativeDependency, error) {
	out := make([]nativeDependency, 0, len(requires))
	for _, r := range requires {
		d := nativeDependency{Feature: r.Flag, Variants: r.Variations}
		if on, ok := r.Extra[extraEnabled].(bool); ok && !on {
			if len(r.Variations) > 0 {
				return nil, fmt.Errorf("the requirement on %q cannot have both variations and \"enabled: false\"", r.Flag)
			}
			d.Enabled = flagfile.Ptr(false)
		}
		out = append(out, d)
	}
	return out, nil
}

type flagRenderer struct {
	name       string
	flag       *flagfile.Flag
	strategies []map[string]any
	// own is the split of the variants that belong to the flag, given by the strategies of users. plain are the
	// strategies that give no variant.
	own          *flagfile.Split
	users, plain []map[string]any
}

// pushVariants is used when only some rules give the variants of the flag. The SDKs give them to every strategy without
// variants, so they are written in each strategy that uses them, and no longer in the flag.
func (r *flagRenderer) pushVariants() error {
	if r.own == nil || len(r.plain) == 0 {
		return nil
	}
	refuse := func(why string) error {
		return fmt.Errorf(`some rules give the variants of the flag and others give %q, and %s: remove "from: flag" from `+
			"the splits to give each rule its own variants", variationEnabled, why)
	}
	weight := 0.0
	for _, b := range r.own.Buckets {
		weight += b.Weight
		if b.Extra[extraOverrides] != nil {
			return refuse("only the variants of a flag can have overrides")
		}
	}
	if weight == 0 { // nobody gets a variant
		r.own = nil
		return nil
	}
	variants, err := r.renderVariants(r.own, true)
	if err != nil {
		return err
	}
	for _, s := range r.users {
		params, _ := s["parameters"].(map[string]any)
		name, _ := s[keyName].(string)
		reads := readParameters[name]
		if slices.Contains(reads, paramGroupID) && params[paramGroupID] != r.name {
			return refuse(fmt.Sprintf("the salt of the rollout must then be the name of the flag, %q", r.name))
		}
		// Yggdrasil looks at the stickiness of the strategy.
		if slices.Contains(reads, "stickiness") && params["stickiness"] != variants[0].Stickiness {
			return refuse("the rollout and the variants must then have the same attribute")
		}
		params[paramGroupID], params["stickiness"] = r.name, variants[0].Stickiness
		s["variants"] = variants
	}
	r.own = nil
	return nil
}

func (r *flagRenderer) add(rule *flagfile.Rule) error {
	conditions, err := flatten(rule.If)
	if err != nil {
		return err
	}
	if err := checkFields(strategyFields, rule.Extra); err != nil {
		return err
	}
	out := map[string]any{}
	maps.Copy(out, rule.Extra)
	params := map[string]any{}
	if rule.Name != "" {
		out["title"] = rule.Name
	}
	var constraints []flagfile.Condition
	var special *flagfile.Condition
	for i := range conditions {
		c := &conditions[i]
		switch {
		case isConstraint(c.Op):
			constraints = append(constraints, *c)
		case c.Op == condSegment:
			ids, err := renderIDs(c)
			if err != nil {
				return err
			}
			previous, _ := out["segments"].([]int)
			out["segments"] = append(previous, ids...)
		case special != nil:
			return fmt.Errorf("an Unleash strategy cannot have both %q and %q, use two rules", special.Op, c.Op)
		default:
			special = c
		}
	}
	if out["constraints"], err = renderConstraints(constraints); err != nil {
		return err
	}
	name, err := renderCheck(rule.Kind, special, params)
	if err != nil {
		return err
	}
	out[keyName], out["parameters"] = name, params
	if err := r.addVariants(rule, name, out, params); err != nil {
		return err
	}
	if err := addOtherParameters(name, params, rule.Extra[extraParameters]); err != nil {
		return err
	}
	r.strategies = append(r.strategies, out)
	return nil
}

func renderIDs(c *flagfile.Condition) ([]int, error) {
	if c.Negate {
		return nil, errNegatedSegment
	}
	values, err := texts(c.Values)
	if err != nil {
		return nil, err
	}
	ids := make([]int, 0, len(values))
	for _, v := range values {
		id, err := segmentID(v)
		if err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, nil
}

// renderCheck writes the parameters of the strategy and returns its name. The kind of the rule only matters when
// several strategies can express the condition.
func renderCheck(kind string, c *flagfile.Condition, params map[string]any) (string, error) {
	if c == nil {
		return strategyAll, nil
	}
	if c.Negate {
		return "", fmt.Errorf("the condition %q cannot be negated", c.Op)
	}
	list := func(name, parameter string) (string, error) {
		values, err := texts(c.Values)
		if err != nil {
			return "", err
		}
		for _, v := range values {
			if strings.Contains(v, ",") || c.Op == condUsers && strings.TrimSpace(v) != v {
				return "", fmt.Errorf("%s: the value %q cannot have a comma, or spaces around it", c.Op, v)
			}
		}
		if len(values) > 0 {
			params[parameter] = strings.Join(values, ",")
		}
		return name, nil
	}
	switch c.Op {
	case condUsers:
		return list(strategyUsers, "userIds")
	case condAddresses:
		return list(strategyRemote, "IPs")
	case condHosts:
		return list(strategyHost, "hostNames")
	case condCustom:
		if kind == "" {
			return "", errors.New(`the "kind" of the rule must be the name of the custom strategy`)
		}
		if _, known := readParameters[kind]; known || kind == strategyAll {
			return "", fmt.Errorf("%q is a strategy that every SDK knows, a custom strategy needs another \"kind\"", kind)
		}
		return kind, addOtherParameters(kind, params, c.Extra)
	}
	return renderRollout(kind, c.Split, params)
}

func renderRollout(kind string, s *flagfile.Split, params map[string]any) (string, error) {
	if s == nil {
		return "", errors.New("a rollout condition needs a split")
	}
	noGroup, _ := s.Extra[extraNoGroupID].(bool)
	gradual := kind == strategyGrUser && s.Attribute == fieldUserID ||
		kind == strategyGrSess && s.Attribute == fieldSessionID
	if noGroup && (!gradual || s.Method == methodRandom) {
		return "", fmt.Errorf("%q only exists for the strategies %q and %q: set the weight to 0 to match nobody",
			extraNoGroupID, strategyGrUser, strategyGrSess)
	}
	percentage, err := renderPercentage(s)
	if err != nil {
		return "", err
	}
	set := func(name string) {
		if percentage != "" || len(s.Extra) > 0 && s.Extra[extraInvalid] == "" {
			params[name] = percentage
		}
	}
	if s.Method == methodRandom {
		set(paramPercentage)
		return strategyRandom, nil
	}
	missing, _ := s.Extra[extraFlagSalt].(bool)
	if gradual {
		set(paramPercentage)
		if !noGroup {
			params[paramGroupID] = s.Salt
		}
		return kind, nil
	}
	set("rollout")
	params["stickiness"] = s.Attribute
	if s.Attribute == "" {
		params["stickiness"] = stickinessDefault
	}
	if !missing || s.Salt != "" {
		params[paramGroupID] = s.Salt
	}
	return strategyFlex, nil
}

// renderPercentage returns an empty text when there is no percentage.
func renderPercentage(s *flagfile.Split) (string, error) {
	switch {
	case len(s.Buckets) > 0:
		weight := s.Buckets[0].Weight
		if written, _ := s.Extra[extraWritten].(string); written != "" {
			f, err := strconv.ParseFloat(written, 64)
			if math.IsInf(f, 0) {
				f = math.Copysign(100, f)
			}
			if err == nil && f == weight {
				return written, nil
			}
		}
		if !usualPercentage(weight) {
			return "", fmt.Errorf("the weight of a rollout must be an integer from 0 to 100, got %v", weight)
		}
		return strconv.FormatFloat(weight, 'f', -1, 64), nil
	case s.Extra[extraInvalid] != nil:
		percentage, _ := text(s.Extra[extraInvalid])
		if f, err := strconv.ParseFloat(percentage, 64); err == nil && !math.IsNaN(f) {
			return "", fmt.Errorf("%q is a number, write it as the weight of a bucket", extraInvalid)
		}
		return percentage, nil
	}
	return "", nil
}

func (r *flagRenderer) addVariants(rule *flagfile.Rule, strategy string, out, params map[string]any) error {
	s := rule.Split
	groupID, hasGroup := text(params[paramGroupID])
	// A rollout without groupId uses an empty one, and the old strategies without groupId match nobody.
	readsGroup := slices.Contains(readParameters[strategy], paramGroupID)
	neverMatches := readsGroup && !hasGroup && strategy != strategyFlex
	if s == nil {
		if isVariation(rule.Variation, variationEnabled) {
			r.plain = append(r.plain, out)
			return nil
		}
		if isVariation(rule.Variation, variationDisabled) {
			return errors.New(`an Unleash strategy cannot give "disabled", remove the rule`)
		}
		// One variant for everybody: the salt does not matter, so it is the one of the rollout.
		s = &flagfile.Split{
			Method: methodVariant, Attribute: stickinessDefault, Salt: groupID,
			Buckets: []flagfile.Bucket{{Variation: *rule.Variation, Weight: 1000}},
		}
		if neverMatches {
			s.Extra = map[string]any{extraFlagSalt: true}
		} else if !hasGroup && !readsGroup {
			s.Salt = r.name
		}
	}
	if len(s.Buckets) == 0 {
		return errors.New("the split has no variant")
	}
	if s.Extra[extraFrom] == fromFlag {
		if r.own != nil && !reflect.DeepEqual(r.own, s) {
			return errors.New("the variants of the flag must be the same in every rule; " +
				`remove "from: flag" from the split to give this rule its own variants`)
		}
		if s.Salt != r.name {
			return fmt.Errorf("the salt of the variants of the flag must be the name of the flag, %q", r.name)
		}
		r.own = s
		r.users = append(r.users, out)
		return nil
	}
	salt := saltOf(s, engine.Scope{Flag: r.name})
	if missing, _ := s.Extra[extraFlagSalt].(bool); !missing {
		if (hasGroup || readsGroup) && groupID != salt || neverMatches {
			return fmt.Errorf("the rollout and the variants of a rule must have the same salt, got %q and %q", groupID, salt)
		}
		params[paramGroupID] = salt
	} else if hasGroup && groupID != salt {
		return fmt.Errorf("the rollout has the salt %q: %q cannot be used on its variants", groupID, extraFlagSalt)
	}
	inherit, _ := s.Extra[extraRolloutStickiness].(bool)
	variants, err := r.renderVariants(s, !inherit || inheritedStickiness(rule, params) != stickinessOf(s))
	if err != nil {
		return err
	}
	out["variants"] = variants
	return nil
}

func stickinessOf(s *flagfile.Split) string {
	if s.Attribute == "" {
		return stickinessDefault
	}
	return s.Attribute
}

// inheritedStickiness is what the SDKs use for variants without stickiness: the one of the strategy.
func inheritedStickiness(rule *flagfile.Rule, params map[string]any) string {
	others, _ := rule.Extra[extraParameters].(map[string]any)
	for _, v := range []any{params["stickiness"], others["stickiness"]} {
		if s, _ := text(v); s != "" {
			return s
		}
	}
	return stickinessDefault
}

func (r *flagRenderer) renderVariants(s *flagfile.Split, stickiness bool) ([]nativeVariant, error) {
	if s == nil {
		return []nativeVariant{}, nil
	}
	out := make([]nativeVariant, 0, len(s.Buckets))
	for i := range s.Buckets {
		b := &s.Buckets[i]
		var value variationValue
		if err := checkVariant(r.flag.Variations[b.Variation], b.Extra); err != nil {
			return nil, fmt.Errorf("variation %q: %w", b.Variation, err)
		}
		if err := convert(r.flag.Variations[b.Variation], &value); err != nil {
			return nil, fmt.Errorf("variation %q: %w", b.Variation, err)
		}
		v := nativeVariant{Name: value.Variant.Name, Weight: int(b.Weight), Payload: value.Variant.Payload}
		v.WeightType, _ = b.Extra[extraWeightType].(string)
		switch v.WeightType {
		case "":
			v.WeightType = weightVariable
		case weightVariable, weightFix:
		default:
			return nil, fmt.Errorf("the weightType of %q must be %q or %q", b.Variation, weightVariable, weightFix)
		}
		if stickiness {
			// Only the one of the first variant is used, and it is the attribute of the split.
			v.Stickiness = stickinessOf(s)
			if own, ok := b.Extra[extraStickiness].(string); ok && i > 0 {
				v.Stickiness = own
			}
		}
		var err error
		if v.Overrides, err = parseOverrides(b.Extra[extraOverrides]); err != nil {
			return nil, fmt.Errorf("overrides of %q: %w", b.Variation, err)
		}
		out = append(out, v)
	}
	return out, nil
}

// convert copies v in the struct pointed to by out, through JSON.
func convert(v, out any) error {
	if v == nil {
		return nil
	}
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, out)
}
