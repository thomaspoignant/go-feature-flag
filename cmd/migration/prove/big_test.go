package prove_test

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/prove"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors"
)

type object = map[string]any

// bigFlag writes a native definition with one flag. Each rule accepts some identifiers, or some emails, that no other
// rule accepts.
func bigFlag(tb testing.TB, vendor string, rules, values int) []byte {
	tb.Helper()
	return bigProject(tb, vendor, 1, rules, values)
}

// bigProject is bigFlag with several flags, "flag" and then "flag-1", "flag-2".
func bigProject(tb testing.TB, vendor string, flags, rules, values int) []byte {
	tb.Helper()
	lists, names := make([][]object, flags), make([]string, flags)
	for f := range flags {
		if names[f] = "flag"; f > 0 {
			names[f] = fmt.Sprintf("flag-%d", f)
		}
		for i := range rules {
			wanted := make([]string, values)
			for j := range wanted {
				wanted[j] = fmt.Sprintf("user-%d-%d", f*rules+i, j)
				if i%2 != 0 {
					wanted[j] += "@example.com"
				}
			}
			lists[f] = append(lists[f], bigRule(tb, vendor, fmt.Sprintf("r%d", f*rules+i), i, wanted))
		}
	}
	return bigDocument(tb, vendor, names, lists)
}

// bigRule gives the rule number i of a flag. In Flagsmith it is a segment.
func bigRule(tb testing.TB, vendor, name string, i int, wanted []string) object {
	tb.Helper()
	id := i%2 == 0
	or := func(name string) string {
		if id {
			return name
		}
		return "email"
	}
	switch vendor {
	case "configcat":
		return object{
			"c": []object{{"u": object{"a": map[bool]string{true: "Identifier", false: "Email"}[id], "c": 0, "l": wanted}}},
			"s": object{"i": "on", "v": object{"b": true}},
		}
	case "flagsmith":
		conditions := make([]object, len(wanted))
		for j, v := range wanted {
			conditions[j] = object{"operator": "EQUAL", "property_": or("id"), "value": v}
		}
		return object{"name": name, "rules": []object{{"type": "ALL", "conditions": []object{}, "rules": []object{
			{"type": "ANY", "rules": []object{}, "conditions": conditions},
		}}}}
	case "flipt":
		data, err := json.Marshal(wanted)
		require.NoError(tb, err)
		kind := "STRING_CONSTRAINT_COMPARISON_TYPE"
		if id {
			kind = "ENTITY_ID_CONSTRAINT_COMPARISON_TYPE"
		}
		return object{"key": name, "name": name, "matchType": "ALL_SEGMENT_MATCH_TYPE", "constraints": []object{{
			"id": name, "type": kind, "property": or("entity"), "operator": "isoneof", "value": string(data),
		}}}
	case "growthbook":
		return object{"id": name, "condition": object{or("id"): object{"$in": wanted}}, "force": i + 1}
	case "launchdarkly":
		return object{"id": name, "variation": 1, "clauses": []object{
			{"contextKind": "user", "attribute": or("key"), "op": "in", "values": wanted},
		}}
	case "statsig":
		condition := object{"type": "user_field", "field": "email", "operator": "any", "targetValue": wanted}
		if id {
			condition = object{"type": "unit_id", "field": nil, "operator": "any", "targetValue": wanted}
		}
		return statsigRule(name, condition)
	}
	return object{"name": "default", "parameters": object{}, "constraints": []object{
		{"contextName": or("userId"), "operator": "IN", "values": wanted},
	}}
}

func statsigRule(name string, conditions ...object) object {
	for _, c := range conditions {
		c["additionalValues"], c["idType"] = object{}, "userID"
	}
	return object{"id": name, "name": name, "salt": name, "passPercentage": 100, "returnValue": true, "idType": "userID",
		"conditions": conditions}
}

