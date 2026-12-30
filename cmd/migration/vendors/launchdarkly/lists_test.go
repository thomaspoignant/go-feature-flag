package launchdarkly_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors/launchdarkly"
)

// TestEditedLists edits the lists of keys of a segment. SDKs only receive their values, so another condition would give
// one answer to the server SDKs, and another one to the browsers and phones.
func TestEditedLists(t *testing.T) {
	const raw = `{"flags":{},"segments":{"s":{"key":"s","version":1,"included":["ann"],"excluded":["bob"],
		"includedContexts":[{"contextKind":"org","values":["o1"]}],
		"excludedContexts":[{"contextKind":"org","values":["o2"]}]}}}`
	email := &flagfile.Condition{Op: "in", Attribute: "email", Values: []any{"ann"}}
	tests := []struct {
		name  string
		edit  func(c *flagfile.Condition)
		valid bool
	}{
		{"nothing", func(*flagfile.Condition) {}, true},
		{"values", func(c *flagfile.Condition) { c.Values = append(c.Values, "zoe") }, true},
		{"attribute", func(c *flagfile.Condition) { *c = *email }, false},
		{"attribute, same operator", func(c *flagfile.Condition) { c.Attribute = "email" }, false},
		{"operator", func(c *flagfile.Condition) { c.Op, c.Attribute = "startsWith", "key" }, false},
		{"no operator", func(c *flagfile.Condition) { c.Op = "" }, false},
		{"negated", func(c *flagfile.Condition) { c.Negate = true }, false},
		{"any", func(c *flagfile.Condition) { c.Any = []flagfile.Condition{*email} }, false},
		{"all", func(c *flagfile.Condition) { c.All = []flagfile.Condition{*email} }, false},
		{"not", func(c *flagfile.Condition) { c.Not = email }, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for i, kind := range []string{"included", "includedContexts", "excluded", "excludedContexts"} {
				file, _, err := launchdarkly.Vendor{}.Import([]byte(raw))
				require.NoError(t, err)
				r := &file.Segments["s"].Rules[i]
				require.Equal(t, kind, r.Kind)
				tt.edit(r.If)
				_, err = launchdarkly.Vendor{}.Render(file)
				if tt.valid {
					require.NoError(t, err, kind)
				} else {
					assert.ErrorContains(t, err, "list of keys", kind)
				}
			}
		})
	}
	t.Run("without its condition", func(t *testing.T) {
		file, _, err := launchdarkly.Vendor{}.Import([]byte(raw))
		require.NoError(t, err)
		file.Segments["s"].Rules[0].If = nil
		_, err = launchdarkly.Vendor{}.Render(file)
		assert.ErrorContains(t, err, "list of keys")
	})
	t.Run("a normal rule instead", func(t *testing.T) {
		file, _, err := launchdarkly.Vendor{}.Import([]byte(raw))
		require.NoError(t, err)
		file.Segments["s"].Rules = []flagfile.SegmentRule{{If: email}}
		_, err = launchdarkly.Vendor{}.Render(file)
		assert.NoError(t, err)
	})
}
