package statsig

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
)

// Render implements vendors.Vendor. The result also has the content of the id lists, removed from what the SDKs
// receive because they download the lists separately.
func (Vendor) Render(file *flagfile.File) ([]byte, error) {
	file, err := dialect{}.Resolve(file)
	if err != nil {
		return nil, err
	}
	d, err := render(file)
	if err != nil {
		return nil, err
	}
	d["time"] = json.RawMessage("1")
	contents := map[string][]string{}
	for name, s := range file.Segments {
		if contents[name], err = segmentIDs(s); err != nil {
			return nil, fmt.Errorf("segment %q: %w", name, err)
		}
	}
	if d["id_list_contents"], err = json.Marshal(contents); err != nil {
		return nil, err
	}
	return d.text(), nil
}

// render writes the document of /v1/download_config_specs, without its time. The file was resolved.
func render(file *flagfile.File) (fields, error) {
	written, err := documentText(file)
	if err != nil {
		return nil, err
	}
	if err := checkOtherSDKs(file.Extra); err != nil {
		return nil, err
	}
	restored, _ := restore(written, sealOfDocument(file.Extra), "", "")
	d := fieldsOf(restored)
	for name, s := range file.Segments {
		if _, err := segmentIDs(s); err != nil {
			return nil, fmt.Errorf("segment %q: %w", name, err)
		}
	}
	lists, autotunes := map[string][]json.RawMessage{}, map[string]json.RawMessage{}
	if hidden, _ := file.Extra[extraHidden].(map[string]any); hidden != nil {
		for name, v := range hidden {
			if f := file.Flags[prefixConfig+name]; f == nil || switchedOff(f) {
				continue // the core would serve the autotune
			}
			if autotunes[name], err = json.Marshal(v); err != nil {
				return nil, err
			}
		}
	}
	doc := newDocument(file)
	for _, key := range slices.Sorted(maps.Keys(file.Flags)) {
		prefix, name := splitKey(key)
		text, err := doc.flag(key, file.Flags[key])
		if err != nil {
			return nil, fmt.Errorf("flag %q: %w", key, err)
		}
		if prefix == prefixAutotune {
			autotunes[name] = text
			continue
		}
		lists[prefix] = append(lists[prefix], text)
	}
	for prefix, field := range specFields {
		if len(lists[prefix]) > 0 {
			if d[field], err = json.Marshal(lists[prefix]); err != nil {
				return nil, err
			}
		}
	}
	withoutOverrides(d, file)
	if len(autotunes) > 0 {
		if d[fieldAutotunes], err = json.Marshal(autotunes); err != nil {
			return nil, err
		}
	}
	return d, nil
}

const fieldAutotunes = "cmab_configs"

//nolint:gochecknoglobals
var specFields = map[string]string{
	prefixGate: "feature_gates", prefixConfig: "dynamic_configs", prefixLayer: "layer_configs",
}

// documentText writes what is around the flags, with an empty list where there is no flag.
func documentText(file *flagfile.File) (json.RawMessage, error) {
	d := struct {
		HasUpdates bool            `json:"has_updates"`
		IDLists    map[string]bool `json:"id_lists"`
		nativeSettings
	}{HasUpdates: true, IDLists: map[string]bool{}}
	if err := fromExtra(file.Extra, &d.nativeSettings); err != nil {
		return nil, fmt.Errorf("extra: %w", err)
	}
	for name := range file.Segments {
		d.IDLists[name] = true
	}
	for name, configs := range d.Layers {
		if configs == nil {
			d.Layers[name] = []string{} // the legacy Node SDK fails on null
		}
	}
	text, err := write(d, file.Extra, knownTop)
	if err != nil {
		return nil, err
	}
	out := fieldsOf(text)
	for prefix, field := range specFields {
		if !hasFlag(file, prefix) {
			out[field] = json.RawMessage("[]")
		}
	}
	return out.text(), nil
}

func hasFlag(file *flagfile.File, prefix string) bool {
	for key := range file.Flags {
		if strings.HasPrefix(key, prefix) {
			return true
		}
	}
	return false
}

// document writes the parts of a file. It knows the other flags and segments, that the conditions can refer to.
type document struct {
	file *flagfile.File
	// loop has a number for each flag, the same for the flags that depend on each other.
	loop map[string]int
}

