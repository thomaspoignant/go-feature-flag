package prove_test

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/prove"
	_ "github.com/thomaspoignant/go-feature-flag/cmd/migration/reference/all"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors"
	_ "github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors/all"
)

func run(t *testing.T, vendor string, opts prove.Options) *prove.Report {
	t.Helper()
	v, err := vendors.Get(vendor)
	require.NoError(t, err)
	ref, err := prove.Get(vendor)
	require.NoError(t, err)
	report, err := prove.Run(v, ref, opts)
	require.NoError(t, err)
	return report
}

func growthBook(rules string) string {
	return fmt.Sprintf(`{"features": {
		"flag": {"defaultValue": 0, "rules": [%s]},
		"off": {"defaultValue": false},
		"plan": {"defaultValue": "free", "rules": [{"condition": {"id": "alice"}, "force": "pro"}]}
	}}`, rules)
}

func launchDarkly(rules string) string {
	return fmt.Sprintf(`{"segments": {}, "flags": {"flag": {"key": "flag", "version": 1, "on": true, "salt": "s",
		"offVariation": 0, "variations": [0, 1, 2], "rules": [%s], "fallthrough": {"variation": 0}}}}`, rules)
}

func unleash(strategies string) string {
	return fmt.Sprintf(`{"version": 2, "features": [{"name": "flag", "type": "release", "enabled": true,
		"strategies": [%s]}]}`, strategies)
}

func flagsmith(attribute string) string {
	return fmt.Sprintf(`{"api_key": "k", "project": {"id": 1, "name": "p", "organisation": {"id": 1, "name": "o",
		"feature_analytics": false, "stop_serving_flags": false, "persist_trait_data": true},
		"hide_disabled_flags": false, "segments": [{"id": 1, "name": "s", "feature_states": [{"feature": {"id": 1,
		"name": "flag", "type": "STANDARD"}, "enabled": true, "feature_state_value": "a", "django_id": 2,
		"multivariate_feature_state_values": []}], "rules": [{"type": "ALL", "rules": [], "conditions": [{
		"operator": "EQUAL", "property_": %q, "value": "x"}]}]}]}, "id": 1, "name": "e", "feature_states": [
		{"feature": {"id": 1, "name": "flag", "type": "STANDARD"}, "enabled": true, "feature_state_value": "b",
		"django_id": 1, "multivariate_feature_state_values": []}], "identity_overrides": []}`, attribute)
}

func statsig(gates ...string) string {
	return fmt.Sprintf(`{"has_updates": true, "time": 1798000000000, "dynamic_configs": [], "layer_configs": [],
		"feature_gates": [%s]}`, strings.Join(gates, ","))
}

func statsigGate(name, condition, value string, percent float64) string {
	return fmt.Sprintf(`{"name": %q, "type": "feature_gate", "salt": %q, "enabled": true, "defaultValue": false,
		"idType": "userID", "entity": "feature_gate", "rules": [{"id": "r", "name": "r", "salt": "r", "passPercentage": %v,
		"returnValue": true, "idType": "userID", "conditions": [{"type": %q, "targetValue": %q, "operator": null,
		"field": null, "additionalValues": {}, "idType": "userID"}]}]}`, name, name, percent, condition, value)
}

func rollout(percent int) string {
	return fmt.Sprintf(`{"name": "flexibleRollout", "parameters": {"rollout": "%d", "stickiness": "userId",
		"groupId": "g"}, "constraints": []}`, percent)
}

