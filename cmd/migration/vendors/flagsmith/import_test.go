package flagsmith_test

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	client "github.com/Flagsmith/flagsmith-go-client/v5"
	"github.com/Flagsmith/flagsmith-go-client/v5/flagengine/environments"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
	reference "github.com/thomaspoignant/go-feature-flag/cmd/migration/reference/flagsmith"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors/flagsmith"
)

// document builds an environment with one segment (id 7) overriding the feature "checkout".
func document(rules string) []byte {
	return []byte(`{"id":1,"name":"Production","api_key":"client-key","updated_at":"2024-05-01T10:00:00Z",
		"project":{"id":2,"name":"Shop","hide_disabled_flags":false,"organisation":{"id":3,"name":"Corp"},"segments":[
			{"id":7,"name":"beta","rules":` + rules + `,"feature_states":[{"feature":{"id":100,"name":"checkout","type":"STANDARD"},
			"enabled":true,"feature_state_value":"new","django_id":5,"featurestate_uuid":"a","feature_segment":{"priority":1},
			"multivariate_feature_state_values":[]}]}]},
		"feature_states":[{"feature":{"id":100,"name":"checkout","type":"STANDARD"},"enabled":false,"feature_state_value":"old",
			"django_id":4,"featurestate_uuid":"b","multivariate_feature_state_values":[]}],
		"identity_overrides":[{"identifier":"boss","environment_api_key":"client-key","identity_features":[
			{"feature":{"id":100,"name":"checkout","type":"STANDARD"},"enabled":true,"feature_state_value":42}]}]}`)
}

func oneCondition(operator, property, value string) []byte {
	c, _ := json.Marshal([]any{map[string]any{"type": "ALL", "conditions": []any{}, "rules": []any{map[string]any{
		"type": "ANY", "rules": []any{}, "conditions": []any{map[string]any{
			"operator": operator, "property_": property, "value": value,
		}},
	}}}})
	return document(string(c))
}

func evaluator(t *testing.T, raw []byte) *engine.Engine {
	t.Helper()
	file, _, err := flagsmith.Vendor{}.Import(raw)
	require.NoError(t, err)
	e, err := engine.New(file, flagsmith.Vendor{}.Dialect())
	require.NoError(t, err)
	return e
}

func TestConditions(t *testing.T) {
	tests := []struct {
		name, operator, property, value string
		trait                           any
		server, goSDK                   bool
	}{
		{"text", "EQUAL", "x", "a", "a", true, true},
		{"missing trait", "NOT_EQUAL", "x", "a", nil, false, false},
		{"numbers", "GREATER_THAN", "x", "9", 10.0, true, true},
		{"number written as a text", "GREATER_THAN", "x", "9", "10", true, true},
		{"boolean", "EQUAL", "x", "true", true, true, true},
		{"any text is true for the server", "EQUAL", "x", "yes", true, true, false},
		{"short boolean", "EQUAL", "x", "true", "t", false, true},
		{"numeric identifier of a pre-release first", "LESS_THAN", "x", "1.0.0-alpha.beta:semver", "1.0.0-alpha.1", true,
			true},
		{"version", "GREATER_THAN", "x", "1.9.0:semver", "1.10.0", true, true},
		{"modulo", "MODULO", "x", "3|1", 7.0, true, true},
		{"modulo of a negative number", "MODULO", "x", "3|1", -2.0, true, false},
		{"list", "IN", "x", "a,b", "b", true, true},
		{"list in JSON", "IN", "x", `["a,b"]`, "a,b", true, true},
		{"decimals in a list", "IN", "x", "1.5", 1.5, false, true},
		{"expression at the start", "REGEX", "x", "b", "ab", false, true},
		{"set", "IS_SET", "x", "", "", true, true},
		{"not set", "IS_NOT_SET", "x", "", nil, true, true},
		{"contains", "CONTAINS", "x", "b", "abc", true, true},
		{"path", "EQUAL", "$.identity.traits.x", "a", "a", true, true},
		{"environment", "EQUAL", "$.environment.name", "Production", nil, true, true},
		{"everybody", "PERCENTAGE_SPLIT", "", "100", nil, true, true},
		{"nobody", "PERCENTAGE_SPLIT", "", "0", nil, false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := evaluator(t, oneCondition(tt.operator, tt.property, tt.value))
			for name, want := range map[string]bool{"": tt.server, flagsmith.EngineGo: tt.goSDK} {
				ctx := map[string]any{"identifier": "u", "traits": map[string]any{"x": tt.trait}, "engine": name}
				a := e.Evaluate("checkout", ctx)
				require.Empty(t, a.Error)
				value := "old"
				if want {
					value = "new"
				}
				assert.Equal(t, value, a.Value.(map[string]any)["value"], "engine %q", name)
			}
		})
	}
}

