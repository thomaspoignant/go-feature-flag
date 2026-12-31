package statsig_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
	reference "github.com/thomaspoignant/go-feature-flag/cmd/migration/reference/statsig"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors/statsig"
)

// decode reads a document without losing the way numbers are written, and without what we do not send back.
func decode(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	d := decodeAll(t, raw)
	for _, k := range []string{"time", "id_list_contents", "hashed_sdk_key_used"} {
		delete(d, k)
	}
	return d
}

func decodeAll(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var d map[string]any
	require.NoError(t, dec.Decode(&d))
	return d
}

// inline puts the conditions of a /v2 document back in the rules: the keys of the table have no meaning.
func inline(t *testing.T, d map[string]any) map[string]any {
	t.Helper()
	table, _ := d["condition_map"].(map[string]any)
	delete(d, "condition_map")
	conditions := func(rules ...any) {
		for _, r := range rules {
			rule, _ := r.(map[string]any)
			keys, _ := rule["conditions"].([]any)
			for i, k := range keys {
				require.Contains(t, table, k)
				keys[i] = table[k.(string)]
			}
		}
	}
	overrides, _ := d["override_rules"].(map[string]any)
	for _, r := range overrides {
		conditions(r)
	}
	for _, group := range []string{"feature_gates", "dynamic_configs", "layer_configs"} {
		specs, _ := d[group].(map[string]any)
		for _, s := range specs {
			spec, _ := s.(map[string]any)
			rules, _ := spec["rules"].([]any)
			conditions(rules...)
		}
	}
	return d
}

// lastOnly keeps the last of the definitions with the same name, in the order of our document.
func lastOnly(d map[string]any) map[string]any {
	for _, group := range []string{"feature_gates", "dynamic_configs", "layer_configs"} {
		list, ok := d["feature_gates"].([]any)
		if !ok {
			continue
		}
		byName := map[string]any{}
		for _, s := range list {
			spec, _ := s.(map[string]any)
			byName[fmt.Sprint(spec["name"])] = s
		}
		d[group] = byName
	}
	return d
}

// TestSameDocument checks that the SDKs receive what Statsig sent, whatever is in it: missing, null, empty, unknown
// and mistyped fields. The original /v2 document is written without our code.
func TestSameDocument(t *testing.T) {
	ref := reference.Reference{}
	for kind, generate := range map[string]func(*rand.Rand, int) []byte{
		"usual": ref.UsualEnvironment, "random": ref.RandomEnvironment, "malformed": ref.MalformedEnvironment,
	} {
		t.Run(kind, func(t *testing.T) {
			for seed := range uint64(reference.Size("MIGRATION_ENVIRONMENTS", 40)) {
				raw := generate(rand.New(rand.NewPCG(seed, 5)), 20)
				v2, err := reference.OriginalV2(raw)
				require.NoError(t, err)
				url, _ := service(t, raw)
				got := get(t, url+"/v1/download_config_specs")
				require.Equal(t, lastOnly(decode(t, raw)), lastOnly(decode(t, got)), "/v1, seed %d", seed)
				got = get(t, url+"/v2/download_config_specs")
				require.Equal(t, inline(t, decode(t, v2)), inline(t, decode(t, got)), "/v2, seed %d", seed)

				// The document of /v2 can be imported too.
				withLists := decodeAll(t, v2)
				withLists["id_list_contents"] = decodeAll(t, raw)["id_list_contents"]
				again, err := json.Marshal(withLists)
				require.NoError(t, err)
				url, _ = service(t, again)
				got = get(t, url+"/v2/download_config_specs")
				want := inline(t, decode(t, v2))
				ours := inline(t, decode(t, got))
				for _, d := range []map[string]any{want, ours} {
					withoutNames(d)
					delete(d, "layers") // the core does not read it
				}
				require.Equal(t, want, ours, "/v2 from /v2, seed %d", seed)
			}
		})
	}
}

// withoutNames removes the names of the flags, which are also their keys.
func withoutNames(d map[string]any) {
	for _, group := range []string{"feature_gates", "dynamic_configs", "layer_configs"} {
		specs, _ := d[group].(map[string]any)
		for name, s := range specs {
			if spec, ok := s.(map[string]any); ok {
				delete(spec, "name")
			} else {
				delete(specs, name) // no SDK reads it, and the import says it
			}
		}
	}
}