// The parts that generated users do not reach, and what is said about them.
func TestUnreached(t *testing.T) {
	const adults = `{"id": "a", "condition": {"age": {"$gte": 18}}, "force": 1}`
	clause := func(attribute, op, values string) string {
		return fmt.Sprintf(`{"clauses": [{"attribute": %q, "op": %q, "values": %s}], "variation": 1}`, attribute, op, values)
	}
	tests := []struct {
		name, vendor, raw string
		want              []prove.Unreached
	}{
		{"everything is reached", "growthbook", growthBook(adults), nil},
		{"a rule without condition hides the others", "growthbook", growthBook(`{"force": 1}, ` + adults), []prove.Unreached{
			{Part: "rule 2", Why: "rule 1 answers every user before it", Certain: true},
			{Part: "DEFAULT", Why: "rule 1 answers every user before it", Certain: true},
		}},
		{"a rule accepts less than the one before", "growthbook",
			growthBook(adults + `, {"condition": {"age": {"$gt": 65}}, "force": 2}`), []prove.Unreached{
				{Part: "rule 2", Why: "every user who matches it also matches rule 1, which answers first", Certain: true},
			}},
		{"two rules share everybody", "growthbook",
			growthBook(adults + `, {"condition": {"age": {"$not": {"$gte": 18}}}, "force": 2}`), []prove.Unreached{
				{Part: "DEFAULT", Why: "the rules before it answer every user who matches it", Certain: true},
			}},
		{"opposite conditions", "growthbook", growthBook(`{"condition": {"age": {"$gt": 65, "$lt": 18}}, "force": 1}`),
			[]prove.Unreached{{Part: "rule 1", Why: "its conditions contradict each other", Certain: true}}},
		{"an empty list", "growthbook", growthBook(`{"condition": {"plan": {"$in": []}}, "force": 1}`),
			[]prove.Unreached{{Part: "rule 1", Why: `its condition "in" is never true`, Certain: true}}},
		{"an answer that another flag never gives", "growthbook",
			growthBook(`{"parentConditions": [{"id": "plan", "condition": {"value": "gold"}}], "force": 1}`),
			[]prove.Unreached{{
				Part: "rule 1", Why: `its condition on the flag "plan" is never true, whatever this flag answers`, Certain: true,
			}}},
		{"two answers of the same flag", "growthbook",
			growthBook(`{"parentConditions": [{"id": "plan", "condition": {"value": "pro"}},
				{"id": "plan", "condition": {"value": "free"}}], "force": 1}`),
			[]prove.Unreached{{Part: "rule 1", Why: "its conditions contradict each other", Certain: true}}},
		{"another flag that must give a rare answer", "growthbook",
			growthBook(`{"parentConditions": [{"id": "plan", "condition": {"value": "pro"}}], "force": 1}`), nil},
		{"a malformed part is not only false", "growthbook",
			growthBook(`{"condition": {"$not": {"plan": "pro", "x": {"$all": 4}}}, "force": 1}, {"force": 2}`), []prove.Unreached{
				{Part: "DEFAULT", Why: "rule 2 answers every user before it", Certain: true},
			}},
		{"the same rule again", "launchdarkly",
			launchDarkly(clause("country", "in", `["FR", "BE"]`) + "," + clause("country", "in", `["BE"]`)), []prove.Unreached{
				{Part: "rule 2", Why: "every user who matches it also matches rule 1, which answers first", Certain: true},
			}},
		{"a list can match two rules that look opposite", "launchdarkly",
			launchDarkly(`{"clauses": [{"attribute": "groups", "op": "in", "values": ["a"]},
				{"attribute": "groups", "op": "in", "values": ["b"]}], "variation": 1}`), nil},
		{"a value of another type", "launchdarkly", launchDarkly(clause("age", "lessThan", `["x"]`)), []prove.Unreached{
			{Part: "rule 1", Why: `its condition "lessThan" is never true`, Certain: true},
		}},
		{"a name is not a path", "launchdarkly",
			launchDarkly(clause("/profile/roles", "in", `["a"]`) + `, {"clauses": [{"contextKind": "user",
				"attribute": "/profile/roles", "op": "in", "values": ["a"]}], "variation": 2}`), nil},
		{"a segment with a share of the users", "launchdarkly", strings.Replace(
			launchDarkly(clause("", "segmentMatch", `["s"]`)), `"segments": {}`, `"segments": {"s": {"key": "s", "salt": "s",
				"version": 1, "included": [], "excluded": [], "rules": [{"clauses": [], "weight": 21000}]}}`, 1), nil},
		{"a weight of 0", "launchdarkly",
			launchDarkly(`{"clauses": [], "rollout": {"variations": [{"variation": 1, "weight": 0},
				{"variation": 2, "weight": 100000}]}}`), []prove.Unreached{
				{Part: "rule 1 → variation-1", Why: "its weight is 0", Certain: true},
				{Part: "DEFAULT", Why: "rule 1 answers every user before it", Certain: true},
			}},
		{"the weights of a contextual bandit replace the ones of the rule", "growthbook",
			strings.Replace(growthBook(`{"key": "e", "contextualVariations": [1, 2], "weights": [1, 0],
				"contextualBanditRef": "b"}`), `"features"`, `"contextualBandits": {"b": {"banditVersion": 1, "contexts": [
				{"leafId": 1, "condition": {"code": {"$regex": "^zz[0-9]{9}$"}}, "weights": [0, 1]}]}}, "features"`, 1),
			[]prove.Unreached{{Part: "rule 1 → 2", Why: prove.NotFound}}},
		{"a larger rollout before", "unleash", unleash(rollout(50) + "," + rollout(30)), []prove.Unreached{
			{Part: "rule 2", Why: "every user who matches it also matches rule 1, which answers first", Certain: true},
		}},
		{"a smaller rollout before", "unleash", unleash(rollout(30) + "," + rollout(50)), nil},
		{"a setting of the project", "flagsmith", flagsmith("$.environment.name"), []prove.Unreached{{
			Part: "rule 1", Why: `its condition "segment" is never true, for the Go SDK of Flagsmith`, Certain: true,
		}}},
		{"a path that an attribute can have as its name", "flagsmith", flagsmith("$.environment.missing"), nil},
		{"variants without weight", "unleash", unleash(`{"name": "default", "parameters": {}, "constraints": [{
			"contextName": "country", "operator": "IN", "values": ["FR"]}], "variants": [{"name": "a", "weight": 0,
			"weightType": "fix", "stickiness": "default"}]}`), []prove.Unreached{
			{Part: "rule 1", Why: prove.NotCompared},
		}},
		{"an empty identifier", "unleash", unleash(`{"name": "userWithId", "parameters": {"userIds": "user-1,"},
			"constraints": [], "variants": [{"name": "a", "weight": 500, "weightType": "fix", "stickiness": "default"},
			{"name": "b", "weight": 500, "weightType": "fix", "stickiness": "default"}]}`), []prove.Unreached{
			{Part: "rule 1", Why: prove.NotCompared}, {Part: "DEFAULT", Why: prove.NotCompared},
		}},
		{"the last variation of LaunchDarkly has the last place", "launchdarkly",
			launchDarkly(`{"clauses": [{"attribute": "country", "op": "in", "values": ["FR"]}], "rollout": {"variations": [
				{"variation": 1, "weight": 100000}, {"variation": 2, "weight": 0}]}}`), []prove.Unreached{
				{Part: "rule 1 → variation-2", Why: "no user found: its weight is 0, but the last variation also has the users " +
					"that the rounding leaves, fewer than one in ten million"},
			}},
		{"a percentage that takes every place", "statsig", statsig(statsigGate("flag", "public", "", 99.995)),
			[]prove.Unreached{{Part: "DEFAULT", Why: "rule 1 answers every user before it", Certain: true}}},
		{"another flag that rarely leaves somebody out", "statsig",
			statsig(statsigGate("flag", "fail_gate", "parent", 100), statsigGate("parent", "public", "", 99.99)),
			[]prove.Unreached{{Part: "rule 1", Why: prove.NotFound}}},
		{"left out by a rollout of Unleash", "unleash", unleash(strings.Replace(rollout(50), `"constraints": []`,
			`"constraints": [{"contextName": "userId", "operator": "IN", "values": ["a"]}]`, 1)), []prove.Unreached{
			{Part: "rule 1", Why: "its conditions only accept a few users, and the rollouts leave all of them out", Certain: true},
		}},
		{"a rollout that takes them", "unleash", unleash(strings.Replace(rollout(90), `"constraints": []`,
			`"constraints": [{"contextName": "userId", "operator": "IN", "values": ["a"]}]`, 1)), []prove.Unreached{
			{Part: "rule 1 (left out)", Why: "its conditions only accept a few users, and the rollouts take all of them", Certain: true},
		}},
		{"left out by a coverage", "growthbook",
			growthBook(`{"condition": {"country": "FR"}, "force": 1, "coverage": 0.997, "hashAttribute": "id"}`), nil},
		{"a namespace needs the attribute", "growthbook", growthBook(`{"condition": {"country": "FR"}, "key": "e",
			"hashAttribute": "id", "variations": [1, 2], "weights": [0.5, 0.5], "coverage": 1, "namespace": ["n", 0, 0.9]}`),
			[]prove.Unreached{{Part: "rule 1 (left out)", Why: "its split leaves nobody out", Certain: true}}},
		{"nothing says that it is impossible", "growthbook",
			growthBook(`{"condition": {"plan": {"$regex": "^a$"}, "email": {"$regex": "^b$"},
				"$not": {"plan": {"$regex": "a"}}}, "force": 1}`),
			[]prove.Unreached{{Part: "rule 1", Why: prove.NotFound}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			report := run(t, tt.vendor, prove.Options{Raw: []byte(tt.raw), Random: 500, Seed: 3})
			assert.True(t, report.Exact())
			key := map[bool]string{false: "flag", true: "gate:flag"}[tt.vendor == "statsig"]
			assert.Equal(t, tt.want, report.Flags[key].Unreached)
		})
	}
}

