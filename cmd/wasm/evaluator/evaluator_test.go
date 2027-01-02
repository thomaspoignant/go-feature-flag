package evaluator

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/modules/core/flag"
	"github.com/thomaspoignant/go-feature-flag/modules/core/model"
)

func Test_Evaluate(t *testing.T) {
	tests := []struct {
		name          string
		inputLocation string
		wantLocation  string
	}{
		{
			name:          "Test with a valid input",
			inputLocation: "../testdata/local_evaluation_inputs/valid.json",
			wantLocation:  "../testdata/local_evaluation_outputs/valid.json",
		},
		{
			name:          "Test with invalid json input",
			inputLocation: "../testdata/local_evaluation_inputs/invalid.json",
			wantLocation:  "../testdata/local_evaluation_outputs/invalid.json",
		},
		{
			name:          "Test with invalid json input",
			inputLocation: "../testdata/local_evaluation_inputs/missing-targeting-key.json",
			wantLocation:  "../testdata/local_evaluation_outputs/missing-targeting-key.json",
		},
		{
			name:          "Test with a parent flag dependency that is met",
			inputLocation: "../testdata/local_evaluation_inputs/depends-on-parent-met.json",
			wantLocation:  "../testdata/local_evaluation_outputs/depends-on-parent-met.json",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			content, err := os.ReadFile(tt.inputLocation)
			require.NoError(t, err)
			want, err := os.ReadFile(tt.wantLocation)
			require.NoError(t, err)
			got := Evaluate(string(content))
			assert.JSONEq(t, string(want), got)
		})
	}
}

func TestEvaluateMissingParent(t *testing.T) {
	content, err := os.ReadFile("../testdata/local_evaluation_inputs/depends-on-parent-met.json")
	require.NoError(t, err)

	tests := []struct {
		name    string
		parents string
	}{
		{name: "no parent map"},
		{name: "missing parent", parents: `{}`},
		{name: "null parent", parents: `{"parent":null}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var input map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(content, &input))
			if tt.parents == "" {
				delete(input, "dependsOn")
			} else {
				input["dependsOn"] = json.RawMessage(tt.parents)
			}
			input["flagContext"] = json.RawMessage(`{"defaultSdkValue":true}`)
			data, err := json.Marshal(input)
			require.NoError(t, err)
			var result model.VariationResult[bool]
			require.NoError(t, json.Unmarshal([]byte(Evaluate(string(data))), &result))
			assert.True(t, result.Value)
			assert.Equal(t, flag.VariationSDKDefault, result.VariationType)
			assert.Equal(t, flag.ReasonDisabled, result.Reason)
			assert.Equal(t, "parent", result.Metadata["unmetDependsOnFlagName"])
			assert.Equal(t, flag.DependencyReasonParentNotFound, result.Metadata["unmetDependsOnReason"])
		})
	}
}

func TestEvaluateRejectsDependsOnInScheduledStep(t *testing.T) {
	const input = `{
		"flagKey": "child",
		"flag": {
			"variations": {"enabled": true},
			"defaultRule": {"variation": "enabled"},
			"scheduledRollout": [{
				"date": "2020-01-01T00:00:00Z",
				"dependsOn": [{"flag": "parent", "variation": "enabled"}]
			}]
		},
		"flagContext": {"defaultSdkValue": false}
	}`
	var result model.VariationResult[bool]
	require.NoError(t, json.Unmarshal([]byte(Evaluate(input)), &result))
	assert.False(t, result.Value)
	assert.True(t, result.Failed)
	assert.Equal(t, flag.ErrorFlagConfiguration, result.ErrorCode)
	assert.Contains(t, result.ErrorDetails, "scheduledRollout step 1")
}

// FuzzLocalEvaluation checks that any input yields a JSON result the host can
// parse, and never a panic (which would trap the WASM instance in production).
func FuzzLocalEvaluation(f *testing.F) {
	inputs, err := filepath.Glob("../testdata/local_evaluation_inputs/*.json")
	require.NoError(f, err)
	for _, input := range inputs {
		content, err := os.ReadFile(input)
		require.NoError(f, err)
		f.Add(string(content))
	}
	f.Fuzz(func(t *testing.T, input string) {
		got := Evaluate(input)
		assert.True(t, json.Valid([]byte(got)), "result is not valid JSON: %q", got)
	})
}
