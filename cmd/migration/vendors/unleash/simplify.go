package unleash

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors"
)

var _ vendors.Simplifier = Vendor{}

// Simplify implements vendors.Simplifier. It follows what the dialect reads: the kind of a rule only matters for the
// custom strategies, the conditions are checked whatever their order, and the default rule is one more rule.
func (Vendor) Simplify(file *flagfile.File) *flagfile.File {
	resolved, err := dialect{}.Resolve(file)
	if err != nil {
		return file
	}
	out := *resolved
	out.Flags = make(map[string]*flagfile.Flag, len(resolved.Flags))
	for key, def := range resolved.Flags {
		out.Flags[key] = simpleFlag(key, def)
	}
	out.Segments = make(map[string]*flagfile.Segment, len(resolved.Segments))
	for key, s := range resolved.Segments {
		if s != nil && len(s.Rules) == 1 && !s.Rules[0].Exclude {
			if c, ok := simpleConditions(s.Rules[0].If); ok {
				s = &flagfile.Segment{Rules: []flagfile.SegmentRule{{If: c}}}
			}
		}
		out.Segments[key] = s
	}
	return &out
}

func simpleFlag(key string, def *flagfile.Flag) *flagfile.Flag {
	if def == nil {
		return nil
	}
	out := *def
	if off := def.OffVariation; off == nil || !def.Disable { // it is not used when the flag is enabled
		out.OffVariation = flagfile.Ptr(variationDisabled)
	}
	if def.Disable && isVariation(out.OffVariation, variationDisabled) {
		out.Requires, out.Targeting, out.DefaultRule = nil, nil, nil
		return &out
	}
	// The flags with another offVariation are enabled for the SDKs, see Resolve.
	out.Disable, out.OffVariation = false, flagfile.Ptr(variationDisabled)
	if on, ok := def.Extra[extraImpression].(bool); ok && !on {
		out.Extra = without(def.Extra, extraImpression)
	}
	out.Requires = slices.Clone(def.Requires)
	for i := range out.Requires {
		r := &out.Requires[i]
		r.Variations = slices.Compact(slices.Sorted(slices.Values(r.Variations)))
		if on, ok := r.Extra[extraEnabled].(bool); ok && on {
			r.Extra = without(r.Extra, extraEnabled)
		}
	}
	rules := slices.Clone(def.Targeting)
	if def.DefaultRule != nil {
		rules = append(rules, *def.DefaultRule)
	}
	out.Targeting, out.DefaultRule = nil, nil
	for i := range rules {
		r := simpleRule(key, &rules[i])
		out.Targeting = append(out.Targeting, r)
		if r.If == nil { // the next ones serve nobody
			break
		}
	}
	// Without an answer, the flag is off too.
	if n := len(out.Targeting); n > 0 && out.Targeting[n-1].If == nil &&
		isVariation(out.Targeting[n-1].Variation, variationDisabled) {
		out.Targeting = out.Targeting[:n-1]
	}
	return &out
}

func simpleRule(flag string, rule *flagfile.Rule) flagfile.Rule {
	out := *rule
	conditions, ok := simpleConditions(rule.If)
	if !ok {
		return out
	}
	out.If, out.Name = conditions, ""
	custom := conditions != nil && slices.ContainsFunc(append([]flagfile.Condition{*conditions}, conditions.All...),
		func(c flagfile.Condition) bool { return c.Op == condCustom })
	if !custom { // the SDKs do not look at the parameters that the strategy does not use
		out.Kind, out.Extra = "", nil
	}
	if rule.Split != nil {
		out.Variation, out.Split = simpleSplit(flag, rule.Split)
	}
	return out
}

