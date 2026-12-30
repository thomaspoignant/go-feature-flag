package statsig

import (
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// operator tells if a value of the user matches a condition. now is the time of the evaluation.
type operator func(v any, now time.Time) bool

// listOperators take a list of values; the others take one value.
//
//nolint:gochecknoglobals
var listOperators = []string{
	"any", "none", "any_case_sensitive", "none_case_sensitive", "str_starts_with_any", "str_ends_with_any",
	"str_contains_any", "str_contains_none", "array_contains_any", "array_contains_none", "array_contains_all",
	"not_array_contains_all",
}

// compileOperator returns nil for an operator that the SDKs do not support. isList is false when the document has
// something else than a list for an operator that needs one.
func compileOperator(op string, values []any, isList bool) operator {
	if slices.Contains(listOperators, op) {
		return listOperator(op, values, isList)
	}
	var target any
	if len(values) > 0 {
		target = values[0]
	}
	switch op {
	case "gt":
		return numberOperator(target, func(a, b float64) bool { return a > b })
	case "gte":
		return numberOperator(target, func(a, b float64) bool { return a >= b })
	case "lt":
		return numberOperator(target, func(a, b float64) bool { return a < b })
	case "lte":
		return numberOperator(target, func(a, b float64) bool { return a <= b })
	case "version_gt":
		return versionOperator(target, func(c int) bool { return c > 0 })
	case "version_gte":
		return versionOperator(target, func(c int) bool { return c >= 0 })
	case "version_lt":
		return versionOperator(target, func(c int) bool { return c < 0 })
	case "version_lte":
		return versionOperator(target, func(c int) bool { return c <= 0 })
	case "version_eq":
		return versionOperator(target, func(c int) bool { return c == 0 })
	case "version_neq":
		return versionOperator(target, func(c int) bool { return c != 0 })
	case "str_matches":
		return regexOperator(target)
	case "eq":
		return func(v any, _ time.Time) bool { return equal(v, target) }
	case "neq":
		return func(v any, _ time.Time) bool { return !equal(v, target) }
	case "before":
		return func(v any, now time.Time) bool { return asTime(v, now).Before(asTime(target, now)) }
	case "after":
		return func(v any, now time.Time) bool { return asTime(v, now).After(asTime(target, now)) }
	case "on":
		return func(v any, now time.Time) bool { return sameDay(asTime(v, now), asTime(target, now)) }
	}
	return nil
}

func listOperator(op string, values []any, isList bool) operator {
	same := func(v, t string) bool { return v == t }
	if !isList {
		values = nil
	}
	switch op {
	case "any":
		return anyString(values, false, true, strings.EqualFold)
	case "none":
		return anyString(values, false, false, strings.EqualFold)
	case "any_case_sensitive":
		return anyString(values, false, true, same)
	case "none_case_sensitive":
		return anyString(values, false, false, same)
	case "str_starts_with_any":
		return anyString(values, true, true, strings.HasPrefix)
	case "str_ends_with_any":
		return anyString(values, true, true, strings.HasSuffix)
	case "str_contains_any":
		return anyString(values, true, true, strings.Contains)
	case "str_contains_none":
		return anyString(values, true, false, strings.Contains)
	}
	targets := make([]string, len(values))
	for i, t := range values {
		targets[i] = asString(t)
	}
	return func(v any, _ time.Time) bool {
		list, ok := v.([]any)
		if !ok || !isList {
			return false // even for the negative operators
		}
		set := make(map[string]struct{}, len(list))
		for _, x := range list {
			set[asString(x)] = struct{}{}
		}
		has := func(t string) bool { _, ok := set[t]; return ok }
		missing := func(t string) bool { return !has(t) }
		switch op {
		case "array_contains_any":
			return slices.ContainsFunc(targets, has)
		case "array_contains_none":
			return !slices.ContainsFunc(targets, has)
		case "array_contains_all":
			return !slices.ContainsFunc(targets, missing)
		}
		return slices.ContainsFunc(targets, missing)
	}
}

// anyString compares texts; the answer is found when one value matches, its opposite otherwise.
func anyString(values []any, lower, found bool, match func(v, t string) bool) operator {
	targets := make([]string, 0, len(values))
	for _, t := range values {
		if t == nil {
			continue
		}
		s := asString(t)
		if lower {
			s = strings.ToLower(s)
		}
		targets = append(targets, s)
	}
	return func(v any, _ time.Time) bool {
		if v == nil {
			return !found
		}
		s := asString(v)
		if lower {
			s = strings.ToLower(s)
		}
		return slices.ContainsFunc(targets, func(t string) bool { return match(s, t) }) == found
	}
}

// bucketOperator is "any" and "none" for the buckets of a user_bucket condition.
func bucketOperator(values []any, found bool) operator {
	set := make(map[int64]struct{}, len(values))
	for _, v := range values {
		if n, ok := asNumber(v); ok {
			set[int64(n)] = struct{}{}
		}
	}
	return func(v any, _ time.Time) bool {
		n, ok := v.(int64)
		if ok {
			_, ok = set[n]
		}
		return ok == found
	}
}

func numberOperator(target any, match func(a, b float64) bool) operator {
	b, okB := asNumber(target)
	return func(v any, _ time.Time) bool {
		a, okA := asNumber(v)
		return okA && okB && match(a, b)
	}
}

func asNumber(v any) (float64, bool) {
	switch n := v.(type) {
	case nil:
		return 0, false
	case float64:
		return n, true
	case int64:
		return float64(n), true
	case string:
		f, err := strconv.ParseFloat(n, 64)
		return f, err == nil
	}
	r := reflect.ValueOf(v)
	switch {
	case r.CanInt():
		return float64(r.Int()), true
	case r.CanUint():
		return float64(r.Uint()), true
	case r.CanFloat():
		return r.Float(), true
	}
	return 0, false
}

// asString writes a value the way the official Go SDK does before comparing texts.
func asString(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case bool:
		return strconv.FormatBool(x)
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case []any:
		parts := make([]string, len(x))
		for i, e := range x {
			parts[i] = fmt.Sprintf("%v", e)
		}
		return strings.Join(parts, ",")
	}
	return fmt.Sprintf("%v", v)
}

