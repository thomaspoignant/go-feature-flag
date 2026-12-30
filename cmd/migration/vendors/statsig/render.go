package statsig

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
)

// Render implements vendors.Vendor. The result also has the content of the id lists, removed from what the SDKs
// receive because they download the lists separately.
func (Vendor) Render(file *flagfile.File) ([]byte, error) {
	d, err := render(file)
	if err != nil {
		return nil, err
	}
	return json.Marshal(d)
}

func render(file *flagfile.File) (*nativeSpecs, error) {
	file, err := dialect{}.Resolve(file)
	if err != nil {
		return nil, err
	}
	d := &nativeSpecs{
		HasUpdates: true, Time: 1, FeatureGates: []nativeSpec{}, DynamicConfigs: []nativeSpec{}, LayerConfigs: []nativeSpec{},
		IDLists: map[string]bool{}, IDListContents: map[string][]string{},
	}
	if err := fromExtra(file.Extra, &d.nativeSettings); err != nil {
		return nil, fmt.Errorf("extra: %w", err)
	}
	for _, key := range slices.Sorted(maps.Keys(file.Flags)) {
		f := file.Flags[key]
		prefix, name := splitKey(key)
		var err error
		var s nativeSpec
		if prefix != prefixAutotune {
			s, err = renderSpec(name, f, prefix == prefixGate)
		}
		switch prefix {
		case prefixGate:
			d.FeatureGates = append(d.FeatureGates, s)
		case prefixConfig:
			d.DynamicConfigs = append(d.DynamicConfigs, s)
		case prefixLayer:
			d.LayerConfigs = append(d.LayerConfigs, s)
		case prefixAutotune:
			if d.CMABConfigs == nil {
				d.CMABConfigs = map[string]nativeCMAB{}
			}
			d.CMABConfigs[name], err = renderAutotune(name, f)
		default:
			err = fmt.Errorf("the key must start with %q, %q, %q or %q", prefixGate, prefixConfig, prefixLayer, prefixAutotune)
		}
		if err != nil {
			return nil, fmt.Errorf("flag %q: %w", key, err)
		}
	}
	for name, s := range file.Segments {
		ids, err := segmentIDs(s)
		if err != nil {
			return nil, fmt.Errorf("segment %q: %w", name, err)
		}
		d.IDLists[name], d.IDListContents[name] = true, ids
	}
	return d, nil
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
	for i := range f.Targeting {
		r, err := renderRule(f, &f.Targeting[i], gate)
		if err != nil {
			return s, fmt.Errorf("rule %d: %w", i+1, err)
		}
		s.Rules = append(s.Rules, r)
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
	if n.EmptySalt && salt == n.ID {
		salt = ""
	}
	n.EmptySalt = false
	var err error
	if n.ReturnValue, err = variation(f, &b.Variation, gate); err != nil {
		return n, err
	}
	if gate && string(n.ReturnValue) != "true" {
		return n, errors.New("a rule of a gate must give true, use a weight of 0 to give false")
	}
	if r.Flag != "" {
		prefix, name := splitKey(r.Flag)
		if prefix != prefixConfig || gate {
			return n, fmt.Errorf("%q cannot be served here, only a layer or a config can serve a config", r.Flag)
		}
		n.ConfigDelegate = name
	}
	n.Conditions, err = renderConditions(r.If)
	return n, err
}

func renderConditions(c *flagfile.Condition) ([]nativeCondition, error) {
	public := []nativeCondition{{Type: kindPublic, AdditionalValues: map[string]any{}, IDType: "userID"}}
	if c == nil {
		return public, nil
	}
	if len(c.Any) > 0 || c.Not != nil {
		return nil, errors.New(`only a list of conditions in "all" exists in Statsig`)
	}
	list := c.All
	if c.Op != "" {
		list = []flagfile.Condition{*c}
	}
	if len(list) == 0 {
		return public, nil
	}
	out := make([]nativeCondition, 0, len(list))
	for i := range list {
		n, err := renderCondition(&list[i])
		if err != nil {
			return nil, fmt.Errorf("condition %d: %w", i+1, err)
		}
		out = append(out, n)
	}
	return out, nil
}

func renderCondition(c *flagfile.Condition) (nativeCondition, error) {
	n := nativeCondition{Type: c.Kind, Operator: c.Op, AdditionalValues: map[string]any{}, IDType: "userID"}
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
		n.Type, n.Field = kindUserField, c.Attribute
	case kindUnitID:
		n.IDType = c.Attribute
	case kindUserBucket:
		n.IDType = c.Attribute
		if c.Split != nil {
			n.IDType, n.AdditionalValues["salt"] = c.Split.Attribute, c.Split.Salt
		}
	default:
		n.Field = c.Attribute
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
