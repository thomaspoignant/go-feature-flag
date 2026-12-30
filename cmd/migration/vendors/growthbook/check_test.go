package growthbook

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
)

// refuses checks that neither the evaluation nor the document accept a file.
func refuses(t *testing.T, file *flagfile.File, want string) {
	t.Helper()
	_, err := engine.New(file, newDialect())
	require.ErrorContains(t, err, want)
	_, err = Vendor{}.Render(file)
	require.ErrorContains(t, err, want)
}

func ruleFile(r flagfile.Rule) *flagfile.File {
	return &flagfile.File{Flags: map[string]*flagfile.Flag{"f": {
		Variations: map[string]any{"a": 1.0, "b": 2.0}, Targeting: []flagfile.Rule{r},
	}}}
}

// The operators of GrowthBook are never read as unknown ones, wherever they are.
func TestDollarOperators(t *testing.T) {
	operators := append([]string{
		"$eq", "$ne", "$lt", "$lte", "$gt", "$gte", "$veq", "$vne", "$vgt", "$vgte", "$vlt", "$vlte", "$in", "$nin", "$ini",
		"$nini", "$exists", "$type", "$inGroup", "$notInGroup", "$regex", "$regexi", "$size", "$elemMatch", "$all",
	}, growthBookOperators...)
	for _, op := range operators {
		t.Run(op, func(t *testing.T) {
			leaf := flagfile.Condition{Op: op, Attribute: "x", Values: []any{true}}
			element := flagfile.Condition{Op: op, Values: []any{true}}
			for _, c := range []flagfile.Condition{
				leaf, {Not: &leaf}, {Any: []flagfile.Condition{leaf}}, {All: []flagfile.Condition{leaf, leaf}},
				{Op: opElemMatch, Attribute: "x", All: []flagfile.Condition{element}},
				{Op: opPrerequisite, Attribute: "f", All: []flagfile.Condition{leaf}},
			} {
				refuses(t, ruleFile(flagfile.Rule{If: &c, Variation: flagfile.Ptr("a")}), op)
				group := &flagfile.Segment{Rules: []flagfile.SegmentRule{{If: &c}}}
				refuses(t, &flagfile.File{Segments: map[string]*flagfile.Segment{"s": group}}, op)
			}
		})
	}
	future := ruleFile(flagfile.Rule{
		If: &flagfile.Condition{Op: "$future", Attribute: "x", Values: []any{true}}, Variation: flagfile.Ptr("a"),
	})
	_, err := engine.New(future, newDialect())
	require.NoError(t, err)
	raw, err := Vendor{}.Render(future)
	require.NoError(t, err)
	assert.Contains(t, string(raw), `{"x":{"$future":true}}`)
}

func TestCheck(t *testing.T) {
	leaf := flagfile.Condition{Op: "eq", Attribute: "x", Values: []any{1.0}}
	parent := flagfile.Condition{Op: opPrerequisite, Attribute: "g"}
	a := flagfile.Ptr("a")
	two := func(first, second string) *flagfile.Split {
		return &flagfile.Split{Method: methodV2, Salt: "s", Buckets: []flagfile.Bucket{
			{Variation: first, Weight: 0.5}, {Variation: second, Weight: 0.5},
		}}
	}
	extra := func(name string, v any) *flagfile.File {
		s := two("a", "b")
		s.Extra = map[string]any{name: v}
		return ruleFile(flagfile.Rule{Kind: kindExperiment, Split: s})
	}
	segment := func(s *flagfile.Segment) *flagfile.File {
		return &flagfile.File{Segments: map[string]*flagfile.Segment{"s": s}}
	}
	withExtra := func(name string, v any) *flagfile.File {
		return &flagfile.File{Extra: map[string]any{name: v}}
	}
	if1 := func(c flagfile.Condition) *flagfile.File { return ruleFile(flagfile.Rule{If: &c, Variation: a}) }
	tests := []struct {
		name string
		file *flagfile.File
		want string
	}{
		{"experiment without kind", ruleFile(flagfile.Rule{Split: two("a", "b")}), `needs "experiment"`},
		{"experiment without split", ruleFile(flagfile.Rule{Kind: kindExperiment, Variation: a}), "two variations"},
		{"same variation twice", ruleFile(flagfile.Rule{Kind: kindExperiment, Split: two("a", "a")}), "twice"},
		{"gate without kind", ruleFile(flagfile.Rule{If: &flagfile.Condition{Not: &parent}}), `needs "gate"`},
		{"gate that serves", ruleFile(flagfile.Rule{Kind: kindGate, If: &leaf, Variation: a}), "does not suit"},
		{"unknown kind", ruleFile(flagfile.Rule{Kind: "x", Variation: a}), "does not suit"},
		{"variation and split", ruleFile(flagfile.Rule{Variation: a, Split: two("a", "b")}), "not both"},
		{"late prerequisite", if1(flagfile.Condition{All: []flagfile.Condition{leaf, parent}}), "before"},
		{"two forms", if1(flagfile.Condition{Not: &leaf, Any: []flagfile.Condition{leaf}}), "one of"},
		{"no operator", if1(flagfile.Condition{Attribute: "x"}), `needs "op"`},
		{"context kind", if1(flagfile.Condition{Op: "eq", Kind: "user", Values: []any{1.0}}), "contextKind"},
		{"useless split", if1(flagfile.Condition{Op: "eq", Split: two("a", "b"), Values: []any{1.0}}), "split"},
		{"type that is not a text", if1(flagfile.Condition{Op: "type", Attribute: "x", Values: []any{nil}}), "a text"},
		{"text instead of a number", extra(extraBucketVersion, "2"), "whole number"},
		{"decimal number", extra(extraMinVersion, 1.5), "whole number"},
		{"text instead of a boolean", extra(extraNoSticky, "true"), "boolean"},
		{"decimal leaf", segment(&flagfile.Segment{
			Extra: map[string]any{extraType: groupBandit},
			Rules: []flagfile.SegmentRule{{Extra: map[string]any{extraLeaf: 1.1}}},
		}), "whole number"},
		{"weights", segment(&flagfile.Segment{Rules: []flagfile.SegmentRule{
			{Extra: map[string]any{extraWeights: []any{"1"}}},
		}}), "list of numbers"},
		{"null segment", segment(nil), "empty"},
		{"null flag", &flagfile.File{Flags: map[string]*flagfile.Flag{"f": nil}}, "empty"},
		{"envelope", withExtra(extraEnvelope, "features"), "list of names"},
		{"name in the envelope", withExtra(extraEnvelope, []any{1.0}), "list of names"},
		{"other fields", withExtra(extraOthers, []any{}), "an object"},
		{"date", withExtra(extraDate, 1.0), "a text"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) { refuses(t, tt.file, tt.want) })
	}

	// The document itself is read again: the Go SDK would refuse all the flags.
	for _, file := range []*flagfile.File{
		withExtra(extraDate, "yesterday"),
		withExtra(extraOthers, map[string]any{fieldStatus: "ok"}),
		withExtra(extraOthers, map[string]any{fieldGroups: 5.0}),
	} {
		_, err := Vendor{}.Render(file)
		require.ErrorContains(t, err, "cannot read")
	}
	_, err := Vendor{}.Render(withExtra(extraEnvelope, []any{fieldFeatures, fieldStatus}))
	require.NoError(t, err)
}