func versionOperator(target any, match func(int) bool) operator {
	b, okB := asVersion(target)
	return func(v any, _ time.Time) bool {
		a, okA := asVersion(v)
		return okA && okB && match(compareVersions(a, b))
	}
}

// asVersion reads "1.2.3" and ignores what follows a dash.
func asVersion(v any) ([]int64, bool) {
	s, ok := v.(string)
	if !ok {
		return nil, false
	}
	s, _, _ = strings.Cut(s, "-")
	parts := strings.Split(s, ".")
	out := make([]int64, len(parts))
	for i, p := range parts {
		n, err := strconv.ParseInt(p, 10, 64)
		if err != nil {
			return nil, false
		}
		out[i] = n
	}
	return out, true
}

func compareVersions(a, b []int64) int {
	for i := range max(len(a), len(b)) {
		var x, y int64
		if i < len(a) {
			x = a[i]
		}
		if i < len(b) {
			y = b[i]
		}
		if x != y {
			if x < y {
				return -1
			}
			return 1
		}
	}
	return 0
}

// regexOperator reads anything that is not a text as an empty one.
func regexOperator(target any) operator {
	pattern, _ := target.(string)
	re, err := regexp.Compile(pattern)
	return func(v any, _ time.Time) bool {
		if target == nil || v == nil {
			return target == nil && v == nil
		}
		s, _ := v.(string)
		return err == nil && re.MatchString(s)
	}
}

// equal is strict: 1 and "1" are different. A target without value matches a missing or an empty attribute.
func equal(v, target any) bool {
	if target == nil {
		return v == nil || v == ""
	}
	return reflect.DeepEqual(v, target)
}

// asTime reads seconds, milliseconds or an RFC 3339 text. Anything else is the year 1.
func asTime(v any, now time.Time) time.Time {
	var n int64
	switch x := v.(type) {
	case float64:
		n = int64(x)
	case int64:
		n = x
	case int:
		n = int64(x)
	case string:
		t, err := time.Parse(time.RFC3339, x)
		if err == nil {
			return t
		}
		if n, err = strconv.ParseInt(x, 10, 64); err != nil {
			return time.Time{}
		}
	default:
		return time.Time{}
	}
	t := time.Unix(n, 0)
	if t.Year() > now.Year()+100 {
		return time.Unix(n/1000, 0)
	}
	return t
}

// sameDay compares the days in the time zone of each time; numbers use the one of the host.
func sameDay(a, b time.Time) bool {
	y1, m1, d1 := a.Date()
	y2, m2, d2 := b.Date()
	return y1 == y2 && m1 == m2 && d1 == d2
}
