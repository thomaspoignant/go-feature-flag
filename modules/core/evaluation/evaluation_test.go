package evaluation_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/thomaspoignant/go-feature-flag/modules/core/evaluation"
	"github.com/thomaspoignant/go-feature-flag/modules/core/ffcontext"
	"github.com/thomaspoignant/go-feature-flag/modules/core/flag"
	"github.com/thomaspoignant/go-feature-flag/modules/core/model"
	"github.com/thomaspoignant/go-feature-flag/modules/core/testutils/testconvert"
)

func Test_evaluate(t *testing.T) {
	type wrappedFlag struct{ flag.Flag }
	ctx := ffcontext.NewEvaluationContext("user-1")
	static := func(value *any) *flag.InternalFlag {
		return &flag.InternalFlag{
			Variations:  &map[string]*any{"on": value},
			DefaultRule: &flag.Rule{VariationResult: testconvert.String("on")},
		}
	}
	targeted := static(testconvert.Interface("not an int"))
	(*targeted.Variations)["matched"] = testconvert.Interface(float64(3))
	targeted.Rules = &[]flag.Rule{{
		Query:           testconvert.String(`key eq "user-1" and env eq "prod"`),
		VariationResult: testconvert.String("matched"),
	}}

	child := static(testconvert.Interface("on value"))
	child.DependsOn = &[]flag.FlagDependency{{Name: "parent", Variation: "on"}}
	on := static(testconvert.Interface(true))
	(*on.Variations)["off"] = testconvert.Interface(false)
	off := *on
	off.DefaultRule = &flag.Rule{VariationResult: testconvert.String("off")}

	staticResult := func(value any) model.VariationResult[any] {
		return model.VariationResult[any]{
			Value:                 value,
			VariationType:         "on",
			Reason:                flag.ReasonStatic,
			TrackEvents:           true,
			Cacheable:             true,
			EvaluationContextUsed: ctx,
		}
	}
	disabledResult := func(reason flag.UnmetDependencyReason) model.VariationResult[any] {
		return model.VariationResult[any]{
			Value:                 "sdk default",
			VariationType:         flag.VariationSDKDefault,
			Reason:                flag.ReasonDisabled,
			TrackEvents:           true,
			Cacheable:             false,
			EvaluationContextUsed: ctx,
			Metadata: map[string]any{
				"unmetDependsOnFlagName": "parent",
				"unmetDependsOnReason":   reason,
			},
		}
	}
	const nilFlagError = "impossible to evaluate the flag: flag instance is nil"
	nilFlagResult := model.VariationResult[any]{
		Value:         true,
		VariationType: flag.VariationSDKDefault,
		Reason:        flag.ReasonError,
		ErrorCode:     flag.ErrorCodeGeneral,
		ErrorDetails:  nilFlagError,
		Failed:        true,
	}
	tests := []struct {
		name         string
		instance     flag.Flag
		parents      flag.ParentLookup
		expectedType string
		flagCtx      flag.Context
		want         model.VariationResult[any]
		wantErr      string
	}{
		{
			name:         "static boolean",
			instance:     on,
			expectedType: "bool",
			flagCtx:      flag.Context{DefaultSdkValue: false},
			want:         staticResult(true),
		},
		{
			name:         "explicit nil variation",
			instance:     static(nil),
			expectedType: "bool",
			flagCtx:      flag.Context{DefaultSdkValue: false},
			want:         staticResult(nil),
		},
		{
			name:         "float64 value with int expected",
			instance:     static(testconvert.Interface(float64(3))),
			expectedType: "int",
			flagCtx:      flag.Context{DefaultSdkValue: 0},
			want:         staticResult(3),
		},
		{
			name:         "targeting uses both contexts before converting to int",
			instance:     targeted,
			expectedType: "int",
			flagCtx:      flag.Context{DefaultSdkValue: 42, EvaluationContextEnrichment: map[string]any{"env": "prod"}},
			want: model.VariationResult[any]{
				Value:                 3,
				VariationType:         "matched",
				Reason:                flag.ReasonTargetingMatch,
				TrackEvents:           true,
				Cacheable:             true,
				EvaluationContextUsed: ffcontext.NewEvaluationContextBuilder("user-1").AddCustom("env", "prod").Build(),
			},
		},
		{
			name:         "float64 value with float expected",
			instance:     static(testconvert.Interface(3.5)),
			expectedType: "float",
			flagCtx:      flag.Context{DefaultSdkValue: 0},
			want:         staticResult(3.5),
		},
		{
			name:         "matching parent",
			instance:     child,
			expectedType: "string",
			parents:      flag.Parents[*flag.InternalFlag]{"parent": on},
			flagCtx:      flag.Context{DefaultSdkValue: "sdk default"},
			want: model.VariationResult[any]{
				Value:                 "on value",
				VariationType:         "on",
				Reason:                flag.ReasonStatic,
				TrackEvents:           true,
				Cacheable:             false,
				EvaluationContextUsed: ctx,
			},
		},
		{
			name:         "mismatched parent",
			instance:     child,
			expectedType: "string",
			parents:      flag.Parents[*flag.InternalFlag]{"parent": &off},
			flagCtx:      flag.Context{DefaultSdkValue: "sdk default"},
			want:         disabledResult(flag.DependencyReasonVariationNotMet),
		},
		{
			name:         "missing parent",
			instance:     child,
			expectedType: "string",
			flagCtx:      flag.Context{DefaultSdkValue: "sdk default"},
			want:         disabledResult(flag.DependencyReasonParentNotFound),
		},
		{
			name:         "nil flag",
			expectedType: "bool",
			flagCtx:      flag.Context{DefaultSdkValue: true},
			want:         nilFlagResult,
			wantErr:      nilFlagError,
		},
		{
			name:         "typed nil InternalFlag",
			instance:     (*flag.InternalFlag)(nil),
			expectedType: "bool",
			flagCtx:      flag.Context{DefaultSdkValue: true},
			want:         nilFlagResult,
			wantErr:      nilFlagError,
		},
		{
			name:         "typed nil custom flag",
			instance:     (*wrappedFlag)(nil),
			expectedType: "bool",
			flagCtx:      flag.Context{DefaultSdkValue: true},
			want:         nilFlagResult,
			wantErr:      nilFlagError,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			query := evaluation.EvaluateQuery[any]{
				FlagInstance:  tt.instance,
				FlagName:      "my-flag",
				EvaluationCtx: ctx,
				FlagCtx:       tt.flagCtx,
				ExpectedType:  tt.expectedType,
			}
			got, err := evaluation.EvaluateWithParents(query, tt.parents)
			if tt.wantErr != "" {
				assert.EqualError(t, err, tt.wantErr)
			} else {
				assert.NoError(t, err)
			}
			assert.Equal(t, tt.want, got)

			// The Go provider still uses Evaluate. Its explicit default takes precedence.
			if tt.parents == nil && tt.wantErr == "" {
				legacyCtx := tt.flagCtx
				legacyCtx.DefaultSdkValue = -1
				got, err = evaluation.Evaluate(
					tt.instance, "my-flag", ctx, legacyCtx, tt.expectedType, tt.flagCtx.DefaultSdkValue)
				assert.NoError(t, err)
				assert.Equal(t, tt.want, got)
			}
		})
	}
}

