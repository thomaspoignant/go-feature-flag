package configcat

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
)

// Render implements vendors.Vendor. The document has no "p.u" nor "p.r": SDKs must not be redirected to ConfigCat.
func (Vendor) Render(file *flagfile.File) ([]byte, error) {
	c, err := render(file)
	if err != nil {
		return nil, err
	}
	return json.Marshal(c)
}

func render(file *flagfile.File) (*nativeConfig, error) {
	file, err := dialect{}.Resolve(file)
	if err != nil {
		return nil, err
	}
	c := &nativeConfig{Settings: map[string]*nativeSetting{}}
	// Without salt, some SDKs refuse the hashed conditions instead of using an empty one.
	if salt, ok := file.Extra[extraSalt].(string); ok {
		c.Preferences = &nativePreferences{Salt: &salt}
	}
	keys := segmentKeys(file)
	for _, key := range keys {
		s, err := renderSegment(file.Segments[key])
		if err != nil {
			return nil, fmt.Errorf("segment %q: %w", key, err)
		}
		c.Segments = append(c.Segments, s)
	}
	for key, f := range file.Flags {
		s, err := renderFlag(file, f, keys)
		if err != nil {
			return nil, fmt.Errorf("flag %q: %w", key, err)
		}
		c.Settings[key] = s
	}
	return c, nil
}

// segmentKeys orders the segments, because ConfigCat refers to them by index.
func segmentKeys(file *flagfile.File) []string {
	return slices.SortedFunc(maps.Keys(file.Segments), func(a, b string) int {
		if len(a) != len(b) && strings.HasPrefix(a, "segment-") && strings.HasPrefix(b, "segment-") {
			return len(a) - len(b)
		}
		return strings.Compare(a, b)
	})
}

func renderSegment(s *flagfile.Segment) (*nativeSegment, error) {
	if len(s.Rules) != 1 || s.Rules[0].Exclude {
		return nil, errors.New(`ConfigCat needs exactly one rule, without "exclude"`)
	}
	out := &nativeSegment{Name: s.Name, Conditions: []*nativeUserCondition{}}
	list, err := leaves(s.Rules[0].If)
	if err != nil {
		return nil, err
	}
	for i := range list {
		c, err := renderCondition(&list[i], nil, nil)
		if err != nil {
			return nil, err
		}
		if c.User == nil {
			return nil, fmt.Errorf("condition %q cannot be used in a segment", list[i].Op)
		}
		out.Conditions = append(out.Conditions, c.User)
	}
	return out, nil
}

func renderFlag(file *flagfile.File, f *flagfile.Flag, segments []string) (*nativeSetting, error) {
	if len(f.Requires) > 0 {
		return nil, errRequires
	}
	t, err := settingTypeNumber(text(f.Extra, extraType))
	if err != nil {
		return nil, err
	}
	out := &nativeSetting{Type: t}
	if f.Disable {
		out.Value, out.VariationID, err = renderValue(f, *f.OffVariation)
		return out, err
	}
	if f.DefaultRule == nil || f.DefaultRule.Variation == nil || f.DefaultRule.If != nil || f.DefaultRule.Split != nil {
		return nil, errors.New("the default rule needs a variation, and nothing else")
	}
	if out.Value, out.VariationID, err = renderValue(f, *f.DefaultRule.Variation); err != nil {
		return nil, err
	}
	attribute, err := percentageAttribute(f)
	if err != nil {
		return nil, err
	}
	if attribute != "" || flagged(f.Extra, extraEmptyAttribute) {
		out.PercentageAttribute = &attribute
	}
	for i := range f.Targeting {
		if err := renderRule(out, f, i, segments, file); err != nil {
			return nil, fmt.Errorf("rule %d: %w", i+1, err)
		}
	}
	return out, nil
}

// percentageAttribute gives the attribute of the splits. ConfigCat has only one for the whole flag.
func percentageAttribute(f *flagfile.Flag) (string, error) {
	var attributes []string
	for i := range f.Targeting {
		if s := f.Targeting[i].Split; s != nil && len(s.Buckets) > 0 && !slices.Contains(attributes, s.Attribute) {
			attributes = append(attributes, s.Attribute)
		}
	}
	switch len(attributes) {
	case 0:
		return "", nil
	case 1:
		return attributes[0], nil
	}
	return "", errors.New("all the splits of a flag must use the same attribute")
}

func renderRule(out *nativeSetting, f *flagfile.Flag, i int, segments []string, file *flagfile.File) error {
	r := &f.Targeting[i]
	if r.OnMiss != "" {
		return errors.New("onMiss does not exist in ConfigCat")
	}
	if r.Kind == kindPercentage {
		if i != len(f.Targeting)-1 || r.If != nil || r.Split == nil {
			return fmt.Errorf("%q must be the last rule, with a split and no condition", kindPercentage)
		}
		var err error
		out.Percentages, err = renderSplit(f, r.Split)
		return err
	}
	list, err := leaves(r.If)
	if err != nil {
		return err
	}
	n := &nativeRule{}
	for j := range list {
		c, err := renderCondition(&list[j], segments, file)
		if err != nil {
			return err
		}
		n.Conditions = append(n.Conditions, c)
	}
	switch {
	case r.Split != nil && r.Variation != nil:
		return errors.New("a rule cannot have both a variation and a split")
	case r.Split != nil:
		n.Percentages, err = renderSplit(f, r.Split)
	case r.Variation != nil:
		n.Served = &nativeServed{}
		n.Served.Value, n.Served.VariationID, err = renderValue(f, *r.Variation)
		original := []byte(text(r.Extra, extraPercentages))
		if len(original) > 0 && json.Unmarshal(original, &n.Percentages) != nil {
			n.Percentages = nil
		}
	default:
		return errors.New("a rule needs a variation or a split")
	}
	out.Rules = append(out.Rules, n)
	return err
}

