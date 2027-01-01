package cli_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/cli"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
)

// imported writes a project, imports it, and edits the file.
func imported(t *testing.T, vendor, document string, edit func(f *flagfile.File)) (original, file string) {
	t.Helper()
	dir := t.TempDir()
	raw := filepath.Join(dir, "project.json")
	require.NoError(t, os.WriteFile(raw, []byte(document), 0o600))
	_, err := run(t, "import", vendor, "--input", raw, "--out", dir)
	require.NoError(t, err)
	file = filepath.Join(dir, "project.yaml")
	if edit != nil {
		f, err := flagfile.Load(file)
		require.NoError(t, err)
		edit(f)
		require.NoError(t, f.Save(file))
	}
	return filepath.Join(dir, "project.original.json"), file
}

const twoConditions = `{"name": "flexibleRollout", "parameters": {"rollout": "50", "stickiness": "random", "groupId": "g"},
	"constraints": [{"contextName": "plan", "operator": "IN", "values": ["1", "2"]},
		{"contextName": "age", "operator": "NUM_GT", "value": "18"}]}`

// An edit that gives the same answers is not an alarm for a flag that is drawn at random. What the SDKs would not receive
// is one.
func TestHarmlessEdits(t *testing.T) {
	flag := func(edit func(def *flagfile.Flag)) func(f *flagfile.File) {
		return func(f *flagfile.File) { edit(f.Flags["flag"]) }
	}
	auto := func(edit func(def *flagfile.Flag)) func(f *flagfile.File) {
		return func(f *flagfile.File) { edit(f.Flags["autotune:flag"]) }
	}
	two := unleashProject(twoConditions, ordinaryUnleash)
	chance := unleashProject(byChance, ordinaryUnleash)
	variants := unleashProject(randomVariants, ordinaryUnleash)
	tests := []struct {
		name, vendor, document string
		edit                   func(f *flagfile.File)
		check, prove           int
	}{
		{"conditions in another order", "unleash", two, flag(func(def *flagfile.Flag) {
			all := def.Targeting[0].If.All
			all[0], all[1], all[2] = all[2], all[0], all[1]
		}), 0, 0},
		{"conditions in two levels", "unleash", two, flag(func(def *flagfile.Flag) {
			c := def.Targeting[0].If
			c.All = []flagfile.Condition{c.All[2], {All: c.All[:2]}}
		}), 0, 0},
		{"values written as numbers", "unleash", two, flag(func(def *flagfile.Flag) {
			all := def.Targeting[0].If.All
			all[0].Values, all[1].Values = []any{2.0, 1.0}, []any{18.0}
		}), 0, 0},
		{"another value", "unleash", two, flag(func(def *flagfile.Flag) {
			def.Targeting[0].If.All[0].Values = []any{1.0, 3.0}
		}), 0, 1},
		{"no kind", "unleash", chance, flag(func(def *flagfile.Flag) { def.Targeting[0].Kind = "" }), 0, 0},
		{"new rule without kind", "unleash", chance, flag(func(def *flagfile.Flag) {
			def.Targeting = append([]flagfile.Rule{{Variation: flagfile.Ptr("enabled"), If: &flagfile.Condition{
				Op: "IN", Attribute: "userId", Values: []any{"alice"},
			}}}, def.Targeting...)
		}), 0, 2},
		{"new rule of a kind without a rollout", "unleash", chance, flag(func(def *flagfile.Flag) {
			def.Targeting = append(def.Targeting, flagfile.Rule{
				Kind: "flexibleRollout", Variation: flagfile.Ptr("enabled"),
				If: &flagfile.Condition{Op: "IN", Attribute: "userId", Values: []any{"alice"}},
			})
		}), 0, 2},
		{"new variant without weightType", "unleash", variants, flag(func(def *flagfile.Flag) {
			def.Variations["c"] = map[string]any{"enabled": true, "variant": map[string]any{"name": "c"}}
			s := def.Targeting[0].Split
			s.Buckets = append(s.Buckets, flagfile.Bucket{Variation: "c", Weight: 10})
		}), 0, 2},
		{"default rule", "unleash", chance, flag(func(def *flagfile.Flag) {
			def.DefaultRule = &flagfile.Rule{Variation: flagfile.Ptr("enabled")}
		}), 0, 2},
		{"no offVariation", "unleash", chance, flag(func(def *flagfile.Flag) { def.OffVariation = nil }), 0, 0},
		{"no default rule", "unleash", chance, flag(func(def *flagfile.Flag) { def.DefaultRule = nil }), 0, 0},
		{"no order", "unleash", chance, flag(func(def *flagfile.Flag) { def.VariationOrder = nil }), 0, 0},
		{"groups in another order", "statsig", autotune, auto(func(def *flagfile.Flag) {
			b := def.DefaultRule.Split.Buckets
			b[0], b[1] = b[1], b[0]
		}), 0, 2},
		{"group removed", "statsig", autotune, auto(func(def *flagfile.Flag) {
			def.DefaultRule.Split.Buckets = append(def.DefaultRule.Split.Buckets, flagfile.Bucket{
				Variation: "A", Extra: map[string]any{"id": "c", "groupName": "C"},
			})
			def.DefaultRule.Split.Buckets = def.DefaultRule.Split.Buckets[1:]
		}), 0, 1},
		{"no order of the variations", "statsig", gatedAutotune(1), func(f *flagfile.File) {
			f.Flags["autotune:flag"].VariationOrder, f.Flags["gate:rare"].VariationOrder = nil, nil
		}, 0, 0},
		{"numbers that are 0", "statsig", autotune, auto(func(def *flagfile.Flag) {
			s := def.DefaultRule.Split
			for i := range s.Buckets {
				stats, _ := s.Buckets[i].Extra["stats"].(map[string]any)
				delete(stats, "intercept")
			}
		}), 0, 0},
		{"gate written in another way", "statsig", gatedAutotune(1), func(f *flagfile.File) {
			rule := &f.Flags["gate:rare"].Targeting[0]
			rule.Split, rule.Variation = nil, flagfile.Ptr("on")
			delete(f.Flags["gate:rare"].Extra, "entity")
		}, 0, 2},
		{"a setting that Statsig does not have", "statsig", autotune, auto(func(def *flagfile.Flag) {
			def.DefaultRule.Split.Kind = "x"
		}), 2, 2},
		{"a weight that Statsig does not have", "statsig", autotune, auto(func(def *flagfile.Flag) {
			def.DefaultRule.Split.Buckets[0].Weight = 7
		}), 2, 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			original, file := imported(t, tt.vendor, tt.document, tt.edit)
			out, err := run(t, "check", file)
			assert.Equal(t, tt.check, cli.ExitCode(err), "check: %s %v", out, err)
			out, err = run(t, "prove", "--original", original, "--file", file, "--random", "1000")
			assert.Equal(t, tt.prove, cli.ExitCode(err), "prove: %s %v", out, err)
		})
	}
}