// The Go SDK of Flagsmith gives an option of 0% to the user whose place is exactly 0, when it is the first one.
func TestOptionWithoutWeight(t *testing.T) {
	option := func(id, percent int) string {
		return fmt.Sprintf(`{"id": %d, "percentage_allocation": %d, "multivariate_feature_option": {"value": "%d"}}`,
			id, percent, id)
	}
	raw := strings.Replace(flagsmith("plan"), `"multivariate_feature_state_values": []}], "identity`,
		`"multivariate_feature_state_values": [`+option(11, 0)+","+option(12, 0)+","+option(13, 50)+`]}], "identity`, 1)
	report := run(t, "flagsmith", prove.Options{Raw: []byte(raw), Random: 500, Aim: -1})
	assert.Equal(t, []prove.Unreached{
		{Part: "DEFAULT → option-1", Why: prove.NotFound},
		{Part: "DEFAULT → option-2", Why: "its weight is 0", Certain: true},
	}, report.Flags["flag"].Unreached)
	report = run(t, "flagsmith", prove.Options{Raw: []byte(raw), Random: 500, Aim: 100, Seed: 1})
	assert.True(t, report.Exact())
	assert.Equal(t, []prove.Unreached{{Part: "DEFAULT → option-2", Why: "its weight is 0", Certain: true}},
		report.Flags["flag"].Unreached, "somebody has it")

	// Users of the operator, without "engine": the ones at 0 and at 50 do not get the same option from every evaluator.
	users := make([]map[string]any, 30_000)
	for i := range users {
		users[i] = map[string]any{"identifier": fmt.Sprintf("user-%d", i)}
	}
	report = run(t, "flagsmith", prove.Options{Raw: []byte(raw), Users: users})
	assert.True(t, report.Exact(), "%v", report.Differences)
	assert.Nil(t, users[0]["engine"], "it is a copy")
	assert.Len(t, report.Flags["flag"].Unreached, 2, "the rule, and the second option")
}