func TestOverrides(t *testing.T) {
	e := evaluator(t, oneCondition("EQUAL", "x", "a"))
	in := map[string]any{"x": "a"}
	tests := []struct {
		name, variation string
		ctx             map[string]any
	}{
		{"the identity wins over the segment", "override-1", map[string]any{"identifier": "boss", "traits": in}},
		{"segment", "segment-7", map[string]any{"identifier": "u", "traits": in}},
		{"nothing", "default", map[string]any{"identifier": "u"}},
		{"without a user", "default", map[string]any{"traits": in}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.variation, e.Evaluate("checkout", tt.ctx).Variation)
		})
	}
	assert.NotEmpty(t, e.Evaluate("checkout", map[string]any{"identifier": 5}).Error)
}

func TestWarnings(t *testing.T) {
	tests := []struct {
		name string
		raw  []byte
		want string
	}{
		{"traits are not stored", oneCondition("EQUAL", "x", "a"), "does not store users"},
		{"look-around", oneCondition("REGEX", "x", "(?=a)"), "matches nobody"},
		{"invalid expression", oneCondition("REGEX", "x", "["), "matches nobody"},
		{"division by zero", oneCondition("MODULO", "x", "0|1"), "divides by zero"},
		{"unknown operator", oneCondition("NEW_ONE", "x", "a"), "unknown operator"},
		{"wildcard", oneCondition("EQUAL", "$.identity.traits.*", "a"), "not supported"},
		{"options of a feature", oneCondition("EQUAL", "$.features.checkout.variants[0].value", "a"), "not supported"},
		{"priority of a feature", oneCondition("EQUAL", "$.features.checkout.priority", "a"), "not supported"},
		{"number in a condition", bytes.Replace(oneCondition("EQUAL", "x", "ONE"), []byte(`"ONE"`), []byte("1"), 1),
			"that is not a text"},
		{"half of a character", oneCondition("EQUAL", "x", "HALF"), "half of a character"},
		{"loop", oneCondition("EQUAL", "$.flags.checkout.enabled", "true"), "depends on itself"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, warnings, err := flagsmith.Vendor{}.Import(bytes.Replace(tt.raw, []byte("HALF"), []byte(`\ud83d`), 1))
			require.NoError(t, err)
			var all []string
			for _, w := range warnings {
				all = append(all, w.Message)
			}
			assert.Contains(t, strings.Join(all, "\n"), tt.want)
		})
	}
	_, warnings, err := flagsmith.Vendor{}.Import([]byte(strings.Replace(string(document("[]")), `"old"`, `{"b":1}`, 1)))
	require.NoError(t, err)
	assert.Contains(t, fmt.Sprint(warnings), "malformed document: a value is an object")
	_, warnings, err = flagsmith.Vendor{}.Import(document("[]"))
	require.NoError(t, err)
	assert.Empty(t, warnings)
}

