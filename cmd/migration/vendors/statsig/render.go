package statsig

import (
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

// render writes the document of /v1/download_config_specs, without its time.
func render(file *flagfile.File) (fields, error) {
	file, err := dialect{}.Resolve(file)
	if err != nil {
		return nil, err
	}
	written, err := documentText(file)
	if err != nil {
		return nil, err
	}
	d := fieldsOf(restore(written, file.Extra, func(text json.RawMessage) (json.RawMessage, error) {
		return againDocument(file, text)
	}))
	for name, s := range file.Segments {
		if _, err := segmentIDs(s); err != nil {
			return nil, fmt.Errorf("segment %q: %w", name, err)
		}
	}
	lists, autotunes := map[string][]json.RawMessage{}, map[string]json.RawMessage{}
	if hidden, _ := file.Extra[extraHidden].(map[string]any); hidden != nil {
		for name, v := range hidden {
			if f := file.Flags[prefixConfig+name]; f == nil || offByHand(f) {
				continue // the core would serve the autotune
			}
			if autotunes[name], err = json.Marshal(v); err != nil {
				return nil, err
			}
		}
	}
	for _, key := range slices.Sorted(maps.Keys(file.Flags)) {
		prefix, name := splitKey(key)
		text, err := flagText(key, file.Flags[key])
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
	text, err := write(d, file.Extra)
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

func againDocument(file *flagfile.File, text json.RawMessage) (json.RawMessage, error) {
	var d nativeSpecs
	lenient(text, &d)
	if !d.HasUpdates || len(d.FeatureGates)+len(d.DynamicConfigs)+len(d.LayerConfigs) > 0 {
		return nil, errEdited
	}
	for name := range d.IDLists {
		if file.Segments[name] == nil {
			return nil, errEdited
		}
	}
	extra := toExtra(d.nativeSettings)
	keepUnknown(&extra, fieldsOf(text), knownTop)
	return documentText(&flagfile.File{Extra: extra, Segments: file.Segments, Flags: file.Flags})
}

var errEdited = errors.New("the part was edited")

// flagText writes a gate, a config, a layer or an autotune.
func flagText(key string, f *flagfile.Flag) (json.RawMessage, error) {
	prefix, name := splitKey(key)
	switch prefix {
	case prefixAutotune:
		text, err := autotuneText(name, f)
		if err != nil {
			return nil, err
		}
		return restore(text, f.Extra, func(text json.RawMessage) (json.RawMessage, error) {
			var n nativeCMAB
			_ = n.UnmarshalJSON(text)
			return autotuneText(name, (&importer{}).autotune(key, &n))
		}), nil
	case prefixGate, prefixConfig, prefixLayer:
	default:
		return nil, fmt.Errorf("the key must start with %q, %q, %q or %q", prefixGate, prefixConfig, prefixLayer,
			prefixAutotune)
	}
	text, err := specText(key, f)
	if err != nil {
		return nil, err
	}
	text = restore(text, specExtra(key, f), func(text json.RawMessage) (json.RawMessage, error) {
		return againSpec(key, f, text)
	})
	if len(f.Targeting) == 0 {
		return text, nil
	}
	spec := fieldsOf(text)
	kind := typeOf(text)
	rules := make([]json.RawMessage, len(f.Targeting))
	for i := range f.Targeting {
		if rules[i], err = fullRule(key, kind, f, &f.Targeting[i]); err != nil {
			return nil, fmt.Errorf("rule %d: %w", i+1, err)
		}
	}
	if spec["rules"], err = json.Marshal(rules); err != nil {
		return nil, err
	}
	return spec.text(), nil
}

// typeOf reads the type of a flag like the Go SDK. A wrong one has the same effect as a missing one.
func typeOf(spec json.RawMessage) string {
	var s struct {
		Type string `json:"type"`
	}
	lenient(spec, &s)
	return s.Type
}

func autotuneText(name string, f *flagfile.Flag) (json.RawMessage, error) {
	n, err := renderAutotune(name, f)
	if err != nil {
		return nil, err
	}
	return write(n, f.Extra)
}

// switchedOff tells if a flag was disabled in the file, and not in Statsig.
func switchedOff(f *flagfile.Flag) bool {
	return f.Disable && (f.Extra[extraDisabled] != true || f.OffVariation == nil ||
		*f.OffVariation != variationOff && *f.OffVariation != variationDefault)
}

// offByHand also finds the gates that are off and true: they have one rule for everybody, see alwaysOn.
func offByHand(f *flagfile.Flag) bool {
	return switchedOff(f) || len(f.Targeting) == 1 && f.Targeting[0].Name == ruleOff &&
		text(f.Targeting[0].Extra, "id") == ruleOff && f.Targeting[0].If == nil
}

// specExtra forgets the default value of a gate that is switched off: some SDKs serve it.
func specExtra(key string, f *flagfile.Flag) map[string]any {
	original, _ := f.Extra[extraOriginal].(map[string]any)
	if !isGate(key) || !switchedOff(f) || original == nil {
		return f.Extra
	}
	extra := maps.Clone(f.Extra)
	original = maps.Clone(original)
	delete(original, fieldDefaultValue)
	extra[extraOriginal] = original
	return extra
}

// specText writes a flag without its rules, unless it has none.
func specText(key string, f *flagfile.Flag) (json.RawMessage, error) {
	_, name := splitKey(key)
	n, err := renderSpec(name, f, isGate(key))
	if err != nil {
		return nil, err
	}
	text, err := write(n, f.Extra)
	if err != nil || len(f.Targeting) == 0 {
		return text, err
	}
	return without(text, "rules"), nil
}

func without(text json.RawMessage, name string) json.RawMessage {
	out := fieldsOf(text)
	if out == nil {
		return text
	}
	delete(out, name)
	return out.text()
}

func againSpec(key string, f *flagfile.Flag, text json.RawMessage) (json.RawMessage, error) {
	var n nativeSpec
	_ = n.UnmarshalJSON(text)
	if len(n.Rules) > 0 {
		return nil, errEdited
	}
	if !isGate(key) && !strings.EqualFold(n.Type, typeConfig) {
		// The Go SDK gives an empty value for this type.
		for _, v := range f.Variations {
			if m, ok := v.(map[string]any); !ok || len(m) > 0 {
				return nil, errEdited
			}
		}
	}
	again := (&importer{}).spec(key, &n)
	if len(f.Targeting) > 0 {
		again.Targeting = nil
		written, err := specText(prefixOf(key)+n.Name, again)
		return without(written, "rules"), err
	}
	return specText(prefixOf(key)+n.Name, again)
}

func prefixOf(key string) string {
	prefix, _ := splitKey(key)
	return prefix
}

// ruleText writes a rule without its conditions.
func ruleText(key string, f *flagfile.Flag, r *flagfile.Rule) (json.RawMessage, error) {
	n, err := renderRule(f, r, isGate(key))
	if err != nil {
		return nil, err
	}
	text, err := write(n, r.Extra)
	return without(text, fieldConditions), err
}

const fieldConditions = "conditions"

func fullRule(key, kind string, f *flagfile.Flag, r *flagfile.Rule) (json.RawMessage, error) {
	text, err := ruleText(key, f, r)
	if err != nil {
		return nil, err
	}
	conditions, err := renderConditions(r.If)
	if err != nil {
		return nil, err
	}
	ours := text
	text = restore(ours, r.Extra, func(text json.RawMessage) (json.RawMessage, error) {
		var n nativeRule
		_ = n.UnmarshalJSON(text)
		n.Conditions = nil
		again := flagfile.Flag{Variations: map[string]any{variationOn: true}}
		rule := (&importer{}).rule(key, kind, &again, &n)
		return ruleText(key, &again, &rule)
	})
	out := fieldsOf(text)
	switch original := r.Extra[extraOriginal].(type) {
	case string:
		if r.If == nil && string(text) == original {
			return text, nil // it is not an object
		}
		out = fieldsOf(ours)
	case map[string]any:
		switch kept := original[fieldConditions].(type) {
		case string:
			if r.If == nil {
				return text, nil
			}
		case []any:
			conditions = merge(kept, conditions, r.If == nil)
		}
	}
	if out[fieldConditions], err = json.Marshal(conditions); err != nil {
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
		if text != "" && json.Valid([]byte(text)) {
			out = append(out, json.RawMessage(text))
			continue
		}
		if len(next) == 0 {
			return conditions
		}
		out, next = append(out, next[0]), next[1:]
	}
	if len(next) > 0 {
		return conditions
	}
	return out
}

func segmentIDs(s *flagfile.Segment) ([]string, error) {
	ids := []string{}
	for _, r := range s.Rules {
		if r.Exclude || r.If == nil || r.If.Op != opHashedID {
			return nil, fmt.Errorf("a Statsig id list only has %q conditions", opHashedID)
		}
		for _, v := range r.If.Values {
			id, ok := v.(string)
			if !ok || id == "" {
				return nil, fmt.Errorf("the id %v is not a text, add quotes", v)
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

func renderSpec(name string, f *flagfile.Flag, gate bool) (nativeSpec, error) {
	s := nativeSpec{Name: name, Type: typeConfig, Enabled: !f.Disable, Rules: []nativeRule{}}
	if gate {
		s.Type = typeGate
	}
	if err := fromExtra(f.Extra, &s.nativeSpecSettings); err != nil {
		return s, fmt.Errorf("extra: %w", err)
	}
	var err error
	if s.DefaultValue, err = defaultValue(f, gate); err != nil {
		return s, err
	}
	d := f.DefaultRule
	if d == nil || d.Split != nil || d.Flag != "" || d.Variation == nil || *d.Variation != *f.OffVariation {
		return s, errors.New("defaultRule must give the same variation as offVariation, add a last rule instead")
	}
	return s, nil
}

func renderRule(f *flagfile.Flag, r *flagfile.Rule, gate bool) (nativeRule, error) {
	n := nativeRule{Name: r.Name}
	if err := fromExtra(r.Extra, &n.nativeRuleSettings); err != nil {
		return n, fmt.Errorf("extra: %w", err)
	}
	if r.Split == nil || r.Split.Method != methodPercentage || len(r.Split.Buckets) != 1 ||
		r.OnMiss != flagfile.OnMissOff || r.Variation != nil {
		return n, fmt.Errorf("a Statsig rule needs a split %q with one bucket, and onMiss: %q",
			methodPercentage, flagfile.OnMissOff)
	}
	b := r.Split.Buckets[0]
	salt := r.Split.Salt
	n.Salt, n.IDType, n.PassPercentage = &salt, r.Split.Attribute, b.Weight
	if salt == "" && n.ID != "" {
		return n, errors.New("the split needs a salt; Statsig uses the id of the rule when it has none")
	}
	var err error
	if n.ReturnValue, err = variation(f, &b.Variation, gate); err != nil {
		return n, err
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

func publicCondition() json.RawMessage {
	text, _ := write(nativeCondition{Type: kindPublic, AdditionalValues: map[string]any{}, IDType: fieldUserID}, nil)
	return text
}

func renderConditions(c *flagfile.Condition) ([]json.RawMessage, error) {
	if c != nil && (len(c.Any) > 0 || c.Not != nil) {
		return nil, errors.New(`only a list of conditions in "all" exists in Statsig`)
	}
	list := conditionsOf(c)
	if len(list) == 0 {
		return []json.RawMessage{publicCondition()}, nil
	}
	out := make([]json.RawMessage, 0, len(list))
	for _, one := range list {
		text, err := conditionText(one)
		if err != nil {
			return nil, fmt.Errorf("condition %d: %w", len(out)+1, err)
		}
		out = append(out, restore(text, one.Extra, func(text json.RawMessage) (json.RawMessage, error) {
			var n nativeCondition
			_ = n.UnmarshalJSON(text)
			again := (&importer{}).condition(&n)
			if again == nil {
				return nil, errEdited
			}
			return conditionText(again)
		}))
	}
	return out, nil
}

// conditionsOf lists the conditions of a rule.
func conditionsOf(c *flagfile.Condition) []*flagfile.Condition {
	if c == nil {
		return nil
	}
	if c.Op != "" {
		return []*flagfile.Condition{c}
	}
	out := make([]*flagfile.Condition, len(c.All))
	for i := range c.All {
		out[i] = &c.All[i]
	}
	return out
}

func conditionText(c *flagfile.Condition) (json.RawMessage, error) {
	n, err := renderCondition(c)
	if err != nil {
		return nil, err
	}
	return write(n, c.Extra)
}

func renderCondition(c *flagfile.Condition) (nativeCondition, error) {
	n := nativeCondition{Type: c.Kind, Operator: orNull(c.Op), AdditionalValues: map[string]any{}, IDType: fieldUserID}
	switch {
	case c.Op == "" || c.Op == opHashedID || c.Op == opGateOff:
		return n, fmt.Errorf("the operator %q cannot be used here", c.Op)
	case c.Negate:
		return n, errors.New("negate does not exist in Statsig, use the opposite operator")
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
	switch c.Op {
	case opPassGate, opFailGate:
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
			n.IDType, n.AdditionalValues["salt"] = c.Split.Attribute, c.Split.Salt
		}
	default:
		n.Field = orNull(c.Attribute)
	}
	return n, nil
}

func renderAutotune(name string, f *flagfile.Flag) (nativeCMAB, error) {
	n := nativeCMAB{Name: name, Enabled: !f.Disable, Groups: []nativeGroup{}}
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
	if f.DefaultRule == nil {
		n.Enabled = false
		return n, nil
	}
	split := f.DefaultRule.Split
	if split == nil || split.Method != methodAutotune {
		return n, fmt.Errorf("the default rule of an autotune needs a split %q", methodAutotune)
	}
	var settings autotuneSettings
	if err := fromExtra(split.Extra, &settings); err != nil {
		return n, err
	}
	n.Salt, n.IDType = split.Salt, split.Attribute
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
