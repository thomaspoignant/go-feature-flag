package configcat_test

import (
	"encoding/json"
	"math/rand/v2"
	"os"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/prove"
	reference "github.com/thomaspoignant/go-feature-flag/cmd/migration/reference/configcat"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors/configcat"
)

// TestSameAnswers compares random flags and users. MIGRATION_ENVIRONMENTS and MIGRATION_USERS make it bigger,
// MIGRATION_SEED continues from another run.
func TestSameAnswers(t *testing.T) {
	environments, users := size("MIGRATION_ENVIRONMENTS", 60), size("MIGRATION_USERS", 300)
	first := size("MIGRATION_SEED", 0)
	var answers int64
	var total, rules, never int
	for i := first; i < first+environments; i++ {
		raw := reference.Reference{}.RandomEnvironment(rand.New(rand.NewPCG(uint64(i), 7)), 12)
		report, err := prove.Run(configcat.Vendor{}, reference.Reference{}, prove.Options{
			Raw: raw, Random: users, Seed: uint64(i), MaxDifferences: 2, Workers: 2,
		})
		require.NoError(t, err, "environment %d", i)
		if !report.Exact() {
			d := report.Differences[0]
			user, _ := json.Marshal(d.User)
			t.Fatalf("environment %d: %d differences\nflag %s (%s): %s\nwant %+v\ngot  %+v\nuser %s\ndocument %s", i,
				report.Answers-report.Identical, d.Flag, d.Path, d.Why, d.Expected, d.Got, user, raw)
		}
		answers += report.Answers
		total += users
		file, _, err := configcat.Vendor{}.Import(raw)
		require.NoError(t, err)
		for key, f := range report.Flags {
			rules += len(file.Flags[key].Targeting) + 1
			never += len(f.NeverServed)
			if testing.Verbose() && len(f.NeverServed) > 0 && environments < 5 {
				def, _ := json.Marshal(file.Flags[key].Targeting)
				t.Logf("%s never served %v: %s", key, f.NeverServed, def)
			}
		}
	}
	t.Logf("%d environments, %d users, %d identical answers, %d of %d rules (or options) never served",
		environments, total, answers, never, rules)
}

func size(name string, fallback int) int {
	if n, err := strconv.Atoi(os.Getenv(name)); err == nil {
		return n
	}
	return fallback
}

// The SDK follows every path between the flags when it loads a document: with 45 flags that each need the next two, it
// would take hours.
func TestTooManyPaths(t *testing.T) {
	flags := map[string]any{}
	for i := range 45 {
		conditions := []any{}
		for j := i + 1; j <= i+2 && j < 45; j++ {
			conditions = append(conditions, map[string]any{"p": map[string]any{
				"f": strconv.Itoa(j), "c": 0, "v": map[string]any{"b": true},
			}})
		}
		on := map[string]any{"i": "on", "v": map[string]any{"b": true}}
		flags[strconv.Itoa(i)] = map[string]any{"t": 0, "i": "off", "v": map[string]any{"b": false},
			"r": []any{map[string]any{"c": conditions, "s": on}}}
	}
	raw, err := json.Marshal(map[string]any{"p": map[string]any{"u": "u", "r": 0, "s": "s"}, "f": flags})
	require.NoError(t, err)
	_, err = reference.Reference{}.New(raw)
	require.ErrorIs(t, err, prove.ErrTooLong)
}