// TestEditedFile checks that the file is the only source of truth: an edit changes our answers and the ones of an SDK.
func TestEditedFile(t *testing.T) {
	file, _, err := flagsmith.Vendor{}.Import(oneCondition("EQUAL", "x", "a"))
	require.NoError(t, err)
	// ANY, with a condition next to a group: Flagsmith cannot write it in one rule.
	file.Segments["7"].Rules[0].If = &flagfile.Condition{Any: []flagfile.Condition{
		{Op: "EQUAL", Attribute: "x", Values: []any{"b"}},
		{All: []flagfile.Condition{
			{Op: "IS_SET", Attribute: "y"}, {Not: &flagfile.Condition{Op: "EQUAL", Attribute: "y", Values: []any{"no"}}},
		}},
	}}
	file.Flags["checkout"].Variations["segment-7"] = map[string]any{"enabled": true, "value": "edited"}
	e, err := engine.New(file, flagsmith.Vendor{}.Dialect())
	require.NoError(t, err)
	raw, err := flagsmith.Vendor{}.Render(file)
	require.NoError(t, err)
	sdk, err := reference.Reference{}.New(raw)
	require.NoError(t, err)
	defer sdk.Close()
	tests := []struct {
		traits map[string]any
		want   string
	}{
		{map[string]any{"x": "b"}, "edited"},
		{map[string]any{"y": "yes"}, "edited"},
		{map[string]any{"y": "no"}, "old"},
		{map[string]any{"x": "a"}, "old"},
	}
	for _, tt := range tests {
		t.Run(fmt.Sprint(tt.traits), func(t *testing.T) {
			ctx := map[string]any{"identifier": "u", "traits": tt.traits}
			assert.Equal(t, tt.want, e.Evaluate("checkout", ctx).Value.(map[string]any)["value"])
			assert.Equal(t, tt.want, sdk.Evaluate("checkout", ctx).Value.(map[string]any)["value"])
		})
	}
}

func TestRoundTrip(t *testing.T) {
	for seed := range uint64(30) {
		raw := reference.Reference{}.RandomEnvironment(rand.New(rand.NewPCG(seed, 5)), 6)
		first, _, err := flagsmith.Vendor{}.Import(raw)
		require.NoError(t, err)
		rendered, err := flagsmith.Vendor{}.Render(first)
		require.NoError(t, err)
		second, _, err := flagsmith.Vendor{}.Import(rendered)
		require.NoError(t, err)
		again, err := flagsmith.Vendor{}.Render(second)
		require.NoError(t, err)
		assert.JSONEq(t, string(rendered), string(again), "seed %d", seed)
	}
}

func TestInvalidDocuments(t *testing.T) {
	for _, raw := range []string{``, `null`, `[]`, `{}`, `5`, `{"feature_states":5}`,
		`{"api_key":"k","feature_states":[{}]}`} {
		t.Run(raw, func(t *testing.T) {
			_, _, err := flagsmith.Vendor{}.Import([]byte(raw))
			assert.Error(t, err)
		})
	}
}

// FuzzImport checks that no document makes the importer, the engine or the renderer panic.
func FuzzImport(f *testing.F) {
	f.Add(oneCondition("EQUAL", "x", "a"))
	f.Add([]byte(`{"api_key":"k","project":{"segments":[null]},"feature_states":[null],"identity_overrides":[null]}`))
	for seed := range uint64(3) {
		f.Add(reference.Reference{}.RandomEnvironment(rand.New(rand.NewPCG(seed, 9)), 3))
	}
	f.Fuzz(func(_ *testing.T, raw []byte) { importAnything(raw) })
}

// TestDamagedDocuments replaces random parts of valid documents.
func TestDamagedDocuments(t *testing.T) {
	r := rand.New(rand.NewPCG(4, 2))
	served := 0
	for seed := range uint64(2000) {
		var doc any
		raw := reference.Reference{}.RandomEnvironment(rand.New(rand.NewPCG(seed%40, 9)), 3)
		require.NoError(t, json.Unmarshal(raw, &doc))
		for range 1 + r.IntN(3) {
			doc = damage(r, doc, 1+r.IntN(9))
		}
		raw, err := json.Marshal(doc)
		require.NoError(t, err)
		if importAnything(raw) {
			served++
		}
	}
	assert.Positive(t, served)
}

