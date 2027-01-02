package main

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/wasm/helpers"
)

func Test_main(_ *testing.T) {
	// just to make sure that the main function exists for tinygo
	main()
}

func Test_evaluatePanicOutput_isStructuredError(t *testing.T) {
	assert.NotZero(t, evaluatePanicOutput)

	outputPtr := uint32(evaluatePanicOutput >> 32)
	outputLen := uint32(evaluatePanicOutput & 0xFFFFFFFF)
	assert.NotZero(t, outputPtr)
	assert.Equal(t, uint32(len(evaluatePanicBuffer)), outputLen)

	var result map[string]any
	require.NoError(t, json.Unmarshal(evaluatePanicBuffer, &result))
	assert.Equal(t, "GENERAL", result["errorCode"])
	assert.Contains(t, result["errorDetails"], "recovered from panic during evaluation")

	// The panic buffer must be rooted by its own variable, not by
	// helpers.lastOutput, which every successful evaluation overwrites.
	// Re-packing it after an intervening output must yield the same pointer.
	helpers.WasmCopyBufferToMemory([]byte(`{"value":true}`))
	assert.Equal(t, evaluatePanicOutput, helpers.WasmCopyBufferToMemory(evaluatePanicBuffer))
}

func Test_safeEvaluation_recovers_from_panic(t *testing.T) {
	original := evaluationFn
	defer func() { evaluationFn = original }()
	evaluationFn = func(string) string { panic("boom during evaluation") }

	got := safeEvaluation((*uint32)(nil), 0)

	var result map[string]any
	require.NoError(t, json.Unmarshal([]byte(got), &result))
	assert.Equal(t, "GENERAL", result["errorCode"])
	assert.Contains(t, result["errorDetails"], "boom during evaluation")
}
