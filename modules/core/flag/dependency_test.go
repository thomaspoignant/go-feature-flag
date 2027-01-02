package flag_test

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/modules/core/ffcontext"
	"github.com/thomaspoignant/go-feature-flag/modules/core/flag"
	"github.com/thomaspoignant/go-feature-flag/modules/core/testutils/testconvert"
)

func TestInternalFlag_DependsOnWithScheduledRollouts(t *testing.T) {
	selectAt := time.Date(2027, 3, 1, 10, 0, 0, 0, time.UTC)
	defineAt := selectAt.Add(2 * time.Hour)
	childSwitch := defineAt.Add(time.Hour)
	parent := newDependencyTestFlag("off")
	parent.Scheduled = &[]flag.ScheduledStep{
		{
			Date:         &selectAt,
			InternalFlag: flag.InternalFlag{DefaultRule: &flag.Rule{VariationResult: testconvert.String("beta")}},
		},
		{
			Date:         &defineAt,
			InternalFlag: flag.InternalFlag{Variations: &map[string]*any{"beta": testconvert.Interface(true)}},
		},
	}
	child := newDependencyTestFlag("on")
	child.DependsOn = &[]flag.FlagDependency{{Name: "parent", Variation: "beta"}}
	child.Scheduled = &[]flag.ScheduledStep{{
		Date:         &childSwitch,
		InternalFlag: flag.InternalFlag{DefaultRule: &flag.Rule{VariationResult: testconvert.String("off")}},
	}}
	parents := flag.Parents[*flag.InternalFlag]{"parent": parent}
	require.NoError(t, child.IsValidWithParents(parents))

	tests := []struct {
		name        string
		date        time.Time
		wantParent  string
		wantChild   string
		unmetReason flag.UnmetDependencyReason
	}{
		{"before selection", selectAt.Add(-time.Second), "off", flag.VariationSDKDefault, flag.DependencyReasonVariationNotMet},
		{"at selection", selectAt, flag.VariationSDKDefault, flag.VariationSDKDefault, flag.DependencyReasonParentErrored},
		{"before definition", defineAt.Add(-time.Second), flag.VariationSDKDefault, flag.VariationSDKDefault, flag.DependencyReasonParentErrored},
		{"at definition", defineAt, "beta", "on", ""},
		{"child changes its own default", childSwitch, "beta", "off", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := ffcontext.NewEvaluationContextBuilder("user").
				AddCustom("gofeatureflag", ffcontext.GoffContextSpecifics{CurrentDateTime: &tt.date}).Build()
			options := flag.Context{DefaultSdkValue: false}
			value, details := parent.Value("parent", ctx, options)
			assert.Equal(t, tt.wantParent, details.Variant)
			if tt.unmetReason == flag.DependencyReasonParentErrored {
				assert.Equal(t, options.DefaultSdkValue, value)
				assert.Equal(t, flag.ReasonError, details.Reason)
				assert.Equal(t, flag.ErrorFlagConfiguration, details.ErrorCode)
				assert.Contains(t, details.ErrorMessage, "beta")
			} else {
				assert.Empty(t, details.ErrorCode)
			}

			value, details = child.ValueWithParents("child", ctx, options, parents)
			assert.Empty(t, details.ErrorCode)
			assert.False(t, details.Cacheable)
			assert.Equal(t, tt.wantChild, details.Variant)
			if tt.unmetReason != "" {
				assert.Equal(t, options.DefaultSdkValue, value)
				assert.Equal(t, flag.ReasonDisabled, details.Reason)
				assert.Equal(t, tt.unmetReason, details.Metadata["unmetDependsOnReason"])
				assert.Equal(t, "parent", details.Metadata["unmetDependsOnFlagName"])
				return
			}
			assert.Equal(t, tt.wantChild == "on", value)
			assert.Empty(t, details.Metadata)
		})
	}
}

type parentLookupFunc func(string) flag.Flag

func (lookup parentLookupFunc) Lookup(name string) flag.Flag {
	return lookup(name)
}

type recordingParent struct {
	flag.Flag
	evaluatedAt *time.Time
}

func (p *recordingParent) Value(name string, ctx ffcontext.Context, options flag.Context) (any, flag.ResolutionDetails) {
	p.evaluatedAt = ctx.ExtractGOFFProtectedFields().CurrentDateTime
	return p.Flag.Value(name, ctx, options)
}

func TestInternalFlag_ParentsShareEvaluationTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		switchAt := start.Add(time.Second)
		scheduled := func(before, after string) *flag.InternalFlag {
			f := newDependencyTestFlag(before)
			f.Scheduled = &[]flag.ScheduledStep{{
				Date:         &switchAt,
				InternalFlag: flag.InternalFlag{DefaultRule: &flag.Rule{VariationResult: &after}},
			}}
			return f
		}
		// The two parents are never on at the same time.
		first := scheduled("on", "off")
		second := &recordingParent{Flag: scheduled("off", "on")}
		child := newDependencyTestFlag("on")
		child.DependsOn = &[]flag.FlagDependency{
			{Name: "first", Variation: "on"},
			{Name: "second", Variation: "on"},
		}
		lookup := parentLookupFunc(func(name string) flag.Flag {
			if name == "first" {
				return first
			}
			time.Sleep(2 * time.Second) // Advance the virtual clock past the switch.
			return second
		})
		ctx := ffcontext.NewEvaluationContext("user")
		options := flag.Context{
			DefaultSdkValue:             false,
			EvaluationContextEnrichment: map[string]any{"env": "production"},
		}

		value, details := child.ValueWithParents("child", ctx, options, lookup)
		assert.Equal(t, false, value)
		assert.Equal(t, flag.ReasonDisabled, details.Reason)
		assert.Equal(t, "second", details.Metadata["unmetDependsOnFlagName"])
		assert.Equal(t, &start, second.evaluatedAt)
		assert.Equal(t, map[string]any{"env": "production"}, details.EvaluationContextUsed.GetCustom())
		assert.Nil(t, details.EvaluationContextUsed.ExtractGOFFProtectedFields().CurrentDateTime)
		assert.Empty(t, ctx.GetCustom())

		// A new evaluation must see the new time, even with the same inputs.
		_, details = child.ValueWithParents("child", ctx, options, lookup)
		assert.Equal(t, "first", details.Metadata["unmetDependsOnFlagName"])
	})
}

