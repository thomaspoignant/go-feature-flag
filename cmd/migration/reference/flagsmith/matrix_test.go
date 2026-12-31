package flagsmith_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
	reference "github.com/thomaspoignant/go-feature-flag/cmd/migration/reference/flagsmith"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors/flagsmith"
)

// TestEveryPair compares every operator with every pair of values: random users rarely meet the rare ones.
func TestEveryPair(t *testing.T) {
	versions := []any{
		"1.2.3", "1.2.4", "1.2.3-alpha", "1.2.3-alpha.1", "1.2.3-alpha.beta", "1.2.3-1", "1.2.3-alpha.1.0", "1.2.3+build",
		"1.2",
		"01.2.3", "v1.2.3", "1.2.3-01", "1.10.0", "1.2.3-rc.10", "1.2.3-rc.9", "18446744073709551616.0.0", " 1.2.3",
		"1.2.3-", "1.2.3\u0085", "1.2.3\n",
	}
	others := []any{
		"", "pro", "Pro", "true", "false", "True", "False", "TRUE", "t", "f", "0", "1", "-1", "5", "5.0", "5.5", "05",
		"007", "-0", "+5",
		"1e3", "1_000", "1000", "_1", "1__0", " 42", "42 ", "42", "42.50", "inf", "-inf", "Infinity", "nan", "NaN", "0x10",
		".5", "5.",
		"12345678901234567890", "9223372036854775807", "9223372036854775808", "10000000000000000", "1e16", "1e+16", "0.1",
		"0.00001",
		"1e-05", "None", "FR", "été", "é", "a,b", "\n", "pro\n", "١٢",
		"5\u0085", "\u00855", "true\u0085", "pro\u0085", "\u0085", "5\u001f", "5\u00a0", "5\u2028", "5\u200b",
		"5\ufeff", "5\u3000",
	}
	//nolint:prealloc // a test
	typed := []any{
		true, false, nil, 0.0, 1.0, -1.0, 5.0, 5.5, 7.0, 42.0, 42.5, 1000.0, 0.1, 1e-5, 1e15, 1e16, 1e17, 1e21, 1.5e300,
		9007199254740992.0,
		json.Number("5.0"), json.Number("1e16"), json.Number("1e15"), json.Number("1e22"), json.Number("0.0001"),
		json.Number("0.00001"), json.Number("12345678901234567890"), json.Number("-0.0"), json.Number("1000.0"),
	}
	type cond struct{ operator, value string }
	var conditions []cond //nolint:prealloc // a test
	compared := []string{"EQUAL", "NOT_EQUAL", "GREATER_THAN", "GREATER_THAN_INCLUSIVE", "LESS_THAN",
		"LESS_THAN_INCLUSIVE"}
	for _, op := range append(compared, "CONTAINS", "NOT_CONTAINS", "IN") {
		for _, v := range others {
			conditions = append(conditions, cond{op, v.(string)})
		}
		for _, v := range versions {
			conditions = append(conditions, cond{op, v.(string) + ":semver"})
		}
	}
	for _, v := range []string{
		`["5"]`, `[5]`, `[5.0]`, `[true]`, `["a,b","é"]`, `[null]`, `null`, `[]`, `["x"`, `{"a":1}`, "5,5.5,True,true",
		" 5", "1e+16,1e16", "[\"5\"]\u0085", `["5"]]`, `["5"]}`, `["5"] 5`, "[\"5\"]\n", `["pro\u0085"]`, "\u0085,pro\u0085",
		`["5","pro",]`, `[NaN]`, `[Infinity,-Infinity]`, `["5",5.50,1E2]`, `["a\"NaN",NaN]`, "[\"a\nb\"]", `[{"a":1},[2]]`,
	} {
		conditions = append(conditions, cond{"IN", v})
	}
	for _, v := range []string{"2|0", "2|1", "3|1", "-3|-1", "-3|1", "2.5|0.5", "0.1|0", "5", "x|1", "1|2|3", "1_0|5",
		" 2 | 1 ", "inf|5", "nan|1", "|",
		"2|1\u0085", "\u00852|1"} {
		conditions = append(conditions, cond{"MODULO", v})
	}
	for _, v := range []string{
		"5", "^5$", `\d+`, `^\d+$`, "[eE]", `\+`, "True", "true", `\.0$`, "o$", `^$`, "", ".", `\w+$`, "^10000", `(?i)pro`,
		"e-05", "0{5}", `\s$`, `^\S+$`, "^5.$", "5$", `pro\W$`, "\u0085$",
	} {
		conditions = append(conditions, cond{"REGEX", v})
	}
	for _, v := range []string{"0", "10", "33.3", "50", "75", "90", "100", "1e1", " 20 ", "x", "", "-1", "nan", "inf",
		"1_0", "50\u0085"} {
		conditions = append(conditions, cond{"PERCENTAGE_SPLIT", v})
	}
	conditions = append(conditions, cond{"IS_SET", ""}, cond{"IS_NOT_SET", ""})

	traits := append(append(typed, others...), versions...)
	pairs := 0
	const chunk = 100
	for start := 0; start < len(conditions); start += chunk {
		part := conditions[start:min(start+chunk, len(conditions))]
		var segments, states []any
		for i, c := range part {
			feature := map[string]any{"id": i + 1, "name": fmt.Sprintf("f%d", i), "type": "STANDARD"}
			state := func(value string) map[string]any {
				return map[string]any{"feature": feature, "enabled": true, "feature_state_value": value, "django_id": 1,
					"featurestate_uuid": "5091ec25-121d-42c4-8d07-e6ef592c449f", "multivariate_feature_state_values": []any{}}
			}
			states = append(states, state("no"))
			segments = append(segments, map[string]any{"id": i + 1, "name": "s", "feature_states": []any{state("yes")},
				"rules": []any{map[string]any{"type": "ALL", "rules": []any{}, "conditions": []any{
					map[string]any{"operator": c.operator, "property_": "x", "value": c.value},
				}}}})
		}
		raw, err := json.Marshal(map[string]any{"id": 1, "name": "e", "api_key": "k", "updated_at": "2024-01-01T00:00:00Z",
			"project": map[string]any{"id": 1, "name": "p", "hide_disabled_flags": false, "segments": segments,
				"organisation": map[string]any{"id": 1, "name": "o", "persist_trait_data": true}},
			"feature_states": states, "identity_overrides": []any{}})
		require.NoError(t, err)
		file, _, err := flagsmith.Vendor{}.Import(raw)
		require.NoError(t, err)
		ours, err := engine.New(file, flagsmith.Vendor{}.Dialect())
		require.NoError(t, err)
		theirs, err := reference.Reference{}.New(raw)
		require.NoError(t, err)
		for i, trait := range traits {
			ctx := map[string]any{"identifier": fmt.Sprint("u", i), "traits": map[string]any{"x": trait}}
			if n, ok := trait.(json.Number); ok && usesGo() {
				f, err := n.Float64() // what the Go SDK gets from an application
				require.NoError(t, err)
				ctx["traits"] = map[string]any{"x": f}
			}
			if usesGo() {
				ctx["engine"] = "go"
			}
			for j, c := range part {
				name := fmt.Sprintf("f%d", j)
				want := theirs.Evaluate(name, ctx)
				got := reference.Reference{}.Normalize(file, name, ours.Evaluate(name, ctx))
				pairs++
				if fmt.Sprint(want.Value) != fmt.Sprint(got.Value) {
					t.Errorf("%s %q with the trait %T %#v: want %v, got %v", c.operator, c.value, trait, trait, want, got.Value)
				}
			}
		}
		theirs.Close()
	}
	t.Logf("%d pairs", pairs)
}

