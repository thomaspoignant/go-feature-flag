package configcat

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors"
)

// The SDKs of the previous generations ask for config_v5.json, or for config_v4.json which has the same flags without
// "f" around them. Both are made from the current document. A flag that they cannot express exactly is left out: the
// application then gets its default value and an error in its logs, and never a wrong value from us.

type olderSetting struct {
	Value       any           `json:"v"`
	Type        int8          `json:"t"`
	Percentages []olderOption `json:"p"`
	Rules       []olderRule   `json:"r"`
	VariationID string        `json:"i"`
}

type olderOption struct {
	Order       int    `json:"o"`
	Value       any    `json:"v"`
	Percentage  int64  `json:"p"`
	VariationID string `json:"i"`
}

type olderRule struct {
	Order       int    `json:"o"`
	Attribute   string `json:"a"`
	Comparator  uint8  `json:"t"`
	Text        string `json:"c"`
	Value       any    `json:"v"`
	VariationID string `json:"i"`
}

// largestWhole is the last whole number that every older SDK reads: they decode the numbers as float64.
const largestWhole = 1 << 53

// Comparators that exist in both formats, or are replaced by one that does.
const (
	isOneOf, isNotOneOf             = 0, 1
	containsAny, containsNone       = 2, 3
	versionOneOfList, versionNoneOf = 4, 5
	versionLess, versionAtLeast     = 6, 9
	numberFirst, numberLast         = 10, 15
	isOneOfSecret, isNotOneOfSecret = 16, 17
	hashedFirst, hashedLast         = 20, 27
	equalsText, notEqualsText       = 28, 29
)

// opposites is used for "is not in segment", which the older format does not have.
var opposites = map[uint8]uint8{ //nolint:gochecknoglobals
	0: 1, 1: 0, 2: 3, 3: 2, 4: 5, 5: 4, 6: 9, 9: 6, 7: 8, 8: 7,
	10: 11, 11: 10, 12: 15, 15: 12, 13: 14, 14: 13, 28: 29, 29: 28,
}

var errHashed = errors.New("it compares hashed values, which older SDKs hash in another way: write them in clear")

// older converts the flags. It also gives the reason why the other ones are left out.
func older(c *nativeConfig) (flags map[string]*olderSetting, left map[string]error) {
	flags, left = make(map[string]*olderSetting, len(c.Settings)), map[string]error{}
	for key, n := range c.Settings {
		s, err := olderFlag(n, c.Segments)
		if err != nil {
			left[key] = err
			continue
		}
		flags[key] = s
	}
	return flags, left
}

// olderDocument writes the document that has this name.
func olderDocument(p *nativePreferences, flags map[string]*olderSetting, version string) ([]byte, error) {
	if version == configV4 {
		return json.Marshal(flags)
	}
	doc := struct {
		Preferences *nativePreferences       `json:"p,omitempty"`
		Flags       map[string]*olderSetting `json:"f"`
	}{Flags: flags}
	if p != nil { // there is no salt in this format
		doc.Preferences = &nativePreferences{URL: p.URL, Redirect: p.Redirect}
	}
	return json.Marshal(doc)
}

func olderFlag(n *nativeSetting, segments []*nativeSegment) (*olderSetting, error) {
	kind := settingType(n.Type)
	if n.Type < 0 || n.Type > 3 {
		return nil, fmt.Errorf("its type is %s", kind)
	}
	out := &olderSetting{Type: n.Type, VariationID: n.VariationID, Percentages: []olderOption{}, Rules: []olderRule{}}
	var err error
	if out.Value, err = olderValue(n.Value, kind); err != nil {
		return nil, err
	}
	if a := n.PercentageAttribute; a != nil && *a != attributeIdentifier && len(n.Percentages) > 0 {
		return nil, fmt.Errorf("its percentages use the attribute %q, older SDKs always use %q", *a, attributeIdentifier)
	}
	percentages := n.Percentages
	for i, r := range n.Rules {
		if len(r.Percentages) > 0 {
			return nil, fmt.Errorf("rule %d has percentages", i+1)
		}
		if r.Served == nil {
			return nil, fmt.Errorf("rule %d serves nothing", i+1)
		}
		value, err := olderValue(r.Served.Value, kind)
		if err != nil {
			return nil, fmt.Errorf("rule %d: %w", i+1, err)
		}
		if len(r.Conditions) == 0 { // this rule is for everybody, and hides what follows
			out.Value, out.VariationID, percentages = value, r.Served.VariationID, nil
			break
		}
		tests, err := olderConditions(r.Conditions, segments)
		if err != nil {
			return nil, fmt.Errorf("rule %d: %w", i+1, err)
		}
		for _, t := range tests {
			t.Order, t.Value, t.VariationID = len(out.Rules), value, r.Served.VariationID
			out.Rules = append(out.Rules, t)
		}
	}
	total := int64(0)
	for i, p := range percentages {
		value, err := olderValue(p.Value, kind)
		if err != nil {
			return nil, err
		}
		total += p.Percentage
		out.Percentages = append(out.Percentages, olderOption{i, value, p.Percentage, p.VariationID})
	}
	if len(percentages) > 0 && total != 100 {
		return nil, errors.New("its percentages do not add up to 100")
	}
	return out, nil
}

