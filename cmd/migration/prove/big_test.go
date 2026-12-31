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
	list := make([]object, 0, rules)
	flagsmithSegments := []object{}
	for i := range rules {
		id, attribute, domain := i%2 == 0, "email", "@example.com"
		if id {
			attribute, domain = "", ""
		}
		wanted := make([]string, values)
		for j := range wanted {
			wanted[j] = fmt.Sprintf("user-%d-%d%s", i, j, domain)
		}
		or := func(name string) string {
			if id {
				return name
			}
			return attribute
		}
		name := fmt.Sprintf("r%d", i)
		switch vendor {
		case "configcat":
			list = append(list, object{
				"c": []object{{"u": object{"a": map[bool]string{true: "Identifier", false: "Email"}[id], "c": 0, "l": wanted}}},
				"s": object{"i": "on", "v": object{"b": true}},
			})
		case "flagsmith":
			conditions := make([]object, len(wanted))
			for j, v := range wanted {
				conditions[j] = object{"operator": "EQUAL", "property_": or("id"), "value": v}
			}
			flagsmithSegments = append(flagsmithSegments, object{
				"id": i + 1, "name": name, "feature_states": []object{flagsmithState(i+2, fmt.Sprint("value-", i))},
				"rules": []object{{"type": "ALL", "conditions": []object{}, "rules": []object{
					{"type": "ANY", "rules": []object{}, "conditions": conditions},
				}}},
			})
		case "flipt":
			data, err := json.Marshal(wanted)
			require.NoError(tb, err)
			kind := "STRING_CONSTRAINT_COMPARISON_TYPE"
			if id {
				kind = "ENTITY_ID_CONSTRAINT_COMPARISON_TYPE"
			}
			list = append(list, object{"type": "SEGMENT_ROLLOUT_TYPE", "rank": i + 1, "segment": object{
				"value": true, "segmentOperator": "OR_SEGMENT_OPERATOR", "segments": []object{{
					"key": name, "name": name, "matchType": "ALL_SEGMENT_MATCH_TYPE", "constraints": []object{{
						"id": name, "type": kind, "property": or("entity"), "operator": "isoneof", "value": string(data),
					}},
				}},
			}})
		case "growthbook":
			list = append(list, object{"id": name, "condition": object{or("id"): object{"$in": wanted}}, "force": i + 1})
		case "launchdarkly":
			list = append(list, object{"id": name, "variation": 1, "clauses": []object{
				{"contextKind": "user", "attribute": or("key"), "op": "in", "values": wanted},
			}})
		case "statsig":
			condition := object{"type": "user_field", "field": attribute, "operator": "any", "targetValue": wanted}
			if id {
				condition = object{"type": "unit_id", "field": nil, "operator": "any", "targetValue": wanted}
			}
			condition["additionalValues"], condition["idType"] = object{}, "userID"
			list = append(list, object{"id": name, "name": name, "salt": name, "passPercentage": 100, "returnValue": true,
				"idType": "userID", "conditions": []object{condition}})
		case "unleash":
			list = append(list, object{"name": "default", "parameters": object{}, "constraints": []object{
				{"contextName": or("userId"), "operator": "IN", "values": wanted},
			}})
		}
	}
	var out object
	switch vendor {
	case "configcat":
		out = object{"p": object{"u": "https://example.com", "r": 0, "s": "salt"}, "f": object{
			"flag": object{"t": 0, "i": "off", "v": object{"b": false}, "r": list},
		}}
	case "flagsmith":
		out = object{"id": 1, "name": "e", "api_key": "k", "identity_overrides": []object{},
			"feature_states": []object{flagsmithState(1, "value")}, "project": object{
				"id": 1, "name": "p", "hide_disabled_flags": false, "segments": flagsmithSegments,
				"organisation": object{"id": 1, "name": "o", "feature_analytics": false, "stop_serving_flags": false,
					"persist_trait_data": true},
			}}
	case "flipt":
		out = object{"namespace": object{"key": "default"}, "flags": []object{{
			"key": "flag", "name": "flag", "enabled": false, "type": "BOOLEAN_FLAG_TYPE", "rules": []object{}, "rollouts": list,
		}}}
	case "growthbook":
		out = object{"features": object{"flag": object{"defaultValue": 0, "rules": list}}}
	case "launchdarkly":
		out = object{"segments": object{}, "flags": object{"flag": object{"key": "flag", "version": 1, "on": true,
			"salt": "s", "offVariation": 0, "variations": []bool{false, true}, "rules": list,
			"fallthrough": object{"variation": 0}}}}
	case "statsig":
		out = object{"has_updates": true, "time": 1798000000000, "dynamic_configs": []object{}, "layer_configs": []object{},
			"feature_gates": []object{{"name": "flag", "type": "feature_gate", "salt": "s", "enabled": true,
				"defaultValue": false, "idType": "userID", "entity": "feature_gate", "rules": list}}}
	case "unleash":
		out = object{"version": 2, "features": []object{
			{"name": "flag", "type": "release", "enabled": true, "strategies": list},
		}}
	}
	data, err := json.Marshal(out)
	require.NoError(tb, err)
	return data
}

func flagsmithState(id int, value string) object {
	return object{"django_id": id, "enabled": true, "feature_state_value": value,
		"feature":                           object{"id": 1, "name": "flag", "type": "STANDARD"},
		"multivariate_feature_state_values": []object{}}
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
