package configcat

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors"
)

// Fields of Extra.
const (
	extraSalt         = "salt"         // file: secret mixed in the hashes
	extraType         = "type"         // flag: type of the setting. Condition: type of the number, if different
	extraNoValue      = "noValue"      // condition: there is nothing to compare to, evaluating it is an error
	extraVariationIDs = "variationIds" // flag: identifier of each variation
	extraValueTypes   = "valueTypes"   // flag: type of the numbers that have not the type of the setting
	// The fields below only matter for the SDKs that do not read a document like the Go SDK.
	extraEmptyAttribute = "emptyPercentageAttribute" // flag: the attribute of the percentages is an empty text
	extraValues         = "originalValues"           // flag: JSON text of the variations that have several values
	extraValue          = "originalValue"            // condition: the same, for the value to compare to
	extraExact          = "exact"                    // condition: all the digits of the number
	extraComparator     = "comparator"               // condition: a comparator that Go reads as "not"
	extraPercentages    = "originalPercentages"      // rule: JSON text of the percentages next to a value
)

// kindPercentage marks the percentage options of the flag itself, used when no rule matched.
const kindPercentage = "percentageOptions"

// invalidVariation is a name that no variation has: serving it is an error, like serving an invalid value in ConfigCat.
const invalidVariation = "invalid:value"

// Import implements vendors.Vendor.
func (Vendor) Import(raw []byte) (*flagfile.File, []vendors.Warning, error) {
	c, err := parseNative(raw)
	if err != nil {
		return nil, nil, fmt.Errorf("invalid ConfigCat document: %w", err)
	}
	im := importer{file: &flagfile.File{
		FormatVersion: flagfile.CurrentVersion,
		Source:        flagfile.Source{Vendor: Name},
		Segments:      map[string]*flagfile.Segment{},
		Flags:         map[string]*flagfile.Flag{},
	}, native: c}
	if im.file.Extra, err = envelope(raw, c); err != nil {
		return nil, nil, fmt.Errorf("invalid ConfigCat document: %w", err)
	}
	for i, s := range c.Segments {
		if err := im.segment(i, s); err != nil {
			return nil, nil, fmt.Errorf("invalid ConfigCat document: segment %d: %w", i, err)
		}
	}
	for key, s := range c.Settings {
		if err := im.flag(key, s); err != nil {
			return nil, nil, fmt.Errorf("invalid ConfigCat document: flag %q: %w", key, err)
		}
	}
	im.warnings = append(im.warnings, olderWarnings(c)...)
	slices.SortFunc(im.warnings, func(a, b vendors.Warning) int {
		return strings.Compare(a.Segment+a.Flag+a.Message, b.Segment+b.Flag+b.Message)
	})
	return im.file, slices.Compact(im.warnings), nil
}

type importer struct {
	file     *flagfile.File
	native   *nativeConfig
	warnings []vendors.Warning
}

func segmentKey(index int) string { return "segment-" + strconv.Itoa(index) }

// errNull is a part of the document that makes the official SDKs crash when it is missing.
var errNull = errors.New("a required part is missing or null")

func (im *importer) segment(index int, n *nativeSegment) error {
	if n == nil {
		return errNull
	}
	key := segmentKey(index)
	warn := func(message string) {
		im.warnings = append(im.warnings, vendors.Warning{Segment: key, Message: message})
	}
	rule := flagfile.SegmentRule{}
	if len(n.Conditions) > 0 {
		rule.If = &flagfile.Condition{}
	}
	for _, u := range n.Conditions {
		if u == nil {
			return errNull
		}
		rule.If.All = append(rule.If.All, userCondition(u, warn))
	}
	im.file.Segments[key] = &flagfile.Segment{Name: n.Name, Rules: []flagfile.SegmentRule{rule}}
	return nil
}

// flagImporter collects the variations of a flag while its rules are read.
type flagImporter struct {
	*importer
	key   string
	flag  *flagfile.Flag
	ids   map[string]any
	types map[string]any
	names map[served]string
}

