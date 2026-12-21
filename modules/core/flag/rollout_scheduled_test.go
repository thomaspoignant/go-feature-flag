package flag

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCloneScheduledValue_PreservesTypes(t *testing.T) {
	tests := []struct {
		name  string
		value any
	}{
		{name: "nil", value: nil},
		{name: "integer", value: 42},
		{name: "integer beyond float64 precision", value: int64(9007199254740993)},
		{name: "float", value: 1.5},
		{name: "boolean", value: true},
		{name: "string", value: "enabled"},
		{name: "nil object", value: map[string]any(nil)},
		{name: "empty object", value: map[string]any{}},
		{name: "nil array", value: []any(nil)},
		{name: "empty array", value: []any{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.value, cloneScheduledValue(tt.value))
		})
	}
}

func TestCloneScheduledValue_IsolatesNestedValues(t *testing.T) {
	const large int64 = 9007199254740993
	original := map[string]any{"plans": []any{map[string]any{"limit": large}, "basic"}}

	cloned := cloneScheduledValue(original)
	require.Equal(t, original, cloned)
	obj := cloned.(map[string]any)
	plans := obj["plans"].([]any)
	plans[0].(map[string]any)["limit"] = 0
	plans[1] = "premium"
	obj["enabled"] = true

	assert.Equal(t, map[string]any{"plans": []any{map[string]any{"limit": large}, "basic"}}, original)
}
