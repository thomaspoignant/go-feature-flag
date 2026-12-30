package unleash_test

import (
	"encoding/json"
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