// gatedAutotune has an autotune for the users of a gate, which has this number of conditions that few users match.
func gatedAutotune(rare int) string {
	conditions := make([]object, rare)
	for i := range conditions {
		conditions[i] = object{
			"type": "user_field", "field": fmt.Sprintf("field%d", i), "operator": "str_matches",
			"targetValue": fmt.Sprintf("^[a-c]{9}%d[x-z]{9}$", i), "additionalValues": object{}, "idType": "userID",
		}
	}
	return documentOf(object{"has_updates": true, "time": 1, "dynamic_configs": []any{}, "layer_configs": []any{},
		"feature_gates": []object{{
			"name": "rare", "type": "feature_gate", "salt": "s", "enabled": true, "defaultValue": false, "idType": "userID",
			"entity": "feature_gate", "rules": []object{{
				"id": "r", "name": "r", "salt": "r", "passPercentage": 100, "returnValue": true, "idType": "userID",
				"conditions": conditions,
			}},
		}},
		"cmab_configs": object{"flag": object{
			"enabled": true, "salt": "s", "idType": "userID", "defaultValue": object{"v": 0}, "sampleRate": 0.3,
			"targetingGateName": "rare",
			"groups": []object{
				{"id": "a", "name": "A", "parameterValues": object{"v": 1}},
				{"id": "b", "name": "B", "parameterValues": object{"v": 2}},
			},
			"config": object{
				"a": object{"alpha": 1, "intercept": 0, "records": 3, "weightsNumerical": object{"age": 0.1}, "weightsCategorical": object{}},
				"b": object{"alpha": 2, "intercept": 0, "records": 3, "weightsNumerical": object{"age": 0.2}, "weightsCategorical": object{}},
			},
		}},
	})
}

