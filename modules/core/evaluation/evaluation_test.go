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
	type args struct {
		flag            flag.Flag
		flagKey         string
		evaluationCtx   ffcontext.Context
		flagCtx         flag.Context
		expectedType    string
		sdkDefaultValue any
	}
	tests := []struct {
		name         string
		args         args
		want         model.VariationResult[any]
		errAssertion assert.ErrorAssertionFunc
	}{
		{
			name: "Test with a rule name",
			args: args{
				flag: &flag.InternalFlag{
					Variations: &map[string]*any{
						"on":  testconvert.Interface(true),
						"off": testconvert.Interface(false),
					},
					DefaultRule: &flag.Rule{
						VariationResult: testconvert.String("on"),
					},
				},
				flagKey:         "my-flag",
				evaluationCtx:   ffcontext.NewEvaluationContext("e22a40e0-28fa-413c-aef8-4dc6a27593b7"),
				flagCtx:         flag.Context{},
				expectedType:    "bool",
				sdkDefaultValue: false,
			},
			want: model.VariationResult[any]{
				TrackEvents:   true,
				VariationType: "on",
				Failed:        false,
				Reason:        flag.ReasonStatic,
				Value:         true,
				Cacheable:     true,
			},
			errAssertion: assert.NoError,
		},
		{
			name: "Test with nil value",
			args: args{
				flag: &flag.InternalFlag{
					Variations: &map[string]*any{
						"on":  nil,
						"off": nil,
					},
					DefaultRule: &flag.Rule{
						VariationResult: testconvert.String("on"),
					},
				},
				flagKey:         "my-flag",
				evaluationCtx:   ffcontext.NewEvaluationContext("e22a40e0-28fa-413c-aef8-4dc6a27593b7"),
				flagCtx:         flag.Context{},
				expectedType:    "bool",
				sdkDefaultValue: false,
			},
			want: model.VariationResult[any]{
				VariationType: "on",
				Failed:        false,
				Reason:        flag.ReasonStatic,
				Value:         nil,
				Cacheable:     true,
				TrackEvents:   true,
			},
			errAssertion: assert.NoError,
		},
		{
			name: "Test with float64 value and int expected",
			args: args{
				flag: &flag.InternalFlag{
					Variations: &map[string]*any{
						"on":  testconvert.Interface(float64(3)),
						"off": testconvert.Interface(float64(0)),
					},
					DefaultRule: &flag.Rule{
						VariationResult: testconvert.String("on"),
					},
				},
				flagKey:         "my-flag",
				evaluationCtx:   ffcontext.NewEvaluationContext("e22a40e0-28fa-413c-aef8-4dc6a27593b7"),
				flagCtx:         flag.Context{},
				expectedType:    "int",
				sdkDefaultValue: 0,
			},
			want: model.VariationResult[any]{
				VariationType: "on",
				Failed:        false,
				Reason:        flag.ReasonStatic,
				Value:         3,
				Cacheable:     true,
				TrackEvents:   true,
			},
			errAssertion: assert.NoError,
		},
		{
			name: "Test with float64 value and int expected",
			args: args{
				flag: &flag.InternalFlag{
					Variations: &map[string]*any{
						"on":  testconvert.Interface(float64(3)),
						"off": testconvert.Interface(float64(0)),
					},
					DefaultRule: &flag.Rule{
						VariationResult: testconvert.String("on"),
					},
				},
				flagKey:         "my-flag",
				evaluationCtx:   ffcontext.NewEvaluationContext("e22a40e0-28fa-413c-aef8-4dc6a27593b7"),
				flagCtx:         flag.Context{},
				expectedType:    "int",
				sdkDefaultValue: 0,
			},
			want: model.VariationResult[any]{
				VariationType: "on",
				Failed:        false,
				Reason:        flag.ReasonStatic,
				Value:         3,
				Cacheable:     true,
				TrackEvents:   true,
			},
			errAssertion: assert.NoError,
		},
		{
			name: "Test with float64 value and float expected",
			args: args{
				flag: &flag.InternalFlag{
					Variations: &map[string]*any{
						"on":  testconvert.Interface(float64(3.5)),
						"off": testconvert.Interface(float64(0.3)),
					},
					DefaultRule: &flag.Rule{
						VariationResult: testconvert.String("on"),
					},
				},
				flagKey:         "my-flag",
				evaluationCtx:   ffcontext.NewEvaluationContext("e22a40e0-28fa-413c-aef8-4dc6a27593b7"),
				flagCtx:         flag.Context{},
				expectedType:    "float",
				sdkDefaultValue: 0,
			},
			want: model.VariationResult[any]{
				VariationType: "on",
				Failed:        false,
				Reason:        flag.ReasonStatic,
				Value:         3.5,
				Cacheable:     true,
				TrackEvents:   true,
			},
			errAssertion: assert.NoError,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			query := evaluation.EvaluateQuery[any]{
				FlagInstance:    tt.args.flag,
				FlagName:        tt.args.flagKey,
				EvaluationCtx:   tt.args.evaluationCtx,
				FlagCtx:         tt.args.flagCtx,
				ExpectedType:    tt.args.expectedType,
				SdkDefaultValue: tt.args.sdkDefaultValue,
			}
			got, err := evaluation.EvaluateWithParents(query, nil)
			tt.errAssertion(t, err)
			if err == nil {
				assert.Equal(t, tt.args.evaluationCtx, got.EvaluationContextUsed)
				got.EvaluationContextUsed = nil
				assert.Equal(t, tt.want, got)
			}
		})
	}
}

