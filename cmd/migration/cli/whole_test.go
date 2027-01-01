package cli_test

import (
	"fmt"
	"maps"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/cli"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
)

// statsigValue has a config whose first rule needs a condition.
func statsigValue(condition object) string {
	condition["additionalValues"], condition["idType"] = object{}, "userID"
	return documentOf(object{"has_updates": true, "time": 1, "feature_gates": []any{}, "layer_configs": []any{},
		"dynamic_configs": []object{{
			"name": "config", "type": "dynamic_config", "salt": "s", "enabled": true, "defaultValue": object{"v": 0},
			"idType": "userID", "entity": "dynamic_config", "rules": []object{{
				"id": "r", "name": "r", "salt": "r", "passPercentage": 100, "returnValue": object{"v": 1}, "idType": "userID",
				"conditions": []object{condition},
			}},
		}}})
}

// flagsmithValue gives another value to a segment that only another environment has.
const flagsmithValue = `{"id": 1, "name": "production", "api_key": "key", "updated_at": "2026-12-01T10:00:00+00:00",
	"identity_overrides": [], "feature_states": [{"django_id": 1, "featurestate_uuid": "00000000-0000-4000-8000-000000000001",
		"feature": {"id": 1, "name": "flag", "type": "STANDARD"}, "enabled": true, "feature_state_value": "a",
		"feature_segment": null, "multivariate_feature_state_values": []}],
	"project": {"id": 1, "name": "p", "hide_disabled_flags": false, "organisation": {"id": 1, "name": "o",
		"feature_analytics": false, "stop_serving_flags": false, "persist_trait_data": true}, "server_key_only_feature_ids": [],
		"segments": [{"id": 7, "name": "staging", "feature_states": [{"django_id": 2,
			"featurestate_uuid": "00000000-0000-4000-8000-000000000002", "feature": {"id": 1, "name": "flag", "type": "STANDARD"},
			"enabled": true, "feature_state_value": "b", "feature_segment": {"priority": 0},
			"multivariate_feature_state_values": []}],
			"rules": [{"type": "ALL", "conditions": [], "rules": [{"type": "ANY", "rules": [], "conditions": [
				{"operator": "EQUAL", "property_": "$.environment.name", "value": "staging"}]}]}]}]}}`

const flipt = `{"namespace": {"key": "default"}, "flags": [{"key": "flag", "name": "flag", "description": "", "enabled": true,
	"type": "VARIANT_FLAG_TYPE", "rollouts": [], "rules": [{"id": "1", "rank": 1, "segmentOperator": "OR_SEGMENT_OPERATOR",
	"segments": [{"key": "s", "name": "s", "description": "", "matchType": "ALL_SEGMENT_MATCH_TYPE", "constraints": [
		{"id": "c", "type": "%s", "property": "plan", "operator": "eq", "value": "pro"}]}],
	"distributions": [{"id": "d", "ruleId": "1", "variantId": "v", "variantKey": "a", "variantAttachment": "{\"x\":1}",
		"rollout": 100}]}]}]}`

const growthBookFlag = `{"features": {"flag": {"defaultValue": "a", "rules": [{"condition": {"id": "alice"}, "force": "b"}]}}}`

const configCatFlag = `{"p": {"u": "https://cdn-global.configcat.com", "r": 0, "s": "salt"}, "f": {"flag": {"t": 1, "a": "Identifier",
	"v": {"s": "a"}, "i": "1", "r": [{"c": [{"u": {"a": "Identifier", "c": 0, "l": ["alice"]}}],
	"s": {"v": {"s": "b"}, "i": "2"}}]}}}`

