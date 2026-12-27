package evaluation

// This package is moved from the modules/evaluation package to the modules/core package.
// It will be now part of the modules/core package.
// The old package is still available for backward compatibility, but will not be maintained anymore.
import (
	"errors"
	"fmt"
	"reflect"

	"github.com/thomaspoignant/go-feature-flag/modules/core/ffcontext"
	"github.com/thomaspoignant/go-feature-flag/modules/core/flag"
	"github.com/thomaspoignant/go-feature-flag/modules/core/model"
)

const errorWrongVariation = "wrong variation used for flag %v"

// EvaluateQuery holds what EvaluateWithParents needs to evaluate a flag.
type EvaluateQuery[T model.JSONType] struct {
	FlagInstance    flag.Flag
	FlagName        string
	EvaluationCtx   ffcontext.Context
	FlagCtx         flag.Context
	ExpectedType    string
	SdkDefaultValue T
}

// Deprecated: Use EvaluateWithParents instead. If you don't need to evaluate with parents, set parents to nil.
// Evaluate evaluates a flag with the given key, evaluation context, flag context, expected type and SDK default value.
// It returns the variation result and an error if the evaluation fails.
func Evaluate[T model.JSONType](
	f flag.Flag,
	flagKey string,
	evaluationCtx ffcontext.Context,
	flagCtx flag.Context,
	expectedType string,
	sdkDefaultValue T) (model.VariationResult[T], error) {
	return EvaluateWithParents(EvaluateQuery[T]{
		FlagInstance:    f,
		FlagName:        flagKey,
		EvaluationCtx:   evaluationCtx,
		FlagCtx:         flagCtx,
		ExpectedType:    expectedType,
		SdkDefaultValue: sdkDefaultValue,
	}, nil)
}

// EvaluateWithParents evaluates the query using the supplied direct parents.
// Pass nil when no parents are available.
func EvaluateWithParents[T model.JSONType](
	q EvaluateQuery[T], parentFlags flag.ParentLookup) (model.VariationResult[T], error) {
	if isNilFlag(q.FlagInstance) {
		return model.VariationResult[T]{
			Value:         q.SdkDefaultValue,
			VariationType: flag.VariationSDKDefault,
			Reason:        flag.ReasonError,
			ErrorCode:     flag.ErrorCodeGeneral,
			ErrorDetails:  "impossible to evaluate the flag: flag instance is nil",
			Failed:        true,
		}, errors.New("impossible to evaluate the flag: flag instance is nil")
	}
	flagValue, resolutionDetails := q.FlagInstance.ValueWithParents(q.FlagName, q.EvaluationCtx, q.FlagCtx, parentFlags)
	var convertedValue any
	switch value := flagValue.(type) {
	case float64:
		// this part ensures that we convert float64 value into int if we call IntVariation on a float64 value.
		if q.ExpectedType == "int" {
			convertedValue = int(value)
		} else {
			convertedValue = value
		}
	default:
		convertedValue = value
	}

	var v T
	switch val := convertedValue.(type) {
	case T:
		v = val
	default:
		if val != nil {
			return model.VariationResult[T]{
				Value:         q.SdkDefaultValue,
				VariationType: flag.VariationSDKDefault,
				Reason:        flag.ReasonError,
				ErrorCode:     flag.ErrorCodeTypeMismatch,
				Failed:        true,
				TrackEvents:   q.FlagInstance.IsTrackEvents(),
				Version:       q.FlagInstance.GetVersion(),
				Metadata:      q.FlagInstance.GetMetadata(),
				// The type mismatch is detected after the evaluation, which used the enriched context.
				EvaluationContextUsed: resolutionDetails.EvaluationContextUsed,
			}, fmt.Errorf(errorWrongVariation, q.FlagName)
		}
	}
	return model.VariationResult[T]{
		Value:                 v,
		VariationType:         resolutionDetails.Variant,
		Reason:                resolutionDetails.Reason,
		ErrorCode:             resolutionDetails.ErrorCode,
		ErrorDetails:          resolutionDetails.ErrorMessage,
		Failed:                resolutionDetails.ErrorCode != "",
		TrackEvents:           q.FlagInstance.IsTrackEvents(),
		Version:               q.FlagInstance.GetVersion(),
		Cacheable:             resolutionDetails.Cacheable,
		Metadata:              resolutionDetails.Metadata,
		EvaluationContextUsed: resolutionDetails.EvaluationContextUsed,
	}, nil
}

// isNilFlag reports whether the flag is missing, including a typed nil pointer
// stored in the flag.Flag interface.
func isNilFlag(f flag.Flag) bool {
	switch v := f.(type) {
	case *flag.InternalFlag:
		return v == nil
	case nil:
		return true
	default:
		value := reflect.ValueOf(v)
		return value.Kind() == reflect.Pointer && value.IsNil()
	}
}