func Test_evaluate_typeMisMatch(t *testing.T) {
	f := &flag.InternalFlag{
		Variations: &map[string]*any{
			"on":  testconvert.Interface(true),
			"off": testconvert.Interface(false),
		},
		DefaultRule: &flag.Rule{
			VariationResult: testconvert.String("on"),
		},
	}
	query := evaluation.EvaluateQuery[int]{
		FlagInstance:    f,
		FlagName:        "my-flag",
		EvaluationCtx:   ffcontext.NewEvaluationContext("e22a40e0-28fa-413c-aef8-4dc6a27593b7"),
		FlagCtx:         flag.Context{},
		ExpectedType:    "int",
		SdkDefaultValue: 42,
	}
	got, err := evaluation.EvaluateWithParents(query, nil)
	assert.Error(t, err)
	want := model.VariationResult[int]{
		VariationType: flag.VariationSDKDefault,
		Failed:        true,
		Reason:        flag.ReasonError,
		ErrorCode:     flag.ErrorCodeTypeMismatch,
		Value:         42,
		TrackEvents:   true,
		// The type mismatch is detected after the evaluation, which used this context.
		EvaluationContextUsed: ffcontext.NewEvaluationContext("e22a40e0-28fa-413c-aef8-4dc6a27593b7"),
	}
	assert.Equal(t, want, got)
}

func Test_evaluate_typeMismatchReturnsACopyOfTheMetadata(t *testing.T) {
	f := &flag.InternalFlag{
		Variations:  &map[string]*any{"on": testconvert.Interface("not-a-bool")},
		DefaultRule: &flag.Rule{VariationResult: testconvert.String("on")},
		Metadata:    &map[string]any{"description": "a string flag"},
	}
	query := evaluation.EvaluateQuery[bool]{
		FlagInstance:    f,
		FlagName:        "my-flag",
		EvaluationCtx:   ffcontext.NewEvaluationContext("user-1"),
		FlagCtx:         flag.Context{},
		ExpectedType:    "bool",
		SdkDefaultValue: false,
	}
	res, err := evaluation.EvaluateWithParents(query, nil)
	assert.Error(t, err)
	assert.Equal(t, flag.ErrorCodeTypeMismatch, res.ErrorCode)

	res.Metadata["added_by_caller"] = true
	assert.Equal(t, map[string]any{"description": "a string flag"}, f.GetMetadata())
}