func documentOf(v any) string {
	data, _ := json.Marshal(v)
	return string(data)
}

// rareRule is a rule of LaunchDarkly that few users match, before one for everybody.
func rareRule() string {
	clauses := make([]object, 8)
	for i := range clauses {
		clauses[i] = object{"attribute": fmt.Sprintf("x%d", i), "op": "matches", "values": []string{"^[a-c]{9}1[x-z]{9}$"}}
	}
	return documentOf(object{"segments": object{}, "flags": object{"flag": object{
		"key": "flag", "version": 1, "on": true, "salt": "s", "offVariation": 0, "variations": []string{"a", "b"},
		"fallthrough": object{"variation": 0}, "rules": []object{{"id": "r", "variation": 1, "clauses": clauses}},
	}}})
}

// An edit of a part that no compared user reached is not proven, in the file or in the original.
func TestEditOfUnreachedPart(t *testing.T) {
	tests := []struct {
		name, vendor, document string
		edit                   func(f *flagfile.File)
		want                   int
		contains               string
	}{
		{"unedited autotune", "statsig", gatedAutotune(8), nil, 0, ""},
		{"sample rate", "statsig", gatedAutotune(8), func(f *flagfile.File) {
			f.Flags["autotune:flag"].DefaultRule.Split.Extra["sampleRate"] = 0.9
		}, 2, `the flag "autotune:flag"`},
		{"unedited rule", "launchdarkly", rareRule(), nil, 0, ""},
		{"variation of a rule", "launchdarkly", rareRule(), func(f *flagfile.File) {
			def := f.Flags["flag"]
			def.Targeting[0].Variation = flagfile.Ptr(def.VariationOrder[0])
		}, 2, `the flag "flag"`},
		{"rule deleted", "launchdarkly", rareRule(), func(f *flagfile.File) { f.Flags["flag"].Targeting = nil }, 2,
			`the flag "flag"` + "\n    targeting: removed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			original, file := imported(t, tt.vendor, tt.document, tt.edit)
			out, err := run(t, "prove", "--original", original, "--file", file, "--random", "200", "--aim", "0")
			assert.Equal(t, tt.want, cli.ExitCode(err), "%s %v", out, err)
			assert.Contains(t, out, tt.contains)
		})
	}
}