func damage(r *rand.Rand, v any, depth int) any {
	bad := []any{nil, "", "x", -1, 1e30, 0.5, true, []any{}, map[string]any{}, []any{nil}, "[", "$.flags[",
		strings.Repeat("9", 400)}
	if depth > 0 {
		switch t := v.(type) {
		case map[string]any:
			n := r.IntN(len(t) + 1)
			for k := range t { // the order of a map is random too
				if n == 0 {
					t[k] = damage(r, t[k], depth-1)
					return t
				}
				n--
			}
		case []any:
			if len(t) > 0 {
				i := r.IntN(len(t))
				t[i] = damage(r, t[i], depth-1)
				return t
			}
		}
	}
	return bad[r.IntN(len(bad))]
}

func importAnything(raw []byte) bool {
	file, _, err := flagsmith.Vendor{}.Import(raw)
	if err != nil {
		return false
	}
	_, _ = flagsmith.Vendor{}.Render(file)
	e, err := engine.New(file, flagsmith.Vendor{}.Dialect())
	if err != nil {
		return false
	}
	for name := range file.Flags {
		for _, kind := range []string{"", flagsmith.EngineGo} {
			e.Evaluate(name, map[string]any{"identifier": "u", "traits": map[string]any{"plan": 5.0, "age": "x"},
				"engine": kind})
			e.Evaluate(name, map[string]any{"engine": kind})
		}
	}
	return true
}

// TestLargeNumbers checks that a value keeps every digit, from the document of Flagsmith to the one sent to the SDKs
// and to the answers of the API. Go and JavaScript cannot see the difference, but Python, Java or Ruby do.
func TestLargeNumbers(t *testing.T) {
	const large = "9007199254740993" // 2^53 + 1
	tests := []struct{ name, old, new string }{
		{"environment", `"feature_state_value": 100,`, `"feature_state_value": ` + large + `,`},
		{"option", `"value": "green"`, `"value": ` + large},
	}
	example, err := os.ReadFile(filepath.Join("..", "..", "examples", "flagsmith", "production.original.json"))
	require.NoError(t, err)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Contains(t, string(example), tt.old)
			want := strings.Trim(strings.SplitN(tt.new, ": ", 2)[1], ",")
			ours := roundTrip(t, []byte(strings.Replace(string(example), tt.old, tt.new, 1)))
			assert.Contains(t, string(ours), want)
		})
	}
	t.Run("overrides and answers", func(t *testing.T) {
		raw := `{"id":1,"name":"e","api_key":"client-key","updated_at":"2024-01-01T00:00:00Z","project":{"id":1,"name":"p",
			"organisation":{"id":1,"name":"o"},"segments":[{"id":7,"name":"s","rules":[{"type":"ALL","rules":[],"conditions":[
			{"operator":"IS_SET","property_":"a","value":null}]}],"feature_states":[{"feature":{"id":1,"name":"f"},
			"enabled":true,			"feature_state_value":9007199254740995,"feature_segment":{"priority":0}}]}]},"feature_states":[{"feature":{"id":1,
			"name":"f"},"enabled":true,"feature_state_value":9007199254740993}],"identity_overrides":[
			{"identifier":"x","identity_features":[{"feature":{"id":1,"name":"f"},"enabled":true,
			"feature_state_value":9007199254740997}]}, {"identifier":"y","identity_features":[{"feature":{"id":1,"name":"f"},
			"enabled":true,"feature_state_value":9007199254740996}]}]}`
		ours := string(roundTrip(t, []byte(raw)))
		for _, n := range []string{large, "9007199254740995", "9007199254740996", "9007199254740997"} {
			assert.Contains(t, ours, `"feature_state_value":`+n)
		}
		url, _ := service(t, []byte(raw))
		for query, n := range map[string]string{
			"flags/": large, "identities/?identifier=x": "9007199254740997", "identities/?identifier=y": "9007199254740996",
		} {
			code, body := call(t, "GET", url+"/api/v1/"+query, clientKey, "")
			assert.Equal(t, 200, code)
			assert.Contains(t, body, `"feature_state_value":`+n)
		}
		_, body := call(t, "POST", url+"/api/v1/identities/", clientKey,
			`{"identifier":"z","traits":[{"trait_key":"a","trait_value":1}]}`)
		assert.Contains(t, body, `"feature_state_value":9007199254740995`)
	})
}

