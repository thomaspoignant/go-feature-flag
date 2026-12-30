package flagsmith_test

import (
	"encoding/json"
	"math/rand/v2"
	"os"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/prove"
	reference "github.com/thomaspoignant/go-feature-flag/cmd/migration/reference/flagsmith"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors/flagsmith"
)

// TestSameAnswers compares random flags and users. MIGRATION_ENVIRONMENTS, MIGRATION_USERS and MIGRATION_FIRST make it
// bigger; reference.PythonEnv compares with the Python core instead of the Go SDK.
func TestSameAnswers(t *testing.T) {
	ref := reference.Reference{}
	environments, users := size("MIGRATION_ENVIRONMENTS", 40), size("MIGRATION_USERS", 200)
	first, workers := size("MIGRATION_FIRST", 0), size("MIGRATION_WORKERS", 2)
	var answers int64
	total, rules, never := 0, 0, 0
	for i := first; i < first+environments; i++ {
		raw := ref.RandomEnvironment(rand.New(rand.NewPCG(uint64(i), 11)), 8)
		report, err := prove.Run(flagsmith.Vendor{}, ref, prove.Options{
			Raw: raw, Random: users, Seed: uint64(i), MaxDifferences: 2, Workers: workers,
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
		file, _, err := flagsmith.Vendor{}.Import(raw)
		require.NoError(t, err)
		for name, f := range report.Flags {
			rules += 1 + len(file.Flags[name].Targeting)
			for _, n := range f.NeverServed {
				if len(n) < 9 {
					never++
				}
			}
		}
	}
	t.Logf("%s: %d environments, %d users, %d identical answers; %d of %d rules never reached", ref.Version(),
		environments, total, answers, never, rules)
}

func usesGo() bool { return os.Getenv(reference.PythonEnv) == "" }

func size(name string, fallback int) int {
	if n, err := strconv.Atoi(os.Getenv(name)); err == nil {
		return n
	}
	return fallback
}