// served is a key of a map: every field is compared.
//
//nolint:unused // see above
type served struct {
	typed
	id, original string
}

func (im *importer) flag(key string, n *nativeSetting) error {
	if n == nil {
		return errNull
	}
	fi := &flagImporter{
		importer: im, key: key, ids: map[string]any{}, types: map[string]any{}, names: map[served]string{},
		flag: &flagfile.Flag{Variations: map[string]any{}, Extra: map[string]any{extraType: settingType(n.Type)}},
	}
	base, err := fi.variation(n.Value, n.VariationID)
	if err != nil {
		return err
	}
	fi.flag.DefaultRule = &flagfile.Rule{Variation: &base}
	attribute := ""
	if n.PercentageAttribute != nil {
		if attribute = *n.PercentageAttribute; attribute == "" {
			fi.flag.Extra[extraEmptyAttribute] = true
		}
	}
	for i, r := range n.Rules {
		rule, err := fi.rule(r, attribute)
		if err != nil {
			return fmt.Errorf("rule %d: %w", i+1, err)
		}
		fi.flag.Targeting = append(fi.flag.Targeting, rule)
	}
	if len(n.Percentages) > 0 {
		split, err := fi.split(n.Percentages, attribute)
		if err != nil {
			return err
		}
		fi.flag.Targeting = append(fi.flag.Targeting, flagfile.Rule{Kind: kindPercentage, Split: split})
	}
	if len(fi.ids) > 0 {
		fi.flag.Extra[extraVariationIDs] = fi.ids
	}
	if len(fi.types) > 0 {
		fi.flag.Extra[extraValueTypes] = fi.types
	}
	im.file.Flags[key] = fi.flag
	return nil
}

func (fi *flagImporter) warn(message string) {
	fi.warnings = append(fi.warnings, vendors.Warning{Flag: fi.key, Message: message})
}

// variation gives the name of a served value, and adds it to the flag the first time.
func (fi *flagImporter) variation(v *nativeValue, id string) (string, error) {
	if v == nil {
		return "", errNull
	}
	value, ok := v.get()
	if !ok {
		fi.warn("a served value is empty: ConfigCat returns an error, and so do we")
		return invalidVariation, nil
	}
	key := served{typed: value, id: id}
	if v.fields() > 1 {
		if raw, err := json.Marshal(v); err == nil {
			key.original = string(raw)
		}
		fi.warn("a served value has several types: we serve the one read by the Go SDK, other SDKs may " +
			"return an error")
	}
	if name, ok := fi.names[key]; ok {
		return name, nil
	}
	setting := text(fi.flag.Extra, extraType)
	if setting != typeUnknown && setting != value.kind {
		fi.warn(fmt.Sprintf("a served value is of type %s but the flag is of type %s: depending on their language, the SDKs "+
			"serve it or return an error", value.kind, setting))
	}
	base := readableName(value.value)
	if base == "" {
		base = "variation"
	}
	name := base
	for i := 2; ; i++ {
		if _, used := fi.flag.Variations[name]; !used {
			break
		}
		name = base + "-" + strconv.Itoa(i)
	}
	fi.names[key], fi.flag.Variations[name] = name, value.value
	if id != "" {
		fi.ids[name] = id
	}
	if key.original != "" {
		texts, _ := fi.flag.Extra[extraValues].(map[string]any)
		if texts == nil {
			texts = map[string]any{}
			fi.flag.Extra[extraValues] = texts
		}
		texts[name] = key.original
	}
	if value.kind != kindOf(value.value, "", setting) {
		fi.types[name] = value.kind
	}
	return name, nil
}

