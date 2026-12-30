package flagsmith_test

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"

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
		{"loop", oneCondition("EQUAL", "$.flags.checkout.enabled", "true"), "depends on itself"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, warnings, err := flagsmith.Vendor{}.Import(tt.raw)
			require.NoError(t, err)
			var all []string
			for _, w := range warnings {
				all = append(all, w.Message)
			}
			assert.Contains(t, strings.Join(all, "\n"), tt.want)
		})
	}
	_, warnings, err := flagsmith.Vendor{}.Import(document("[]"))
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