// A large project without repeated work can be copied after a check.
func TestCheckOfLargeProjects(t *testing.T) {
	flags, segments := object{}, object{}
	for i := range 100 {
		key := fmt.Sprintf("s%d", i)
		segments[key] = object{"key": key, "version": 1, "salt": "s", "included": []string{"user-" + key}, "rules": []any{}}
	}
	for i := range 300 {
		rules := make([]object, 5)
		for j := range rules {
			rules[j] = object{"id": fmt.Sprintf("r%d", j), "variation": 1, "clauses": []object{{
				"contextKind": "user", "attribute": "", "op": "segmentMatch", "values": []string{fmt.Sprintf("s%d", (i+j*7)%100)},
			}}}
		}
		key := fmt.Sprintf("flag-%d", i)
		flags[key] = object{"key": key, "version": 1, "on": true, "salt": "s", "offVariation": 0, "variations": []any{false, true},
			"fallthrough": object{"variation": 0}, "rules": rules}
	}
	gate := func(name string, rules ...object) object {
		return object{"name": name, "type": "feature_gate", "salt": name, "enabled": true, "defaultValue": false,
			"idType": "userID", "entity": "feature_gate", "rules": rules}
	}
	rule := func(id string, condition object) object {
		condition["additionalValues"], condition["idType"] = object{}, "userID"
		return object{"id": id, "name": id, "salt": id, "passPercentage": 100, "returnValue": true, "idType": "userID",
			"conditions": []object{condition}}
	}
	const count = 400
	gates, rules := make([]object, 0, count+1), make([]object, 0, count)
	for i := range count {
		name := fmt.Sprintf("gate-%d", i)
		gates = append(gates, gate(name, rule("r", object{
			"type": "user_field", "field": "email", "operator": "any", "targetValue": []string{name + "@example.com"},
		})))
		rules = append(rules, rule(name, object{"type": "pass_gate", "targetValue": name, "operator": nil, "field": nil}))
	}
	gates = append(gates, gate("all", rules...))
	circle := make([]object, 17) // the SDK takes long for each answer, but that is not work that we refuse
	for i := range circle {
		circle[i] = gate(fmt.Sprintf("g%d", i), rule("r", object{
			"type": "pass_gate", "targetValue": fmt.Sprintf("g%d", (i+1)%len(circle)), "operator": nil, "field": nil,
		}))
	}
	statsig := func(gates []object) object {
		return object{"has_updates": true, "time": 1, "dynamic_configs": []any{}, "layer_configs": []any{},
			"feature_gates": gates}
	}
	chain := object{}
	for i := range 300 {
		def := object{"key": fmt.Sprintf("f%d", i), "version": 1, "on": true, "salt": "s", "offVariation": 0,
			"variations": []any{false, true}, "fallthrough": object{"variation": 1}, "rules": []any{}}
		if i > 0 {
			def["prerequisites"] = []object{{"key": fmt.Sprintf("f%d", i-1), "variation": 1}}
		}
		chain[fmt.Sprintf("f%d", i)] = def
	}
	const fewer = "users were generated"
	tests := []struct {
		name, vendor string
		document     any
		contains     string
	}{
		{"flags on many segments", "launchdarkly", object{"flags": flags, "segments": segments}, ""},
		{"a gate on many gates", "statsig", statsig(gates), fewer},
		{"gates in a circle", "statsig", statsig(circle), fewer},
		{"a long chain", "launchdarkly", object{"flags": chain, "segments": object{}}, fewer},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, file := imported(t, tt.vendor, documentOf(tt.document), nil)
			out, err := run(t, "check", file)
			assert.NoError(t, err, out)
			assert.Contains(t, out, tt.contains)
		})
	}
}

