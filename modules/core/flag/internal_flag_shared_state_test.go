package flag_test

import (
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/modules/core/ffcontext"
	"github.com/thomaspoignant/go-feature-flag/modules/core/flag"
	"github.com/thomaspoignant/go-feature-flag/modules/core/testutils/testconvert"
)

// TestInternalFlag_Value_DoesNotModifySharedState evaluates one flag and one evaluation context
// from several goroutines, as happens with a flag held in the cache, and checks that neither of them
// is modified. Run with -race to also catch unsynchronised writes.
func TestInternalFlag_Value_DoesNotModifySharedState(t *testing.T) {
	future := "2100-01-01T00:00:00Z"
	datedCtx := func(key string) ffcontext.EvaluationContext {
		return ffcontext.NewEvaluationContextBuilder(key).
			AddCustom("gofeatureflag", map[string]any{"currentDateTime": future}).
			Build()
	}
	progressiveEnd := func(percentage *float64) *flag.InternalFlag {
		return &flag.InternalFlag{
			Variations: &map[string]*any{
				"A": testconvert.Interface("A"),
				"B": testconvert.Interface("B"),
			},
			DefaultRule: &flag.Rule{
				ProgressiveRollout: &flag.ProgressiveRollout{
					Initial: &flag.ProgressiveRolloutStep{
						Variation: testconvert.String("A"),
						Date:      testconvert.Time(time.Now().Add(-1 * time.Hour)),
					},
					End: &flag.ProgressiveRolloutStep{
						Variation:  testconvert.String("B"),
						Date:       testconvert.Time(time.Now().Add(1 * time.Hour)),
						Percentage: percentage,
					},
				},
			},
		}
	}

	tests := []struct {
		name        string
		flag        *flag.InternalFlag
		ctx         ffcontext.EvaluationContext
		flagContext flag.Context
		wantValue   any
		wantReason  flag.ResolutionReason
	}{
		{
			name: "disabled flag returns a copy of its metadata",
			flag: &flag.InternalFlag{
				Variations:  &map[string]*any{"on": testconvert.Interface(true)},
				DefaultRule: &flag.Rule{VariationResult: testconvert.String("on")},
				Metadata:    &map[string]any{"description": "off for now"},
				Disable:     testconvert.Bool(true),
			},
			ctx:         ffcontext.NewEvaluationContext("user-1"),
			flagContext: flag.Context{DefaultSdkValue: false},
			wantValue:   false,
			wantReason:  flag.ReasonDisabled,
		},
		{
			name: "missing targeting key returns a copy of the metadata",
			flag: &flag.InternalFlag{
				Variations: &map[string]*any{"on": testconvert.Interface(true), "off": testconvert.Interface(false)},
				DefaultRule: &flag.Rule{
					Percentages: &map[string]float64{"on": 50, "off": 50},
				},
				Metadata: &map[string]any{"description": "split"},
			},
			ctx:         ffcontext.NewEvaluationContext(""),
			flagContext: flag.Context{DefaultSdkValue: false},
			wantValue:   false,
			wantReason:  flag.ReasonError,
		},
		{
			name: "configuration error returns a copy of the metadata",
			flag: &flag.InternalFlag{
				Variations:  &map[string]*any{"on": testconvert.Interface(true)},
				DefaultRule: &flag.Rule{},
				Metadata:    &map[string]any{"description": "broken"},
			},
			ctx:         ffcontext.NewEvaluationContext("user-1"),
			flagContext: flag.Context{DefaultSdkValue: false},
			wantValue:   false,
			wantReason:  flag.ReasonError,
		},
		{
			name: "matching named rule adds its name to a copy of the metadata",
			flag: &flag.InternalFlag{
				Variations: &map[string]*any{"on": testconvert.Interface(true), "off": testconvert.Interface(false)},
				Rules: &[]flag.Rule{{
					Name:            testconvert.String("beta-users"),
					Query:           testconvert.String(`key eq "user-1"`),
					VariationResult: testconvert.String("on"),
				}},
				DefaultRule: &flag.Rule{VariationResult: testconvert.String("off")},
				Metadata:    &map[string]any{"description": "beta"},
			},
			ctx:         ffcontext.NewEvaluationContext("user-1"),
			flagContext: flag.Context{DefaultSdkValue: false},
			wantValue:   true,
			wantReason:  flag.ReasonTargetingMatch,
		},
		{
			name: "future scheduled step does not change the percentages of a rule added by an earlier step",
			flag: &flag.InternalFlag{
				Variations: &map[string]*any{
					"legacy": testconvert.Interface("legacy"),
					"new":    testconvert.Interface("new"),
				},
				DefaultRule: &flag.Rule{VariationResult: testconvert.String("legacy")},
				Scheduled: &[]flag.ScheduledStep{
					{
						Date: testconvert.Time(time.Now().Add(-24 * time.Hour)),
						InternalFlag: flag.InternalFlag{
							Rules: &[]flag.Rule{{
								Name:        testconvert.String("beta"),
								Query:       testconvert.String(`beta eq true`),
								Percentages: &map[string]float64{"new": 10, "legacy": 90},
							}},
						},
					},
					{
						Date: testconvert.Time(time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC)),
						InternalFlag: flag.InternalFlag{
							Rules: &[]flag.Rule{{
								Name:        testconvert.String("beta"),
								Percentages: &map[string]float64{"new": 100, "legacy": 0},
							}},
						},
					},
				},
			},
			ctx: ffcontext.NewEvaluationContextBuilder("user-1").
				AddCustom("beta", true).
				AddCustom("gofeatureflag", map[string]any{"currentDateTime": future}).
				Build(),
			flagContext: flag.Context{DefaultSdkValue: "default"},
			wantValue:   "new",
			wantReason:  flag.ReasonTargetingMatch,
		},
		{
			name: "future scheduled step does not change the progressive rollout of a rule added by an earlier step",
			flag: &flag.InternalFlag{
				Variations: &map[string]*any{
					"legacy": testconvert.Interface("legacy"),
					"new":    testconvert.Interface("new"),
				},
				DefaultRule: &flag.Rule{VariationResult: testconvert.String("legacy")},
				Scheduled: &[]flag.ScheduledStep{
					{
						Date: testconvert.Time(time.Now().Add(-24 * time.Hour)),
						InternalFlag: flag.InternalFlag{
							Rules: &[]flag.Rule{{
								Name: testconvert.String("ramp"),
								ProgressiveRollout: &flag.ProgressiveRollout{
									Initial: &flag.ProgressiveRolloutStep{
										Variation: testconvert.String("legacy"),
										Date:      testconvert.Time(time.Date(2090, 1, 1, 0, 0, 0, 0, time.UTC)),
									},
									End: &flag.ProgressiveRolloutStep{
										Variation: testconvert.String("new"),
										Date:      testconvert.Time(time.Date(2091, 1, 1, 0, 0, 0, 0, time.UTC)),
									},
								},
							}},
						},
					},
					{
						Date: testconvert.Time(time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC)),
						InternalFlag: flag.InternalFlag{
							Rules: &[]flag.Rule{{
								Name: testconvert.String("ramp"),
								ProgressiveRollout: &flag.ProgressiveRollout{
									Initial: &flag.ProgressiveRolloutStep{
										Date: testconvert.Time(time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)),
									},
									End: &flag.ProgressiveRolloutStep{
										Date:       testconvert.Time(time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC)),
										Percentage: testconvert.Float64(100),
									},
								},
							}},
						},
					},
				},
			},
			ctx:         datedCtx("user-1"),
			flagContext: flag.Context{DefaultSdkValue: "default"},
			wantValue:   "new",
			wantReason:  flag.ReasonTargetingMatchSplit,
		},
		{
			name: "scheduled steps updating default rule, variations, experimentation and base rule do not modify shared flag",
			flag: &flag.InternalFlag{
				Variations: &map[string]*any{
					"legacy": testconvert.Interface("legacy"),
					"new":    testconvert.Interface("new"),
				},
				Rules: &[]flag.Rule{{
					Name:        testconvert.String("canary"),
					Query:       testconvert.String(`canary eq true`),
					Percentages: &map[string]float64{"new": 10, "legacy": 90},
				}},
				DefaultRule: &flag.Rule{
					Percentages: &map[string]float64{"new": 0, "legacy": 100},
				},
				Experimentation: &flag.ExperimentationRollout{
					Start: testconvert.Time(time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)),
					End:   testconvert.Time(time.Date(2021, 1, 1, 0, 0, 0, 0, time.UTC)),
				},
				Metadata: &map[string]any{"owner": "core"},
				Scheduled: &[]flag.ScheduledStep{
					{
						Date: testconvert.Time(time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)),
						InternalFlag: flag.InternalFlag{
							Variations: &map[string]*any{"new": testconvert.Interface("v2")},
							Rules: &[]flag.Rule{{
								Name:        testconvert.String("canary"),
								Percentages: &map[string]float64{"new": 100, "legacy": -1},
							}},
							DefaultRule: &flag.Rule{
								Percentages: &map[string]float64{"new": 100, "legacy": -1},
							},
							Experimentation: &flag.ExperimentationRollout{
								End: testconvert.Time(time.Date(2101, 1, 1, 0, 0, 0, 0, time.UTC)),
							},
						},
					},
					{
						Date: testconvert.Time(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)),
						InternalFlag: flag.InternalFlag{
							Variations: &map[string]*any{"new": testconvert.Interface("v3")},
						},
					},
				},
			},
			ctx:         datedCtx("user-1"),
			flagContext: flag.Context{DefaultSdkValue: "default"},
			wantValue:   "v3",
			wantReason:  flag.ReasonDefault,
		},
		{
			name: "future-only scheduled steps leave flag unchanged under concurrent evaluation",
			flag: &flag.InternalFlag{
				Variations: &map[string]*any{
					"old": testconvert.Interface("old"),
					"new": testconvert.Interface("new"),
				},
				DefaultRule: &flag.Rule{VariationResult: testconvert.String("old")},
				Metadata:    &map[string]any{"version": 1},
				Scheduled: &[]flag.ScheduledStep{{
					Date: testconvert.Time(time.Date(2199, 1, 1, 0, 0, 0, 0, time.UTC)),
					InternalFlag: flag.InternalFlag{
						DefaultRule: &flag.Rule{VariationResult: testconvert.String("new")},
					},
				}},
			},
			ctx:         datedCtx("user-1"),
			flagContext: flag.Context{DefaultSdkValue: "default"},
			wantValue:   "old",
			wantReason:  flag.ReasonStatic,
		},
		{
			name:        "progressive rollout without end percentage keeps it unset",
			flag:        progressiveEnd(nil),
			ctx:         ffcontext.NewEvaluationContext("user-1"),
			flagContext: flag.Context{DefaultSdkValue: "default"},
			wantReason:  flag.ReasonSplit,
		},
		{
			name:        "progressive rollout with end percentage 0 keeps it at 0",
			flag:        progressiveEnd(testconvert.Float64(0)),
			ctx:         ffcontext.NewEvaluationContext("user-1"),
			flagContext: flag.Context{DefaultSdkValue: "default"},
			wantReason:  flag.ReasonSplit,
		},
		{
			name:        "progressive rollout with end percentage above 100 keeps its value",
			flag:        progressiveEnd(testconvert.Float64(150)),
			ctx:         ffcontext.NewEvaluationContext("user-1"),
			flagContext: flag.Context{DefaultSdkValue: "default"},
			wantReason:  flag.ReasonSplit,
		},
		{
			name: "enrichment is applied to the evaluation but not written into the caller's context",
			flag: &flag.InternalFlag{
				Variations: &map[string]*any{
					"on":  testconvert.Interface(true),
					"off": testconvert.Interface(false),
				},
				Rules: &[]flag.Rule{{
					Query:           testconvert.String(`env eq "production"`),
					VariationResult: testconvert.String("on"),
				}},
				DefaultRule: &flag.Rule{VariationResult: testconvert.String("off")},
			},
			ctx: ffcontext.NewEvaluationContextBuilder("user-1").AddCustom("plan", "pro").Build(),
			flagContext: flag.Context{
				DefaultSdkValue:             false,
				EvaluationContextEnrichment: map[string]any{"env": "production"},
			},
			wantValue:  true,
			wantReason: flag.ReasonTargetingMatch,
		},
		{
			name: "enrichment works with a zero value context",
			flag: &flag.InternalFlag{
				Variations: &map[string]*any{
					"on":  testconvert.Interface(true),
					"off": testconvert.Interface(false),
				},
				Rules: &[]flag.Rule{{
					Query:           testconvert.String(`env eq "production"`),
					VariationResult: testconvert.String("on"),
				}},
				DefaultRule: &flag.Rule{VariationResult: testconvert.String("off")},
			},
			ctx: ffcontext.EvaluationContext{},
			flagContext: flag.Context{
				DefaultSdkValue:             false,
				EvaluationContextEnrichment: map[string]any{"env": "production"},
			},
			wantValue:  true,
			wantReason: flag.ReasonTargetingMatch,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			flagBefore, err := json.Marshal(tt.flag)
			require.NoError(t, err)
			ctxBefore, err := json.Marshal(tt.ctx)
			require.NoError(t, err)

			const goroutines = 8
			var wg sync.WaitGroup
			wg.Add(goroutines)
			for range goroutines {
				go func() {
					defer wg.Done()
					for range 50 {
						value, details := tt.flag.Value("my-flag", tt.ctx, tt.flagContext)
						assert.Equal(t, tt.wantReason, details.Reason)
						if tt.wantValue != nil {
							assert.Equal(t, tt.wantValue, value)
						}
						// Callers own the returned metadata and may add to it (the OFREP handler does).
						if details.Metadata != nil {
							details.Metadata["added_by_caller"] = true
						}
					}
				}()
			}
			wg.Wait()

			flagAfter, err := json.Marshal(tt.flag)
			require.NoError(t, err)
			assert.JSONEq(t, string(flagBefore), string(flagAfter), "the flag must not be modified by an evaluation")
			ctxAfter, err := json.Marshal(tt.ctx)
			require.NoError(t, err)
			assert.JSONEq(t, string(ctxBefore), string(ctxAfter), "the evaluation context must not be modified")
		})
	}
}

