package configcat

import (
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
)

// kindPercentage marks the percentage options of the flag itself, used when no rule matched.
const kindPercentage = "percentageOptions"

// invalidVariation is a name that no variation has: serving it is an error, like serving an invalid value in ConfigCat.
const invalidVariation = "invalid:value"

// maxWhole is the largest whole number that a flag file keeps exactly.
const maxWhole = 1 << 53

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
	if c.Preferences != nil && c.Preferences.Salt != nil {
		im.file.Extra = map[string]any{extraSalt: *c.Preferences.Salt}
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

type served struct {
	typed
	id string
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
	for i, r := range n.Rules {
		rule, err := fi.rule(r, n.PercentageAttribute)
		if err != nil {
			return fmt.Errorf("rule %d: %w", i+1, err)
		}
		fi.flag.Targeting = append(fi.flag.Targeting, rule)
	}
	if len(n.Percentages) > 0 {
		split, err := fi.split(n.Percentages, n.PercentageAttribute)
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
	fi.checkWhole(value)
	if v.fields() > 1 {
		fi.warn("a served value has several types: only the one read by the Go SDK is kept")
	}
	key := served{value, id}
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
	if value.kind != kindOf(value.value, "", setting) {
		fi.types[name] = value.kind
	}
	return name, nil
}

func (fi *flagImporter) checkWhole(v typed) {
	if f, ok := v.value.(float64); ok && v.kind == typeInt && (f >= maxWhole || f <= -maxWhole) {
		fi.warn("a whole number is too large to be kept exactly")
	}
}

// readableName is the value itself when it can be a name.
func readableName(v any) string {
	switch t := v.(type) {
	case bool:
		return strconv.FormatBool(t)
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
		if len(n.Percentages) > 0 {
			fi.warn("a rule has both a value and percentages: only the value is kept, like in the Go SDK")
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
		return flagfile.Condition{Op: op, Values: []any{segmentKey(n.Segment.Index)}}, nil
	case n.Flag != nil:
		return fi.flagCondition(n.Flag)
	}
	fi.warn("a condition is empty: ConfigCat returns an error, and so do we")
	return flagfile.Condition{Op: opInvalid}, nil
}

func (fi *flagImporter) flagCondition(n *nativeFlagCondition) (flagfile.Condition, error) {
	c := flagfile.Condition{Op: opFlagEquals, Attribute: n.Flag, Extra: map[string]any{}}
	if n.Comparator != 0 {
		c.Op = opFlagDiffers
	}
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
	fi.checkWhole(value)
	c.Values = []any{value.value}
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
		c.Values = []any{*n.Number}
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