func renderSplit(f *flagfile.Flag, s *flagfile.Split) ([]*nativeOption, error) {
	if s.Method != methodPercentage {
		return nil, fmt.Errorf("unknown bucketing method %q, expected %q", s.Method, methodPercentage)
	}
	if s.Kind != "" || s.Salt != "" || s.Seed != nil {
		return nil, errors.New("a ConfigCat split has no contextKind, salt nor seed")
	}
	out := make([]*nativeOption, 0, len(s.Buckets))
	for _, b := range s.Buckets {
		if b.Weight != float64(int64(b.Weight)) || b.Weight < 0 || b.Weight > 100 {
			return nil, fmt.Errorf("weight %v is not a whole number between 0 and 100", b.Weight)
		}
		v, id, err := renderValue(f, b.Variation)
		if err != nil {
			return nil, err
		}
		out = append(out, &nativeOption{Percentage: int64(b.Weight), Value: v, VariationID: id})
	}
	return out, nil
}

func renderValue(f *flagfile.Flag, name string) (*nativeValue, string, error) {
	value, ok := f.Variations[name]
	if !ok {
		if name == invalidVariation {
			return &nativeValue{}, "", nil
		}
		return nil, "", fmt.Errorf("variation %q does not exist", name)
	}
	v, err := typed{value, variationType(f, name)}.native()
	if err != nil {
		return nil, "", fmt.Errorf("variation %q: %w", name, err)
	}
	texts, _ := f.Extra[extraValues].(map[string]any)
	v = withOthers(v, text(texts, name))
	ids, _ := f.Extra[extraVariationIDs].(map[string]any)
	return v, text(ids, name), nil
}

// leaves flattens a condition: ConfigCat only has a list of conditions that must all match.
func leaves(c *flagfile.Condition) ([]flagfile.Condition, error) {
	switch {
	case c == nil || c.Op == opAlways:
		return nil, nil
	case len(c.Any) > 0 || c.Not != nil:
		return nil, errors.New(`ConfigCat only supports a list of conditions in "all"`)
	case c.Op != "":
		return []flagfile.Condition{*c}, nil
	}
	for i := range c.All {
		if c.All[i].Op == "" || c.All[i].Op == opAlways {
			return nil, errors.New(`ConfigCat only supports a flat list of conditions in "all"`)
		}
	}
	return c.All, nil
}

func renderCondition(c *flagfile.Condition, segments []string, file *flagfile.File) (*nativeCondition, error) {
	switch c.Op {
	case opInvalid:
		return &nativeCondition{}, nil
	case opInSegment, opNotInSegment:
		key, err := one[string](c)
		if err != nil {
			return nil, err
		}
		n := &nativeSegmentCondition{Index: slices.Index(segments, key)}
		if n.Index < 0 {
			return nil, fmt.Errorf("segment %q does not exist", key)
		}
		if c.Op == opNotInSegment {
			n.Comparator = not(c)
		}
		return &nativeCondition{Segment: n}, nil
	case opFlagEquals, opFlagDiffers:
		if file == nil {
			return nil, fmt.Errorf("condition %q cannot be used in a segment", c.Op)
		}
		n := &nativeFlagCondition{Flag: c.Attribute, Value: &nativeValue{}}
		if c.Op == opFlagDiffers {
			n.Comparator = not(c)
		}
		if flagged(c.Extra, extraNoValue) {
			return &nativeCondition{Flag: n}, nil
		}
		value, err := exactValue(c)
		if err != nil {
			return nil, err
		}
		n.Value, err = typed{value, kindOf(value, text(c.Extra, extraType), flagType(file.Flags[c.Attribute]))}.native()
		n.Value = withOthers(n.Value, text(c.Extra, extraValue))
		return &nativeCondition{Flag: n}, err
	}
	n, err := renderUserCondition(c)
	return &nativeCondition{User: n}, err
}

// withOthers gives the original value, that has several types, if the one read by the Go SDK was not edited.
func withOthers(v *nativeValue, original string) *nativeValue {
	var n nativeValue
	if original == "" || json.Unmarshal([]byte(original), &n) != nil {
		return v
	}
	was, ok1 := n.get()
	if now, ok2 := v.get(); !ok1 || !ok2 || was != now {
		return v
	}
	return &n
}

func not(c *flagfile.Condition) uint8 {
	if n, ok := flagfile.Rounded(c.Extra[extraComparator]).(float64); ok && n > 1 && n < 256 {
		return uint8(n)
	}
	return 1
}

func renderUserCondition(c *flagfile.Condition) (*nativeUserCondition, error) {
	if number, ok := strings.CutPrefix(c.Op, opUnknown); ok {
		i, err := strconv.ParseUint(number, 10, 8)
		return &nativeUserCondition{Attribute: c.Attribute, Comparator: uint8(i)}, err
	}
	number := operatorNumber(c.Op)
	if number < 0 {
		return nil, fmt.Errorf("unknown condition %q", c.Op)
	}
	n := &nativeUserCondition{Attribute: c.Attribute, Comparator: uint8(number)} // #nosec G115 -- lower than 36
	if flagged(c.Extra, extraNoValue) {
		return n, nil
	}
	switch operators[number].operand {
	case operandText:
		v, err := one[string](c)
		n.Text = &v
		return n, err
	case operandNumber:
		v, err := exactValue(c)
		if err != nil {
			return nil, err
		}
		n.Number, err = newDecimal(v)
		return n, err
	}
	list, err := stringValues(c.Values)
	n.List = &list
	return n, err
}