func TestInternalFlag_Value_ScheduledVariationTypes(t *testing.T) {
	// This integer cannot be represented exactly by a float64.
	const large = int64(9007199254740993)
	step := func(year int, value any) flag.ScheduledStep {
		return flag.ScheduledStep{
			Date: testconvert.Time(time.Date(year, 1, 1, 0, 0, 0, 0, time.UTC)),
			InternalFlag: flag.InternalFlag{
				Variations: &map[string]*any{"limit": testconvert.Interface(value)},
			},
		}
	}
	f := &flag.InternalFlag{
		Variations:  &map[string]*any{"limit": testconvert.Interface(42)},
		DefaultRule: &flag.Rule{VariationResult: testconvert.String("limit")},
		Scheduled:   &[]flag.ScheduledStep{step(2026, large), step(2025, 1.5)},
	}
	tests := []struct {
		name string
		date string
		want any
	}{
		{name: "base integer", date: "2024-01-01T00:00:00Z", want: 42},
		{name: "floating point override", date: "2025-01-01T00:00:00Z", want: 1.5},
		{name: "latest override keeps integer precision", date: "2026-01-01T00:00:00Z", want: large},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := ffcontext.NewEvaluationContextBuilder("user-1").
				AddCustom("gofeatureflag", map[string]any{"currentDateTime": tt.date}).Build()
			got, details := f.Value("my-flag", ctx, flag.Context{})
			require.Equal(t, flag.ReasonStatic, details.Reason)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestInternalFlag_Value_ScheduledVariationDoesNotShareNestedValues(t *testing.T) {
	value := map[string]any{"limits": []any{42}}
	f := &flag.InternalFlag{
		Variations:  &map[string]*any{"plan": testconvert.Interface(map[string]any{})},
		DefaultRule: &flag.Rule{VariationResult: testconvert.String("plan")},
		Scheduled: &[]flag.ScheduledStep{{
			Date: testconvert.Time(time.Unix(0, 0)),
			InternalFlag: flag.InternalFlag{
				Variations: &map[string]*any{"plan": testconvert.Interface(value)},
			},
		}},
	}
	ctx := ffcontext.NewEvaluationContext("user-1")
	got, _ := f.Value("my-flag", ctx, flag.Context{})
	got.(map[string]any)["limits"].([]any)[0] = 0

	again, _ := f.Value("my-flag", ctx, flag.Context{})
	assert.Equal(t, map[string]any{"limits": []any{42}}, again)
}

func TestInternalFlag_Value_ScheduledRolloutPointerToNilSlice(t *testing.T) {
	f := &flag.InternalFlag{
		Variations:  &map[string]*any{"on": testconvert.Interface(true)},
		DefaultRule: &flag.Rule{VariationResult: testconvert.String("on")},
		Scheduled:   new([]flag.ScheduledStep),
	}
	value, details := f.Value("my-flag", ffcontext.NewEvaluationContext("user-1"), flag.Context{})
	assert.Equal(t, true, value)
	assert.Equal(t, flag.ReasonStatic, details.Reason)
}

// The enrichment is applied before the evaluation date is read, so the date used for scheduled
// steps is the same one the targeting rules see.
func TestInternalFlag_Value_EnrichmentAppliesToEvaluationDate(t *testing.T) {
	f := &flag.InternalFlag{
		Variations: &map[string]*any{
			"old": testconvert.Interface("old"),
			"new": testconvert.Interface("new"),
		},
		DefaultRule: &flag.Rule{VariationResult: testconvert.String("old")},
		Scheduled: &[]flag.ScheduledStep{{
			Date: testconvert.Time(time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC)),
			InternalFlag: flag.InternalFlag{
				DefaultRule: &flag.Rule{VariationResult: testconvert.String("new")},
			},
		}},
	}
	value, _ := f.Value("my-flag", ffcontext.NewEvaluationContext("user-1"), flag.Context{
		EvaluationContextEnrichment: map[string]any{
			"gofeatureflag": map[string]any{"currentDateTime": "2100-01-01T00:00:00Z"},
		},
	})
	assert.Equal(t, "new", value)
}

func TestInternalFlag_GetMetadata_ReturnsACopy(t *testing.T) {
	tests := []struct {
		name     string
		metadata *map[string]any
		want     map[string]any
	}{
		{name: "no metadata", metadata: nil, want: nil},
		{name: "empty metadata", metadata: &map[string]any{}, want: map[string]any{}},
		{
			name:     "with metadata",
			metadata: &map[string]any{"description": "my flag"},
			want:     map[string]any{"description": "my flag"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := &flag.InternalFlag{Metadata: tt.metadata}
			got := f.GetMetadata()
			assert.Equal(t, tt.want, got)
			if got != nil {
				got["added_by_caller"] = true
				assert.Equal(t, tt.want, f.GetMetadata(), "the flag metadata must not be modified")
			}
		})
	}
}

func TestInternalFlag_Value_EvaluationContextUsed(t *testing.T) {
	f := &flag.InternalFlag{
		Variations:  &map[string]*any{"on": testconvert.Interface(true)},
		DefaultRule: &flag.Rule{VariationResult: testconvert.String("on")},
	}
	tests := []struct {
		name       string
		ctx        ffcontext.Context
		enrichment map[string]any
		want       ffcontext.Context
	}{
		{
			name: "without enrichment, the caller's context is used",
			ctx:  ffcontext.NewEvaluationContextBuilder("user-1").AddCustom("plan", "pro").Build(),
			want: ffcontext.NewEvaluationContextBuilder("user-1").AddCustom("plan", "pro").Build(),
		},
		{
			name:       "with enrichment, the context used contains the caller's attributes and the enrichment",
			ctx:        ffcontext.NewEvaluationContextBuilder("user-1").AddCustom("plan", "pro").Build(),
			enrichment: map[string]any{"env": "production"},
			want: ffcontext.NewEvaluationContextBuilder("user-1").
				AddCustom("plan", "pro").
				AddCustom("env", "production").
				Build(),
		},
		{
			name: "without context, an empty context is used",
			ctx:  nil,
			want: ffcontext.NewEvaluationContext(""),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, details := f.Value("my-flag", tt.ctx, flag.Context{EvaluationContextEnrichment: tt.enrichment})
			assert.Equal(t, tt.want, details.EvaluationContextUsed)
		})
	}
}