// The file is the one that the import makes from the original, or the exit code is not 0: also for what no user can reach
// today, and for the settings.
func TestWholeFile(t *testing.T) {
	value := func(flag string, edit func(variations map[string]any)) func(f *flagfile.File) {
		return func(f *flagfile.File) { edit(f.Flags[flag].Variations) }
	}
	replaced := func(old, now any) func(variations map[string]any) {
		return func(variations map[string]any) {
			for name, v := range variations {
				if fmt.Sprint(v) == fmt.Sprint(old) {
					variations[name] = now
				}
			}
		}
	}
	rename := func(f *flagfile.File) {
		def := f.Flags["flag"]
		name := map[string]string{}
		for old := range maps.Clone(def.Variations) {
			name[old] = "new-" + old
			def.Variations["new-"+old] = def.Variations[old]
			delete(def.Variations, old)
		}
		for i, old := range def.VariationOrder {
			def.VariationOrder[i] = name[old]
		}
		for _, v := range def.Extra { // what is written by name
			if values, ok := v.(map[string]any); ok {
				for old := range maps.Clone(values) {
					if name[old] != "" {
						values[name[old]] = values[old]
						delete(values, old)
					}
				}
			}
		}
		rules := append([]*flagfile.Rule{}, def.DefaultRule)
		for i := range def.Targeting {
			rules = append(rules, &def.Targeting[i])
		}
		for _, r := range rules {
			if r == nil {
				continue
			}
			if r.Variation != nil {
				r.Variation = flagfile.Ptr(name[*r.Variation])
			}
			if r.Split != nil {
				for i := range r.Split.Buckets {
					r.Split.Buckets[i].Variation = name[r.Split.Buckets[i].Variation]
				}
			}
		}
		if def.OffVariation != nil {
			def.OffVariation = flagfile.Ptr(name[*def.OffVariation])
		}
	}
	after2099 := statsigValue(object{"type": "current_time", "field": nil, "operator": "after", "targetValue": 4102444800000})
	unknown, known := fmt.Sprintf(flipt, "NEW_CONSTRAINT_COMPARISON_TYPE"), fmt.Sprintf(flipt, "STRING_CONSTRAINT_COMPARISON_TYPE")
	off := strings.Replace(unleashProject(oneUser, ordinaryUnleash), `"enabled": true`, `"enabled": false`, 1)
	oneVariant := func(weight int) string { // the only variant of a random rollout: its users are not compared
		return documentOf(object{"version": 2, "segments": []any{}, "features": []object{
			{"name": "flag", "enabled": true, "variants": []object{{"name": "v0", "weight": weight, "weightType": "variable",
				"stickiness": "default", "payload": object{"type": "string", "value": "x"}}},
				"strategies": []object{{"name": "flexibleRollout",
					"parameters": object{"rollout": "50", "stickiness": "random", "groupId": "g"}}}},
			{"name": "ordinary", "enabled": true, "strategies": []object{{"name": "default"}}},
		}})
	}
	weight := func(w float64) func(f *flagfile.File) {
		return func(f *flagfile.File) {
			found := 0
			for i := range f.Flags["flag"].Targeting {
				if split := f.Flags["flag"].Targeting[i].Split; split != nil {
					for j := range split.Buckets {
						split.Buckets[j].Weight, found = w, found+1
					}
				}
			}
			if d := f.Flags["flag"].DefaultRule; d != nil && d.Split != nil {
				for j := range d.Split.Buckets {
					d.Split.Buckets[j].Weight, found = w, found+1
				}
			}
			require.Equal(t, 1, found)
		}
	}
	tests := []struct {
		name, vendor, document string
		edit                   func(f *flagfile.File) // nil for the file of the import
		want                   int
		contains               string
	}{
		{"statsig, after 2099", "statsig", after2099, value("config:config", replaced(map[string]any{"v": 1}, object{"v": 9})),
			2, `the flag "config:config"`},
		{"statsig, unedited", "statsig", after2099, nil, 0, ""},
		{"flagsmith, another environment", "flagsmith", flagsmithValue, func(f *flagfile.File) {
			for _, v := range f.Flags["flag"].Variations {
				if state, _ := v.(map[string]any); state["value"] == "b" {
					state["value"] = "c"
				}
			}
		}, 2, `the flag "flag"`},
		{"flagsmith, unedited", "flagsmith", flagsmithValue, nil, 0, ""},
		{"flipt, attachment", "flipt", unknown, func(f *flagfile.File) {
			attachments, _ := f.Flags["flag"].Extra["attachments"].(map[string]any)
			require.Contains(t, attachments, "a")
			attachments["a"] = `{"x":2}`
		}, 2, `the flag "flag"`},
		{"flipt, unedited", "flipt", unknown, nil, 0, ""},
		{"unleash, rule of a flag that is off", "unleash", off, func(f *flagfile.File) {
			f.Flags["flag"].Targeting = nil
		}, 2, `the flag "flag"`},
		{"unleash, what a flag serves once it is off", "unleash", unleashProject(oneUser, ordinaryUnleash), func(f *flagfile.File) {
			f.Flags["flag"].OffVariation = flagfile.Ptr("enabled")
		}, 2, `the flag "flag"`},
		{"unleash, weight of the only variant", "unleash", oneVariant(1000), weight(0), 2, `the flag "flag"`},
		{"unleash, weight of the only variant, from 0", "unleash", oneVariant(0), weight(1000), 2, `the flag "flag"`},
		{"unleash, another weight for the only variant", "unleash", oneVariant(1000), weight(500), 0, ""},
		{"unleash, only variant without weight, unedited", "unleash", oneVariant(0), nil, 0, ""},
		{"unleash, default project written", "unleash", off, func(f *flagfile.File) {
			f.Flags["flag"].Metadata = map[string]any{"project": "default"}
		}, 0, ""},
		{"unleash, flag that is off, unedited", "unleash", off, nil, 0, ""},
		{"configcat, new names", "configcat", configCatFlag, rename, 0, ""},
		{"flagsmith, new names", "flagsmith", flagsmithValue, rename, 0, ""},
		{"flipt, new names", "flipt", known, rename, 0, ""},
		{"growthbook, new names", "growthbook", growthBookFlag, rename, 0, ""},
		{"new flag", "growthbook", growthBookFlag, func(f *flagfile.File) {
			f.Flags["new"] = f.Flags["flag"]
		}, 1, "the flag \"new\"\n    it is not in the original"},
		{"new segment", "growthbook", growthBookFlag, func(f *flagfile.File) {
			f.Segments = map[string]*flagfile.Segment{"s": {}}
		}, 2, `the segment "s"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			original, file := imported(t, tt.vendor, tt.document, tt.edit)
			out, err := run(t, "prove", "--original", original, "--file", file, "--random", "300")
			assert.Equal(t, tt.want, cli.ExitCode(err), "%s %v", out, err)
			const same = "Every flag, segment and setting is as the import makes it from the original."
			if tt.want == 0 {
				assert.Contains(t, out, same)
				return
			}
			assert.Contains(t, out, tt.contains)
			assert.Contains(t, out, "migration import "+tt.vendor+" --input")
			assert.NotContains(t, out, "Every ")
			if tt.want == 2 {
				assert.Contains(t, out, "No compared user shows a difference, but this is not as the import makes it")
			}
			_, err = run(t, "check", file)
			assert.NoError(t, err, "an edit is wanted")
		})
	}
}

// The examples are as the import makes them, with any seed.
func TestUneditedExamples(t *testing.T) {
	for _, vendor := range []string{"configcat", "flagsmith", "flipt", "growthbook", "launchdarkly", "statsig", "unleash"} {
		t.Run(vendor, func(t *testing.T) {
			document, err := os.ReadFile("../examples/" + vendor + "/production.original.json")
			require.NoError(t, err)
			original, file := imported(t, vendor, string(document), nil)
			for _, seed := range []string{"1", "2", "3"} {
				out, err := run(t, "prove", "--original", original, "--file", file, "--random", "300", "--seed", seed)
				assert.NoError(t, err, out)
			}
		})
	}
}
