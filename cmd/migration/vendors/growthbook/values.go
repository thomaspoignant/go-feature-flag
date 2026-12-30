package growthbook

import (
	"cmp"
	"encoding/json"
	"math"
	"reflect"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// plain converts what is not JSON (whole numbers and typed lists given by Go code) to the types of encoding/json.
func plain(v any) any {
	if isPlain(v) {
		return v
	}
	return plainReflect(reflect.ValueOf(v))
}

func isPlain(v any) bool {
	switch v := v.(type) {
	case nil, bool, float64, string:
		return true
	case []any:
		for _, x := range v {
			if !isPlain(x) {
				return false
			}
		}
		return true
	case map[string]any:
		for _, x := range v {
			if !isPlain(x) {
				return false
			}
		}
		return true
	}
	return false
}

func plainReflect(r reflect.Value) any {
	if n, ok := r.Interface().(json.Number); ok {
		f, _ := n.Float64()
		return f
	}
	switch {
	case r.CanFloat():
		return r.Float()
	case r.CanInt():
		return float64(r.Int())
	case r.CanUint():
		return float64(r.Uint())
	}
	switch r.Kind() { //nolint:exhaustive // the others are not JSON
	case reflect.String:
		return r.String()
	case reflect.Bool:
		return r.Bool()
	case reflect.Slice, reflect.Array:
		out := make([]any, r.Len())
		for i := range out {
			out[i] = plain(r.Index(i).Interface())
		}
		return out
	case reflect.Map:
		out := map[string]any{}
		for it := r.MapRange(); it.Next(); {
			if it.Key().Kind() == reflect.String {
				out[it.Key().String()] = plain(it.Value().Interface())
			}
		}
		return out
	}
	return nil
}

// lookup follows a path in objects and lists. A missing value is nil, like null.
func lookup(v any, path []string) any {
	for _, part := range path {
		switch current := v.(type) {
		case map[string]any:
			v = current[part]
		case []any:
			if part == "length" {
				v = float64(len(current))
				continue
			}
			i, err := strconv.Atoi(part)
			if err != nil || i < 0 || i >= len(current) || strconv.Itoa(i) != part {
				return nil
			}
			v = current[i]
		default:
			return nil
		}
	}
	return v
}

func typeName(v any) string {
	switch v.(type) {
	case nil:
		return "null"
	case bool:
		return "boolean"
	case float64:
		return "number"
	case string:
		return "string"
	case []any:
		return "array"
	}
	return "object"
}

// strictEqual is === of JS: a list or an object is only equal to itself.
func strictEqual(a, b any) bool {
	switch a := a.(type) {
	case nil:
		return b == nil
	case bool:
		x, ok := b.(bool)
		return ok && a == x
	case float64:
		x, ok := b.(float64)
		return ok && a == x
	case string:
		x, ok := b.(string)
		return ok && a == x
	}
	return false
}

// deepEqual compares lists and objects by their content.
func deepEqual(a, b any) bool {
	switch a := a.(type) {
	case []any:
		x, ok := b.([]any)
		if !ok || len(a) != len(x) {
			return false
		}
		for i := range a {
			if !deepEqual(a[i], x[i]) {
				return false
			}
		}
		return true
	case map[string]any:
		x, ok := b.(map[string]any)
		if !ok || len(a) != len(x) {
			return false
		}
		for k, v := range a {
			if other, ok := x[k]; !ok || !deepEqual(v, other) {
				return false
			}
		}
		return true
	}
	return strictEqual(a, b)
}

func equalFold(a, b any) bool {
	x, ok1 := a.(string)
	y, ok2 := b.(string)
	if ok1 && ok2 {
		return strings.EqualFold(x, y)
	}
	return strictEqual(a, b)
}

// order compares two numbers or two texts. Anything else has no order.
func order(a, b any) (int, bool) {
	switch a := a.(type) {
	case float64:
		b, ok := b.(float64)
		return cmp.Compare(a, b), ok && !math.IsNaN(a) && !math.IsNaN(b)
	case string:
		b, ok := b.(string)
		if !ok {
			return 0, false
		}
		return compareText(a, b), true
	}
	return 0, false
}

// compareText uses the UTF-16 order, like JS: an emoji comes before U+FF01.
func compareText(a, b string) int {
	for a != "" && b != "" {
		x, n := utf8.DecodeRuneInString(a)
		y, m := utf8.DecodeRuneInString(b)
		if x != y {
			if u, v := firstUnit(x), firstUnit(y); u != v {
				return cmp.Compare(u, v)
			}
			return cmp.Compare(x, y)
		}
		a, b = a[n:], b[m:]
	}
	return cmp.Compare(len(a), len(b))
}

func firstUnit(r rune) rune {
	if r > 0xFFFF {
		r, _ = utf16.EncodeRune(r)
	}
	return r
}

func formatNumber(n float64) string { return strconv.FormatFloat(n, 'f', -1, 64) }

// versionText writes a version so that the order of the texts is the order of the versions: numbers are aligned on
// five characters, and a version without pre-release gets a last part greater than any other.
func versionText(v any) string {
	text, _ := v.(string)
	if n, ok := v.(float64); ok {
		text = formatNumber(n)
	}
	if text == "" {
		text = "0"
	}
	text, _, _ = strings.Cut(strings.TrimPrefix(text, "v"), "+")
	parts := strings.Split(strings.ReplaceAll(text, ".", "-"), "-")
	for i, p := range parts {
		if len(p) > 0 && len(p) < 5 && strings.Trim(p, "0123456789") == "" {
			parts[i] = strings.Repeat(" ", 5-len(p)) + p
		}
	}
	if len(parts) == 3 {
		parts = append(parts, "~")
	}
	return strings.Join(parts, "-")
}

// hashable gives the text of a value that identifies a user: a text or a number. Empty texts and zero are missing.
func hashable(v any) (string, bool) {
	switch v := v.(type) {
	case string:
		return v, v != ""
	case float64:
		return formatNumber(v), v != 0 && !math.IsNaN(v) && !math.IsInf(v, 0)
	}
	return "", false
}

// fnv is the 32 bits FNV-1a hash of the UTF-16 units of the texts.
func fnv(texts ...string) uint32 {
	h := uint32(2166136261)
	for _, s := range texts {
		for _, r := range s {
			if r > 0xFFFF {
				var high rune
				high, r = utf16.EncodeRune(r)
				h = (h ^ uint32(high)) * 16777619 // #nosec G115 -- a code unit
			}
			h = (h ^ uint32(r)) * 16777619 // #nosec G115 -- a code unit
		}
	}
	return h
}

// Bucketing methods. Both give a number between 0 and 1.
const (
	methodV1 = "fnv32a-v1"
	methodV2 = "fnv32a-v2"
)

func bucket(method, seed, value string) float64 {
	if method == methodV2 {
		return float64(fnv(strconv.FormatUint(uint64(fnv(seed, value)), 10))%10000) / 10000
	}
	return float64(fnv(value, seed)%1000) / 1000
}
