package launchdarkly_test

import (
	"encoding/json"
	"math/rand/v2"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/engine"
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

// TestBigNumbers checks the projects whose whole numbers of more than 64 bits have all their digits. The Go SDK misreads
// them: an unedited file must still be accepted, and the answers of this service are the ones for the right numbers.
func TestBigNumbers(t *testing.T) {
	const three, one = "30000000000000000000", "-150000000000000000000"
	number := func(text string) *regexp.Regexp {
		return regexp.MustCompile(`([\[,:])` + regexp.QuoteMeta(text) + `([,\]}])`)
	}
	big, negative := number("3e19"), number("-1.5e20") // a salt can have the same letters
	var skipped, answers int64
	for i := range 30 {
		raw := reference.Reference{}.RandomEnvironment(rand.New(rand.NewPCG(uint64(i), 7)), 12) //nolint:gosec // same
		digits := big.ReplaceAll(raw, []byte("${1}"+three+"${2}"))
		digits = big.ReplaceAll(digits, []byte("${1}"+three+"${2}")) // the comma between two of them is only seen once
		digits = negative.ReplaceAll(digits, []byte("${1}"+one+"${2}"))
		file, _, err := launchdarkly.Vendor{}.Import(digits)
		require.NoError(t, err)
		document, err := launchdarkly.Vendor{}.Render(file)
		require.NoError(t, err)
		options := prove.Options{Raw: document, File: file, Random: 200, Seed: uint64(i), OnlyDifferences: true}
		report, err := prove.Run(launchdarkly.Vendor{}, reference.Reference{}, options)
		require.NoError(t, err)
		require.Empty(t, report.Differences, "environment %d", i)
		skipped, answers = skipped+report.NotCompared, answers+report.Answers

		// With exponents nothing is misread: this service must be right.
		ours, err := engine.New(file, launchdarkly.Vendor{}.Dialect())
		require.NoError(t, err)
		theirs, err := reference.Reference{}.New(raw)
		require.NoError(t, err)
		users, err := reference.Reference{}.Contexts(raw)
		require.NoError(t, err)
		r := rand.New(rand.NewPCG(uint64(i), 8)) //nolint:gosec // reproducible
		for range 50 {
			data, err := json.Marshal(users(r))
			require.NoError(t, err)
			var user map[string]any
			require.NoError(t, json.Unmarshal(data, &user))
			for key := range file.Flags {
				got := reference.Reference{}.Normalize(file, key, ours.Evaluate(key, user))
				want := theirs.Evaluate(key, user)
				wanted, err := json.Marshal(want)
				require.NoError(t, err)
				found, err := json.Marshal(got)
				require.NoError(t, err)
				require.JSONEq(t, string(wanted), string(found), "environment %d, flag %s", i, key)
			}
		}
	}
	require.Positive(t, skipped)
	require.Less(t, skipped, answers/10, "only the answers that the misread numbers change are left out")
}

func size(name string, fallback int) int {
	if n, err := strconv.Atoi(os.Getenv(name)); err == nil {
		return n
	}
	return fallback
}