// readableName is the value itself when it can be a name.
func readableName(v any) string {
	switch t := v.(type) {
	case bool:
		return strconv.FormatBool(t)
	case json.Number:
		return t.String()
	case float64:
		format := byte('f')
		if math.Abs(t) >= 1e21 {
			format = 'g'
		}
		return strconv.FormatFloat(t, format, -1, 64)
	case string:
		for _, c := range t {
			if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && c != '-' && c != '_' && c != '.' {
				return ""
			}
		}
		if len(t) <= 40 {
			return t
		}
	}
	return ""
}

func (fi *flagImporter) rule(n *nativeRule, attribute string) (flagfile.Rule, error) {
	if n == nil {
		return flagfile.Rule{}, errNull
	}
	r := flagfile.Rule{If: &flagfile.Condition{Op: opAlways}}
	if len(n.Conditions) > 0 {
		r.If = &flagfile.Condition{}
	}
	for _, c := range n.Conditions {
		leaf, err := fi.condition(c)
		if err != nil {
			return r, err
		}
		r.If.All = append(r.If.All, leaf)
	}
	if n.Served != nil {
		if n.Percentages != nil {
			fi.warn("a rule has both a value and percentages: we serve the value, like the Go SDK, other SDKs return an error")
			raw, err := json.Marshal(n.Percentages)
			if err != nil {
				return r, err
			}
			r.Extra = map[string]any{extraPercentages: string(raw)}
		}
		name, err := fi.variation(n.Served.Value, n.Served.VariationID)
		r.Variation = &name
		return r, err
	}
	if len(n.Percentages) == 0 {
		fi.warn("a rule serves nothing: it is ignored, like in the Go SDK; other SDKs return an error")
	}
	var err error
	r.Split, err = fi.split(n.Percentages, attribute)
	return r, err
}

func (fi *flagImporter) split(options []*nativeOption, attribute string) (*flagfile.Split, error) {
	s := &flagfile.Split{Method: methodPercentage, Attribute: attribute}
	var total int64
	for _, o := range options {
		if o == nil {
			return nil, errNull
		}
		if o.Percentage < 0 || o.Percentage > 100 {
			return nil, fmt.Errorf("percentage %d is not between 0 and 100", o.Percentage)
		}
		total += o.Percentage
		name, err := fi.variation(o.Value, o.VariationID)
		if err != nil {
			return nil, err
		}
		s.Buckets = append(s.Buckets, flagfile.Bucket{Variation: name, Weight: float64(o.Percentage)})
	}
	if len(options) > 0 && total < 100 {
		fi.warn("the percentages do not add up to 100: the other users go to the next rule, like in the Go SDK; other SDKs " +
			"return an error")
	}
	return s, nil
}

func (fi *flagImporter) condition(n *nativeCondition) (flagfile.Condition, error) {
	if n == nil {
		return flagfile.Condition{}, errNull
	}
	kinds := 0
	for _, present := range []bool{n.User != nil, n.Segment != nil, n.Flag != nil} {
		if present {
			kinds++
		}
	}
	switch {
	case kinds > 1:
		return flagfile.Condition{}, errors.New("a condition is of several kinds")
	case n.User != nil:
		return userCondition(n.User, fi.warn), nil
	case n.Segment != nil:
		if n.Segment.Index < 0 || n.Segment.Index >= len(fi.native.Segments) {
			return flagfile.Condition{}, fmt.Errorf("segment %d does not exist", n.Segment.Index)
		}
		op := opInSegment
		if n.Segment.Comparator != 0 {
			op = opNotInSegment
		}
		c := flagfile.Condition{Op: op, Values: []any{segmentKey(n.Segment.Index)}}
		fi.keepComparator(&c, n.Segment.Comparator)
		return c, nil
	case n.Flag != nil:
		return fi.flagCondition(n.Flag)
	}
	fi.warn("a condition is empty: ConfigCat returns an error, and so do we")
	return flagfile.Condition{Op: opInvalid}, nil
}