// Browsers and phones are not the users of the comparison, so their settings are compared apart.
func TestVisibility(t *testing.T) {
	launchDarkly := func(more string) string {
		return `{"segments": {}, "flags": {"flag": {"key": "flag", "version": 1, "on": true, "salt": "s", "offVariation": 0,
			"variations": [false, true], "fallthrough": {"variation": 1}, "rules": []` + more + `}}}`
	}
	statsig := documentOf(object{"has_updates": true, "time": 1, "dynamic_configs": []any{}, "layer_configs": []any{},
		"sdk_keys_to_app_ids": object{"client-key": "app"},
		"feature_gates": []object{{"name": "flag", "type": "feature_gate", "salt": "s", "enabled": true, "defaultValue": false,
			"idType": "userID", "entity": "feature_gate", "rules": []any{}, "targetAppIDs": []string{"app", "other"}}}})
	flagsmith, err := os.ReadFile("../examples/flagsmith/production.original.json")
	require.NoError(t, err)
	extra := func(key, name string, value any) func(f *flagfile.File) {
		return func(f *flagfile.File) {
			if f.Flags[key].Extra == nil {
				f.Flags[key].Extra = object{}
			}
			f.Flags[key].Extra[name] = value
		}
	}
	both := launchDarkly(`, "clientSideAvailability": {"usingMobileKey": true, "usingEnvironmentId": false}`)
	hidden := strings.Replace(flagsmithValue, `"hide_disabled_flags": false`, `"hide_disabled_flags": true`, 1)
	hide := func(v bool) func(f *flagfile.File) {
		return func(f *flagfile.File) { f.Extra["hideDisabledFlags"] = v }
	}
	inProject := documentOf(object{"version": 2, "segments": []any{}, "features": []object{
		{"name": "flag", "enabled": true, "project": "shop", "strategies": []object{{"name": "default"}}},
	}})
	project := func(name string) func(f *flagfile.File) {
		return func(f *flagfile.File) { f.Flags["flag"].Metadata = map[string]any{"project": name} }
	}
	tests := []struct {
		name, vendor, document string
		edit                   func(f *flagfile.File)
		want                   int
		contains               string
	}{
		{"unedited", "launchdarkly", both, nil, 0, ""},
		{"browsers", "launchdarkly", both, extra("flag", "clientSideAvailability",
			object{"usingMobileKey": true, "usingEnvironmentId": true}), 1, "flag: browsers receive it: false expected, got true"},
		{"no longer written", "launchdarkly", both, func(f *flagfile.File) {
			delete(f.Flags["flag"].Extra, "clientSideAvailability")
		}, 0, ""},
		{"phones", "launchdarkly", launchDarkly(""), extra("flag", "clientSideAvailability", object{}), 1, "phones receive it"},
		{"old setting", "launchdarkly", launchDarkly(""), extra("flag", "clientSide", true), 1, "browsers receive it"},
		{"application", "statsig", statsig, extra("gate:flag", "targetAppIDs", []any{"app"}), 1, "applications that receive it"},
		{"order of the applications", "statsig", statsig, extra("gate:flag", "targetAppIDs", []any{"other", "app"}), 0, ""},
		{"kind of gate", "statsig", statsig, extra("gate:flag", "entity", "segment"), 1, "browsers never receive it"},
		{"application of a key", "statsig", statsig, func(f *flagfile.File) {
			f.Extra["sdk_keys_to_app_ids"] = object{"client-key": "other"}
		}, 1, "sdk_keys_to_app_ids, a setting of the environment, is not the same"},
		{"servers only", "flagsmith", string(flagsmith), func(f *flagfile.File) {
			for key := range f.Flags {
				extra(key, "serverKeyOnly", true)(f)
			}
		}, 1, "only servers receive it: false expected, got true"},
		{"flagsmith, disabled flags hidden", "flagsmith", flagsmithValue, hide(true), 1,
			"hideDisabledFlags, a setting of the environment, is not the same"},
		{"flagsmith, disabled flags shown", "flagsmith", hidden, hide(false), 1,
			"hideDisabledFlags, a setting of the environment, is not the same"},
		{"unleash, project", "unleash", inProject, project("shops"), 1,
			"flag: project of the SDKs that receive it: shop expected, got shops"},
		{"unleash, project removed", "unleash", inProject, func(f *flagfile.File) { f.Flags["flag"].Metadata = nil }, 1,
			"shop expected, got default"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			original, file := imported(t, tt.vendor, tt.document, tt.edit)
			out, err := run(t, "prove", "--original", original, "--file", file, "--random", "200")
			assert.Equal(t, tt.want, cli.ExitCode(err), "%s %v", out, err)
			assert.Contains(t, out, tt.contains)
			assert.NotContains(t, out, "client-key")
			if tt.want == 1 {
				assert.ErrorIs(t, err, cli.ErrNotReceived)
			}
			assert.Equal(t, tt.want == 0, strings.Contains(out, "Every flag, segment and setting is as the import makes it"))
		})
	}
}
