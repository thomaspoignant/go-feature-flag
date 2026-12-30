package launchdarkly_test

import (
	"encoding/json"
	"math/rand/v2"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/prove"
	reference "github.com/thomaspoignant/go-feature-flag/cmd/migration/reference/launchdarkly"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors/launchdarkly"
)

// TestSameAnswers compares random flags and users. MIGRATION_ENVIRONMENTS and MIGRATION_USERS make it bigger, and
// MIGRATION_SEED continues from another run.
func TestSameAnswers(t *testing.T) {
	environments, users := size("MIGRATION_ENVIRONMENTS", 60), size("MIGRATION_USERS", 300)
	first := size("MIGRATION_SEED", 0)
	var answers int64
	var total, partial, flags, rules int
	unreached := map[string]int{} // by kind: a rule or variation that no user reached is not proven
	for n := range environments {
		i := first + n
		raw := reference.Reference{}.RandomEnvironment(rand.New(rand.NewPCG(uint64(i), 7)), 12)
		report, err := prove.Run(launchdarkly.Vendor{}, reference.Reference{}, prove.Options{
			Raw: raw, Random: users, Seed: uint64(i), MaxDifferences: 2,
		})
		require.NoError(t, err, "environment %d", i)
		if !report.Exact() {
			d := report.Differences[0]
			user, _ := json.Marshal(d.User)
			var native map[string]map[string]any
			require.NoError(t, json.Unmarshal(raw, &native))
			def, _ := json.Marshal(native["flags"][d.Flag])
			t.Fatalf("environment %d: %d differences\nflag %s (%s): %s\nwant %+v\ngot  %+v\nuser %s\ndefinition %s", i,
				report.Answers-report.Identical, d.Flag, d.Path, d.Why, d.Expected, d.Got, user, def)
		}
		file, _, err := launchdarkly.Vendor{}.Import(raw)
		require.NoError(t, err)
		for _, f := range file.Flags {
			if !f.Disable {
				rules += len(f.Targeting)
			}
		}
		for _, f := range report.Flags {
			flags++
			if len(f.NeverServed) > 0 {
				partial++
			}
			for _, what := range f.NeverServed {
				kind := strings.Fields(what)[0]
				if strings.Contains(what, "→") {
					kind = "outcome of a split"
				}
				unreached[kind]++
			}
		}
		answers += report.Answers
		total += users
	}
	t.Logf("%d environments from seed %d, %d users, %d identical answers", environments, first, total, answers)
	t.Logf("%d flags, %d targeting rules, %d flags with something no user reached: %v", flags, rules, partial, unreached)
}

func size(name string, fallback int) int {
	if n, err := strconv.Atoi(os.Getenv(name)); err == nil {
		return n
	}
	return fallback
}
