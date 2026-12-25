package evaluation

// This package is moved from the modules/evaluation package to the modules/core package.
// It will be now part of the modules/core package.
// The old package is still available for backward compatibility, but will not be maintained anymore.
import (
	"fmt"

	"github.com/thomaspoignant/go-feature-flag/modules/core/ffcontext"
	"github.com/thomaspoignant/go-feature-flag/modules/core/flag"
	"github.com/thomaspoignant/go-feature-flag/modules/core/model"
)

const errorWrongVariation = "wrong variation used for flag %v"

func Evaluate[T model.JSONType](
	f flag.Flag,
	flagKey string,
	evaluationCtx ffcontext.Context,
	flagCtx flag.Context,
	expectedType string,
	sdkDefaultValue T) (model.VariationResult[T], error) {
	flagValue, resolutionDetails := f.Value(flagKey, evaluationCtx, flagCtx)
	var convertedValue any
	switch value := flagValue.(type) {
	case float64:
		// this part ensures that we convert float64 value into int if we call IntVariation on a float64 value.
		if expectedType == "int" {
			convertedValue = int(value)
		} else {
			convertedValue = value
		}
	case int64:
		_, floatExpected := any(sdkDefaultValue).(float64)
		switch {
		case expectedType == "int" && int64(int(value)) == value:
			convertedValue = int(value)
		case floatExpected:
			convertedValue = float64(value)
		default:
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
				Value:         sdkDefaultValue,
				VariationType: flag.VariationSDKDefault,
				Reason:        flag.ReasonError,
				ErrorCode:     flag.ErrorCodeTypeMismatch,
				Failed:        true,
				TrackEvents:   f.IsTrackEvents(),
				Version:       f.GetVersion(),
				Metadata:      f.GetMetadata(),
				// The type mismatch is detected after the evaluation, which used the enriched context.
				EvaluationContextUsed: resolutionDetails.EvaluationContextUsed,
			}, fmt.Errorf(errorWrongVariation, flagKey)
		}
	}
	return model.VariationResult[T]{
		Value:                 v,
		VariationType:         resolutionDetails.Variant,
		Reason:                resolutionDetails.Reason,
		ErrorCode:             resolutionDetails.ErrorCode,
		ErrorDetails:          resolutionDetails.ErrorMessage,
		Failed:                resolutionDetails.ErrorCode != "",
		TrackEvents:           f.IsTrackEvents(),
		Version:               f.GetVersion(),
		Cacheable:             resolutionDetails.Cacheable,
		Metadata:              resolutionDetails.Metadata,
		EvaluationContextUsed: resolutionDetails.EvaluationContextUsed,
	}, nil
}
