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
	id, err := strconv.Atoi(key)
	if err != nil {
		return renderedSegment{}, errors.New("the key of an Unleash segment must be a number")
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
	out := map[string]any{extraImpression: false}
	maps.Copy(out, f.Extra)
	for _, k := range metadataFields {
		if v, ok := f.Metadata[k]; ok {
			out[k] = v
		}
	}
	out["name"], out["enabled"] = name, !f.Disable || !isVariation(f.OffVariation, variationDisabled)

	r := &flagRenderer{name: name, flag: f, strategies: []map[string]any{}}
	for i := range f.Targeting {
		if err := r.add(&f.Targeting[i]); err != nil {
			return nil, fmt.Errorf("rule %d: %w", i+1, err)
		}
	}
	// Without a default rule, or when it gives "disabled", the users who match no rule do not get the flag.
	def := f.DefaultRule
	switch {
	case def == nil || (def.Split == nil && isVariation(def.Variation, variationDisabled)):
		if len(f.Targeting) == 0 {
			out["enabled"] = false // a flag without a strategy is on for everybody
		}
	case def.If != nil:
		return nil, errors.New("the default rule cannot have a condition")
	default:
		if err := r.add(&flagfile.Rule{Kind: strategyAll, Variation: def.Variation, Split: def.Split}); err != nil {
			return nil, fmt.Errorf("default rule: %w", err)
		}
		if len(f.Targeting) == 0 && r.strategies[0]["variants"] == nil {
			r.strategies = r.strategies[:0]
		}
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
		out["dependencies"] = renderDependencies(f.Requires)
	}
	return out, nil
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
		if !reflect.DeepEqual(f.Variations[name], map[string]any{"enabled": want}) {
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

func renderDependencies(requires []flagfile.Requirement) []nativeDependency {
	out := make([]nativeDependency, 0, len(requires))
	for _, r := range requires {
		d := nativeDependency{Feature: r.Flag, Variants: r.Variations}
		if on, ok := r.Extra[extraEnabled].(bool); ok && !on {
			d.Enabled = flagfile.Ptr(false)
		}
		out = append(out, d)
	}
	return out
}

type flagRenderer struct {
	name       string
	flag       *flagfile.Flag
	strategies []map[string]any
	// own is the split of the variants that belong to the flag.
	own *flagfile.Split
}

func (r *flagRenderer) add(rule *flagfile.Rule) error {
	conditions, err := flatten(rule.If)
	if err != nil {
		return err
	}
	out := map[string]any{}
	maps.Copy(out, rule.Extra)
	delete(out, extraParameters)
	params := map[string]any{}
	if rest, ok := rule.Extra[extraParameters].(map[string]any); ok {
		maps.Copy(params, rest)
	}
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
	if out["name"], err = renderCheck(rule.Kind, special, params); err != nil {
		return err
	}
	if err := r.addVariants(rule, out, params); err != nil {
		return err
	}
	out["parameters"] = params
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
		id, err := strconv.Atoi(v)
		if err != nil {
			return nil, fmt.Errorf("segment %q: the key of an Unleash segment must be a number", v)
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
		maps.Copy(params, c.Extra)
		return kind, nil
	}
	return renderRollout(kind, c.Split, params)
}

func renderRollout(kind string, s *flagfile.Split, params map[string]any) (string, error) {
	if s == nil {
		return "", errors.New("a rollout condition needs a split")
	}
	var percentage string
	switch {
	case len(s.Buckets) > 0:
		percentage = strconv.FormatFloat(s.Buckets[0].Weight, 'f', -1, 64)
		if written, _ := s.Extra[extraWritten].(string); written != "" {
			f, err := strconv.ParseFloat(written, 64)
			if math.IsInf(f, 0) {
				f = math.Copysign(100, f)
			}
			if err == nil && f == s.Buckets[0].Weight {
				percentage = written
			}
		}
	case s.Extra[extraInvalid] != nil:
		percentage, _ = text(s.Extra[extraInvalid])
	}
	set := func(name string) {
		if percentage != "" || len(s.Extra) > 0 && s.Extra[extraInvalid] == "" {
			params[name] = percentage
		}
	}
	if s.Method == methodRandom {
		set("percentage")
		return strategyRandom, nil
	}
	gradual := kind == strategyGrUser && s.Attribute == fieldUserID ||
		kind == strategyGrSess && s.Attribute == fieldSessionID
	missing, _ := s.Extra[extraFlagSalt].(bool)
	if gradual {
		set("percentage")
		if s.Extra[extraNoGroupID] == nil {
			params["groupId"] = s.Salt
		}
		return kind, nil
	}
	set("rollout")
	params["stickiness"] = s.Attribute
	if s.Attribute == "" {
		params["stickiness"] = stickinessDefault
	}
	if !missing || s.Salt != "" {
		params["groupId"] = s.Salt
	}
	return strategyFlex, nil
}

func (r *flagRenderer) addVariants(rule *flagfile.Rule, out, params map[string]any) error {
	if rule.Split == nil {
		if isVariation(rule.Variation, variationEnabled) {
			return nil
		}
		if isVariation(rule.Variation, variationDisabled) {
			return errors.New(`an Unleash strategy cannot give "disabled", remove the rule`)
		}
		// One variant for everybody.
		groupID, ok := text(params["groupId"])
		if !ok {
			groupID = r.name
		}
		rule = &flagfile.Rule{Split: &flagfile.Split{
			Method: methodVariant, Attribute: stickinessDefault, Salt: groupID,
			Buckets: []flagfile.Bucket{{Variation: *rule.Variation, Weight: 1000}},
		}}
	}
	s := rule.Split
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
		return nil
	}
	if missing, _ := s.Extra[extraFlagSalt].(bool); !missing {
		if groupID, ok := text(params["groupId"]); ok && groupID != s.Salt {
			return fmt.Errorf("the rollout and the variants of a rule must have the same salt, got %q and %q",
				groupID, s.Salt)
		}
		params["groupId"] = s.Salt
	}
	noStickiness, _ := s.Extra[extraRolloutStickiness].(bool)
	variants, err := r.renderVariants(s, !noStickiness)
	if err != nil {
		return err
	}
	out["variants"] = variants
	return nil
}

func (r *flagRenderer) renderVariants(s *flagfile.Split, stickiness bool) ([]nativeVariant, error) {
	if s == nil {
		return []nativeVariant{}, nil
	}
	out := make([]nativeVariant, 0, len(s.Buckets))
	for i := range s.Buckets {
		b := &s.Buckets[i]
		var value variationValue
		if err := convert(r.flag.Variations[b.Variation], &value); err != nil {
			return nil, fmt.Errorf("variation %q: %w", b.Variation, err)
		}
		if !value.Enabled || value.Variant == nil {
			return nil, fmt.Errorf(
				`the variation %q must be written as {enabled: true, variant: {name: "..."}}`, b.Variation)
		}
		v := nativeVariant{Name: value.Variant.Name, Weight: int(b.Weight), Payload: value.Variant.Payload}
		v.WeightType, _ = b.Extra[extraWeightType].(string)
		if v.WeightType == "" {
			v.WeightType = "variable"
		}
		if stickiness {
			v.Stickiness = s.Attribute
			if own, ok := b.Extra[extraStickiness].(string); ok {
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