func Test_evaluate_typeMisMatch(t *testing.T) {
	ctx := ffcontext.NewEvaluationContext("user-1")
	const wrongDefault = `invalid SDK default for flag "my-flag": got string, want int`
	tests := []struct {
		name       string
		variation  any
		sdkDefault any
		want       model.VariationResult[int]
		wantErr    string
	}{
		{
			name:       "wrong variation type",
			variation:  true,
			sdkDefault: 42,
			want: model.VariationResult[int]{
				VariationType:         flag.VariationSDKDefault,
				Failed:                true,
				Reason:                flag.ReasonError,
				ErrorCode:             flag.ErrorCodeTypeMismatch,
				Value:                 42,
				TrackEvents:           true,
				EvaluationContextUsed: ctx,
			},
			wantErr: "wrong variation used for flag my-flag",
		},
		{
			name:       "wrong SDK default type",
			variation:  1,
			sdkDefault: "wrong type",
			want: model.VariationResult[int]{
				VariationType: flag.VariationSDKDefault,
				Failed:        true,
				Reason:        flag.ReasonError,
				ErrorCode:     flag.ErrorCodeTypeMismatch,
				ErrorDetails:  wrongDefault,
			},
			wantErr: wrongDefault,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := &flag.InternalFlag{
				Variations:  &map[string]*any{"on": testconvert.Interface(tt.variation)},
				DefaultRule: &flag.Rule{VariationResult: testconvert.String("on")},
			}
			query := evaluation.EvaluateQuery[int]{
				FlagInstance:  f,
				FlagName:      "my-flag",
				EvaluationCtx: ctx,
				FlagCtx:       flag.Context{DefaultSdkValue: tt.sdkDefault},
				ExpectedType:  "int",
			}
			got, err := evaluation.EvaluateWithParents(query, nil)
			assert.EqualError(t, err, tt.wantErr)
			assert.Equal(t, tt.want, got)

			if fallback, ok := tt.sdkDefault.(int); ok {
				got, err = evaluation.Evaluate(f, "my-flag", ctx, flag.Context{DefaultSdkValue: -1}, "int", fallback)
				assert.EqualError(t, err, tt.wantErr)
				assert.Equal(t, tt.want, got)
			}
		})
	}
}

