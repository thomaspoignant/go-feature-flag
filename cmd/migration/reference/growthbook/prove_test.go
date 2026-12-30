package growthbook_test

import (
	"bytes"
	"encoding/json"
	"math/rand/v2"
	"os"
	"slices"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/prove"
	reference "github.com/thomaspoignant/go-feature-flag/cmd/migration/reference/growthbook"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors/growthbook"
)

// TestSameAnswers compares random flags and users. MIGRATION_ENVIRONMENTS and MIGRATION_USERS make it bigger,
// MIGRATION_SEED continues from another run.
func TestSameAnswers(t *testing.T) {
	environments, users := size("MIGRATION_ENVIRONMENTS", 20), size("MIGRATION_USERS", 200)
	first := size("MIGRATION_SEED", 0)
	var answers int64
	var total, rules, never int
	for i := first; i < first+environments; i++ {
		raw := environment(t, i)
		report, err := prove.Run(growthbook.Vendor{}, reference.Reference{}, prove.Options{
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
		file, _, err := growthbook.Vendor{}.Import(raw)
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

// environment gives a random document. One in four has a few more malformed parts.
func environment(t *testing.T, seed int) []byte {
	t.Helper()
	r := rand.New(rand.NewPCG(uint64(seed), 7))
	raw := reference.Reference{}.RandomEnvironment(r, 12)
	if seed%4 != 3 {
		return raw
	}
	type part struct{ from, to int }
	var parts []part
	for dec := json.NewDecoder(bytes.NewReader(raw)); ; {
		if _, err := dec.Token(); err != nil {
			break
		}
		// The value after this token, if any.
		at := bytes.TrimLeft(raw[dec.InputOffset():], ":, \n")
		var value json.RawMessage
		if json.NewDecoder(bytes.NewReader(at)).Decode(&value) == nil && len(value) < 300 {
			parts = append(parts, part{len(raw) - len(at), len(raw) - len(at) + len(value)})
		}
	}
	end := len(raw)
	chosen := make([]part, 12)
	for i := range chosen {
		chosen[i] = pick(r, parts)
	}
	slices.SortFunc(chosen, func(a, b part) int { return b.from - a.from })
	for _, p := range chosen {
		if p.to > end {
			continue
		}
		next := slices.Concat(raw[:p.from], []byte(pick(r, oddParts)), raw[p.to:])
		if !bytes.Contains(next, []byte(`"features":{`)) {
			continue // we refuse it, not to replace all the flags by nothing
		}
		if evaluator, err := (reference.Reference{}).New(next); err == nil { // the SDK refuses some documents
			evaluator.Close()
			raw, end = next, p.from
		}
	}
	return raw
}

func pick[T any](r *rand.Rand, list []T) T { return list[r.IntN(len(list))] }

var oddParts = []string{ //nolint:gochecknoglobals
	"null", "4", `"x"`, "[]", "{}", "[4]", "true", "-1", "0.5", `{"$not":4}`, `{"$and":[null]}`, "[[1]]", "[null,null]",
	`{"b":1,"a":2}`, `[{"b":1,"a":2}]`, `{"a":{"$size":{"$gt":null}}}`, `{"$exists":[]}`, `{"$in":{"b":1,"a":2}}`,
}

func size(name string, fallback int) int {
	if n, err := strconv.Atoi(os.Getenv(name)); err == nil {
		return n
	}
	return fallback
}
