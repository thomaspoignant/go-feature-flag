package prove

import (
	"math/rand/v2"
	"regexp"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
)

// What a condition that is true, or false, says about another one on the same attribute.
func TestFollows(t *testing.T) {
	is := func(op string, values ...any) flagfile.Condition {
		return flagfile.Condition{Op: op, Attribute: "x", Values: values}
	}
	tests := []struct {
		name, vendor  string
		a             flagfile.Condition
		value         bool
		b             flagfile.Condition
		known, result bool
	}{
		{"a larger list", vendorConfigCat, is("isOneOf", "a"), true, is("isOneOf", "a", "b"), true, true},
		{"another value", vendorConfigCat, is("isOneOf", "a"), true, is("isOneOf", "b"), true, false},
		{"a part of the list", vendorConfigCat, is("isOneOf", "a", "b"), true, is("isOneOf", "a"), false, false},
		{"the opposite", vendorConfigCat, is("isOneOf", "a"), true, is("isNotOneOf", "a"), true, false},
		{"the start of a text", vendorConfigCat, is("equals", "abc"), true, is("startsWithAnyOf", "ab"), true, true},
		{"the other start", vendorConfigCat, is("equals", "abc"), true, is("startsWithAnyOf", "b"), true, false},
		{"two starts", vendorConfigCat, is("startsWithAnyOf", "a"), true, is("startsWithAnyOf", "b"), false, false},
		{"false for a larger list", vendorConfigCat, is("isOneOf", "a", "b"), false, is("isOneOf", "a"), true, false},
		{"another attribute", vendorConfigCat, is("isOneOf", "a"), true,
			flagfile.Condition{Op: "isOneOf", Attribute: "y", Values: []any{"b"}}, false, false},
		{"numbers in order", vendorGrowthBook, is("gt", 65.0), true, is("gte", 18.0), true, true},
		{"numbers that exclude each other", vendorGrowthBook, is("gt", 65.0), true, is("lt", 18.0), true, false},
		{"numbers that can be both", vendorGrowthBook, is("gt", 18.0), true, is("lt", 65.0), false, false},
		{"versions", vendorUnleash, is("SEMVER_GT", "1.10.0"), true, is("SEMVER_GT", "1.9.0"), true, true},
		{"a version that is not simple", vendorUnleash, is("SEMVER_GT", "1.10.0-a"), true, is("SEMVER_GT", "1.9.0"), false, false},
		{"a list has several values", vendorLaunchDarkly, is("in", "a"), true, is("in", "b"), false, false},
		{"all of them", vendorStatsig, is("array_contains_all", "a", "b"), true, is("array_contains_all", "a"), true, true},
		{"only some of them", vendorStatsig, is("array_contains_all", "a"), true, is("array_contains_all", "a", "b"), false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a, b := factOf(tt.vendor, &tt.a, ""), factOf(tt.vendor, &tt.b, "")
			require.NotNil(t, a)
			require.NotNil(t, b)
			known, result := a.follows(tt.value, b)
			assert.Equal(t, tt.known, known)
			if known {
				assert.Equal(t, tt.result, result)
			}
		})
	}
}

func TestNotAList(t *testing.T) {
	c := &flagfile.Condition{Op: "array_contains_all", Attribute: "x", Extra: map[string]any{"notAList": true}}
	assert.Nil(t, factOf(vendorStatsig, c, ""))
}

func TestNever(t *testing.T) {
	tests := []struct {
		vendor, op string
		values     []any
		want       bool
	}{
		{vendorConfigCat, "isOneOf", []any{}, true},
		{vendorConfigCat, "isNotOneOf", []any{}, false},
		{vendorConfigCat, "notContainsAnyOf", []any{""}, true},
		{vendorConfigCat, "semverLess", []any{"x"}, true},
		{vendorFlagsmith, "MODULO", []any{"4"}, true},
		{vendorFlagsmith, "MODULO", []any{"4|2"}, false},
		{vendorFlagsmith, "MODULO", []any{"4|x"}, true},
		{vendorGrowthBook, "eq", []any{map[string]any{}}, true},
		{vendorGrowthBook, "is", []any{map[string]any{}}, false},
		{vendorLaunchDarkly, "lessThan", []any{"x", 3.0}, false},
		{vendorLaunchDarkly, "lessThan", []any{"x"}, true},
		{vendorStatsig, "gt", []any{"pro"}, true},
		{vendorStatsig, "gt", []any{"18"}, false},
		{vendorStatsig, "version_gt", []any{""}, true},
		{vendorStatsig, "any", []any{nil}, true},
		{vendorStatsig, "array_contains_all", nil, false},
		{vendorStatsig, "array_contains_any", nil, true},
		{vendorStatsig, "array_contains_none", nil, false},
	}
	for _, tt := range tests {
		t.Run(tt.vendor+" "+tt.op, func(t *testing.T) {
			f := factOf(tt.vendor, &flagfile.Condition{Op: tt.op, Attribute: "x", Values: tt.values}, "")
			require.NotNil(t, f)
			assert.Equal(t, tt.want, f.never(tt.vendor), "%v", tt.values)
		})
	}
}

func TestMatching(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 1)) // #nosec G404 -- test
	for _, pattern := range []string{`^a+b?$`, `@example\.com$`, `^(FR|BE)[0-9]{2}$`, `(?i)PRO`} {
		t.Run(pattern, func(t *testing.T) {
			text, ok := matching(r, pattern)
			require.True(t, ok)
			assert.Regexp(t, regexp.MustCompile(pattern), text)
		})
	}
	_, ok := matching(r, "[")
	assert.False(t, ok)
}

func TestWith(t *testing.T) {
	user := map[string]any{"key": "a", "custom": map[string]any{"plan": "pro"}}
	tests := []struct {
		name  string
		place place
		value any
		want  map[string]any
	}{
		{"a field", place{"key"}, "b", map[string]any{"key": "b", "custom": map[string]any{"plan": "pro"}}},
		{"a nested field", place{"custom", "age"}, 3.0,
			map[string]any{"key": "a", "custom": map[string]any{"plan": "pro", "age": 3.0}}},
		{"nothing", place{"custom", "plan"}, removed{}, map[string]any{"key": "a", "custom": map[string]any{}}},
		{"nothing in nothing", place{"other", "plan"}, removed{}, user},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, with(user, tt.place, tt.value))
			assert.Equal(t, map[string]any{"key": "a", "custom": map[string]any{"plan": "pro"}}, user, "it is a copy")
		})
	}
}

// A text is one identifier. A number can be written in several ways, and a split gives each one its place.
func TestNeeds(t *testing.T) {
	const about = "\x00Age"
	tests := []struct {
		op   string
		want bool
	}{{"equals", true}, {"isOneOf", true}, {"isNotOneOf", false}, {"numberEquals", false}}
	for _, tt := range tests {
		t.Run(tt.op, func(t *testing.T) {
			p := &proof{file: &flagfile.File{Source: flagfile.Source{Vendor: vendorConfigCat}}, ids: map[string]int{},
				opposite: map[int]int{}, facts: map[int]*fact{}, rollouts: map[int]*flagfile.Condition{},
				results: func(*flagfile.Condition) (results, bool) { return results{}, false }}
			values := []any{"0"}
			if tt.op == "numberEquals" {
				values = []any{0.0}
			}
			f := p.condition(&flagfile.Condition{Op: tt.op, Attribute: "Age", Values: values}, true)
			assert.Equal(t, tt.want, p.needs(f.id, about, f))
		})
	}
}