// A gate at 99.99% has two answers, and a few hundred users only show one of them.
func TestLeftOut(t *testing.T) {
	raw := []byte(statsig(statsigGate("flag", "public", "", 99.99)))
	hidden := prove.Unreached{Part: "DEFAULT", Why: "rule 1 answers every user before it", Certain: true}
	report := run(t, "statsig", prove.Options{Raw: raw, Random: 300, Aim: -1})
	assert.Equal(t, []prove.Unreached{{Part: "rule 1 (left out)", Why: prove.NotFound}, hidden},
		report.Flags["gate:flag"].Unreached)
	assert.Contains(t, report.Flags["gate:flag"].NeverServed, "rule 1 (left out)")
	report = run(t, "statsig", prove.Options{Raw: raw, Random: 300, Aim: 10})
	assert.True(t, report.Exact())
	assert.Equal(t, []prove.Unreached{hidden}, report.Flags["gate:flag"].Unreached, "an aimed user is left out")
}

func TestSwitchedOff(t *testing.T) {
	raw := `{"segments": {}, "flags": {"flag": {"key": "flag", "version": 1, "on": false, "salt": "s", "offVariation": 0,
		"variations": [0], "rules": [], "fallthrough": {"variation": 0}}}}`
	report := run(t, "launchdarkly", prove.Options{Raw: []byte(raw), Random: 10})
	assert.Equal(t, []prove.Unreached{{Part: "every rule", Why: "the flag is switched off", Certain: true}},
		report.Flags["flag"].Unreached)
	assert.Empty(t, report.Flags["flag"].NeverServed)
}