// flag writes a gate, a config, a layer or an autotune.
func (d *document) flag(key string, f *flagfile.Flag) (json.RawMessage, error) {
	if f == nil {
		return nil, errors.New("it is empty")
	}
	if v, ok := f.Extra[extraDisabled].(bool); f.Extra[extraDisabled] != nil && !ok {
		return nil, fmt.Errorf("the extra field %q must be true or false, not %v", extraDisabled, v)
	}
	var ours json.RawMessage
	var word string
	var problem, err error
	switch prefix, name := splitKey(key); prefix {
	case prefixAutotune:
		if ours, err = autotuneText(name, f); err == nil {
			word, problem = d.autotuneProblem(key, f)
		}
	case prefixGate, prefixConfig, prefixLayer:
		wrongType := originalTypeIsWrong(key, f)
		ours, err = d.specText(key, f, wrongType)
		if err != nil && !wrongType {
			return nil, err
		}
		if _, ok := restore(ours, f.Extra, key, ""); err != nil || !ok {
			ours, err = d.specText(key, f, false)
		}
		problem = specProblem(f)
	default:
		return nil, fmt.Errorf("the key must start with %q, %q, %q or %q", prefixGate, prefixConfig, prefixLayer,
			prefixAutotune)
	}
	if err != nil {
		return nil, err
	}
	text, sealed := restore(ours, f.Extra, key, word)
	if !sealed && problem != nil {
		return nil, problem
	}
	return text, nil
}

// typeOf reads the type of a flag like the Go SDK. A wrong one has the same effect as a missing one.
func typeOf(spec json.RawMessage) string {
	var s struct {
		Type string `json:"type"`
	}
	lenient(spec, &s)
	return s.Type
}

// originalTypeIsWrong finds the configs and layers that Statsig wrote with a type that makes the Go SDK give an empty
// value. This changes how their rules are kept.
func originalTypeIsWrong(key string, f *flagfile.Flag) bool {
	if isGate(key) {
		return false
	}
	switch original := f.Extra[extraOriginal].(type) {
	case string:
		return true // the flag is not an object
	case map[string]any:
		if original["type"] == nil {
			return false // it is not different
		}
		texts := fields{}
		for name, kept := range original {
			if text, _ := kept.(string); text != "" {
				texts[name] = json.RawMessage(text)
			}
		}
		return typeIsWrong(texts)
	}
	return false
}

// typeIsWrong tells if a config does not have the type of the configs. The name of the field can have capital letters.
func typeIsWrong(f fields) bool {
	for _, name := range append([]string{"type"}, slices.Sorted(maps.Keys(f))...) {
		if text, ok := f[name]; ok && strings.EqualFold(name, "type") {
			return !strings.EqualFold(typeOf(fields{"type": text}.text()), typeConfig)
		}
	}
	return true
}

func autotuneText(name string, f *flagfile.Flag) (json.RawMessage, error) {
	n, err := renderAutotune(name, f)
	if err != nil {
		return nil, err
	}
	return write(n, f.Extra, knownAutotune)
}

// specText writes a flag with its rules. The conditions and the rules that were not edited are the original ones.
func (d *document) specText(key string, f *flagfile.Flag, wrongType bool) (json.RawMessage, error) {
	_, name := splitKey(key)
	n, err := renderSpec(name, f, prefixOf(key))
	if err != nil {
		return nil, err
	}
	text, err := write(n, f.Extra, knownSpec)
	last, more := everybody(f)
	if err != nil || len(f.Targeting) == 0 && !more {
		return text, err
	}
	rules := make([]json.RawMessage, len(f.Targeting), len(f.Targeting)+1)
	for i := range f.Targeting {
		if rules[i], err = d.rule(key, wrongType, f, &f.Targeting[i]); err != nil {
			return nil, fmt.Errorf("rule %d: %w", i+1, err)
		}
	}
	if more {
		text, err := d.rule(key, false, f, last)
		if err != nil {
			return nil, fmt.Errorf("defaultRule: %w", err)
		}
		rules = append(rules, text)
	}
	spec := fieldsOf(text)
	if spec["rules"], err = json.Marshal(rules); err != nil {
		return nil, err
	}
	return spec.text(), nil
}

func without(text json.RawMessage, name string) json.RawMessage {
	out := fieldsOf(text)
	if out == nil {
		return text
	}
	delete(out, name)
	return out.text()
}

func prefixOf(key string) string {
	prefix, _ := splitKey(key)
	return prefix
}

