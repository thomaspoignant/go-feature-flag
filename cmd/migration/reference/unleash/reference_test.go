package unleash_test

import (
	"encoding/json"
	"math/rand/v2"
	"os"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/prove"
	reference "github.com/thomaspoignant/go-feature-flag/cmd/migration/reference/unleash"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors/unleash"
)

func number(name string, def int) int {
	if n, err := strconv.Atoi(os.Getenv(name)); err == nil {
		return n
	}
	return def
}

// TestProve compares random environments and random users with the official SDK. The big run is:
// PROVE_ENVIRONMENTS=500 PROVE_USERS=2000 PROVE_FLAGS=30 PROVE_SEED=1 go test -run TestProve ./reference/unleash
func TestProve(t *testing.T) {
	environments, users := number("PROVE_ENVIRONMENTS", 25), number("PROVE_USERS", 200)
	seed, flags := number("PROVE_SEED", 1), number("PROVE_FLAGS", 20)
	var total prove.Report
	notCompared := map[string]int64{}
	unreached, rules := 0, 0
	for i := range environments {
		raw := reference.Reference{}.RandomEnvironment(rand.New(rand.NewPCG(uint64(seed), uint64(i))), flags)
		report, err := prove.Run(unleash.Vendor{}, reference.Reference{}, prove.Options{
			Raw: raw, Random: users, Seed: uint64(seed*1_000_000 + i),
		})
		require.NoError(t, err)
		if !report.Exact() {
			d, _ := json.MarshalIndent(report.Differences[0], "", " ")
			var doc struct {
				Features []map[string]any `json:"features"`
			}
			require.NoError(t, json.Unmarshal(raw, &doc))
			for _, f := range doc.Features {
				if f["name"] == report.Differences[0].Flag {
					def, _ := json.Marshal(f)
					t.Logf("%s", def)
				}
			}
			t.Fatalf("environment %d: %d differences, the first is %s", i, report.Answers-report.Identical, d)
		}
		total.Users += report.Users
		total.Answers += report.Answers
		total.Identical += report.Identical
		total.NotCompared += report.NotCompared
		for _, f := range report.Flags {
			unreached += len(f.NeverServed)
			rules++
			for why, n := range f.NotCompared {
				notCompared[why] += n
			}
		}
	}
	require.Equal(t, total.Answers, total.Identical)
	t.Logf("%d users, %d answers compared and identical, %d not compared %v; "+
		"%d rules or variants never reached in %d flags",
		total.Users, total.Answers, total.NotCompared, notCompared, unreached, rules)
}
