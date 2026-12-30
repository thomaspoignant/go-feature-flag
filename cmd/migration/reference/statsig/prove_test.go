package statsig_test

import (
	"encoding/json"
	"math/rand/v2"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/prove"
	reference "github.com/thomaspoignant/go-feature-flag/cmd/migration/reference/statsig"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors/statsig"
)

// TestSameAnswers compares random flags and users. MIGRATION_ENVIRONMENTS, MIGRATION_USERS and MIGRATION_SEED make it
// bigger, in parts that add up.
func TestSameAnswers(t *testing.T) {
	environments, users := reference.Size("MIGRATION_ENVIRONMENTS", 20), reference.Size("MIGRATION_USERS", 150)
	first := reference.Size("MIGRATION_SEED", 0)
	var answers int64
	total, rules, never := 0, 0, 0
	for i := first; i < first+environments; i++ {
		raw := reference.Reference{}.RandomEnvironment(rand.New(rand.NewPCG(uint64(i), 11)), 18)
		report, err := prove.Run(statsig.Vendor{}, reference.Reference{}, prove.Options{
			Raw: raw, Random: users, Seed: uint64(i), MaxDifferences: 2, Workers: 2,
		})
		require.NoError(t, err, "environment %d", i)
		if !report.Exact() {
			d := report.Differences[0]
			user, _ := json.Marshal(d.User)
			t.Fatalf("environment %d: %d differences\nflag %s (%s): %s\nwant %+v\ngot  %+v\nuser %s", i,
				report.Answers-report.Identical, d.Flag, d.Path, d.Why, d.Expected, d.Got, user)
		}
		answers += report.Answers
		total += users
		file, _, err := statsig.Vendor{}.Import(raw)
		require.NoError(t, err)
		for key, f := range file.Flags {
			if !f.Disable {
				rules += len(f.Targeting)
				for _, label := range report.Flags[key].NeverServed {
					if strings.HasPrefix(label, "rule ") && !strings.Contains(label, "→") {
						never++
						if os.Getenv("MIGRATION_VERBOSE") != "" {
							n, _ := strconv.Atoi(label[5:])
							if n > 0 {
								def, _ := json.Marshal(f.Targeting[:n])
								t.Logf("never served: %s %s: %s", key, label, def)
							}
						}
					}
				}
			}
		}
	}
	t.Logf("%d environments, %d users, %d identical answers, %d of %d rules never matched",
		environments, total, answers, never, rules)
}