// part finds the first gate, its first rule or its condition in the /v1 document.
func part(t *testing.T, raw []byte, where string) map[string]any {
	t.Helper()
	d := decode(t, raw)
	list, _ := d["feature_gates"].([]any)
	require.NotEmpty(t, list)
	spec, _ := list[0].(map[string]any)
	if where == "flag" {
		return spec
	}
	rules, _ := spec["rules"].([]any)
	require.NotEmpty(t, rules)
	rule, _ := rules[0].(map[string]any)
	if where == "rule" {
		return rule
	}
	conditions, _ := rule["conditions"].([]any)
	require.NotEmpty(t, conditions)
	condition, _ := conditions[0].(map[string]any)
	return condition
}

const absent = "(absent)"

// TestEditOriginal edits flags whose original text is kept. What is around the edit is then written in the usual way,
// the one that all the SDKs read alike, and the other parts stay as they were.
func TestEditOriginal(t *testing.T) {
	const email = `{"type":"user_field","field":"email","operator":"any","targetValue":["a"],"new":1.0}`
	document := func(enabled, more string) string {
		return `{"has_updates":true,"default_environment":"dev","overrides":{"g":[],"other":[]},"feature_gates":[{"name":"g",
			"type":"feature_gate","salt":"s","enabled":` + enabled + `,"idType":"userID","entity":"feature_gate",` + more + `,
			"rules":[{"name":"r","id":"r","passPercentage":100,"returnValue":false,"idType":null,"conditions":[` + email + `,
			{"type":"public","idType":null}]}]}]}`
	}
	tests := []struct {
		name, enabled, more string
		edit                func(f *flagfile.Flag)
		flag, rule, second  map[string]any // what must be in the document
	}{
		{
			"nothing", "true", `"defaultValue":true,"x":1.0`, func(*flagfile.Flag) {},
			map[string]any{"defaultValue": true, "x": json.Number("1.0")},
			map[string]any{"returnValue": false, "idType": nil, "salt": absent},
			map[string]any{"new": json.Number("1.0"), "idType": absent, "additionalValues": absent},
		},
		{
			"condition", "true", `"defaultValue":true`, func(f *flagfile.Flag) { f.Targeting[0].If.Values = []any{"b"} },
			map[string]any{"defaultValue": false}, map[string]any{"returnValue": true, "idType": "userID", "salt": "r"},
			map[string]any{"targetValue": []any{"b"}, "idType": "userID"},
		},
		{
			"unknown field", "true", `"defaultValue":false`, func(f *flagfile.Flag) {
				f.Targeting[0].If.Extra["fields"] = map[string]any{"new": "edited"}
			},
			map[string]any{"defaultValue": false}, map[string]any{"idType": "userID"}, map[string]any{"new": "edited"},
		},
		{
			"percentage", "true", `"defaultValue":false`,
			func(f *flagfile.Flag) { f.Targeting[0].Split.Buckets[0].Weight = 5 },
			map[string]any{"defaultValue": false},
			map[string]any{"passPercentage": json.Number("5"), "idType": "userID", "salt": "r"},
			map[string]any{"idType": absent},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			file, _, err := statsig.Vendor{}.Import([]byte(document(tt.enabled, tt.more)))
			require.NoError(t, err)
			data, err := file.Marshal("yaml")
			require.NoError(t, err)
			file, err = flagfile.Parse(data)
			require.NoError(t, err)
			tt.edit(file.Flags["gate:g"])
			raw, err := statsig.Vendor{}.Render(file)
			require.NoError(t, err)
			for where, want := range map[string]map[string]any{"flag": tt.flag, "rule": tt.rule, "condition": tt.second} {
				got := part(t, raw, where)
				for k, v := range want {
					if v == absent {
						assert.NotContains(t, got, k, where)
						continue
					}
					assert.Contains(t, got, k, where)
					assert.Equal(t, v, got[k], "%s %s", where, k)
				}
			}
			assert.Equal(t, "dev", decode(t, raw)["default_environment"])
		})
	}

	// Only the shared core sees the autotune, which must not replace a config that is switched off.
	t.Run("hidden autotune", func(t *testing.T) {
		file, _, err := statsig.Vendor{}.Import([]byte(`{"has_updates":true,"dynamic_configs":[{"name":"a",
			"type":"dynamic_config","enabled":true,"defaultValue":{}}],"cmab_configs":{"a":{"enabled":true}}}`))
		require.NoError(t, err)
		assert.Contains(t, decode(t, get(t, serveFile(t, file)+"/v2/download_config_specs"))["cmab_configs"], "a")
		file.Flags["config:a"].Disable = true
		autotunes, _ := decode(t, get(t, serveFile(t, file)+"/v2/download_config_specs"))["cmab_configs"].(map[string]any)
		assert.NotContains(t, autotunes, "a")
	})

	t.Run("null flag", func(t *testing.T) {
		file, _, err := statsig.Vendor{}.Import([]byte(`{"has_updates":true,"feature_gates":[null],"dynamic_configs":[{}]}`))
		require.NoError(t, err)
		d := decode(t, get(t, serveFile(t, file)+"/v2/download_config_specs"))
		assert.Equal(t, map[string]any{"": nil}, d["feature_gates"])
	})

	// The rules of the overrides are outside the flags, with their conditions in the same table.
	t.Run("override rules", func(t *testing.T) {
		const condition = `{"type":"user_field","field":"email","operator":"any","targetValue":["a"],"idType":"userID"}`
		const doc = `{"has_updates":true,"override_rules":{"r":{"name":"r","conditions":[%s]},"none":{"name":"x"}}%s}`
		for name, raw := range map[string]string{
			"v1": fmt.Sprintf(doc, condition, ""),
			"v2": fmt.Sprintf(doc, `"k"`, `,"condition_map":{"k":`+condition+`}`),
		} {
			file, _, err := statsig.Vendor{}.Import([]byte(raw))
			require.NoError(t, err, name)
			d := decode(t, get(t, serveFile(t, file)+"/v2/download_config_specs"))
			table := d["condition_map"].(map[string]any)
			rules := d["override_rules"].(map[string]any)
			key := rules["r"].(map[string]any)["conditions"].([]any)[0].(string)
			require.Contains(t, table, key, name)
			assert.JSONEq(t, condition, toJSON(t, table[key]), name)
			assert.Equal(t, map[string]any{"name": "x"}, rules["none"], name)
		}
	})

	// The shared core evaluates the rules of a disabled flag: it must receive them from Statsig, and only then.
	t.Run("disabled", func(t *testing.T) {
		for _, tt := range []struct {
			name    string
			enabled string
			edit    func(*flagfile.Flag)
			off     bool
			on      bool // in the document
		}{
			{"in Statsig", "false", func(*flagfile.Flag) {}, false, false},
			{"in the file", "true", func(f *flagfile.Flag) { f.Disable = true }, true, false},
			{"on for everybody", "true", func(f *flagfile.Flag) {
				f.Disable, f.OffVariation = true, flagfile.Ptr("on")
			}, true, true},
			{"in both", "false", func(f *flagfile.Flag) { f.Disable = true }, true, false},
			{"in both and edited", "false", func(f *flagfile.Flag) {
				f.Disable = true
				f.Targeting[0].If.All = nil
			}, true, false},
			{"no more in Statsig", "false", func(f *flagfile.Flag) { delete(f.Extra, "disabledInStatsig") }, false, true},
		} {
			file, _, err := statsig.Vendor{}.Import([]byte(document(tt.enabled, `"defaultValue":true`)))
			require.NoError(t, err)
			assert.False(t, file.Flags["gate:g"].Disable)
			tt.edit(file.Flags["gate:g"])
			url := serveFile(t, file)
			d := decode(t, get(t, url+"/v2/download_config_specs"))
			spec := d["feature_gates"].(map[string]any)["g"].(map[string]any)
			assert.Equal(t, tt.on, spec["enabled"], tt.name)
			assert.Equal(t, tt.off && !tt.on, len(spec["rules"].([]any)) == 0, tt.name)
			assert.Equal(t, tt.name == "in Statsig", spec["defaultValue"], tt.name)
			overrides := d["overrides"].(map[string]any)
			_, overridden := overrides["g"]
			assert.Equal(t, !tt.off, overridden, tt.name)
			assert.Contains(t, overrides, "other", tt.name)
		}

		file, _, err := statsig.Vendor{}.Import([]byte(document("false", `"defaultValue":true`)))
		require.NoError(t, err)
		file.Flags["gate:g"].Targeting[0].Split.Buckets[0].Weight = 5
		_, err = statsig.Vendor{}.Render(file)
		require.ErrorContains(t, err, "remove the extra field")
	})
}

func toJSON(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	require.NoError(t, err)
	return string(raw)
}
