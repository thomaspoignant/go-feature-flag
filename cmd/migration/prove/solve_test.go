package prove

import (
	"fmt"
	"math/rand/v2"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
)

// The quick comparison of a condition with all the others gives what comparing them two by two gives.
func TestFollow(t *testing.T) {
	texts := []any{"a", "ab", "abc", "b", "A", "AB", "1", "12", "1.2.3", "", 1.0, 12.0, true}
	tests := []struct {
		vendor string
		ops    []string
	}{
		{vendorConfigCat, []string{"isOneOf", "isNotOneOf", "equals", "startsWithAnyOf", "containsAnyOf",
			"notContainsAnyOf", "semverLess", "arrayContainsAnyOf"}},
		{vendorFlagsmith, []string{"EQUAL", "NOT_EQUAL", "IN", "CONTAINS", "GREATER_THAN", "IS_SET", "IS_NOT_SET"}},
		{vendorGrowthBook, []string{"is", "eq", "ne", "in", "nin", "ini", "gt", "lte", "exists", "vgt"}},
		{vendorLaunchDarkly, []string{"in", "startsWith", "endsWith", "contains", "lessThan", "semVerGreaterThan"}},
		{vendorStatsig, []string{"any", "none", "any_case_sensitive", "str_starts_with_any", "gt", "version_gt",
			"array_contains_any", "array_contains_all"}},
		{vendorUnleash, []string{"IN", "NOT_IN", "STR_STARTS_WITH", "STR_CONTAINS", "NUM_GT", "SEMVER_GT"}},
	}
	for _, tt := range tests {
		t.Run(tt.vendor, func(t *testing.T) {
			compared := 0
			for seed := range uint64(300) {
				r := rand.New(rand.NewPCG(seed, 1))
				p := newProof(&flagfile.File{}, &budget{limit: 1_000_000})
				for id := range 12 {
					c := &flagfile.Condition{Op: tt.ops[r.IntN(len(tt.ops))], Attribute: "x"}
					for range 1 + r.IntN(3) {
						c.Values = append(c.Values, texts[r.IntN(len(texts))])
					}
					if f := factOf(tt.vendor, c, ""); f != nil {
						p.learn(id, f)
					}
				}
				for id, f := range p.facts {
					for _, value := range []bool{false, true} {
						var want []literal
						for other, g := range p.facts {
							if known, result := f.follows(value, g); known && other != id {
								want = append(want, literalOf(other, result))
							}
						}
						compared += len(want)
						assert.ElementsMatch(t, want, p.follow(literalOf(id, value)),
							fmt.Sprintf("seed %d: %+v is %v", seed, f, value))
					}
				}
				if t.Failed() {
					return
				}
			}
			assert.Positive(t, compared)
		})
	}
}

// Nothing is impossible when the search has no work left.
func TestNoWorkLeft(t *testing.T) {
	is := func(value string) *flagfile.Condition {
		return &flagfile.Condition{Op: "isOneOf", Attribute: "x", Values: []any{value}}
	}
	for limit, possible := range map[int64]bool{1_000_000: false, 0: true} {
		p := newProof(&flagfile.File{}, &budget{limit: limit})
		a, b := p.id("a"), p.id("b")
		p.learn(a, factOf(vendorConfigCat, is("a"), ""))
		p.learn(b, factOf(vendorConfigCat, is("b"), ""))
		assert.Equal(t, possible, p.possible(formula{kind: isTrue, id: a}, formula{kind: isTrue, id: b}), limit)
	}
}