const fieldConditions = "conditions"

func ruleText(key string, f *flagfile.Flag, r *flagfile.Rule, conditions []json.RawMessage) (json.RawMessage, error) {
	n, err := renderRule(f, r, isGate(key))
	if err != nil {
		return nil, err
	}
	text, err := write(n, r.Extra, knownRule)
	if err != nil {
		return nil, err
	}
	out := fieldsOf(text)
	if out[fieldConditions], err = json.Marshal(conditions); err != nil {
		return nil, err
	}
	return out.text(), nil
}

// whereRule is where a rule is, for its seal.
func whereRule(key string, wrongType bool) string {
	if wrongType {
		return key + " without value"
	}
	return key
}

func (d *document) rule(key string, wrongType bool, f *flagfile.Flag, r *flagfile.Rule) (json.RawMessage, error) {
	conditions, err := d.conditions(key, r.If)
	if err != nil {
		return nil, err
	}
	ours, err := ruleText(key, f, r, conditions)
	if err != nil {
		return nil, err
	}
	word, problem := d.ruleProblem(key, r)
	text, sealed := restore(ours, r.Extra, whereRule(key, wrongType), word)
	if !sealed {
		return ours, problem
	}
	original, _ := r.Extra[extraOriginal].(map[string]any)
	kept, ok := original[fieldConditions].([]any)
	if !ok {
		return text, nil
	}
	out := fieldsOf(text)
	if out[fieldConditions], err = json.Marshal(merge(kept, conditions, r.If == nil)); err != nil {
		return nil, err
	}
	return out.text(), nil
}

// merge puts the conditions that are always true back at their place. A flag file does not have them; they are the
// texts of kept, where "" is the place of another condition.
func merge(kept []any, conditions []json.RawMessage, none bool) []json.RawMessage {
	next := conditions
	if none {
		next = nil
	}
	out := make([]json.RawMessage, 0, len(kept))
	for _, k := range kept {
		text, _ := k.(string)
		if text != "" {
			out = append(out, json.RawMessage(text))
			continue
		}
		if len(next) == 0 {
			return conditions
		}
		out, next = append(out, next[0]), next[1:]
	}
	return out
}

// isHashedID tells if an id is written like in the lists of Statsig, see hashID.
func isHashedID(id string) bool {
	data, err := base64.StdEncoding.DecodeString(id)
	return err == nil && len(id) == 8 && len(data) == 6
}

func segmentIDs(s *flagfile.Segment) ([]string, error) {
	ids := []string{}
	if s == nil {
		return nil, errors.New("it is empty")
	}
	if len(s.Extra) > 0 {
		return nil, errors.New("a Statsig id list has no extra field")
	}
	for _, r := range s.Rules {
		c := r.If
		if r.Exclude || r.Kind != "" || len(r.Extra) > 0 || c == nil || c.Op != opHashedID || c.Attribute != "" ||
			c.Kind != "" || c.Negate || c.Split != nil || len(c.Extra) > 0 || c.All != nil || c.Any != nil || c.Not != nil {
			return nil, fmt.Errorf("a Statsig id list only has %q conditions, with values", opHashedID)
		}
		for _, v := range c.Values {
			id, ok := v.(string)
			if !ok || !isHashedID(id) {
				return nil, fmt.Errorf("%v is not a hashed id: write the first 8 characters of the SHA-256 of the id in "+
					"base64, between quotes", v)
			}
			ids = append(ids, id)
		}
	}
	return ids, nil
}

func raw(v any) (json.RawMessage, error) {
	data, err := json.Marshal(v)
	return data, err
}

// variation gives the value of a variation, that must be a boolean for a gate and an object for the others.
func variation(f *flagfile.Flag, name *string, gate bool) (json.RawMessage, error) {
	if name == nil {
		return nil, errors.New("a variation is missing")
	}
	v, ok := f.Variations[*name]
	if !ok {
		return nil, fmt.Errorf("variation %q does not exist", *name)
	}
	if gate {
		if _, ok := v.(bool); !ok {
			return nil, fmt.Errorf("variation %q of a gate must be true or false", *name)
		}
	} else if _, ok := v.(map[string]any); !ok {
		return nil, fmt.Errorf("variation %q must be an object", *name)
	}
	return raw(v)
}