func TestInternalFlag_ChildUsesTimeBeforeParentLookup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		switchAt := start.Add(time.Second)
		end := switchAt.Add(time.Second)
		parent := &recordingParent{Flag: newDependencyTestFlag("on")}
		lookup := parentLookupFunc(func(string) flag.Flag {
			time.Sleep(3 * time.Second)
			return parent
		})
		child := newDependencyTestFlag("off")
		child.DependsOn = &[]flag.FlagDependency{{Name: "parent", Variation: "on"}}
		child.Experimentation = &flag.ExperimentationRollout{End: &end}
		child.DefaultRule = &flag.Rule{ProgressiveRollout: &flag.ProgressiveRollout{
			Initial: &flag.ProgressiveRolloutStep{
				Date: &switchAt, Variation: testconvert.String("on"), Percentage: testconvert.Float64(0),
			},
			End: &flag.ProgressiveRolloutStep{
				Date: &end, Variation: testconvert.String("off"), Percentage: testconvert.Float64(100),
			},
		}}
		ctx := ffcontext.NewEvaluationContext("user")
		options := flag.Context{DefaultSdkValue: false}

		value, details := child.ValueWithParents("child", ctx, options, lookup)
		assert.Equal(t, true, value)
		assert.Equal(t, "on", details.Variant)
		assert.Equal(t, ctx, details.EvaluationContextUsed)

		// Replaying with an explicit time must still use that time after the window ends.
		ctx.AddCustomAttribute("gofeatureflag", ffcontext.GoffContextSpecifics{CurrentDateTime: &start})
		_, details = child.ValueWithParents("child", ctx, options, lookup)
		assert.Equal(t, "on", details.Variant)
		assert.Equal(t, &start, parent.evaluatedAt)
	})
}

func TestInternalFlag_LooksUpParentsOnDemand(t *testing.T) {
	child := newDependencyTestFlag("on")
	ctx := ffcontext.NewEvaluationContext("user")
	var names []string
	lookup := parentLookupFunc(func(name string) flag.Flag {
		names = append(names, name)
		return nil
	})

	child.ValueWithParents("child", ctx, flag.Context{}, lookup)
	assert.Empty(t, names)

	child.DependsOn = &[]flag.FlagDependency{
		{Name: "release", Variation: "on"},
		{Name: "access", Variation: "on"},
	}
	_, details := child.ValueWithParents("child", ctx, flag.Context{}, lookup)
	assert.Equal(t, []string{"release"}, names)
	assert.Equal(t, flag.DependencyReasonParentNotFound, details.Metadata["unmetDependsOnReason"])
}

type parentWithError struct {
	flag.Flag
	reason    flag.ResolutionReason
	errorCode flag.ErrorCode
}

func (p parentWithError) Value(string, ffcontext.Context, flag.Context) (any, flag.ResolutionDetails) {
	return true, flag.ResolutionDetails{Variant: "on", Reason: p.reason, ErrorCode: p.errorCode}
}

func TestInternalFlag_ParentPercentageRollout(t *testing.T) {
	parent := newDependencyTestFlag("on")
	parent.DefaultRule = &flag.Rule{Percentages: &map[string]float64{"on": 50, "off": 50}}
	child := newDependencyTestFlag("on")
	child.DependsOn = &[]flag.FlagDependency{{Name: "parent", Variation: "on"}}
	parents := flag.Parents[*flag.InternalFlag]{"parent": parent}
	options := flag.Context{DefaultSdkValue: false}

	// Both keys land in different buckets for "parent" and "child".
	for _, key := range []string{"user-1", "user-3"} {
		t.Run(key, func(t *testing.T) {
			ctx := ffcontext.NewEvaluationContext(key)
			want, direct := parent.Value("parent", ctx, options)
			require.Equal(t, flag.ReasonSplit, direct.Reason)
			got, details := child.ValueWithParents("child", ctx, options, parents)
			assert.Equal(t, want, got)
			assert.False(t, details.Cacheable)
			if direct.Variant == "on" {
				assert.Equal(t, flag.ReasonStatic, details.Reason)
			} else {
				assert.Equal(t, flag.DependencyReasonVariationNotMet, details.Metadata["unmetDependsOnReason"])
			}
		})
	}
}

func newDependencyTestFlag(variation string) *flag.InternalFlag {
	return &flag.InternalFlag{
		Variations: &map[string]*any{
			"on":  testconvert.Interface(true),
			"off": testconvert.Interface(false),
		},
		DefaultRule: &flag.Rule{VariationResult: testconvert.String(variation)},
	}
}