func bigDocument(tb testing.TB, vendor string, names []string, lists [][]object) []byte {
	tb.Helper()
	flags, byName, segments := make([]object, len(names)), object{}, []object{}
	for i, name := range names {
		flags[i] = bigDefinition(vendor, name, i, lists[i], &segments)
		byName[name] = flags[i]
	}
	var out object
	switch vendor {
	case "configcat":
		out = object{"p": object{"u": "https://example.com", "r": 0, "s": "salt"}, "f": byName}
	case "flagsmith":
		out = object{"id": 1, "name": "e", "api_key": "k", "identity_overrides": []object{}, "feature_states": flags,
			"project": object{"id": 1, "name": "p", "hide_disabled_flags": false, "segments": segments,
				"organisation": object{"id": 1, "name": "o", "feature_analytics": false, "stop_serving_flags": false,
					"persist_trait_data": true}}}
	case "flipt":
		out = object{"namespace": object{"key": "default"}, "flags": flags}
	case "growthbook":
		out = object{"features": byName}
	case "launchdarkly":
		out = object{"segments": object{}, "flags": byName}
	case "statsig":
		out = object{"has_updates": true, "time": 1798000000000, "dynamic_configs": []object{}, "layer_configs": []object{},
			"feature_gates": flags}
	case "unleash":
		out = object{"version": 2, "features": flags}
	}
	data, err := json.Marshal(out)
	require.NoError(tb, err)
	return data
}

func bigDefinition(vendor, name string, number int, list []object, segments *[]object) object {
	switch vendor {
	case "configcat":
		return object{"t": 0, "i": "off", "v": object{"b": false}, "r": list}
	case "flagsmith":
		for i, s := range list {
			id := len(*segments) + 1
			s["id"], s["feature_states"] = id, []object{flagsmithState(name, number, 1000+id, fmt.Sprint("value-", i))}
			*segments = append(*segments, s)
		}
		return flagsmithState(name, number, number+1, "value")
	case "flipt": // the first flag has shares, the next one has not
		if number%2 == 1 {
			for i, s := range list {
				list[i] = object{"type": "SEGMENT_ROLLOUT_TYPE", "rank": i + 1, "segment": object{
					"value": true, "segmentOperator": "OR_SEGMENT_OPERATOR", "segments": []object{s}}}
			}
			return object{"key": name, "name": name, "enabled": false, "type": "BOOLEAN_FLAG_TYPE", "rules": []object{},
				"rollouts": list}
		}
		for i, s := range list {
			list[i] = object{"id": s["key"], "rank": i + 1, "segmentOperator": "OR_SEGMENT_OPERATOR", "segments": []object{s},
				"distributions": []object{{"variantKey": "on", "variantAttachment": "", "rollout": 100}}}
		}
		return object{"key": name, "name": name, "enabled": true, "type": "VARIANT_FLAG_TYPE", "rules": list,
			"rollouts": []object{}}
	case "growthbook":
		return object{"defaultValue": 0, "rules": list}
	case "launchdarkly":
		return object{"key": name, "version": 1, "on": true, "salt": "s", "offVariation": 0,
			"variations": []bool{false, true}, "rules": list, "fallthrough": object{"variation": 0}}
	case "statsig":
		return object{"name": name, "type": "feature_gate", "salt": "s", "enabled": true, "defaultValue": false,
			"idType": "userID", "entity": "feature_gate", "rules": list}
	}
	return object{"name": name, "type": "release", "enabled": true, "strategies": list}
}

func flagsmithState(name string, number, id int, value string) object {
	return object{"django_id": id, "enabled": true, "feature_state_value": value,
		"feature":                           object{"id": number + 1, "name": name, "type": "STANDARD"},
		"multivariate_feature_state_values": []object{}}
}

