package cli_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/cli"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
	"gopkg.in/yaml.v3"
)

const ordinaryUnleash = `, {"name": "ordinary", "enabled": true, "strategies": [{"name": "default", "constraints": [
	{"contextName": "userId", "operator": "IN", "values": ["alice"]}]}]}`

const byChance = `{"name": "flexibleRollout", "parameters": {"rollout": "50", "stickiness": "random", "groupId": "g"}}`

func unleashProject(strategies, more string) string {
	return `{"version": 2, "features": [{"name": "flag", "enabled": true, "strategies": [` + strategies + `]}` + more + `]}`
}

const randomVariants = `{"name": "default", "variants": [
	{"name": "a", "weight": 500, "weightType": "variable", "stickiness": "random", "payload": {"type": "string", "value": "x"}},
	{"name": "b", "weight": 500, "weightType": "variable", "stickiness": "random"}]}`

const oneUser = `{"name": "userWithId", "parameters": {"userIds": "alice"}}`

const neededByChance = `{"version": 2, "features": [
	{"name": "flag", "enabled": true, "dependencies": [{"feature": "parent"}], "strategies": [{"name": "default"}]},
	{"name": "parent", "enabled": true, "strategies": [` + byChance + `]}` + ordinaryUnleash + `]}`

const segmentByChance = `{"version": 2, "features": [{"name": "flag", "enabled": true, "strategies": [{"name": "flexibleRollout",
	"parameters": {"rollout": "50", "stickiness": "random", "groupId": "g"}, "segments": [1]}]}` + ordinaryUnleash + `],
	"segments": [{"id": 1, "name": "s", "constraints": [{"contextName": "userId", "operator": "STR_CONTAINS", "values": ["a"]}]}]}`

const autotune = `{"has_updates": true, "time": 1, "dynamic_configs": [], "layer_configs": [], "feature_gates": [
	{"name": "ordinary", "type": "feature_gate", "salt": "s", "enabled": true, "defaultValue": false, "idType": "userID",
		"entity": "feature_gate", "rules": [{"id": "r", "name": "r", "salt": "r", "passPercentage": 100, "returnValue": true,
		"idType": "userID", "conditions": [{"type": "public", "targetValue": null, "operator": null, "field": null,
		"additionalValues": {}, "idType": "userID"}]}]}],
	"cmab_configs": {"flag": {"enabled": true, "salt": "s", "idType": "userID", "defaultValue": {"v": 0}, "sampleRate": 0.3,
		"groups": [{"id": "a", "name": "A", "parameterValues": {"v": 1}}, {"id": "b", "name": "B", "parameterValues": {"v": 2}}],
		"config": {
			"a": {"alpha": 1, "intercept": 0, "records": 3, "weightsNumerical": {"age": 0.1}, "weightsCategorical": {}},
			"b": {"alpha": 2, "intercept": 0, "records": 3, "weightsNumerical": {"age": 0.2}, "weightsCategorical": {}}}}}}`

const bigNumber = `{"segments": {}, "flags": {
	"flag": {"key": "flag", "version": 1, "on": true, "salt": "s", "offVariation": 0, "variations": ["a", "b", "c"],
		"fallthrough": {"variation": 0}, "rules": [{"id": "r", "variation": 1,
		"clauses": [{"attribute": "n", "op": "lessThan", "values": [30000000000000000000]}]}]},
	"ordinary": {"key": "ordinary", "version": 1, "on": true, "salt": "s", "offVariation": 0, "variations": [false, true],
		"fallthrough": {"variation": 1}, "rules": []}}}`

// editTree changes the file as a tree, for the parts that are only written as extra fields.
func editTree(t *testing.T, file *flagfile.File, change func(tree map[string]any)) {
	t.Helper()
	data, err := file.Marshal("json")
	require.NoError(t, err)
	var tree map[string]any
	require.NoError(t, json.Unmarshal(data, &tree))
	change(tree)
	data, err = json.Marshal(tree)
	require.NoError(t, err)
	edited, err := flagfile.Parse(data)
	require.NoError(t, err)
	*file = *edited
}

