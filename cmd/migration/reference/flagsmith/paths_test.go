package flagsmith_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
	reference "github.com/thomaspoignant/go-feature-flag/cmd/migration/reference/flagsmith"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors/flagsmith"
)

type object = map[string]any

// pathNames are names that are difficult to write in a path.
func pathNames() []string {
	return []string{
		"plain", "with space", "a.b", "it's", `say "yes"`, `back\slash`, "line\nfeed", "tab\t", "été", "/slash", "0", "-1",
		"a-b", "$dollar", "[x]", "smile \U0001F600", "", "name", "\u0085", "a\u0085", "\b\f\r",
	}
}

// writtenPaths gives the ways to write a name after a prefix, right or wrong.
func writtenPaths(prefix, name string) []string {
	quote := func(s string) string { return strings.ReplaceAll(s, `\`, `\\`) }
	encoded, _ := json.Marshal(name)
	ascii := strings.Trim(fmt.Sprintf("%+q", name), `"`)
	return []string{
		prefix + "." + name,
		prefix + "['" + name + "']",
		prefix + `["` + name + `"]`,
		prefix + "['" + strings.ReplaceAll(quote(name), "'", `\'`) + "']",
		prefix + `["` + strings.ReplaceAll(quote(name), `"`, `\"`) + `"]`,
		prefix + "[" + string(encoded) + "]",
		prefix + "['" + strings.ReplaceAll(strings.Trim(string(encoded), `"`), "/", `\/`) + "']",
		prefix + `["` + ascii + `"]`,
		prefix + "['" + ascii + "']",
		prefix + `[ "` + name + `" ]`,
	}
}

// paths are the properties that the evaluators may read outside the traits.
func paths() []string {
	list := []string{
		`$.identity.traits["\u0061"]`, `$.identity.traits['\u0061']`, `$.identity.traits["\x61"]`, `$.identity.traits["\a"]`,
		`$.identity.traits["\uD83D\uDE00"]`, `$.identity.traits["\uD83D"]`, `$.identity.traits["\'"]`,
		`$.identity.traits['\"']`, `$.identity.traits["a`, `$.identity.traits[a]`, `$.identity.traits[0]`,
		`$.identity.traits`,
		`$.identity.traits.`, `$.identity.traits .plain`, `$.identity. traits.plain`, `$.identity.traits.plain `,
		` $.identity.key`,
		`$.identity['traits'].plain`, `$.identity["traits"]["plain"]`, `$['identity'].traits.plain`,
		`$.identity.traits.deep.x`,
		`$.identity.traits['deep'].x`, `$.identity.traits.deep['x']`, `$.identity.traits.deep`, `$.identity.traits.list`,
		`$.identity.traits.list[0]`, `$.identity.traits.list.length`, `$.identity.traits.plain.length`, `$.identity.traits.*`,
		`$.identity`, `$.identity.*`, `$.identity.identifier`, `$.identity['identifier']`, `$.identity.key`, `$.identity.Key`,
		`$.identity.Identifier`, `$.environment`, `$.environment.key`, `$.environment.name`, `$.environment.Name`,
		`$.environment.api_key`, `$.environment.id`, `$.environment["name"]`, `$`, `$.`, `$.segments`, `$.segments['1'].name`,
		`$.segments['1'].key`, `$.features`, `$.flags`, `$..name`, `$.Environment.Name`,
	}
	for _, name := range pathNames() {
		list = append(list, writtenPaths("$.identity.traits", name)...)
	}
	fields := []string{
		"enabled", "value", "variant", "reason", "name", "key", "priority", "metadata", "metadata.id", "metadata['id']",
		"metadata.feature_id", "metadata.FeatureID", "metadata.experiment", "metadata.experiment.name", "Name", "Key",
		"variants", "variants.length", "variants[0].value", "value.length", "nothing", "metadata.nothing",
	}
	for _, feature := range []string{"plain", "split", "with.dot", "", "decimals"} {
		for _, root := range []string{"$.flags", "$.features"} {
			for _, field := range fields {
				list = append(list, root+"['"+feature+"']."+field)
			}
		}
	}
	return append(list, "$.flags.plain", "$.features.plain", `$.flags["plain"]["enabled"]`, `$.flags.plain['enabled']`,
		`$.flags.plain.enabled.x`, "$.flags.missing.enabled", "$.features.missing.enabled", "$['flags'].plain.enabled")
}

func pathDocument(t *testing.T, list []string) []byte {
	t.Helper()
	state := func(id int, name string, value any) object {
		return object{
			"feature": object{"id": id, "name": name, "type": "STANDARD"}, "enabled": true, "feature_state_value": value,
			"django_id": id * 7, "featurestate_uuid": "5091ec25-121d-42c4-8d07-e6ef592c449f", "feature_segment": nil,
			"multivariate_feature_state_values": []any{},
		}
	}
	split := state(2, "split", "red")
	split["metadata"] = object{"experiment": object{"name": "exp", "id": 4, "in_experiment": true}}
	split["multivariate_feature_state_values"] = []any{
		object{"id": 5, "mv_fs_value_uuid": "", "percentage_allocation": json.Number("50.0"),
			"multivariate_feature_option": object{"id": 1, "value": "blue", "key": "k"}},
	}
	byUUID := state(3, "with.dot", 12.5)
	byUUID["django_id"] = nil
	//nolint:prealloc // a test
	states := []any{
		state(1, "plain", "text"), split, byUUID, state(4, "", "empty"), state(5, "decimals", json.Number("5.0")),
	}
	segments := []any{} //nolint:prealloc // a test
	for i, property := range list {
		for j, c := range [][2]string{
			{"IS_SET", ""}, {"IS_NOT_SET", ""}, {"PERCENTAGE_SPLIT", "50"}, {"PERCENTAGE_SPLIT", "20"}, {"REGEX", "^[a-e0-4]"},
			{"IN", "1,2,5,7,14,exp,red,blue,plain,k"}, {"EQUAL", "true"}, {"CONTAINS", "0"},
		} {
			id := 100 + 10*i + j
			name := fmt.Sprintf("%d %s %s: %s", id, c[0], c[1], property)
			states = append(states, state(id, name, "no"))
			override := state(id, name, "yes")
			override["feature_segment"] = object{"priority": 1}
			segments = append(segments, object{"id": id, "name": "s", "feature_states": []any{override}, "rules": []any{
				object{"type": "ALL", "rules": []any{}, "conditions": []any{
					object{"operator": c[0], "property_": property, "value": c[1]},
				}},
			}})
		}
	}
	raw, err := json.Marshal(object{
		"id": 1, "name": "Production", "api_key": "k", "updated_at": "2024-01-01T00:00:00Z",
		"project": object{"id": 1, "name": "p", "hide_disabled_flags": false, "segments": segments,
			"organisation": object{"id": 1, "name": "o", "persist_trait_data": true}},
		"feature_states": states, "identity_overrides": []any{},
	})
	require.NoError(t, err)
	return raw
}

func pathUsers() []object {
	traits, longer := object{}, object{}
	for i, name := range pathNames() {
		traits[name] = fmt.Sprint("e", i)
		longer[name] = 100.5 + float64(i)
	}
	traits["list"], traits["a"] = []any{"first"}, "letter"
	if usesGo() { // the Python SDK refuses it
		traits["deep"] = object{"x": "deep"}
	}
	wrong := object{}
	for _, property := range paths() { // the whole property can also be the name of a trait
		wrong[property] = "exact"
	}
	return []object{
		{"identifier": "u1", "traits": traits}, {"identifier": "u2", "traits": longer}, {"identifier": "u3", "traits": wrong},
		{"identifier": "7", "traits": object{}}, {},
	}
}

// TestPaths compares what the conditions read outside the traits, however it is written.
func TestPaths(t *testing.T) {
	list := paths()
	raw := pathDocument(t, list)
	file, warnings, err := flagsmith.Vendor{}.Import(raw)
	require.NoError(t, err)
	data, err := file.Marshal("yaml")
	require.NoError(t, err)
	file, err = flagfile.Parse(data)
	require.NoError(t, err)
	ours, err := engine.New(file, flagsmith.Vendor{}.Dialect())
	require.NoError(t, err)
	theirs, err := reference.Reference{}.New(raw)
	require.NoError(t, err)
	defer theirs.Close()
	warned := func(name string) bool {
		id, _, _ := strings.Cut(name, " ")
		for _, w := range warnings {
			if w.Segment == id {
				return true
			}
		}
		return false
	}
	same, announced := 0, 0
	for _, user := range pathUsers() {
		if usesGo() {
			user["engine"] = "go"
		}
		for name := range file.Flags {
			want := theirs.Evaluate(name, user)
			got := reference.Reference{}.Normalize(file, name, ours.Evaluate(name, user))
			switch {
			case fmt.Sprint(want) == fmt.Sprint(got):
				same++
			case warned(name):
				announced++
			default:
				t.Errorf("%q, user %v: want %v, got %v", name, user["identifier"], want, got)
			}
		}
	}
	t.Logf("%d properties, %d same answers, %d others with a warning", len(list), same, announced)
}

// TestPathsInSDK gives the original document and ours to the official SDKs.
func TestPathsInSDK(t *testing.T) {
	sdks := startSDKs(t)
	users := []any{} //nolint:prealloc // a test
	for _, u := range pathUsers() {
		users = append(users, u)
	}
	for _, property := range paths() {
		raw := pathDocument(t, []string{property})
		file, warnings, err := flagsmith.Vendor{}.Import(raw)
		require.NoError(t, err)
		data, err := file.Marshal("yaml")
		require.NoError(t, err)
		file, err = flagfile.Parse(data)
		require.NoError(t, err)
		ours, err := flagsmith.Vendor{}.Render(file)
		require.NoError(t, err)
		for name, ask := range sdks {
			if name == "go" && strings.Contains(property, "*") {
				continue // any trait, another one each time
			}
			a := ask([]string{string(raw), string(ours)}, users)
			require.Equal(t, a[0].Error, a[1].Error, "%s %q", name, property)
			for i := range a[0].Answers {
				if a[0].Answers[i] != a[1].Answers[i] {
					x, y := firstDifference(a[0].Answers[i], a[1].Answers[i])
					t.Errorf("%s %q, warnings %v\noriginal ...%s\nours     ...%s", name, property, warnings, x, y)
					break
				}
			}
		}
	}
}