func Test_evaluate_nilFlagInstance(t *testing.T) {
	type wrappedFlag struct{ flag.Flag }

	tests := []struct {
		name string
		flag flag.Flag
	}{
		{name: "nil flag instance", flag: nil},
		{name: "typed nil InternalFlag", flag: (*flag.InternalFlag)(nil)},
		{name: "typed nil custom flag", flag: (*wrappedFlag)(nil)},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			query := evaluation.EvaluateQuery[bool]{
				FlagInstance:    tt.flag,
				FlagName:        "my-flag",
				EvaluationCtx:   ffcontext.NewEvaluationContext("user-1"),
				FlagCtx:         flag.Context{},
				ExpectedType:    "bool",
				SdkDefaultValue: false,
			}

			got, err := evaluation.EvaluateWithParents(query, nil)
			assert.EqualError(t, err, "impossible to evaluate the flag: flag instance is nil")
			assert.Equal(t, model.VariationResult[bool]{
				Value:         false,
				VariationType: flag.VariationSDKDefault,
				Reason:        flag.ReasonError,
				ErrorCode:     flag.ErrorCodeGeneral,
				ErrorDetails:  "impossible to evaluate the flag: flag instance is nil",
				Failed:        true,
			}, got)
		})
	}
}

// Evaluate is deprecated, but the OpenFeature Go provider still calls it: it must forward all its arguments.
func Test_Evaluate_withoutParents(t *testing.T) {
	newFlag := func(dependsOn *[]flag.FlagDependency) *flag.InternalFlag {
		return &flag.InternalFlag{
			Variations: &map[string]*any{
				"matched": testconvert.Interface(float64(3)),
				"default": testconvert.Interface("not an int"),
			},
			Rules: &[]flag.Rule{{
				Query:           testconvert.String(`key eq "user-1" and env eq "prod"`),
				VariationResult: testconvert.String("matched"),
			}},
			DefaultRule: &flag.Rule{VariationResult: testconvert.String("default")},
			DependsOn:   dependsOn,
		}
	}
	tests := []struct {
		name          string
		flag          flag.Flag
		userKey       string
		wantValue     int
		wantVariation string
		wantReason    string
		wantErr       string
	}{
		{
			name:          "should use both contexts and convert the value to the expected type",
			flag:          newFlag(nil),
			userKey:       "user-1",
			wantValue:     3,
			wantVariation: "matched",
			wantReason:    flag.ReasonTargetingMatch,
		},
		{
			name:          "should return the SDK default value and name the flag on a type mismatch",
			flag:          newFlag(nil),
			userKey:       "user-2",
			wantValue:     42,
			wantVariation: flag.VariationSDKDefault,
			wantReason:    flag.ReasonError,
			wantErr:       "wrong variation used for flag my-flag",
		},
		{
			name:          "should disable a flag with a parent, because no parent is available",
			flag:          newFlag(&[]flag.FlagDependency{{Name: "parent", Variation: "on"}}),
			userKey:       "user-1",
			wantValue:     42,
			wantVariation: flag.VariationSDKDefault,
			wantReason:    flag.ReasonDisabled,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			flagCtx := flag.Context{
				EvaluationContextEnrichment: map[string]any{"env": "prod"},
				DefaultSdkValue:             42,
			}
			got, err := evaluation.Evaluate(
				tt.flag, "my-flag", ffcontext.NewEvaluationContext(tt.userKey), flagCtx, "int", 42)
			if tt.wantErr != "" {
				assert.EqualError(t, err, tt.wantErr)
			} else {
				assert.NoError(t, err)
			}
			assert.Equal(t, tt.wantValue, got.Value)
			assert.Equal(t, tt.wantVariation, got.VariationType)
			assert.Equal(t, tt.wantReason, got.Reason)
		})
	}
}
