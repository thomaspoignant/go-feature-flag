package statsig_test

import (
	"encoding/json"
	"fmt"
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

// TestTargetingGate checks the autotunes with a targeting gate that the Go SDK cannot evaluate. It checks all the
// conditions of a rule: an id list without a value makes it give up on the autotune, also after an unsupported one.
func TestTargetingGate(t *testing.T) {
	const (
		unsupported = `{"type":"user_field","field":"plan","operator":"new_operator","targetValue":["a"]}`
		noValue     = `{"type":"user_field","field":"missing","operator":"in_segment_list","targetValue":"list"}`
		public      = `{"type":"public"}`
		other       = `{"type":"pass_gate","targetValue":"other"}`
		both        = unsupported + "," + noValue
	)
	for name, tt := range map[string]struct{ gate, other string }{
		"unsupported":         {unsupported, public},
		"no value":            {noValue, public},
		"unsupported first":   {both, public},
		"no value first":      {noValue + "," + unsupported, public},
		"in another gate":     {unsupported + "," + other, both},
		"other unsupported":   {unsupported + "," + other, unsupported},
		"other without value": {unsupported + "," + other, noValue},
		"supported":           {public + "," + other, public},
	} {
		t.Run(name, func(t *testing.T) {
			gate := `{"name":%q,"type":"feature_gate","salt":"s","enabled":true,"idType":"userID","rules":[{"name":"r","id":"r",
				"salt":"r","passPercentage":100,"returnValue":true,"idType":"userID","conditions":[%s]}]}`
			raw := fmt.Sprintf(`{"has_updates":true,"time":1,"dynamic_configs":[],"layer_configs":[],"layers":{},
				"id_lists":{"list":true},"id_list_contents":{"list":["x"]},"feature_gates":[`+gate+","+gate+`],
				"cmab_configs":{"a":{"enabled":true,"salt":"a","idType":"userID","targetingGateName":"gate",
				"defaultValue":{"v":0},"groups":[{"id":"1","name":"g","parameterValues":{"v":1}}]}}}`,
				"other", tt.other, "gate", tt.gate)
			report, err := prove.Run(statsig.Vendor{}, reference.Reference{}, prove.Options{
				Raw: []byte(raw), Random: 50, MaxDifferences: 1, Workers: 1,
			})
			require.NoError(t, err)
			require.True(t, report.Exact(), "%+v", report.Differences)
		})
	}
}