// A mistake in an answer that cannot be compared never ends with the exit code 0.
func TestSkippedAnswers(t *testing.T) {
	type edit = func(t *testing.T, f *flagfile.File)
	// share changes the weight of the rollout of the last rule of a flag.
	share := func(key string) edit {
		return func(t *testing.T, f *flagfile.File) {
			t.Helper()
			rules := f.Flags[key].Targeting
			c := rules[len(rules)-1].If
			for c.Split == nil {
				c = &c.All[len(c.All)-1]
			}
			require.InDelta(t, 50, c.Split.Buckets[0].Weight, 0)
			c.Split.Buckets[0].Weight = 5
		}
	}
	deleteLast := func(_ *testing.T, f *flagfile.File) {
		rules := f.Flags["flag"].Targeting
		f.Flags["flag"].Targeting = rules[:len(rules)-1]
	}
	off := func(_ *testing.T, f *flagfile.File) { f.Flags["flag"].Disable = true }
	variant := func(change func(variant map[string]any)) edit {
		return func(t *testing.T, f *flagfile.File) {
			t.Helper()
			value, _ := f.Flags["flag"].Variations["a"].(map[string]any)
			v, _ := value["variant"].(map[string]any)
			require.NotNil(t, v)
			change(v)
		}
	}
	splitOf := func(t *testing.T, tree map[string]any) map[string]any {
		t.Helper()
		flags, _ := tree["flags"].(map[string]any)
		flag, _ := flags["autotune:flag"].(map[string]any)
		rule, _ := flag["defaultRule"].(map[string]any)
		split, _ := rule["split"].(map[string]any)
		require.NotNil(t, split)
		return split
	}
	const same = "The definition of these flags is the one that the import makes from the original: "
	const changed = "this is not as the import makes it from the original: "
	onlyRandom := unleashProject(byChance, "")
	random := unleashProject(byChance, ordinaryUnleash)
	variants := unleashProject(randomVariants, ordinaryUnleash)
	afterUser := unleashProject(oneUser+","+byChance, ordinaryUnleash)
	tests := []struct {
		name, vendor, document string
		edit                   edit // nil for the file of the import
		check, prove           int
		contains               string
	}{
		{"unleash, share", "unleash", random, share("flag"), 0, 2, changed + `the flag "flag"`},
		{"unleash, rule deleted", "unleash", random, deleteLast, 0, 2, changed},
		{"unleash, switched off", "unleash", random, off, 0, 2, changed},
		{"unleash, flag deleted", "unleash", random, func(_ *testing.T, f *flagfile.File) { delete(f.Flags, "flag") }, 0, 2, changed},
		{"unleash, unedited", "unleash", random, nil, 0, 0, same + "flag"},
		{"unleash, metadata", "unleash", random, func(_ *testing.T, f *flagfile.File) {
			f.Flags["flag"].Metadata = map[string]any{"owner": "me"}
		}, 0, 0, same + "flag"},
		{"unleash, part that the SDKs cannot receive", "unleash", random, func(_ *testing.T, f *flagfile.File) {
			f.Flags["flag"].Targeting[0].If.Split.Seed = flagfile.Ptr(int64(3)) // Unleash has none
		}, 2, 2, changed},
		{"unleash, name of a variation, for check", "unleash", variants, func(_ *testing.T, f *flagfile.File) {
			def := f.Flags["flag"]
			def.Variations["z"] = def.Variations["a"]
			delete(def.Variations, "a")
			def.Targeting[0].Split.Buckets[0].Variation = "z"
			for i, name := range def.VariationOrder {
				if name == "a" {
					def.VariationOrder[i] = "z"
				}
			}
		}, 0, 0, same + "flag"},
		{"unleash, only random flags", "unleash", onlyRandom, nil, 0, 0, same + "flag"},
		{"unleash, only random flags, share", "unleash", onlyRandom, share("flag"), 0, 2, changed},
		{"unleash, weight of a variant", "unleash", variants, func(_ *testing.T, f *flagfile.File) {
			rule := f.Flags["flag"].Targeting[0]
			rule.Split.Buckets[0].Weight, rule.Split.Buckets[1].Weight = 900, 100
		}, 0, 2, changed},
		{"unleash, payload of a variant", "unleash", variants, variant(func(v map[string]any) {
			v["payload"] = map[string]any{"type": "string", "value": "y"}
		}), 0, 2, changed},
		{"unleash, name of a variant", "unleash", variants, variant(func(v map[string]any) { v["name"] = "z" }), 0, 2, changed},
		{"unleash, unedited variants", "unleash", variants, nil, 0, 0, same},
		{"unleash, random rule after a user, deleted", "unleash", afterUser, deleteLast, 0, 2, changed},
		{"unleash, random rule after a user, unedited", "unleash", afterUser, nil, 0, 0, same},
		{"unleash, required flag", "unleash", neededByChance, share("parent"), 0, 2, changed + `the flag "parent"`},
		{"unleash, required flag, unedited", "unleash", neededByChance, nil, 0, 0, same + "flag, parent"},
		{"unleash, segment", "unleash", segmentByChance, func(_ *testing.T, f *flagfile.File) {
			f.Segments["1"].Rules[0].If.Values = []any{"b"} // the users with both letters, or none, see no difference
		}, 0, 1, changed + `the segment "1"`},
		{"unleash, another flag of the file", "unleash", random, func(_ *testing.T, f *flagfile.File) {
			f.Flags["ordinary"].Targeting = nil
		}, 0, 1, same + "flag"},
		{"statsig, value", "statsig", autotune, func(_ *testing.T, f *flagfile.File) {
			f.Flags["autotune:flag"].Variations["A"] = map[string]any{"v": 7.0}
		}, 0, 1, changed},
		{"statsig, sample rate", "statsig", autotune, func(t *testing.T, f *flagfile.File) {
			t.Helper()
			editTree(t, f, func(tree map[string]any) {
				splitOf(t, tree)["extra"].(map[string]any)["sampleRate"] = 0.300001 //nolint:forcetypeassert // a test
			})
		}, 0, 2, changed},
		{"statsig, score", "statsig", autotune, func(t *testing.T, f *flagfile.File) {
			t.Helper()
			editTree(t, f, func(tree map[string]any) {
				buckets, _ := splitOf(t, tree)["buckets"].([]any)
				extra, _ := buckets[1].(map[string]any)["extra"].(map[string]any)
				stats, _ := extra["stats"].(map[string]any)
				require.NotNil(t, stats)
				stats["alpha"] = 2.000001
			})
		}, 0, 2, changed},
		{"statsig, unedited", "statsig", autotune, nil, 0, 0, same},
		{"launchdarkly, rule deleted", "launchdarkly", bigNumber, deleteLast, 0, 2, changed},
		{"launchdarkly, another variation", "launchdarkly", bigNumber, func(_ *testing.T, f *flagfile.File) {
			def := f.Flags["flag"]
			def.Targeting[0].Variation = flagfile.Ptr(def.VariationOrder[2])
		}, 0, 2, changed},
		{"launchdarkly, unedited", "launchdarkly", bigNumber, nil, 0, 0, same},
		{"launchdarkly, name of a variation", "launchdarkly", bigNumber, func(_ *testing.T, f *flagfile.File) {
			def := f.Flags["flag"]
			old := def.VariationOrder[1]
			def.Variations["renamed"], def.VariationOrder[1] = def.Variations[old], "renamed"
			delete(def.Variations, old)
			def.Targeting[0].Variation = flagfile.Ptr("renamed")
		}, 0, 0, same},
		{"launchdarkly, order of the variations", "launchdarkly", bigNumber, func(_ *testing.T, f *flagfile.File) {
			order := f.Flags["flag"].VariationOrder
			order[1], order[2] = order[2], order[1] // the SDKs receive the number
		}, 0, 2, changed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			raw := filepath.Join(dir, "project.json")
			require.NoError(t, os.WriteFile(raw, []byte(tt.document), 0o600))
			_, err := run(t, "import", tt.vendor, "--input", raw, "--out", dir)
			require.NoError(t, err)
			file := filepath.Join(dir, "project.yaml")
			if tt.edit != nil {
				f, err := flagfile.Load(file)
				require.NoError(t, err)
				tt.edit(t, f)
				require.NoError(t, f.Save(file))
			}
			for _, path := range []string{file, reordered(t, file)} {
				out, err := run(t, "check", path)
				assert.Equal(t, tt.check, cli.ExitCode(err), "check: %s %v", out, err)
				out, err = run(t, "prove", "--original", filepath.Join(dir, "project.original.json"), "--file", path,
					"--random", "1000")
				assert.Equal(t, tt.prove, cli.ExitCode(err), "prove: %s %v", out, err)
				assert.Contains(t, out, tt.contains)
				if tt.prove != 0 {
					assert.NotContains(t, out, "Every rule and every outcome")
				}
			}
		})
	}
}

// reordered writes the same file with its names in another order, comments, and numbers written in another way.
func reordered(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	var document yaml.Node
	require.NoError(t, yaml.Unmarshal(data, &document))
	var turn func(n *yaml.Node)
	turn = func(n *yaml.Node) {
		for _, c := range n.Content {
			turn(c)
		}
		if n.Kind == yaml.MappingNode {
			for i, j := 0, len(n.Content)-2; i < j; i, j = i+2, j-2 {
				n.Content[i], n.Content[j] = n.Content[j], n.Content[i]
				n.Content[i+1], n.Content[j+1] = n.Content[j+1], n.Content[i+1]
			}
			n.HeadComment = "a comment"
		}
		if n.Tag == "!!int" && n.Value == "500" {
			n.Value, n.Tag = "500.0", "!!float"
		}
	}
	turn(&document)
	var out bytes.Buffer
	require.NoError(t, yaml.NewEncoder(&out).Encode(&document))
	path += ".reordered.yaml"
	require.NoError(t, os.WriteFile(path, out.Bytes(), 0o600))
	return path
}