// required writes flags that each need the next ones: one makes a chain, two make a diamond, where the work doubles at
// each level when nothing is remembered.
func required(tb testing.TB, vendor string, flags, next int) []byte {
	tb.Helper()
	names, lists := make([]string, flags), make([][]object, flags)
	needs := make([][]string, flags)
	for i := range flags {
		names[i] = fmt.Sprintf("flag-%03d", i)
		for j := i + 1; j < flags && j <= i+next; j++ {
			needs[i] = append(needs[i], fmt.Sprintf("flag-%03d", j))
		}
	}
	for i := range names {
		var list []object
		for _, need := range needs[i] {
			switch vendor {
			case "configcat":
				list = append(list, object{"p": object{"f": need, "c": 0, "v": object{"b": true}}})
			case "growthbook":
				list = append(list, object{"id": need, "condition": object{"value": 1}})
			case "statsig":
				list = append(list, object{"type": "pass_gate", "targetValue": need, "operator": nil, "field": nil})
			}
		}
		switch vendor {
		case "configcat":
			lists[i] = []object{{"c": list, "s": object{"i": "on", "v": object{"b": true}}}}
			if list == nil {
				lists[i] = []object{bigRule(tb, vendor, "r", 1, []string{"a@example.com"})}
			}
		case "growthbook":
			lists[i] = []object{{"id": "r", "parentConditions": list, "force": 1}}
		case "statsig":
			lists[i] = []object{statsigRule("r", list...)}
			if list == nil {
				lists[i] = []object{statsigRule("r", object{"type": "public", "targetValue": nil, "operator": nil, "field": nil})}
			}
		}
	}
	if vendor != "launchdarkly" {
		return bigDocument(tb, vendor, names, lists)
	}
	flagsByName := object{}
	for i, name := range names {
		def := bigDefinition(vendor, name, i, []object{}, nil)
		list := []object{}
		for _, need := range needs[i] {
			list = append(list, object{"key": need, "variation": 1})
		}
		def["prerequisites"], def["fallthrough"] = list, object{"variation": 1}
		flagsByName[name] = def
	}
	data, err := json.Marshal(object{"segments": object{}, "flags": flagsByName})
	require.NoError(tb, err)
	return data
}

// nestedSegments writes a flag of LaunchDarkly with segments that each need the next two.
func nestedSegments(tb testing.TB, count int) []byte {
	tb.Helper()
	segments := object{}
	for i := range count {
		clauses := []object{}
		for j := i + 1; j < count && j <= i+2; j++ {
			clauses = append(clauses, object{"contextKind": "user", "attribute": "", "op": "segmentMatch",
				"values": []string{fmt.Sprintf("s%d", j)}})
		}
		if len(clauses) == 0 {
			clauses = append(clauses, object{"contextKind": "user", "attribute": "key", "op": "in", "values": []string{"nobody"},
				"negate": true})
		}
		key := fmt.Sprintf("s%d", i)
		segments[key] = object{"key": key, "version": 1, "salt": "s", "included": []string{}, "excluded": []string{},
			"rules": []object{{"id": "r", "clauses": clauses}}}
	}
	flag := bigDefinition("launchdarkly", "flag", 0, []object{{"id": "r", "variation": 1, "clauses": []object{
		{"contextKind": "user", "attribute": "", "op": "segmentMatch", "values": []string{"s0"}},
	}}}, nil)
	data, err := json.Marshal(object{"segments": segments, "flags": object{"flag": flag}})
	require.NoError(tb, err)
	return data
}

// theFlag is the only flag of a report.
func theFlag(r *prove.Report) *prove.FlagReport {
	for _, fr := range r.Flags {
		return fr
	}
	return nil
}