// The users that the random phase does not find.
func TestAim(t *testing.T) {
	rare := launchDarkly(`{"clauses": [
			{"contextKind": "user", "attribute": "country", "op": "in", "values": ["FR"]},
			{"contextKind": "org", "attribute": "plan", "op": "startsWith", "values": ["pro"]},
			{"contextKind": "device", "attribute": "os", "op": "semVerGreaterThan", "values": ["2.0.0"]}
		], "rollout": {"variations": [{"variation": 1, "weight": 99700}, {"variation": 2, "weight": 300}]}}`)
	tests := []struct {
		name  string
		aim   float64
		aimed bool
		want  []string
	}{
		{"off", -1, false, []string{"rule 1 → variation-2"}},
		{"on by default", 0, true, nil},
		{"on", 2, true, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			report := run(t, "launchdarkly", prove.Options{Raw: []byte(rare), Random: 300, Seed: 5, Aim: tt.aim})
			assert.True(t, report.Exact())
			assert.False(t, report.AimStopped)
			assert.Equal(t, tt.aimed, report.Aimed > 0)
			assert.Equal(t, int64(300)+report.Aimed+report.Beside, report.Users, "the aimed users are compared like the others")
			assert.Equal(t, 2*report.Users, report.Answers, "on both paths")
			assert.Equal(t, tt.want, report.Flags["flag"].NeverServed)
		})
	}
}

// In this project, many flags depend on each other: the search for one user must not look into all of them, or the clock
// stops it.
func TestAimOnNestedFlags(t *testing.T) {
	const flags = 12
	ref, err := prove.Get("growthbook")
	require.NoError(t, err)
	raw := ref.RandomEnvironment(rand.New(rand.NewPCG(160003, 99)), flags)
	report := run(t, "growthbook", prove.Options{Raw: raw, Random: 1000, Seed: 160003})
	assert.False(t, report.AimStopped)
}

// An aimed user shows a difference that the random users do not.
func TestAimedDifference(t *testing.T) {
	theirs := growthBook(`{"condition": {"plan": "pro", "country": "FR", "age": 41, "city": "Paris"}, "force": 1}`)
	v, err := vendors.Get("growthbook")
	require.NoError(t, err)
	file, _, err := v.Import([]byte(theirs))
	require.NoError(t, err)
	name := *file.Flags["flag"].DefaultRule.Variation
	file.Flags["flag"].Targeting[0].Variation = &name
	report := run(t, "growthbook", prove.Options{Raw: []byte(theirs), File: file, Random: 200, Seed: 1})
	assert.False(t, report.Exact())
	require.NotEmpty(t, report.Differences)
	assert.Equal(t, "flag", report.Differences[0].Flag)
}

// The same seed gives the same report, whatever the number of workers, and what is said to be out of reach is never
// reached by other users.
func TestRandomEnvironments(t *testing.T) {
	const flags = 8
	for _, name := range vendors.Names() {
		t.Run(name, func(t *testing.T) {
			ref, err := prove.Get(name)
			require.NoError(t, err)
			for seed := range uint64(2) {
				raw := ref.RandomEnvironment(rand.New(rand.NewPCG(seed, 11)), flags)
				opts := prove.Options{Raw: raw, Random: 150, Seed: seed, Workers: 1}
				one := run(t, name, opts)
				if name != "unleash" { // some of its answers are drawn at random
					opts.Workers = 3
					want, err := json.Marshal(one)
					require.NoError(t, err)
					got, err := json.Marshal(run(t, name, opts))
					require.NoError(t, err)
					assert.JSONEq(t, string(want), string(got))
				}
				others := run(t, name, prove.Options{Raw: raw, Random: 1000, Seed: seed + 100, Aim: -1})
				for key, fr := range one.Flags {
					left := map[string]bool{}
					for _, u := range others.Flags[key].Unreached {
						left[u.Part] = true
					}
					for _, u := range fr.Unreached {
						ruleLeft := len(u.Part) > 6 && left[u.Part[:6]]
						assert.True(t, !u.Certain || left[u.Part] || ruleLeft || left["DEFAULT"],
							"seed %d, %s, %s: %s", seed, key, u.Part, u.Why)
					}
				}
			}
		})
	}
}
