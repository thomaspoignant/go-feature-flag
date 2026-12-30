package configcat

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
)

// The native types below follow the config JSON v6 that ConfigCat sends to its SDKs. The Go types are as strict as the
// ones of the Go SDK: a document that it refuses is refused here too.

type nativeConfig struct {
	Preferences *nativePreferences        `json:"p,omitempty"`
	Settings    map[string]*nativeSetting `json:"f"`
	Segments    []*nativeSegment          `json:"s,omitempty"`
}

type nativePreferences struct {
	URL      *string `json:"u,omitempty"`
	Redirect *uint8  `json:"r,omitempty"`
	Salt     *string `json:"s,omitempty"`
}

func (p *nativePreferences) url() string {
	if p.URL == nil {
		return ""
	}
	return *p.URL
}

type nativeSetting struct {
	Type                int8            `json:"t"`
	PercentageAttribute *string         `json:"a,omitempty"`
	Rules               []*nativeRule   `json:"r,omitempty"`
	Percentages         []*nativeOption `json:"p,omitempty"`
	Value               *nativeValue    `json:"v"`
	VariationID         string          `json:"i,omitempty"`
}

type nativeRule struct {
	Conditions  []*nativeCondition `json:"c,omitempty"`
	Served      *nativeServed      `json:"s,omitempty"`
	Percentages []*nativeOption    `json:"p,omitzero"`
}

type nativeServed struct {
	Value       *nativeValue `json:"v"`
	VariationID string       `json:"i,omitempty"`
}

type nativeOption struct {
	Percentage  int64        `json:"p"`
	Value       *nativeValue `json:"v"`
	VariationID string       `json:"i,omitempty"`
}

type nativeSegment struct {
	Name       string                 `json:"n"`
	Conditions []*nativeUserCondition `json:"r"`
}

// nativeCondition has one of its fields, or none when it is invalid.
type nativeCondition struct {
	User    *nativeUserCondition    `json:"u,omitempty"`
	Segment *nativeSegmentCondition `json:"s,omitempty"`
	Flag    *nativeFlagCondition    `json:"p,omitempty"`
}

type nativeUserCondition struct {
	Attribute  string    `json:"a"`
	Comparator uint8     `json:"c"`
	Text       *string   `json:"s,omitempty"`
	Number     *decimal  `json:"d,omitempty"`
	List       *[]string `json:"l,omitempty"`
}

type nativeSegmentCondition struct {
	Index      int   `json:"s"`
	Comparator uint8 `json:"c"`
}

type nativeFlagCondition struct {
	Flag       string       `json:"f"`
	Comparator uint8        `json:"c"`
	Value      *nativeValue `json:"v"`
}

// nativeValue has one of its fields, or none when the value is invalid.
type nativeValue struct {
	Bool   *bool    `json:"b,omitempty"`
	Text   *string  `json:"s,omitempty"`
	Int    *int     `json:"i,omitempty"`
	Double *decimal `json:"d,omitempty"`
}

// decimal is a float64 that remembers how it was written when it has too many digits.
type decimal struct {
	float float64
	exact any
}

// UnmarshalJSON implements json.Unmarshaler.
func (d *decimal) UnmarshalJSON(data []byte) error {
	if err := json.Unmarshal(data, &d.float); err != nil {
		return err
	}
	var err error
	d.exact, err = flagfile.DecodeValue(data)
	return err
}

// MarshalJSON implements json.Marshaler.
func (d decimal) MarshalJSON() ([]byte, error) { return json.Marshal(d.exact) }

func newDecimal(v any) (*decimal, error) {
	f, ok := flagfile.Rounded(v).(float64)
	if !ok {
		return nil, fmt.Errorf("%v is not a number", v)
	}
	return &decimal{f, v}, nil
}

// whole gives a whole number like flagfile.DecodeValue.
func whole(i int) any {
	v, err := flagfile.DecodeValue([]byte(strconv.Itoa(i)))
	if err != nil {
		return float64(i)
	}
	return v
}

// Types of settings.
const (
	typeUnknown = "unknown"
	typeBoolean = "boolean"
	typeText    = "text"
	typeInt     = "int"
	typeDouble  = "double"
)

var settingTypes = map[int8]string{ //nolint:gochecknoglobals
	-1: typeUnknown, 0: typeBoolean, 1: typeText, 2: typeInt, 3: typeDouble,
}

func settingType(t int8) string {
	if name, ok := settingTypes[t]; ok {
		return name
	}
	return strconv.Itoa(int(t))
}

func settingTypeNumber(name string) (int8, error) {
	for n, s := range settingTypes {
		if s == name {
			return n, nil
		}
	}
	n, err := strconv.ParseInt(name, 10, 8)
	if err != nil {
		return 0, fmt.Errorf("unknown setting type %q", name)
	}
	return int8(n), nil
}

// typed is a value with its type: ConfigCat does not mix whole and decimal numbers.
type typed struct {
	value any
	kind  string
}

// get returns false when the value is invalid. The order matters when several fields are present.
func (v *nativeValue) get() (typed, bool) {
	switch {
	case v == nil:
	case v.Bool != nil:
		return typed{*v.Bool, typeBoolean}, true
	case v.Int != nil:
		return typed{whole(*v.Int), typeInt}, true
	case v.Double != nil:
		return typed{v.Double.exact, typeDouble}, true
	case v.Text != nil:
		return typed{*v.Text, typeText}, true
	}
	return typed{}, false
}

func (v *nativeValue) fields() int {
	n := 0
	for _, present := range []bool{v.Bool != nil, v.Text != nil, v.Int != nil, v.Double != nil} {
		if present {
			n++
		}
	}
	return n
}

// compared gives what the Go SDK compares: the whole numbers with every digit, the others as float64.
func (t typed) compared() typed {
	if t.kind != typeInt {
		t.value = flagfile.Rounded(t.value)
	}
	return t
}

func (t typed) native() (*nativeValue, error) {
	switch v := t.value.(type) {
	case bool:
		return &nativeValue{Bool: &v}, nil
	case string:
		return &nativeValue{Text: &v}, nil
	case json.Number:
		if t.kind == typeDouble {
			d, err := newDecimal(v)
			return &nativeValue{Double: d}, err
		}
		i, err := strconv.Atoi(v.String())
		return &nativeValue{Int: &i}, err
	case float64:
		if t.kind == typeDouble {
			return &nativeValue{Double: &decimal{v, v}}, nil
		}
		if v != float64(int(v)) {
			return nil, fmt.Errorf("%v is not a whole number", v)
		}
		return &nativeValue{Int: flagfile.Ptr(int(v))}, nil
	}
	return nil, fmt.Errorf("a value must be a boolean, a text or a number, not %T", t.value)
}

// kindOf gives the type of a value: extra says it when it is not the type of the setting.
func kindOf(value any, extra, setting string) string {
	switch value.(type) {
	case bool:
		return typeBoolean
	case string:
		return typeText
	}
	if extra != "" {
		return extra
	}
	if setting == typeInt {
		return typeInt
	}
	return typeDouble
}

func parseNative(raw []byte) (*nativeConfig, error) {
	var c nativeConfig
	if err := json.Unmarshal(raw, &c); err != nil {
		return nil, err
	}
	if c.Settings == nil && c.Segments == nil && c.Preferences == nil {
		return nil, errors.New(`none of "f", "s" and "p" is present`)
	}
	if c.Settings == nil && c.Preferences != nil && c.Preferences.Redirect != nil && c.Preferences.url() != "" {
		return nil, errors.New("this document is only a redirection to another server")
	}
	return &c, nil
}