// roundTrip imports a document, writes and reads the flag file, and gives our document.
func roundTrip(t *testing.T, raw []byte) []byte {
	t.Helper()
	file, _, err := flagsmith.Vendor{}.Import(raw)
	require.NoError(t, err)
	data, err := file.Marshal("yaml")
	require.NoError(t, err)
	file, err = flagfile.Parse(data)
	require.NoError(t, err)
	ours, err := flagsmith.Vendor{}.Render(file)
	require.NoError(t, err)
	return ours
}

// TestSameDocument covers what SDKs show of the document besides the answers: the order of the flags and of the
// segments, the traits known by the Node.js SDK and the empty keys. The official SDKs compare more in reference/flagsmith.
func TestSameDocument(t *testing.T) {
	feature := func(id, name string) string {
		return `{"feature":{"id":` + id + `,"name":"` + name + `"},"enabled":true,"feature_state_value":null,"django_id":` +
			id + `,"multivariate_feature_state_values":[{"id":1,"percentage_allocation":50.0,"multivariate_feature_option":{"value":1,
			"key":""}},{"id":2,"percentage_allocation":10.0,"multivariate_feature_option":{"value":5.0}}]}`
	}
	segment := func(id string) string {
		return `{"id":` + id + `,"name":"s","rules":[{"type":"ALL","rules":[],"conditions":[]}],"feature_states":[]}`
	}
	raw := []byte(`{"id":1,"name":"e","api_key":"k","updated_at":"2024-01-01T00:00:00Z","project":{"id":1,"name":"p",
		"organisation":{"id":1,"name":"o"},"segments":[` + segment("10") + `,` + segment("9") + `,` + segment("11") + `]},
		"feature_states":[` + feature("2", "b") + `,` + feature("3", "a") + `,` + feature("1", "c") + `],
		"identity_overrides":[{"identifier":"x","identity_features":[],"identity_traits":[
		{"trait_key":"n","trait_value":5}]}]}`)
	type id struct {
		ID int `json:"id"`
	}
	var env struct {
		Project struct {
			Segments []id `json:"segments"`
		} `json:"project"`
		Features []struct {
			Feature struct {
				Name string `json:"name"`
			} `json:"feature"`
			Options []struct {
				Option map[string]any `json:"multivariate_feature_option"`
			} `json:"multivariate_feature_state_values"`
		} `json:"feature_states"`
		Identities []struct {
			Identifier string          `json:"identifier"`
			Traits     json.RawMessage `json:"identity_traits"`
		} `json:"identity_overrides"`
	}
	require.NoError(t, json.Unmarshal(roundTrip(t, raw), &env))
	assert.Equal(t, []id{{10}, {9}, {11}}, env.Project.Segments)
	require.Len(t, env.Features, 3)
	assert.Equal(t, "bac", env.Features[0].Feature.Name+env.Features[1].Feature.Name+env.Features[2].Feature.Name)
	assert.Contains(t, env.Features[0].Options[0].Option, "key")
	assert.NotContains(t, env.Features[0].Options[1].Option, "key")
	require.Len(t, env.Identities, 1)
	assert.JSONEq(t, `[{"trait_key":"n","trait_value":5}]`, string(env.Identities[0].Traits))

	assert.Contains(t, string(roundTrip(t, raw)), `"value":5.0`)

	_, warnings, err := flagsmith.Vendor{}.Import(raw)
	require.NoError(t, err)
	assert.NotContains(t, fmt.Sprint(warnings), "malformed document")
	_, warnings, err = flagsmith.Vendor{}.Import([]byte(strings.Replace(string(raw), `"name":"s",`, "", 1)))
	require.NoError(t, err)
	assert.Contains(t, fmt.Sprint(warnings), `malformed document: segment without "name" (1 times)`)
}