// simpleConditions sorts the conditions that must all be true. It is nil when everybody matches.
func simpleConditions(c *flagfile.Condition) (*flagfile.Condition, bool) {
	list, err := flatten(c)
	if err != nil {
		return nil, false
	}
	type written struct {
		text string
		c    flagfile.Condition
	}
	var out []written
	for _, c := range list {
		values, err := texts(c.Values)
		if err != nil {
			return nil, false
		}
		if c.Op == condRollout && c.Split != nil {
			if c.Split = simpleRollout(c.Split); c.Split == nil {
				continue
			}
		}
		c.Values = anys(simpleValues(c.Op, values))
		if fold, ok := c.Extra[extraCaseInsensitive].(bool); ok && !fold {
			c.Extra = without(c.Extra, extraCaseInsensitive)
		}
		if c.Op == condSegment { // each segment is a condition
			for _, v := range c.Values {
				one := flagfile.Condition{Op: c.Op, Values: []any{v}, Negate: c.Negate}
				text, _ := json.Marshal(one)
				out = append(out, written{string(text), one})
			}
			continue
		}
		text, err := json.Marshal(c)
		if err != nil {
			return nil, false
		}
		out = append(out, written{string(text), c})
	}
	slices.SortFunc(out, func(a, b written) int { return strings.Compare(a.text, b.text) })
	out = slices.CompactFunc(out, func(a, b written) bool {
		return a.text == b.text && a.c.Op != condRollout // two draws are not one
	})
	all := make([]flagfile.Condition, len(out))
	for i := range out {
		all[i] = out[i].c
	}
	return allOf(all), true
}

func simpleValues(op string, values []string) []string {
	if op == condAddresses || op == condHosts {
		for i := range values {
			values[i] = strings.TrimSpace(values[i])
		}
	}
	if listOperator(op) || !isConstraint(op) {
		return slices.Compact(slices.Sorted(slices.Values(values)))
	}
	return values
}

// simpleRollout is nil when everybody is in the rollout.
func simpleRollout(s *flagfile.Split) *flagfile.Split {
	out := *s
	if noGroup, _ := s.Extra[extraNoGroupID].(bool); noGroup || len(s.Buckets) != 1 || s.Buckets[0].Weight <= 0 {
		return &flagfile.Split{Method: methodRollout} // nobody
	}
	out.Extra, out.Buckets = nil, []flagfile.Bucket{{Weight: s.Buckets[0].Weight}}
	if s.Method == methodRandom {
		out.Attribute, out.Salt = "", ""
	} else {
		out.Attribute = stickinessOf(s)
	}
	if out.Attribute == stickinessRandom {
		out.Salt = ""
	}
	const everybody = 100
	drawn := s.Method == methodRandom || out.Attribute == stickinessRandom || out.Attribute == stickinessDefault
	if drawn && s.Buckets[0].Weight >= everybody { // the other attributes can be missing
		return nil
	}
	return &out
}

// simpleSplit gives the variation when everybody has the same one.
func simpleSplit(flag string, s *flagfile.Split) (*string, *flagfile.Split) {
	out := flagfile.Split{Method: s.Method, Attribute: stickinessOf(s), Salt: s.Salt}
	if missing, _ := s.Extra[extraFlagSalt].(bool); missing {
		out.Salt = flag
	}
	if out.Attribute == stickinessRandom {
		out.Salt = ""
	}
	overridden := false
	for _, b := range s.Buckets {
		overrides, err := parseOverrides(b.Extra[extraOverrides])
		if err != nil {
			return nil, s
		}
		if b.Weight == 0 && len(overrides) == 0 {
			continue
		}
		simple := flagfile.Bucket{Variation: b.Variation, Weight: b.Weight}
		if len(overrides) > 0 {
			overridden = true
			simple.Extra = map[string]any{extraOverrides: overrides}
		}
		out.Buckets = append(out.Buckets, simple)
	}
	switch {
	case overridden:
	case len(out.Buckets) == 1:
		return flagfile.Ptr(out.Buckets[0].Variation), nil
	case len(out.Buckets) == 0 && s.Extra[extraFrom] == fromFlag:
		return flagfile.Ptr(variationEnabled), nil
	}
	return nil, &out
}

// without copies a map without one of its names.
func without(m map[string]any, name string) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		if k != name {
			out[k] = v
		}
	}
	return orNil(out)
}