func olderValue(v *nativeValue, kind string) (any, error) {
	t, ok := v.get()
	if !ok || t.kind != kind || v.fields() != 1 {
		return nil, fmt.Errorf("a served value is not of type %s", kind)
	}
	if v.Int != nil && (*v.Int > largestWhole || *v.Int < -largestWhole) {
		return nil, fmt.Errorf("older SDKs do not read all the digits of %d", *v.Int)
	}
	return t.value, nil
}

// olderConditions gives rules without value: the first one that matches serves the value.
func olderConditions(list []*nativeCondition, segments []*nativeSegment) ([]olderRule, error) {
	if len(list) > 1 {
		return nil, errors.New("it has several conditions")
	}
	switch c := list[0]; {
	case c.Flag != nil:
		return nil, errors.New("it depends on another flag")
	case c.Segment != nil:
		if c.Segment.Index < 0 || c.Segment.Index >= len(segments) || c.Segment.Comparator > 1 {
			return nil, errors.New("its segment is invalid")
		}
		s := segments[c.Segment.Index]
		if len(s.Conditions) != 1 {
			return nil, fmt.Errorf("the segment %q has %d conditions", s.Name, len(s.Conditions))
		}
		return olderCondition(s.Conditions[0], c.Segment.Comparator == 1)
	case c.User != nil:
		return olderCondition(c.User, false)
	}
	return nil, errors.New("it has an empty condition")
}

func olderCondition(u *nativeUserCondition, negate bool) ([]olderRule, error) {
	op := u.Comparator
	if op == isOneOfSecret || op == isNotOneOfSecret || op >= hashedFirst && op <= hashedLast {
		return nil, errHashed
	}
	if negate {
		opposite, ok := opposites[op]
		if !ok {
			return nil, unknownToOlder(op)
		}
		op = opposite
	}
	texts, err := olderOperands(u, op)
	if err != nil {
		return nil, err
	}
	switch op {
	case equalsText:
		op = isOneOf
	case notEqualsText:
		op = isNotOneOf
	}
	out := make([]olderRule, len(texts))
	for i, text := range texts {
		out[i] = olderRule{Attribute: u.Attribute, Comparator: op, Text: text}
	}
	return out, nil
}

// olderOperands gives the texts to compare to: when there are several, the condition matches if one of them does.
func olderOperands(u *nativeUserCondition, op uint8) ([]string, error) {
	errNothing := errors.New("it compares to nothing")
	switch {
	case op == containsAny || op == containsNone:
		if u.List == nil {
			return nil, errNothing
		}
		if op == containsNone && len(*u.List) != 1 {
			return nil, fmt.Errorf("%s has %d values, older SDKs accept one", operators[op].name, len(*u.List))
		}
		return *u.List, nil
	case op <= versionNoneOf:
		if u.List == nil {
			return nil, errNothing
		}
		return joined(*u.List, op >= versionOneOfList)
	case op == equalsText || op == notEqualsText:
		if u.Text == nil {
			return nil, errNothing
		}
		return joined([]string{*u.Text}, false)
	case op >= versionLess && op <= versionAtLeast:
		if u.Text == nil {
			return nil, errNothing
		}
		if _, ok := parseVersion(strings.TrimSpace(*u.Text)); !ok {
			return nil, fmt.Errorf("%q is not a version", *u.Text)
		}
		return []string{*u.Text}, nil
	case op >= numberFirst && op <= numberLast:
		if u.Number == nil {
			return nil, errNothing
		}
		text, err := json.Marshal(u.Number)
		return []string{string(text)}, err
	}
	return nil, unknownToOlder(op)
}

// joined writes a list as a text separated by commas. The SDKs remove the spaces around each value.
func joined(list []string, versions bool) ([]string, error) {
	for _, s := range list {
		if versions {
			if _, ok := parseVersion(strings.TrimSpace(s)); !ok && strings.TrimSpace(s) != "" {
				return nil, fmt.Errorf("%q is not a version", s)
			}
		} else if strings.Contains(s, ",") || strings.TrimSpace(s) != s {
			return nil, fmt.Errorf("the value %q has a comma, or spaces around it", s)
		}
	}
	return []string{strings.Join(list, ",")}, nil
}

func unknownToOlder(op uint8) error {
	if int(op) < len(operators) {
		return fmt.Errorf("older SDKs do not have the condition %q", operators[op].name)
	}
	return fmt.Errorf("the comparator %d is unknown", op)
}

// olderWarnings tells which flags the older SDKs do not get.
func olderWarnings(c *nativeConfig) []vendors.Warning {
	_, left := older(c)
	out := make([]vendors.Warning, 0, len(left))
	for key, err := range left {
		out = append(out, vendors.Warning{Flag: key, Message: "SDKs that read config_v5.json or older do not get this flag " +
			"and use the default value of the application: " + err.Error()})
	}
	slices.SortFunc(out, func(a, b vendors.Warning) int { return strings.Compare(a.Flag, b.Flag) })
	return out
}
