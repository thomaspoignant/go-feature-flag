package flagsmith_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors/flagsmith"
)

func TestToOpenFeature(t *testing.T) {
	tests := []struct {
		name  string
		value any
		want  any
	}{
		{name: "text", value: map[string]any{"enabled": true, "value": "red"}, want: "red"},
		{name: "number", value: map[string]any{"enabled": true, "value": 0}, want: 0},
		{name: "no value, enabled", value: map[string]any{"enabled": true, "value": nil}, want: true},
		{name: "empty value, disabled", value: map[string]any{"enabled": false, "value": ""}, want: false},
		{name: "no answer", want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			value, variant := flagsmith.Vendor{}.ToOpenFeature(engine.Answer{Value: tt.value, Variation: "v"})
			assert.Equal(t, tt.want, value)
			assert.Equal(t, "v", variant)
		})
	}
}