// defaultValue checks what Statsig cannot do: only one value is served when no rule matches, or when the flag is off.
func defaultValue(f *flagfile.Flag, gate bool) (json.RawMessage, error) {
	if len(f.Requires) > 0 {
		return nil, errors.New(`"requires" does not exist in Statsig, use a pass_gate condition`)
	}
	if f.OffVariation == nil {
		return nil, errors.New("offVariation is required")
	}
	if gate && f.Variations[*f.OffVariation] != false {
		return nil, errors.New("offVariation of a gate must be false")
	}
	return variation(f, f.OffVariation, gate)
}

func enabled(f *flagfile.Flag) bool { return !f.Disable && f.Extra[extraDisabled] != true }

func renderSpec(name string, f *flagfile.Flag, prefix string) (nativeSpec, error) {
	s, gate := nativeSpec{Name: name, Type: typeConfig, Enabled: enabled(f), Rules: []nativeRule{}}, prefix == prefixGate
	if gate {
		s.Type = typeGate
	}
	if err := fromExtra(f.Extra, &s.nativeSpecSettings); err != nil {
		return s, fmt.Errorf("extra: %w", err)
	}
	if s.Entity == "" { // the shared core does not list the flags without it
		s.Entity = map[string]string{prefixGate: typeGate, prefixConfig: typeConfig, prefixLayer: "layer"}[prefix]
	}
	var err error
	if s.DefaultValue, err = defaultValue(f, gate); err != nil {
		return s, err
	}
	d := f.DefaultRule
	if d == nil || d.Variation == nil && d.Split == nil {
		return s, errors.New("defaultRule needs a variation, or a split")
	}
	if d.If != nil || d.Kind != "" || d.OnMiss != "" || d.Flag != "" || len(d.Extra) > 0 {
		return s, errors.New("defaultRule only has a variation, or a split")
	}
	return s, nil
}

// ruleDefault is the id that the SDKs give when no rule matches.
const ruleDefault = "default"

// everybody gives the last rule of the document when defaultRule does not serve offVariation: Statsig has nothing else
// for the users that match no rule. Its id is the one that the SDKs give in this case.
func everybody(f *flagfile.Flag) (*flagfile.Rule, bool) {
	d := f.DefaultRule
	if d == nil || d.Split == nil && (d.Variation == nil || f.OffVariation != nil && *d.Variation == *f.OffVariation) {
		return nil, false
	}
	r := *d
	r.Extra, r.OnMiss = map[string]any{"id": ruleDefault}, flagfile.OnMissOff
	if r.Name == "" {
		r.Name = ruleDefault
	}
	return &r, true
}

// splitOf gives the percentage of a rule. A variation without split is for everybody.
func splitOf(f *flagfile.Flag, r *flagfile.Rule, gate bool) (*flagfile.Split, error) {
	if r.Variation != nil && r.Split == nil && (r.OnMiss == "" || r.OnMiss == flagfile.OnMissOff) {
		s := &flagfile.Split{
			Method: methodPercentage, Attribute: fieldUserID, Salt: ruleDefault,
			Buckets: []flagfile.Bucket{{Variation: *r.Variation, Weight: 100}},
		}
		if gate && f.Variations[*r.Variation] == false {
			s.Buckets[0].Weight = 0
		}
		return s, nil
	}
	if r.Split == nil || r.Split.Method != methodPercentage || len(r.Split.Buckets) != 1 || r.Variation != nil {
		return nil, fmt.Errorf("a Statsig rule needs a variation, or a split %q with one bucket", methodPercentage)
	}
	if r.OnMiss != flagfile.OnMissOff {
		return nil, fmt.Errorf("a Statsig rule with a split needs onMiss: %q, the next rules are never read after it",
			flagfile.OnMissOff)
	}
	return r.Split, nil
}