// TestReadFlags compares the conditions reading another flag, for every type of value and every place it can come from.
// The Go SDK makes a text of the value of an identity override, also when the value is missing.
func TestReadFlags(t *testing.T) {
	values := []any{
		nil, "", "red", true, false, "true", 0, 5, "5", json.Number("5.0"), 12.5, -1, 1000000, 123456789, 1e21, 1e-7,
		json.Number("9007199254740993"), `{"a": 1}`, "null", "<nil>",
	}
	if !usesGo() { // 5.0 is served as 5, the import says it
		values = slices.DeleteFunc(values, func(v any) bool { return v == json.Number("5.0") })
	}
	type cond struct{ operator, value string }
	//nolint:prealloc // a test
	conditions := []cond{{"IS_SET", ""}, {"IS_NOT_SET", ""}, {"MODULO", "5|0"}, {"PERCENTAGE_SPLIT", "50"}}
	for _, op := range []string{"EQUAL", "NOT_EQUAL", "GREATER_THAN", "LESS_THAN_INCLUSIVE", "IN", "CONTAINS", "REGEX"} {
		for _, v := range []string{
			"", "red", "true", "True", "5", "5.0", "12.5", "1000000", "1e+06", "123456789", "1.23456789e+08", "1e+21",
			"9007199254740993", "9007199254740992", "9.007199254740992e+15", "null", "<nil>", "None",
		} {
			conditions = append(conditions, cond{op, v})
		}
	}
	state := func(id int, name string, value any) map[string]any {
		return map[string]any{
			"feature": map[string]any{"id": id, "name": name, "type": "STANDARD"}, "enabled": true,
			"feature_state_value": value, "django_id": id, "featurestate_uuid": "5091ec25-121d-42c4-8d07-e6ef592c449f",
			"multivariate_feature_state_values": []any{},
		}
	}
	condition := func(operator, property, value string) []any {
		return []any{map[string]any{"type": "ALL", "rules": []any{}, "conditions": []any{
			map[string]any{"operator": operator, "property_": property, "value": value},
		}}}
	}
	for i, value := range values {
		base, fromSegment, option := state(1, "read", value), state(1, "read", value), state(1, "read", "control")
		option["feature_segment"] = map[string]any{"priority": 0}
		option["multivariate_feature_state_values"] = []any{map[string]any{
			"id": 1, "mv_fs_value_uuid": "", "percentage_allocation": json.Number("100.0"),
			"multivariate_feature_option": map[string]any{"id": 1, "value": value},
		}}
		//nolint:prealloc // a test
		segments := []any{
			map[string]any{"id": 1, "name": "a", "feature_states": []any{fromSegment},
				"rules": condition("EQUAL", "$.identity.identifier", "in-segment")},
			map[string]any{"id": 2, "name": "b", "feature_states": []any{option},
				"rules": condition("EQUAL", "$.identity.identifier", "in-split")},
		}
		states := []any{base} //nolint:prealloc // a test
		for j, c := range conditions {
			for k, property := range []string{"$.flags['read'].value", "$.features['read'].value"} {
				id := 10 + 2*j + k
				states = append(states, state(id, fmt.Sprintf("%s %s %q", property, c.operator, c.value), "no"))
				segments = append(segments, map[string]any{
					"id": id, "name": "s", "rules": condition(c.operator, property, c.value),
					"feature_states": []any{state(id, fmt.Sprintf("%s %s %q", property, c.operator, c.value), "yes")},
				})
			}
		}
		raw, err := json.Marshal(map[string]any{
			"id": 1, "name": "e", "api_key": "k", "updated_at": "2024-01-01T00:00:00Z",
			"project": map[string]any{"id": 1, "name": "p", "hide_disabled_flags": false, "segments": segments,
				"organisation": map[string]any{"id": 1, "name": "o", "persist_trait_data": true}},
			"feature_states": states, "identity_overrides": []any{map[string]any{
				"identifier": "in-override", "environment_api_key": "k", "created_date": "2024-01-01T00:00:00Z",
				"identity_uuid": "5091ec25-121d-42c4-8d07-e6ef592c449f", "composite_key": "k_in-override",
				"identity_traits": []any{}, "identity_features": []any{state(1, "read", value)},
			}},
		})
		require.NoError(t, err)
		file, _, err := flagsmith.Vendor{}.Import(raw)
		require.NoError(t, err)
		ours, err := engine.New(file, flagsmith.Vendor{}.Dialect())
		require.NoError(t, err)
		theirs, err := reference.Reference{}.New(raw)
		require.NoError(t, err)
		for _, id := range []string{"other", "in-segment", "in-split", "in-override"} {
			ctx := map[string]any{"identifier": id, "traits": map[string]any{}}
			if usesGo() {
				ctx["engine"] = "go"
			}
			for name := range file.Flags {
				want := theirs.Evaluate(name, ctx)
				got := reference.Reference{}.Normalize(file, name, ours.Evaluate(name, ctx))
				if fmt.Sprint(flagfile.Rounded(want.Value)) != fmt.Sprint(flagfile.Rounded(got.Value)) {
					t.Errorf("value %d %#v, %s, user %s: want %v, got %v", i, value, name, id, want.Value, got.Value)
				}
			}
		}
		theirs.Close()
	}
}
