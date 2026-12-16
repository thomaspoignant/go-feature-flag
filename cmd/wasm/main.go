package main

import (
	"fmt"

	"github.com/thomaspoignant/go-feature-flag/cmd/wasm/evaluator"
	"github.com/thomaspoignant/go-feature-flag/cmd/wasm/helpers"
	"github.com/thomaspoignant/go-feature-flag/modules/core/flag"
)

// main is the entry point for the wasm module.
// we should keep it to be make sure that the module
// is a valid wasm module for tinygo.
func main() {
	// We keep this main empty because it is required by the tinygo when building wasm.
}

// evaluatePanicBuffer holds the pre-serialized GENERAL error that evaluate
// returns when the output-copy path panics, so that path allocates nothing and
// never calls back into helpers that might panic again.
//
// It has to be its own package-level variable: helpers.lastOutput is a single
// slot that every successful evaluation overwrites, so it cannot keep this
// buffer reachable. Without a root here the bytes behind evaluatePanicOutput
// could be collected, and a bare uint64 is not a reference the GC can follow.
var evaluatePanicBuffer = []byte(evaluator.ErrorResult(
	flag.ErrorCodeGeneral,
	"recovered from panic during evaluation",
))

// evaluatePanicOutput is the packed pointer/length of evaluatePanicBuffer.
// WasmCopyBufferToMemory points at the slice it is given rather than copying,
// so this stays valid for the lifetime of the instance.
var evaluatePanicOutput = helpers.WasmCopyBufferToMemory(evaluatePanicBuffer)

// nolint: unused
// evaluate is the entry point for the wasm module.
// what it does is:
// 1. read the input from the memory
// 2. call the evaluator.Evaluate function
// 3. write the result to the memory
//
//export evaluate
func evaluate(valuePosition *uint32, length uint32) (result uint64) {
	// The copy into module memory runs outside safeEvaluation's recover; a
	// panic here must not trap either (a trap poisons the instance), so return
	// the pre-serialized GENERAL error instead of 0.
	defer func() {
		if recover() != nil {
			result = evaluatePanicOutput
		}
	}()
	return helpers.WasmCopyBufferToMemory([]byte(safeEvaluation(valuePosition, length)))
}

// evaluationFn is an indirection over evaluator.Evaluate so tests can exercise
// the panic-recovery path of safeEvaluation.
var evaluationFn = evaluator.Evaluate

// safeEvaluation wraps the evaluation so that any Go panic becomes a
// structured error result instead of a WASM trap. A trap must be avoided:
// it leaves the module's shadow stack pointer unrestored, which permanently
// poisons the instance (every later call faults inside malloc). Note that
// recover cannot catch a stack-overflow trap itself — that is what the
// nesting-depth guards in evaluator.Evaluate are for.
func safeEvaluation(valuePosition *uint32, length uint32) (result string) {
	defer func() {
		if r := recover(); r != nil {
			result = evaluator.ErrorResult(flag.ErrorCodeGeneral,
				fmt.Sprintf("recovered from panic during evaluation: %v", r))
		}
	}()
	input := helpers.WasmReadBufferFromMemory(valuePosition, length)
	return evaluationFn(string(input))
}