// TestUnusualDocuments covers documents that the SDKs accept, with the answers of the Python core and of the Go SDK.
func TestUnusualDocuments(t *testing.T) {
	feature := func(name, value, more string) string {
		id := map[string]string{`"f"`: "101"}[name]
		return `{"feature":{"id":` + cmp.Or(id, "100") + `,"name":` + name + `},"enabled":true,"django_id":44,
			"feature_state_value":` + value + more + `}`
	}
	segment := func(id, conditions, state string) string {
		return `{"id":` + id + `,"name":"s` + id + `","rules":[{"type":"ALL","rules":[],"conditions":[` + conditions +
			`]}],"feature_states":[` + state + `]}`
	}
	reads := func(property, operator, value string) string {
		return `{"operator":"` + operator + `","property_":` + strconv.Quote(property) + `,"value":"` + value + `"}`
	}
	environment := func(segments, states string) string {
		return `{"id":1,"name":"e","api_key":"k","updated_at":"2024-01-01T00:00:00Z","project":{"id":1,"name":"p",
			"organisation":{"id":1,"name":"o"},"segments":[` + segments + `]},"feature_states":[` + states + `],
			"identity_overrides":[{"identifier":"boss","identity_features":[` + feature(`"f"`, "5", "") + `]}]}`
	}
	priority := `,"feature_segment":{"priority":1}`
	options := `,"multivariate_feature_state_values":[
		{"percentage_allocation":100.0,"multivariate_feature_option":{"value":"a"}},
		{"percentage_allocation":100.0,"multivariate_feature_option":{"value":"b"}}]`
	when := func(property, operator, value string) string {
		return environment(segment("7", reads(property, operator, value), feature(`"f"`, `"yes"`, priority)),
			feature(`"f"`, `"no"`, "")+`,`+feature(`"it's"`, "5.0", ""))
	}
	tests := []struct {
		name, raw     string
		server, goSDK any
		document      string // must be in our document
	}{
		{"feature without a name", environment("", feature(`""`, "1", "")), nil, nil, `"name":""`},
		{"options without id", environment("", feature(`"f"`, `"no"`, options)), "a", "a", `"value":"b"`},
		{"segment defined twice", environment(segment("7", "", feature(`"f"`, `"first"`, priority))+`,`+
			segment("7", "", feature(`"f"`, `"last"`, priority)), feature(`"f"`, `"no"`, "")), "last", "last", ""},
		{"same priority, the higher id first", environment(segment("9", "", feature(`"f"`, `"nine"`, priority))+`,`+
			segment("7", "", feature(`"f"`, `"seven"`, priority)), feature(`"f"`, `"no"`, "")), "nine", "nine", ""},
		{"key of a feature", when("$.features.f.key", "EQUAL", "44"), "yes", "yes", `"django_id":44`},
		{"id of a feature in a flag", when(`$.flags["it's"].metadata.id`, "EQUAL", "100"), "yes", "no", ""},
		{"id of a feature", when(`$.features['it\'s'].metadata.id`, "EQUAL", "100"), "yes", "no", ""},
		{"id of a feature, in Go", when(`$.Features["it's"].Metadata.FeatureID`, "EQUAL", "100"), "no", "yes", ""},
		{"decimals", when(`$.flags["it's"].value`, "REGEX", `^5\\.0$`), "yes", "no", `"feature_state_value":5.0`},
		{"escaped trait", when(`$.identity.traits["\u00e9\n"]`, "EQUAL", "1"), "yes", "yes", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ours := string(roundTrip(t, []byte(tt.raw)))
			assert.Contains(t, ours, tt.document)
			for _, raw := range []string{tt.raw, ours} {
				for name, want := range map[string]any{"": tt.server, flagsmith.EngineGo: tt.goSDK} {
					user := map[string]any{"identifier": "u", "traits": map[string]any{"é\n": "1"}, "engine": name}
					value, _ := evaluator(t, []byte(raw)).Evaluate("f", user).Value.(map[string]any)
					assert.Equal(t, want, value["value"], "engine %q", name)
				}
			}
		})
	}
	t.Run("identity override", func(t *testing.T) {
		e := evaluator(t, []byte(when("x", "IS_SET", "")))
		for name, want := range map[string]any{"": 5.0, flagsmith.EngineGo: "5"} { // the Go SDK makes a text of it
			a := e.Evaluate("f", map[string]any{"identifier": "boss", "engine": name})
			assert.Equal(t, want, a.Value.(map[string]any)["value"], "engine %q", name)
		}
	})
	t.Run("priorities", func(t *testing.T) {
		file, _, err := flagsmith.Vendor{}.Import([]byte(tests[3].raw))
		require.NoError(t, err)
		ours, err := flagsmith.Vendor{}.Render(file)
		require.NoError(t, err)
		assert.Equal(t, 2, strings.Count(string(ours), `"priority":0`))
		rules := file.Flags["f"].Targeting // the segments keep their order, so the priorities must say it
		rules[1], rules[2] = rules[2], rules[1]
		rules[1].Extra, rules[2].Extra = nil, rules[1].Extra
		ours, err = flagsmith.Vendor{}.Render(file)
		require.NoError(t, err)
		assert.Equal(t, 1, strings.Count(string(ours), `"priority":0`))
	})
}

