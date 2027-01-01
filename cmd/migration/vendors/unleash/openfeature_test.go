package unleash_test

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors/unleash"
)

func TestOpenFeature(t *testing.T) {
	raw := `{"version":2,"features":[
	{"name":"plain","enabled":true,"strategies":[{"name":"userWithId","parameters":{"userIds":"ann"}}]},
	{"name":"number","enabled":true,"strategies":[{"name":"default"}],"variants":[{"name":"n","weight":1000,"payload":{"type":"number","value":"4.5"}}]},
	{"name":"not-number","enabled":true,"strategies":[{"name":"default"}],"variants":[{"name":"n","weight":1000,"payload":{"type":"number","value":"x"}}]},
	{"name":"text","enabled":true,"strategies":[{"name":"default"}],"variants":[{"name":"t","weight":1000,"payload":{"type":"string","value":"12"}}]},
	{"name":"no-payload","enabled":true,"strategies":[{"name":"default"}],"variants":[{"name":"v","weight":1000}]}]}`
	file, _, err := unleash.Vendor{}.Import([]byte(raw))
	require.NoError(t, err)
	en, err := engine.New(file, unleash.Vendor{}.Dialect())
	require.NoError(t, err)
	tests := []struct {
		flag    string
		ctx     map[string]any
		value   any
		variant string
	}{
		{"plain", map[string]any{"targetingKey": "ann"}, true, "enabled"},
		{"plain", map[string]any{"targetingKey": "bob"}, false, "disabled"},
		{"plain", map[string]any{"targetingKey": "bob", "userId": "ann"}, true, "enabled"},
		{"plain", nil, false, "disabled"},
		{"number", nil, json.Number("4.5"), "n"},
		{"not-number", nil, "x", "n"},
		{"text", nil, "12", "t"},
		{"no-payload", nil, true, "v"},
	}
	for _, tt := range tests {
		value, variant := unleash.Vendor{}.ToOpenFeature(en.Evaluate(tt.flag, unleash.Vendor{}.FromOpenFeature(tt.ctx)))
		assert.Equal(t, tt.value, value, tt.flag)
		assert.Equal(t, tt.variant, variant, tt.flag)
	}
}

// For the SDKs, a flag is off when nothing in it gives an answer. OpenFeature says the same, and not that the application
// must use its default value.
func TestNothingServed(t *testing.T) {
	const on = `if: {attribute: userId, op: IN, values: [ann]}, variation: enabled`
	const variations = `variations: {enabled: {enabled: true}, disabled: {enabled: false}}`
	tests := []struct{ name, flag, reason string }{
		{"written", `targeting: [{` + on + `}], offVariation: disabled, defaultRule: {variation: disabled}`, "DEFAULT"},
		{"no defaultRule", `targeting: [{` + on + `}], offVariation: disabled`, "DEFAULT"},
		{"no offVariation", `requires: [{flag: unknown, variations: [enabled]}], defaultRule: {variation: enabled}`, "DISABLED"},
		{"off", `disable: true`, "DISABLED"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "flags.yaml")
			require.NoError(t, os.WriteFile(path, []byte("formatVersion: 1\nsource: {vendor: unleash}\nflags:\n  f: {"+variations+
				", "+tt.flag+"}\n"), 0o600))
			url, _ := start(t, "    file: "+path)
			code, _, body := call(t, http.MethodPost, url+"/ofrep/v1/evaluate/flags/f", "Bearer "+serverToken,
				`{"context":{"targetingKey":"bob"}}`)
			assert.Equal(t, http.StatusOK, code, body)
			assert.JSONEq(t, `{"key":"f","value":false,"variant":"disabled","reason":"`+tt.reason+`"}`, body)
			code, _, body = call(t, http.MethodPost, url+"/ofrep/v1/evaluate/flags/other", "Bearer "+serverToken, "{}")
			assert.Equal(t, http.StatusNotFound, code, body)
		})
	}
}
