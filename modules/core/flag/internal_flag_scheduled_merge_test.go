package flag_test

import (
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/modules/core/ffcontext"
	"github.com/thomaspoignant/go-feature-flag/modules/core/flag"
	"github.com/thomaspoignant/go-feature-flag/modules/core/testutils/testconvert"
)

// A rule added by one scheduled step and edited by a later step must not
// change the earlier step itself: evaluating after both steps must leave the
// flag configuration untouched for evaluations made between the two steps.
func TestInternalFlag_ScheduledStepDoesNotMutateRuleAddedByEarlierStep(t *testing.T) {
	step1 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	step2 := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	betweenSteps := time.Date(2026, 1, 15, 0, 0, 0, 0, time.UTC)
	afterSteps := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)

	tests := []struct {
		name  string
		added flag.Rule
		edit  flag.Rule
	}{
		{
			name: "percentages",
			added: flag.Rule{
				Name:        testconvert.String("rule1"),
				Query:       testconvert.String(`key eq "user"`),
				Percentages: &map[string]float64{"variation_A": 0, "variation_B": 100},
			},
			edit: flag.Rule{
				Name:        testconvert.String("rule1"),
				Percentages: &map[string]float64{"variation_A": 100, "variation_B": -1},
			},
		},
		{
			name: "progressive rollout",
			added: flag.Rule{
				Name:  testconvert.String("rule1"),
				Query: testconvert.String(`key eq "user"`),
				ProgressiveRollout: &flag.ProgressiveRollout{
					Initial: &flag.ProgressiveRolloutStep{
						Variation: testconvert.String("variation_B"),
						Date:      testconvert.Time(step1),
					},
					End: &flag.ProgressiveRolloutStep{
						Variation: testconvert.String("variation_B"),
						Date:      testconvert.Time(step1.Add(time.Hour)),
					},
				},
			},
			edit: flag.Rule{
				Name: testconvert.String("rule1"),
				ProgressiveRollout: &flag.ProgressiveRollout{
					Initial: &flag.ProgressiveRolloutStep{Variation: testconvert.String("variation_A")},
					End:     &flag.ProgressiveRolloutStep{Variation: testconvert.String("variation_A")},
				},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := flag.InternalFlag{
				Variations: &map[string]*any{
					"variation_A": testconvert.Interface("A"),
					"variation_B": testconvert.Interface("B"),
				},
				DefaultRule: &flag.Rule{VariationResult: testconvert.String("variation_B")},
				Scheduled: &[]flag.ScheduledStep{
					{
						InternalFlag: flag.InternalFlag{Rules: &[]flag.Rule{tt.added}},
						Date:         testconvert.Time(step1),
					},
					{
						InternalFlag: flag.InternalFlag{Rules: &[]flag.Rule{tt.edit}},
						Date:         testconvert.Time(step2),
					},
				},
			}

			eval := func(date time.Time) any {
				ctx := ffcontext.NewEvaluationContextBuilder("user").
					AddCustom("gofeatureflag", map[string]any{"currentDateTime": date.Format(time.RFC3339)}).
					Build()
				v, details := f.Value("flag", ctx, flag.Context{DefaultSdkValue: "sdk"})
				require.Empty(t, details.ErrorMessage)
				return v
			}

			assert.Equal(t, "B", eval(betweenSteps))
			assert.Equal(t, "A", eval(afterSteps))
			// The evaluation after step 2 must not have rewritten step 1.
			assert.Equal(t, "B", eval(betweenSteps))
		})
	}
}

// Evaluating such a flag concurrently must not write to the shared flag
// configuration (run with -race).
func TestInternalFlag_ScheduledStepEditingAddedRuleConcurrentEvaluation(t *testing.T) {
	step1 := time.Now().Add(-2 * time.Hour)
	step2 := time.Now().Add(-time.Hour)
	f := flag.InternalFlag{
		Variations: &map[string]*any{
			"variation_A": testconvert.Interface("A"),
			"variation_B": testconvert.Interface("B"),
		},
		DefaultRule: &flag.Rule{VariationResult: testconvert.String("variation_B")},
		Scheduled: &[]flag.ScheduledStep{
			{
				InternalFlag: flag.InternalFlag{Rules: &[]flag.Rule{{
					Name:        testconvert.String("rule1"),
					Query:       testconvert.String(`key eq "user"`),
					Percentages: &map[string]float64{"variation_A": 0, "variation_B": 100},
				}}},
				Date: testconvert.Time(step1),
			},
			{
				InternalFlag: flag.InternalFlag{Rules: &[]flag.Rule{{
					Name:        testconvert.String("rule1"),
					Percentages: &map[string]float64{"variation_A": 100, "variation_B": 0},
				}}},
				Date: testconvert.Time(step2),
			},
		},
	}

	var wg sync.WaitGroup
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			v, _ := f.Value("flag", ffcontext.NewEvaluationContext("user"), flag.Context{DefaultSdkValue: "sdk"})
			assert.Equal(t, "A", v)
		}()
	}
	wg.Wait()
}

// A Scheduled pointer that references a nil slice must not panic on evaluation:
// it survives the nil-pointer check, but the deep copy's json round-trip turns the
// nil slice into a nil pointer, so the evaluation must guard against it.
func TestInternalFlag_ScheduledPointerToNilSliceDoesNotPanic(t *testing.T) {
	var steps []flag.ScheduledStep // nil slice
	f := flag.InternalFlag{
		Variations: &map[string]*any{
			"variation_A": testconvert.Interface("A"),
			"variation_B": testconvert.Interface("B"),
		},
		DefaultRule: &flag.Rule{VariationResult: testconvert.String("variation_A")},
		Scheduled:   &steps,
	}

	assert.NotPanics(t, func() {
		v, details := f.Value("flag", ffcontext.NewEvaluationContext("user"),
			flag.Context{DefaultSdkValue: "sdk"})
		assert.Empty(t, details.ErrorMessage)
		assert.Equal(t, "A", v)
	})
}