// TestCompleteDocuments checks what makes the Python core fail for every flag: an import completes it, with a warning,
// and an edited file is refused.
func TestCompleteDocuments(t *testing.T) {
	raw := oneCondition("IN", "x", "a")
	edit := func(change func(f *flagfile.File)) error {
		file, _, err := flagsmith.Vendor{}.Import(raw)
		require.NoError(t, err)
		change(file)
		_, err = flagsmith.Vendor{}.Render(file)
		return err
	}
	for _, op := range []string{"IN", "PERCENTAGE_SPLIT"} {
		empty := func(f *flagfile.File) {
			f.Segments["7"].Rules[0].If = &flagfile.Condition{Op: op, Attribute: "x"}
		}
		require.ErrorContains(t, edit(empty), `values is missing`, op)
		file, _, err := flagsmith.Vendor{}.Import(raw)
		require.NoError(t, err)
		empty(file)
		_, err = engine.New(file, flagsmith.Vendor{}.Dialect())
		require.ErrorContains(t, err, `values is missing`, op)

		without := bytes.Replace(oneCondition(op, "x", "NONE"), []byte(`"NONE"`), []byte("null"), 1)
		_, warnings, err := flagsmith.Vendor{}.Import(without)
		require.NoError(t, err)
		assert.Contains(t, fmt.Sprint(warnings), "has no value")
		assert.Contains(t, string(roundTrip(t, without)), `"operator":"`+op+`","value":""`)
	}
	require.NoError(t, edit(func(f *flagfile.File) { // the other operators need none
		f.Segments["7"].Rules[0].If = &flagfile.Condition{Op: "IS_SET", Attribute: "x"}
	}))

	experiments := []struct {
		name       string
		experiment any
		want       string // the error, nothing when it is accepted
		imported   string // nothing when it is not possible in a document
	}{
		{"complete", map[string]any{"id": 4, "name": "exp", "in_experiment": true}, "",
			`{"id":4,"in_experiment":true,"name":"exp"}`},
		{"empty", map[string]any{}, "", `{}`},
		{"only a name", map[string]any{"name": "exp"}, "experiment.id is missing",
			`{"id":0,"in_experiment":false,"name":"exp"}`},
		{"no name", map[string]any{"id": 4.0, "in_experiment": true}, "experiment.name is missing",
			`{"id":4,"in_experiment":true,"name":""}`},
		{"no in_experiment", map[string]any{"id": 4.0, "name": "exp"}, "experiment.in_experiment is missing",
			`{"id":4,"in_experiment":false,"name":"exp"}`},
		{"text as id", map[string]any{"id": "4", "name": "exp", "in_experiment": true}, "experiment.id is missing or",
			`{"id":0,"in_experiment":true,"name":"exp"}`},
		{"not an object", "exp", "needs the fields", ""},
	}
	for _, tt := range experiments {
		t.Run(tt.name, func(t *testing.T) {
			err := edit(func(f *flagfile.File) {
				for _, flag := range f.Flags {
					flag.DefaultRule.Extra = map[string]any{"experiment": tt.experiment}
				}
			})
			if tt.want == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tt.want)
			}
			if tt.imported == "" {
				return
			}
			data, err := json.Marshal(tt.experiment)
			require.NoError(t, err)
			document := `{"id":1,"name":"e","api_key":"k","updated_at":"2024-01-01T00:00:00Z","project":{"id":1,"name":"p",
				"organisation":{"id":1,"name":"o"},"segments":[]},"feature_states":[{"feature":{"id":1,"name":"f"},
				"enabled":true,"feature_state_value":1,"django_id":1,"metadata":{"experiment":` + string(data) + `}}]}`
			assert.Contains(t, string(roundTrip(t, []byte(document))), `"metadata":{"experiment":`+tt.imported+`}`)
			_, warnings, err := flagsmith.Vendor{}.Import([]byte(document))
			require.NoError(t, err)
			assert.Equal(t, tt.name != "complete", strings.Contains(fmt.Sprint(warnings), "experiment without a valid"))
		})
	}
}