func renderRule(f *flagfile.Flag, r *flagfile.Rule, gate bool) (nativeRule, error) {
	n := nativeRule{Name: r.Name}
	if err := fromExtra(r.Extra, &n.nativeRuleSettings); err != nil {
		return n, fmt.Errorf("extra: %w", err)
	}
	split, err := splitOf(f, r, gate)
	if err != nil {
		return n, err
	}
	b := split.Buckets[0]
	if r.Kind != "" || split.Kind != "" || split.Seed != nil || len(split.Extra)+len(b.Extra) > 0 {
		return n, errors.New("a Statsig rule has no kind, and its split no contextKind, seed or extra field")
	}
	salt := split.Salt
	n.Salt, n.IDType, n.PassPercentage = &salt, orUserID(split.Attribute), b.Weight
	if salt == "" && n.ID != "" {
		return n, errors.New("the split needs a salt; Statsig uses the id of the rule when it has none")
	}
	if n.ReturnValue, err = variation(f, &b.Variation, gate); err != nil {
		return n, err
	}
	if gate && r.Split == nil {
		n.ReturnValue = json.RawMessage(jsonTrue) // a rule that gives false is for 0% of the users
	}
	if gate && string(n.ReturnValue) != jsonTrue {
		return n, errors.New("a rule of a gate must give true, use a weight of 0 to give false")
	}
	if r.Flag != "" {
		prefix, name := splitKey(r.Flag)
		if prefix != prefixConfig || gate {
			return n, fmt.Errorf("%q cannot be served here, only a layer or a config can serve a config", r.Flag)
		}
		n.ConfigDelegate = name
	}
	return n, err
}

// orUserID writes the id used when none is given: some SDKs would read nothing.
func orUserID(idType string) string {
	if idType == "" {
		return fieldUserID
	}
	return idType
}

func publicCondition() json.RawMessage {
	text, _ := write(nativeCondition{Type: kindPublic, AdditionalValues: map[string]any{}, IDType: fieldUserID}, nil, "")
	return text
}

func (d *document) conditions(key string, c *flagfile.Condition) ([]json.RawMessage, error) {
	list, err := leaves(c)
	if err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return []json.RawMessage{publicCondition()}, nil
	}
	out := make([]json.RawMessage, 0, len(list))
	for i, one := range list {
		ours, err := conditionText(one)
		if err != nil {
			return nil, fmt.Errorf("condition %d: %w", i+1, err)
		}
		word, problem := d.conditionProblem(key, one, list)
		native, sealed := restore(ours, one.Extra, key, word)
		var rewrite *rewriteError
		if !sealed && errors.As(problem, &rewrite) {
			written := *one
			written.Values = []any{rewrite.pattern}
			if native, err = conditionText(&written); err != nil {
				return nil, err
			}
			if rewrite.present {
				guard, err := conditionText(present(one))
				if err != nil {
					return nil, err
				}
				out = append(out, guard)
			}
		} else if !sealed && problem != nil {
			return nil, fmt.Errorf("condition %d: %w", i+1, problem)
		}
		out = append(out, native)
	}
	return out, nil
}

// leaves lists the conditions of a rule: Statsig has one, or several that must all be true.
func leaves(c *flagfile.Condition) ([]*flagfile.Condition, error) {
	if c == nil {
		return nil, nil
	}
	list := []*flagfile.Condition{c}
	if c.All != nil {
		if len(c.All) == 0 || c.Op != "" || c.Kind != "" || c.Attribute != "" || c.Values != nil || c.Negate ||
			c.Split != nil || len(c.Extra) > 0 {
			return nil, errors.New(`a list "all" cannot be empty, or be with another field like "op"`)
		}
		list = make([]*flagfile.Condition, len(c.All))
		for i := range c.All {
			list[i] = &c.All[i]
		}
	}
	for i, one := range append([]*flagfile.Condition{c}, list...) {
		switch {
		case one.Any != nil || one.Not != nil || i > 0 && one != c && one.All != nil:
			return nil, errors.New(`only a list of conditions in "all" exists in Statsig`)
		case i > 0 && one.Op == "":
			return nil, errors.New(`a condition needs an "op"; remove "if" for a rule that matches everybody`)
		}
	}
	return list, nil
}

// conditionsOf lists the conditions of a rule.
func conditionsOf(c *flagfile.Condition) []*flagfile.Condition {
	list, _ := leaves(c)
	return list
}

func conditionText(c *flagfile.Condition) (json.RawMessage, error) {
	n, err := renderCondition(c)
	if err != nil {
		return nil, err
	}
	return write(n, c.Extra, knownCondition)
}