func (fi *flagImporter) keepComparator(c *flagfile.Condition, number uint8) {
	if number < 2 {
		return
	}
	fi.warn(fmt.Sprintf("comparator %d is unknown: we read it as \"not\", like the Go SDK, other SDKs return an error",
		number))
	if c.Extra == nil {
		c.Extra = map[string]any{}
	}
	c.Extra[extraComparator] = float64(number)
}

func (fi *flagImporter) flagCondition(n *nativeFlagCondition) (flagfile.Condition, error) {
	c := flagfile.Condition{Op: opFlagEquals, Attribute: n.Flag, Extra: map[string]any{}}
	if n.Comparator != 0 {
		c.Op = opFlagDiffers
	}
	fi.keepComparator(&c, n.Comparator)
	if n.Value == nil {
		return c, errNull
	}
	value, ok := n.Value.get()
	if !ok {
		fi.warn(fmt.Sprintf("the prerequisite flag %q is compared to nothing: ConfigCat returns an error, and so do we",
			n.Flag))
		c.Extra[extraNoValue] = true
		return c, nil
	}
	setNumber(&c, value.value)
	if n.Value.fields() > 1 {
		raw, err := json.Marshal(n.Value)
		if err != nil {
			return c, err
		}
		c.Extra[extraValue] = string(raw)
	}
	parent := ""
	if p := fi.native.Settings[n.Flag]; p != nil {
		parent = settingType(p.Type)
	}
	if value.kind != kindOf(value.value, "", parent) {
		c.Extra[extraType] = value.kind
	}
	return c, nil
}

func userCondition(n *nativeUserCondition, warn func(string)) flagfile.Condition {
	c := flagfile.Condition{Attribute: n.Attribute}
	if int(n.Comparator) >= len(operators) {
		warn(fmt.Sprintf("comparator %d is unknown: the flag cannot be evaluated, like in the SDKs that do not know it",
			n.Comparator))
		c.Op = opUnknown + strconv.Itoa(int(n.Comparator))
		return c
	}
	op := operators[n.Comparator]
	c.Op = op.name
	switch {
	case op.operand == operandText && n.Text != nil:
		c.Values = []any{*n.Text}
	case op.operand == operandNumber && n.Number != nil:
		setNumber(&c, n.Number.exact)
	case op.operand == operandList && n.List != nil:
		c.Values = make([]any, len(*n.List))
		for i, s := range *n.List {
			c.Values[i] = s
		}
	default:
		warn(fmt.Sprintf("a condition on %q has no comparison value: ConfigCat returns an error, and so do we", n.Attribute))
		c.Extra = map[string]any{extraNoValue: true}
	}
	return c
}

// setNumber sets a value to compare to. The conditions of a flag file only have float64 numbers.
func setNumber(c *flagfile.Condition, v any) {
	c.Values = []any{flagfile.Rounded(v)}
	if n, ok := v.(json.Number); ok {
		if c.Extra == nil {
			c.Extra = map[string]any{}
		}
		c.Extra[extraExact] = n.String()
	}
}

// exactValue gives the value to compare to, with all its digits if it was not edited.
func exactValue(c *flagfile.Condition) (any, error) {
	v, err := one[any](c)
	if err != nil {
		return nil, err
	}
	if digits := text(c.Extra, extraExact); digits != "" {
		if exact, err := flagfile.DecodeValue([]byte(digits)); err == nil && flagfile.Rounded(exact) == flagfile.Rounded(v) {
			return exact, nil
		}
	}
	return v, nil
}

func text(m map[string]any, key string) string {
	s, _ := m[key].(string)
	return s
}

func flagged(m map[string]any, key string) bool {
	b, _ := m[key].(bool)
	return b
}

func flagType(f *flagfile.Flag) string {
	if f == nil {
		return ""
	}
	return text(f.Extra, extraType)
}

// variationType gives the type of the value of a variation.
func variationType(f *flagfile.Flag, name string) string {
	types, _ := f.Extra[extraValueTypes].(map[string]any)
	return kindOf(f.Variations[name], text(types, name), flagType(f))
}