// TestIdentityOrder keeps the order that decides the answers of the Go and Node SDKs when an identifier looks like a
// list.
func TestIdentityOrder(t *testing.T) {
	const list = `["u1"]`
	document := func(ids ...string) []byte {
		overrides := make([]string, len(ids))
		for i, id := range ids {
			overrides[i] = `{"identifier":` + strconv.Quote(id) + `,"identity_features":[{"feature":{"id":1,"name":"f"},
				"enabled":true,"feature_state_value":` + strconv.Quote("of "+id) + `}]}`
		}
		return []byte(`{"id":1,"name":"e","api_key":"k","updated_at":"2024-01-01T00:00:00Z","project":{"id":1,"name":"p",
			"organisation":{"id":1,"name":"o"},"segments":[]},"feature_states":[{"feature":{"id":1,"name":"f"},
			"enabled":true,"feature_state_value":"x","django_id":1}],"identity_overrides":[` +
			strings.Join(overrides, ",") + `]}`)
	}
	order := func(t *testing.T, ours []byte) (ids []string) {
		t.Helper()
		var env struct {
			Overrides []struct {
				Identifier string `json:"identifier"`
			} `json:"identity_overrides"`
		}
		require.NoError(t, json.Unmarshal(ours, &env))
		for _, o := range env.Overrides {
			ids = append(ids, o.Identifier)
		}
		return ids
	}
	for _, tt := range []struct{ ids, want []string }{
		{[]string{"u1", list}, []string{"u1", list}},
		{[]string{list, "u1"}, []string{list, "u1"}},
		{[]string{"b", "b,a", "a"}, []string{"b", "b,a", "a"}},
		{[]string{"b", "a"}, []string{"a", "b"}},
	} {
		raw := document(tt.ids...)
		ours := roundTrip(t, raw)
		assert.Equal(t, tt.want, order(t, ours))
		assert.Equal(t, goValue(t, raw, "u1"), goValue(t, ours, "u1"), tt.ids)
	}
	// In a file written by hand, the order is the one of the rules.
	file, _, err := flagsmith.Vendor{}.Import(document("u1", list))
	require.NoError(t, err)
	delete(file.Extra, "identityOrder")
	ours, err := flagsmith.Vendor{}.Render(file)
	require.NoError(t, err)
	assert.Equal(t, []string{"u1", list}, order(t, ours))
	assert.Equal(t, "of u1", goValue(t, ours, "u1"))
	slices.Reverse(file.Flags["f"].Targeting)
	ours, err = flagsmith.Vendor{}.Render(file)
	require.NoError(t, err)
	assert.Equal(t, []string{list, "u1"}, order(t, ours))
}

type offline struct{ env environments.EnvironmentModel }

func (o *offline) GetEnvironment() *environments.EnvironmentModel { return &o.env }

// goValue is the answer of the official Go SDK for the flag "f".
func goValue(t *testing.T, raw []byte, user string) any {
	t.Helper()
	var o offline
	require.NoError(t, json.Unmarshal(raw, &o.env))
	c := client.NewClient("", client.WithOfflineMode(), client.WithOfflineHandler(&o),
		client.WithSlogLogger(slog.New(slog.DiscardHandler)))
	flags, err := c.GetIdentityFlags(t.Context(), user, nil)
	require.NoError(t, err)
	value, err := flags.GetFeatureValue("f")
	require.NoError(t, err)
	return value
}