func Test_evaluate_int64Variation(t *testing.T) {
	tests := []struct {
		name      string
		variation int64
		wantInt   int
		wantFloat float64
	}{
		{name: "positive value", variation: 3, wantInt: 3, wantFloat: 3},
		{name: "zero", variation: 0, wantInt: 0, wantFloat: 0},
		{name: "negative value", variation: -7, wantInt: -7, wantFloat: -7},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := &flag.InternalFlag{
				Variations:  &map[string]*any{"on": testconvert.Interface(tt.variation)},
				DefaultRule: &flag.Rule{VariationResult: testconvert.String("on")},
			}
			evalCtx := ffcontext.NewEvaluationContext("e22a40e0-28fa-413c-aef8-4dc6a27593b7")

			gotInt, err := evaluation.Evaluate[int](f, "my-flag", evalCtx, flag.Context{}, "int", 42)
			assert.NoError(t, err)
			assert.Equal(t, tt.wantInt, gotInt.Value)
			assert.Equal(t, "on", gotInt.VariationType)
			assert.Equal(t, flag.ReasonStatic, gotInt.Reason)

			gotFloat, err := evaluation.Evaluate[float64](f, "my-flag", evalCtx, flag.Context{}, "float64", 42.5)
			assert.NoError(t, err)
			assert.Equal(t, tt.wantFloat, gotFloat.Value)
			assert.Equal(t, "on", gotFloat.VariationType)
		})
	}
}

func Test_evaluate_int64RawVariationIsNotConverted(t *testing.T) {
	const large = int64(9007199254740993)
	f := &flag.InternalFlag{
		Variations:  &map[string]*any{"on": testconvert.Interface(large)},
		DefaultRule: &flag.Rule{VariationResult: testconvert.String("on")},
	}
	evalCtx := ffcontext.NewEvaluationContext("e22a40e0-28fa-413c-aef8-4dc6a27593b7")

	tests := []struct {
		name     string
		fallback any
	}{
		{name: "float fallback", fallback: 42.5},
		{name: "nil fallback", fallback: nil},
		{name: "int fallback", fallback: 42},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := evaluation.Evaluate[any](f, "my-flag", evalCtx, flag.Context{}, "interface{}", tt.fallback)
			assert.NoError(t, err)
			assert.Equal(t, large, got.Value)
		})
	}
}

func Test_evaluate_typeMismatchReturnsACopyOfTheMetadata(t *testing.T) {
	f := &flag.InternalFlag{
		Variations:  &map[string]*any{"on": testconvert.Interface("not-a-bool")},
		DefaultRule: &flag.Rule{VariationResult: testconvert.String("on")},
		Metadata:    &map[string]any{"description": "a string flag"},
	}
	query := evaluation.EvaluateQuery[bool]{
		FlagInstance:  f,
		FlagName:      "my-flag",
		EvaluationCtx: ffcontext.NewEvaluationContext("user-1"),
		FlagCtx:       flag.Context{DefaultSdkValue: false},
		ExpectedType:  "bool",
	}
	res, err := evaluation.EvaluateWithParents(query, nil)
	assert.Error(t, err)
	assert.Equal(t, flag.ErrorCodeTypeMismatch, res.ErrorCode)

	res.Metadata["added_by_caller"] = true
	assert.Equal(t, map[string]any{"description": "a string flag"}, f.GetMetadata())
}

func Test_EvaluateWithParents_sdkDefault(t *testing.T) {
	disabled := flag.Parents[*flag.InternalFlag]{"parent": {Disable: testconvert.Bool(true)}}
	broken := flag.Parents[*flag.InternalFlag]{"parent": {BucketingKey: testconvert.String("missing")}}

	assertSDKDefault(t, disabled, "int", 42)
	assertSDKDefault(t, nil, "int", 0)
	assertSDKDefault(t, broken, "bool", true)
	assertSDKDefault(t, nil, "string", "on")
	assertSDKDefault(t, nil, "object", map[string]any{"enabled": true})
	assertSDKDefault(t, nil, "object", map[string]any(nil))
	assertSDKDefault[any](t, nil, "interface{}", nil)
}

func assertSDKDefault[T model.JSONType](t *testing.T, parents flag.ParentLookup, expectedType string, fallback T) {
	t.Helper()
	query := evaluation.EvaluateQuery[T]{
		FlagInstance: &flag.InternalFlag{
			DependsOn:   &[]flag.FlagDependency{{Name: "parent", Variation: "on"}},
			Variations:  &map[string]*any{"active": testconvert.Interface(1)},
			DefaultRule: &flag.Rule{VariationResult: testconvert.String("active")},
		},
		FlagName:      "child",
		EvaluationCtx: ffcontext.NewEvaluationContext("user-1"),
		FlagCtx:       flag.Context{DefaultSdkValue: fallback},
		ExpectedType:  expectedType,
	}
	got, err := evaluation.EvaluateWithParents(query, parents)
	assert.NoError(t, err)
	assert.Equal(t, fallback, got.Value)
	assert.Equal(t, flag.VariationSDKDefault, got.VariationType)
	assert.Equal(t, flag.ReasonDisabled, got.Reason)
	assert.False(t, got.Failed)
	assert.Empty(t, got.ErrorCode)
}
