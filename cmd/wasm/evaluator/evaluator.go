// Package evaluator evaluates a flag from the JSON input the WASM host sends.
// It holds everything but the WASM glue, so it can be tested and fuzzed like
// any Go package (package main cannot be imported by fuzzing tools).
package evaluator

import (
	"encoding/json"
	"fmt"

	"github.com/thomaspoignant/go-feature-flag/modules/core/evaluation"
	"github.com/thomaspoignant/go-feature-flag/modules/core/ffcontext"
	"github.com/thomaspoignant/go-feature-flag/modules/core/flag"
	"github.com/thomaspoignant/go-feature-flag/modules/core/model"
	"github.com/thomaspoignant/go-feature-flag/modules/core/utils"
)

// ErrorResult serializes a structured evaluation error the host can parse.
func ErrorResult(code flag.ErrorCode, details string) string {
	return model.VariationResult[any]{
		ErrorCode:    code,
		ErrorDetails: details,
	}.ToJsonStr()
}

// Evaluate unmarshals the input, evaluates the flag and returns the result as JSON.
func Evaluate(input string) string {
	if scanJSONDepth(input) > maxInputNestingDepth {
		return ErrorResult(flag.ErrorCodeParseError, fmt.Sprintf(
			"input JSON exceeds the maximum nesting depth (%d)", maxInputNestingDepth))
	}

	var evaluateInput EvaluateInput
	err := json.Unmarshal([]byte(input), &evaluateInput)
	if err != nil {
		return ErrorResult(flag.ErrorCodeParseError, err.Error())
	}

	if detail, over := firstQueryViolation(&evaluateInput.Flag); over {
		return ErrorResult(flag.ErrorCodeParseError, detail)
	}
	// The queries of the parents are evaluated too, so they can overflow the stack the same way.
	for _, dependency := range evaluateInput.Flag.GetDependsOn() {
		if detail, over := firstQueryViolation(evaluateInput.DependsOn[dependency.Name]); over {
			return ErrorResult(flag.ErrorCodeParseError, fmt.Sprintf("parent flag %q: %s", dependency.Name, detail))
		}
	}

	evalCtx := convertEvaluationCtx(evaluateInput.EvaluationCtx)

	// we don't care about the error here because the errorCode and errorDetails
	// contains information about the type of the error directly, no need to check the Go error.
	query := evaluation.EvaluateQuery[any]{
		FlagInstance:  &evaluateInput.Flag,
		FlagName:      evaluateInput.FlagKey,
		EvaluationCtx: evalCtx,
		FlagCtx:       evaluateInput.FlagContext,
		ExpectedType:  "interface{}",
	}

	c, _ := evaluation.EvaluateWithParents(query, evaluateInput.DependsOn)
	return c.ToJsonStr()
}

// convertEvaluationCtx converts the evaluation context from the input to a ffcontext.Context.
// Note: Empty targeting keys are now allowed - the core evaluation logic will determine
// if a targeting key is required based on whether the flag needs bucketing.
func convertEvaluationCtx(ctx map[string]any) ffcontext.Context {
	// Allow empty or missing targeting keys - core evaluation logic will handle requirements
	targetingKey := ""
	if key, ok := ctx["targetingKey"].(string); ok {
		targetingKey = key
	}

	// Create evaluation context (empty targeting key is allowed)
	evalCtx := utils.ConvertEvaluationCtxFromRequest(targetingKey, ctx)
	return evalCtx
}