func TestInternalFlag_Value_ScheduledMetadataPreservesTypes(t *testing.T) {
	// 9007199254740993 cannot be represented exactly as float64 (rounds to 9007199254740992 in JSON).
	const largeID = int64(9007199254740993)
	const count = 42

	makeFlag := func(steps *[]flag.ScheduledStep) *flag.InternalFlag {
		return &flag.InternalFlag{
			Variations: &map[string]*any{
				"old": testconvert.Interface("old"),
				"new": testconvert.Interface("new"),
			},
			DefaultRule: &flag.Rule{VariationResult: testconvert.String("old")},
			Metadata:    &map[string]any{"id": largeID, "count": count},
			Scheduled:   steps,
		}
	}

	stepDate := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	steps := []flag.ScheduledStep{{
		Date: testconvert.Time(stepDate),
		InternalFlag: flag.InternalFlag{
			DefaultRule: &flag.Rule{VariationResult: testconvert.String("new")},
		},
	}}

	tests := []struct {
		name      string
		flag      *flag.InternalFlag
		date      string
		wantValue string
	}{
		{
			name:      "no scheduled rollout",
			flag:      makeFlag(nil),
			date:      "2026-01-01T00:00:00Z",
			wantValue: "old",
		},
		{
			name:      "scheduled step not due yet",
			flag:      makeFlag(&steps),
			date:      "2026-01-01T00:00:00Z",
			wantValue: "old",
		},
		{
			name:      "scheduled step due",
			flag:      makeFlag(&steps),
			date:      "2026-07-01T00:00:00Z",
			wantValue: "new",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := ffcontext.NewEvaluationContextBuilder("user-1").
				AddCustom("gofeatureflag", map[string]any{"currentDateTime": tt.date}).
				Build()
			got, details := tt.flag.Value("my-flag", ctx, flag.Context{DefaultSdkValue: "default"})
			assert.Equal(t, tt.wantValue, got)
			assert.Equal(t, largeID, details.Metadata["id"])
			assert.Equal(t, count, details.Metadata["count"])
		})
	}
}