// A flag with thousands of rules, or with long lists, must not take forever. This counts the work instead of the time,
// which depends on the machine.
func TestBigFlags(t *testing.T) {
	const users = 40
	work := func(t *testing.T, vendor string, raw []byte) int64 {
		t.Helper()
		report := run(t, vendor, prove.Options{Raw: raw, Random: users, Aim: -1, Workers: 1})
		require.True(t, report.Exact())
		for _, u := range theFlag(report).Unreached {
			require.NotEqual(t, prove.NotSearched, u.Why, u.Part)
			require.False(t, u.Certain, "%s: %s", u.Part, u.Why)
		}
		reasons, _ := prove.Work(report)
		return reasons
	}
	for _, vendor := range vendors.Names() {
		t.Run(vendor, func(t *testing.T) {
			few, many := work(t, vendor, bigFlag(t, vendor, 300, 1)), work(t, vendor, bigFlag(t, vendor, 1200, 1))
			t.Logf("300 rules %d, 1200 rules %d", few, many)
			assert.Positive(t, few)
			assert.Less(t, many, 20*few, "four times more rules are sixteen times more work, each one looks at the others")
			assert.Less(t, many, int64(20_000_000))

			short, long := work(t, vendor, bigFlag(t, vendor, 20, 100)), work(t, vendor, bigFlag(t, vendor, 20, 1000))
			t.Logf("lists of 100 values %d, of 1000 values %d", short, long)
			assert.Less(t, long, 15*short, "ten times more values are ten times more work")

			project := func(flags int) (reasons, aim int64) {
				report := run(t, vendor, prove.Options{Raw: bigProject(t, vendor, flags, 5, 1), Random: users, Workers: 1})
				require.True(t, report.Exact())
				return prove.Work(report)
			}
			fewReasons, fewAim := project(50)
			manyReasons, manyAim := project(200)
			t.Logf("50 flags %d and %d, 200 flags %d and %d", fewReasons, fewAim, manyReasons, manyAim)
			assert.Less(t, manyReasons, 6*fewReasons+50_000, "four times more flags are four times more work")
			assert.LessOrEqual(t, manyAim, max(200_000, 6*fewAim))

			raw := bigFlag(t, vendor, 300, 1)
			_, aim := prove.Work(run(t, vendor, prove.Options{Raw: raw, Random: users, Workers: 1}))
			assert.LessOrEqual(t, aim, int64(200_000), "the search of aimed users has a limit")

			report := run(t, vendor, prove.Options{Raw: raw, Random: users, Workers: 1, OnlyDifferences: true})
			assert.True(t, report.Exact())
			reasons, aim := prove.Work(report)
			assert.Zero(t, reasons+aim, "the check command prints no reason")
			assert.Empty(t, theFlag(report).Unreached)
		})
	}
}

// The reasons stop at a limit, and say so. The limit is not a clock: the report is always the same.
func TestReasonsHaveALimit(t *testing.T) {
	defer prove.SetReasonWork(prove.SetReasonWork(20_000))
	raw := bigFlag(t, "launchdarkly", 300, 1)
	opts := prove.Options{Raw: raw, Random: 40, Aim: -1}
	report := run(t, "launchdarkly", opts)
	stopped := 0
	for _, u := range report.Flags["flag"].Unreached {
		assert.False(t, u.Certain, u.Part)
		if u.Why == prove.NotSearched {
			stopped++
		}
	}
	assert.Positive(t, stopped)
	assert.Equal(t, report.Flags, run(t, "launchdarkly", opts).Flags)
}

func BenchmarkRules(b *testing.B) {
	for _, vendor := range vendors.Names() {
		v, err := vendors.Get(vendor)
		require.NoError(b, err)
		ref, err := prove.Get(vendor)
		require.NoError(b, err)
		for _, rules := range []int{1000, 3000} {
			raw := bigFlag(b, vendor, rules, 1)
			for name, only := range map[string]bool{"check": true, "prove": false} {
				b.Run(fmt.Sprintf("%s/%s/%d", vendor, name, rules), func(b *testing.B) {
					for b.Loop() {
						if _, err := prove.Run(v, ref, prove.Options{Raw: raw, Random: 100, OnlyDifferences: only}); err != nil {
							b.Fatal(err)
						}
					}
				})
			}
		}
	}
}
