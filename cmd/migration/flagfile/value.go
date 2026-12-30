package flagfile

import (
	"bytes"
	"encoding/json"
	"strings"
)

// UnmarshalJSON implements json.Unmarshaler. The variations are read by DecodeValue.
func (f *Flag) UnmarshalJSON(data []byte) error {
	type plain Flag
	in := struct {
		*plain
		Variations variations `json:"variations"` // hides the one of plain
	}{plain: (*plain)(f)}
	if err := json.Unmarshal(data, &in); err != nil {
		return err
	}
	f.Variations = in.Variations
	return nil
}

type variations map[string]any

// UnmarshalJSON implements json.Unmarshaler.
func (v *variations) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	if raw == nil {
		*v = nil
		return nil
	}
	out := make(variations, len(raw))
	for name, r := range raw {
		value, err := DecodeValue(r)
		if err != nil {
			return err
		}
		out[name] = value
	}
	*v = out
	return nil
}

// DecodeValue reads the value of a variation. It is encoding/json, except that a whole number that a float64 would
// write with other digits stays a json.Number: Go and JavaScript lose its last digits, but Python, Java or Ruby
// applications do not.
func DecodeValue(data []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	return numbers(v, true)
}

// Rounded gives a value as encoding/json reads it, with every number in a float64.
func Rounded(v any) any {
	out, err := numbers(v, false)
	if err != nil {
		return v
	}
	return out
}

// numbers replaces the numbers of v, in place for the objects and lists when exact is true.
func numbers(v any, exact bool) (any, error) {
	switch t := v.(type) {
	case json.Number:
		f, err := t.Float64()
		if err != nil {
			return nil, err
		}
		if exact && !strings.ContainsAny(t.String(), ".eE") {
			// 2^63 fits in a float64, but is written with other digits.
			if written, err := json.Marshal(f); err == nil && string(written) != t.String() {
				return t, nil
			}
		}
		return f, nil
	case map[string]any:
		out := t
		if !exact {
			out = make(map[string]any, len(t))
		}
		for k, x := range t {
			n, err := numbers(x, exact)
			if err != nil {
				return nil, err
			}
			out[k] = n
		}
		return out, nil
	case []any:
		out := t
		if !exact {
			out = make([]any, len(t))
		}
		for i, x := range t {
			n, err := numbers(x, exact)
			if err != nil {
				return nil, err
			}
			out[i] = n
		}
		return out, nil
	}
	return v, nil
}
