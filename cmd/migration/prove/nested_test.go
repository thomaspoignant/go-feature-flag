package prove_test

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/prove"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors"
)

// manySegments writes flags of LaunchDarkly with the same rules, which each name a different segment. needs is a
// segment that all of them need.
func manySegments(tb testing.TB, flags, rules int, needs string) []byte {
	tb.Helper()
	in := func(key string) []object {
		return []object{{"contextKind": "user", "attribute": "", "op": "segmentMatch", "values": []string{key}}}
	}
	list, segments := make([]object, rules), object{}
	for i := range list {
		key := fmt.Sprintf("s%d", i)
		list[i] = object{"id": "r-" + key, "variation": 1, "clauses": in(key)}
		segment := object{"key": key, "version": 1, "salt": "s", "included": []string{"user-" + key}, "rules": []object{}}
		if needs != "" {
			segment["rules"] = []object{{"clauses": in(needs)}}
		}
		segments[key] = segment
	}
	if needs != "" {
		segments[needs] = object{"key": needs, "version": 1, "salt": "s", "included": []string{"nobody"}, "rules": []object{}}
	}
	all := object{}
	for i := range flags {
		key := fmt.Sprintf("flag-%03d", i)
		all[key] = bigDefinition("launchdarkly", key, 0, list, nil)
	}
	data, err := json.Marshal(object{"segments": segments, "flags": all})
	require.NoError(tb, err)
	return data
}

// Only the work that doubles at each level is limited. This counts what the evaluator of the vendor reads, not the time.
func TestNestedLimit(t *testing.T) {
	const users = 100_000
	tests := []struct {
		name, vendor string
		raw          []byte
		flag         string  // the one that reads the most
		compared     float64 // the part of its answers that is compared
		most         float64 // reads of one evaluator
	}{
		{"150 rules", "launchdarkly", manySegments(t, 1, 150, ""), "flag-000", 1, 1.5e7},
		{"400 rules", "launchdarkly", manySegments(t, 1, 400, ""), "flag-000", 1, 4e7},
		{"2,000 rules", "launchdarkly", manySegments(t, 1, 2000, ""), "flag-000", 1, 2e8},
		{"a segment that all the others need", "launchdarkly", manySegments(t, 1, 1000, "all"), "flag-000", 1, 2e8},
		{"flags with the same segments", "launchdarkly", manySegments(t, 5, 400, ""), "flag-000", 1, 2e8},
		{"a large project", "launchdarkly", manySegments(t, 300, 30, ""), "flag-000", 1, 9e8},
		{"a chain", "launchdarkly", required(t, "launchdarkly", 90, 1), "flag-000", 1, 5e8},
		{"too many flags with the same segments", "launchdarkly", manySegments(t, 40, 1000, ""), "flag-000", 0.5, 2e9},
		{"40 levels of flags", "launchdarkly", required(t, "launchdarkly", 40, 2), "flag-000", 0, 3e8},
		{"60 levels of flags", "launchdarkly", required(t, "launchdarkly", 60, 2), "flag-000", 0, 3e8},
		{"40 levels of segments", "launchdarkly", nestedSegments(t, 40), "flag", 0, 1e8},
		{"60 levels of segments", "launchdarkly", nestedSegments(t, 60), "flag", 0, 1e8},
		{"60 levels of Statsig", "statsig", required(t, "statsig", 60, 2), "gate:flag-000", 0, 3e8},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			v, err := vendors.Get(tt.vendor)
			require.NoError(t, err)
			file, _, err := v.Import(tt.raw)
			require.NoError(t, err)
			en, err := engine.New(file, v.Dialect())
			require.NoError(t, err)
			user := map[string]any{"kind": "user", "key": "a"}
			compared, reads := prove.Limited(en, user, users)
			t.Logf("%s: %.3f compared, %.3g reads", tt.flag, compared[tt.flag], reads)
			assert.InDelta(t, tt.compared, compared[tt.flag], 0.001)
			assert.LessOrEqual(t, reads, tt.most)
		})
	}
}

// An edit can make our engine stop at the first required flag. The evaluator of the vendor still has the original, where
// the work doubles at each level, so the limit must count that.
func TestNestedLimitOfEditedFile(t *testing.T) {
	for _, vendor := range []string{"launchdarkly", "statsig"} {
		t.Run(vendor, func(t *testing.T) {
			raw := required(t, vendor, 40, 2)
			v, err := vendors.Get(vendor)
			require.NoError(t, err)
			file, _, err := v.Import(raw)
			require.NoError(t, err)
			prefix := ""
			if vendor == "statsig" {
				prefix = "gate:"
			}
			last := file.Flags[prefix+"flag-039"] // all the others need it
			last.Targeting, last.DefaultRule = nil, &flagfile.Rule{Variation: last.OffVariation}

			report := run(t, vendor, prove.Options{Raw: raw, File: file, Random: 100, Seed: 1})
			assert.False(t, report.Exact())
			assert.Contains(t, report.Incomplete, prefix+"flag-000")
			assert.Less(t, report.Flags[prefix+"flag-000"].Compared, int64(10), "only the users that the SDK refuses")
			require.Len(t, report.Changed, 1)
			assert.Equal(t, `the flag "`+prefix+`flag-039"`, report.Changed[0].Part)
		})
	}
}