func renderCondition(c *flagfile.Condition) (nativeCondition, error) {
	n := nativeCondition{Type: c.Kind, Operator: orNull(c.Op), AdditionalValues: map[string]any{}, IDType: fieldUserID}
	gate := c.Op == opPassGate || c.Op == opFailGate
	var none struct{}
	switch err := fromExtra(c.Extra, &none); {
	case err != nil:
		return n, fmt.Errorf("extra: %w", err)
	case c.Op == opHashedID || c.Op == opGateOff:
		return n, fmt.Errorf("the operator %q cannot be used here", c.Op)
	case c.Negate:
		return n, errors.New("negate does not exist in Statsig, use the opposite operator")
	case gate && (c.Kind != "" || c.Attribute != ""):
		return n, fmt.Errorf("%q only has values, the name of the gate", c.Op)
	case (c.Kind == kindTime || c.Kind == kindTargetApp) && c.Attribute != "":
		return n, fmt.Errorf("a condition %q has no attribute", c.Kind)
	case c.Split != nil:
		if s := c.Split; c.Kind != kindUserBucket || c.Attribute != "" || s.Method != methodUserBucket || s.Kind != "" ||
			s.Seed != nil || len(s.Buckets)+len(s.Extra) > 0 {
			return n, fmt.Errorf("a split in a condition is for %q, it has the method %q, an attribute and a salt",
				kindUserBucket, methodUserBucket)
		}
	}
	isList := slices.Contains(listOperators, c.Op) && c.Extra[extraNotAList] == nil
	switch {
	case isList && c.Values == nil:
		n.TargetValue = []any{}
	case isList:
		n.TargetValue = c.Values
	case len(c.Values) > 1:
		return n, fmt.Errorf("the operator %q takes one value", c.Op)
	case len(c.Values) == 1:
		n.TargetValue = c.Values[0]
	}
	if gate {
		n.Type, n.Operator = c.Op, ""
		return n, nil
	}
	switch c.Kind {
	case "":
		n.Type, n.Field = kindUserField, orNull(c.Attribute)
	case kindUnitID:
		n.IDType = c.Attribute
	case kindUserBucket:
		n.IDType = c.Attribute
		if c.Split != nil {
			n.IDType, n.AdditionalValues["salt"] = orUserID(c.Split.Attribute), c.Split.Salt
		}
	default:
		n.Field = orNull(c.Attribute)
	}
	return n, nil
}

func renderAutotune(name string, f *flagfile.Flag) (nativeCMAB, error) {
	n := nativeCMAB{Name: name, Enabled: enabled(f), Groups: []nativeGroup{}}
	if err := fromExtra(f.Extra, &n.nativeSpecSettings); err != nil {
		return n, fmt.Errorf("extra: %w", err)
	}
	var err error
	if n.DefaultValue, err = defaultValue(f, false); err != nil {
		return n, err
	}
	if len(f.Targeting) > 0 {
		r := &f.Targeting[0]
		if len(f.Targeting) > 1 || r.Kind != ruleTargeting || r.If == nil || r.If.Op != opGateOff || len(r.If.Values) != 1 ||
			r.Variation == nil || *r.Variation != *f.OffVariation {
			return n, fmt.Errorf("an autotune only has one rule, of kind %q", ruleTargeting)
		}
		gate, ok := r.If.Values[0].(string)
		if !ok {
			return n, errors.New("the name of the gate must be a text")
		}
		n.TargetingGateName = &gate
	}
	if !n.Enabled && (f.DefaultRule == nil || f.DefaultRule.Split == nil) {
		return n, nil
	}
	if f.DefaultRule == nil || f.DefaultRule.Split == nil || f.DefaultRule.Split.Method != methodAutotune {
		return n, fmt.Errorf("the default rule of an autotune needs a split %q", methodAutotune)
	}
	split := f.DefaultRule.Split
	var settings autotuneSettings
	if err := fromExtra(split.Extra, &settings); err != nil {
		return n, err
	}
	n.Salt, n.IDType = split.Salt, orUserID(split.Attribute)
	n.SampleRate, n.HigherIsBetter = settings.SampleRate, settings.HigherIsBetter
	if settings.Trained {
		n.Config = map[string]nativeGroupStat{}
	}
	for i := range split.Buckets {
		var g autotuneGroup
		if err := fromExtra(split.Buckets[i].Extra, &g); err != nil {
			return n, err
		}
		value, err := variation(f, &split.Buckets[i].Variation, false)
		if err != nil {
			return n, err
		}
		n.Groups = append(n.Groups, nativeGroup{Name: g.GroupName, ID: g.ID, ParameterValues: value})
		if g.Stats != nil && settings.Trained {
			n.Config[g.ID] = *g.Stats
		}
	}
	return n, nil
}
