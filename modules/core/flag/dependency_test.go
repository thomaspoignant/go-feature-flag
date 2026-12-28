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

func TestInternalFlag_HasDependency(t *testing.T) {
	tests := []struct {
		name      string
		dependsOn *[]flag.FlagDependency
		want      bool
	}{
		{name: "absent", dependsOn: nil, want: false},
		{name: "empty", dependsOn: &[]flag.FlagDependency{}, want: false},
		{name: "one parent", dependsOn: &[]flag.FlagDependency{{Name: "parent", Variation: "on"}}, want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := flag.InternalFlag{DependsOn: tt.dependsOn}
			assert.Equal(t, tt.want, len(f.GetDependsOn()) > 0)
		})
	}
}

func TestInternalFlag_GetDependsOn_ReturnsACopy(t *testing.T) {
	child := newDependencyTestFlag("on")
	child.DependsOn = &[]flag.FlagDependency{{Name: "parent", Variation: "on"}}
	parents := flag.Parents[*flag.InternalFlag]{"parent": newDependencyTestFlag("off")}

	dependencies := child.GetDependsOn()
	require.Len(t, dependencies, 1)
	dependencies[0].Variation = "off"

	assert.Equal(t, []flag.FlagDependency{{Name: "parent", Variation: "on"}}, child.GetDependsOn())
	value, details := child.ValueWithParents("child", ffcontext.NewEvaluationContext("user"),
		flag.Context{DefaultSdkValue: false}, parents)
	assert.Equal(t, false, value)
	assert.Equal(t, flag.ReasonDisabled, details.Reason)
}

func TestInternalFlag_IsValidWithParents(t *testing.T) {
	child := newDependencyTestFlag("on")
	child.DependsOn = &[]flag.FlagDependency{
		{Name: "first", Variation: "on"},
		{Name: "second", Variation: "on"},
	}
	direct := newDependencyTestFlag("on")
	direct.DependsOn = &[]flag.FlagDependency{}
	nested := newDependencyTestFlag("on")
	nested.DependsOn = &[]flag.FlagDependency{{Name: "first", Variation: "on"}}

	withoutOn := newDependencyTestFlag("off")
	withoutOn.Variations = &map[string]*any{"off": testconvert.Interface(false)}
	stepDate := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	onAddedByStep := newDependencyTestFlag("off")
	onAddedByStep.Variations = withoutOn.Variations
	onAddedByStep.Scheduled = &[]flag.ScheduledStep{
		{Date: testconvert.Time(stepDate), InternalFlag: flag.InternalFlag{TrackEvents: testconvert.Bool(false)}},
		{Date: testconvert.Time(stepDate), InternalFlag: flag.InternalFlag{
			Variations: &map[string]*any{"on": testconvert.Interface(true)},
		}},
	}

	require.NoError(t, child.IsValid())
	require.NoError(t, child.IsValidWithParents(nil))
	tests := []struct {
		name    string
		second  *flag.InternalFlag
		wantErr string
	}{
		{name: "multiple direct parents", second: direct},
		{name: "typed nil parent", second: nil},
		{
			name:    "second parent has its own dependency",
			second:  nested,
			wantErr: `cannot depend on flag "second" because it depends on "first"`,
		},
		{
			name:    "second parent does not define the required variation",
			second:  withoutOn,
			wantErr: `cannot depend on variation "on" because flag "second" does not define it`,
		},
		{name: "required variation is added by a scheduled step", second: onAddedByStep},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			parents := flag.Parents[*flag.InternalFlag]{"first": direct, "second": tt.second}
			err := child.IsValidWithParents(parents)
			if tt.wantErr != "" {
				assert.EqualError(t, err, tt.wantErr)
				return
			}
			assert.NoError(t, err)
		})
	}
}

func TestInternalFlag_IsValid_IncompleteDependency(t *testing.T) {
	complete := flag.FlagDependency{Name: "parent", Variation: "on"}
	tests := []struct {
		name       string
		dependency flag.FlagDependency
	}{
		{name: "empty entry", dependency: flag.FlagDependency{}},
		{name: "missing flag", dependency: flag.FlagDependency{Variation: "on"}},
		{name: "missing variation", dependency: flag.FlagDependency{Name: "parent"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			child := newDependencyTestFlag("on")
			child.DependsOn = &[]flag.FlagDependency{complete, tt.dependency}
			assert.EqualError(t, child.IsValid(), "invalid dependsOn entry 2: flag and variation are required")
		})
	}
}

func TestInternalFlag_IsValid_DuplicateParent(t *testing.T) {
	tests := []struct {
		name         string
		dependencies []flag.FlagDependency
		wantErr      assert.ErrorAssertionFunc
	}{
		{
			name:         "different parents requiring the same variation",
			dependencies: []flag.FlagDependency{{Name: "a", Variation: "on"}, {Name: "b", Variation: "on"}},
			wantErr:      assert.NoError,
		},
		{
			name:         "same parent with different variations",
			dependencies: []flag.FlagDependency{{Name: "a", Variation: "on"}, {Name: "a", Variation: "off"}},
			wantErr: func(t assert.TestingT, err error, _ ...any) bool {
				return assert.EqualError(t, err, `invalid dependsOn entry 2: flag "a" is already listed`)
			},
		},
		{
			name: "same parent repeated later with the same variation",
			dependencies: []flag.FlagDependency{
				{Name: "a", Variation: "on"}, {Name: "b", Variation: "on"}, {Name: "a", Variation: "on"},
			},
			wantErr: func(t assert.TestingT, err error, _ ...any) bool {
				return assert.EqualError(t, err, `invalid dependsOn entry 3: flag "a" is already listed`)
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			child := newDependencyTestFlag("on")
			child.DependsOn = &tt.dependencies
			tt.wantErr(t, child.IsValid())
		})
	}
}

func TestInternalFlag_RejectsDependsOnInScheduledStep(t *testing.T) {
	now := time.Date(2027, 3, 1, 0, 0, 0, 0, time.UTC)
	ctx := ffcontext.NewEvaluationContextBuilder("user").
		AddCustom("gofeatureflag", ffcontext.GoffContextSpecifics{CurrentDateTime: &now}).Build()
	deps := &[]flag.FlagDependency{{Name: "parent", Variation: "on"}}
	past := flag.ScheduledStep{
		Date:         testconvert.Time(now.Add(-time.Hour)),
		InternalFlag: flag.InternalFlag{DependsOn: deps},
	}
	future := flag.ScheduledStep{
		Date:         testconvert.Time(now.Add(time.Hour)),
		InternalFlag: flag.InternalFlag{DependsOn: deps},
	}
	tests := []struct {
		name     string
		steps    []flag.ScheduledStep
		rootDeps *[]flag.FlagDependency
		wantErr  string
	}{
		{
			name:    "past step",
			steps:   []flag.ScheduledStep{past},
			wantErr: "invalid scheduledRollout step 1: dependsOn must be defined at the flag level",
		},
		{
			name:    "future step",
			steps:   []flag.ScheduledStep{future},
			wantErr: "invalid scheduledRollout step 1: dependsOn must be defined at the flag level",
		},
		{
			name: "empty dependency list on an undated step",
			steps: []flag.ScheduledStep{{
				InternalFlag: flag.InternalFlag{DependsOn: &[]flag.FlagDependency{}},
			}},
			wantErr: "invalid scheduledRollout step 1: dependsOn must be defined at the flag level",
		},
		{
			name:     "report the original step number even when a root parent is missing",
			steps:    []flag.ScheduledStep{{Date: &now}, past},
			rootDeps: deps,
			wantErr:  "invalid scheduledRollout step 2: dependsOn must be defined at the flag level",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			child := newDependencyTestFlag("on")
			child.DependsOn = tt.rootDeps
			child.Scheduled = &tt.steps
			assert.EqualError(t, child.IsValid(), tt.wantErr)

			// Direct evaluators can receive flags that have never been validated.
			value, details := child.Value("child", ctx, flag.Context{DefaultSdkValue: false})
			assert.Equal(t, false, value)
			assert.Equal(t, flag.ReasonError, details.Reason)
			assert.Equal(t, flag.ErrorFlagConfiguration, details.ErrorCode)
			assert.Equal(t, tt.wantErr, details.ErrorMessage)
			assert.Equal(t, flag.VariationSDKDefault, details.Variant)
			assert.False(t, details.Cacheable)
		})
	}
}

func TestInternalFlag_DependsOnWithScheduledRollouts(t *testing.T) {
	start := time.Date(2027, 3, 1, 0, 0, 0, 0, time.UTC)
	end := start.Add(time.Hour)
	parent := newDependencyTestFlag("off")
	parent.Scheduled = &[]flag.ScheduledStep{{
		Date: &start,
		InternalFlag: flag.InternalFlag{
			Variations:  &map[string]*any{"beta": testconvert.Interface(true)},
			DefaultRule: &flag.Rule{VariationResult: testconvert.String("beta")},
		},
	}}
	child := newDependencyTestFlag("on")
	child.DependsOn = &[]flag.FlagDependency{{Name: "parent", Variation: "beta"}}
	child.Scheduled = &[]flag.ScheduledStep{{
		Date:         &end,
		InternalFlag: flag.InternalFlag{DefaultRule: &flag.Rule{VariationResult: testconvert.String("off")}},
	}}
	parents := flag.Parents[*flag.InternalFlag]{"parent": parent}
	require.NoError(t, child.IsValidWithParents(parents))

	tests := []struct {
		name        string
		date        time.Time
		wantVariant string
	}{
		{"before the parent introduces beta", start.Add(-time.Second), flag.VariationSDKDefault},
		{"parent serves beta", start, "on"},
		{"child changes its own default", end, "off"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := ffcontext.NewEvaluationContextBuilder("user").
				AddCustom("gofeatureflag", ffcontext.GoffContextSpecifics{CurrentDateTime: &tt.date}).Build()
			_, details := child.ValueWithParents("child", ctx, flag.Context{}, parents)
			assert.Empty(t, details.ErrorCode)
			assert.Equal(t, tt.wantVariant, details.Variant)
		})
	}
}

func TestInternalFlag_DependsOnVariationBeforeScheduledDefinition(t *testing.T) {
	selectAt := time.Date(2027, 3, 1, 10, 0, 0, 0, time.UTC)
	defineAt := selectAt.Add(2 * time.Hour)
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
	parents := flag.Parents[*flag.InternalFlag]{"parent": parent}
	require.NoError(t, child.IsValidWithParents(parents))

	tests := []struct {
		name        string
		date        time.Time
		wantParent  string
		unmetReason flag.UnmetDependencyReason
	}{
		{"before selection", selectAt.Add(-time.Second), "off", flag.DependencyReasonVariationNotMet},
		{"at selection", selectAt, flag.VariationSDKDefault, flag.DependencyReasonParentErrored},
		{"before definition", defineAt.Add(-time.Second), flag.VariationSDKDefault, flag.DependencyReasonParentErrored},
		{"at definition", defineAt, "beta", ""},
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
			if tt.unmetReason != "" {
				assert.Equal(t, options.DefaultSdkValue, value)
				assert.Equal(t, flag.ReasonDisabled, details.Reason)
				assert.Equal(t, flag.VariationSDKDefault, details.Variant)
				assert.Equal(t, tt.unmetReason, details.Metadata["unmetDependsOnReason"])
				assert.Equal(t, "parent", details.Metadata["unmetDependsOnFlagName"])
				return
			}
			assert.Equal(t, true, value)
			assert.Equal(t, "on", details.Variant)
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

func TestInternalFlag_UnmetParentDependencies(t *testing.T) {
	on := newDependencyTestFlag("on")
	off := newDependencyTestFlag("off")
	disabled := newDependencyTestFlag("on")
	disabled.Disable = testconvert.Bool(true)
	broken := newDependencyTestFlag("on")
	broken.DefaultRule = nil
	nested := newDependencyTestFlag("on")
	nested.DependsOn = &[]flag.FlagDependency{{Name: "access", Variation: "on"}}

	tests := []struct {
		name       string
		rollout    flag.Flag
		access     flag.Flag
		wantParent string
		wantReason flag.UnmetDependencyReason
	}{
		{
			name:       "second parent has the wrong variation",
			rollout:    on,
			access:     off,
			wantParent: "access",
			wantReason: flag.DependencyReasonVariationNotMet,
		},
		{
			name:       "first failure in declaration order wins",
			rollout:    off,
			access:     disabled,
			wantParent: "rollout",
			wantReason: flag.DependencyReasonVariationNotMet,
		},
		{
			name:       "parent is disabled",
			rollout:    disabled,
			access:     on,
			wantParent: "rollout",
			wantReason: flag.DependencyReasonParentDisabled,
		},
		{
			name:       "parent evaluation fails",
			rollout:    broken,
			access:     on,
			wantParent: "rollout",
			wantReason: flag.DependencyReasonParentErrored,
		},
		{
			name:       "matching parent reports an error code without a reason",
			rollout:    parentWithError{Flag: on, errorCode: flag.ErrorFlagConfiguration},
			access:     on,
			wantParent: "rollout",
			wantReason: flag.DependencyReasonParentErrored,
		},
		{
			name:       "error code takes precedence over a disabled reason",
			rollout:    parentWithError{Flag: on, reason: flag.ReasonDisabled, errorCode: flag.ErrorCodeGeneral},
			access:     on,
			wantParent: "rollout",
			wantReason: flag.DependencyReasonParentErrored,
		},
		{
			name:       "matching parent reports an error reason without a code",
			rollout:    on,
			access:     parentWithError{Flag: on, reason: flag.ReasonError},
			wantParent: "access",
			wantReason: flag.DependencyReasonParentErrored,
		},
		{
			name:       "a parent cannot resolve its own dependency even when it is available",
			rollout:    nested,
			access:     on,
			wantParent: "rollout",
			wantReason: flag.DependencyReasonParentDisabled,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			child := newDependencyTestFlag("off")
			child.DependsOn = &[]flag.FlagDependency{
				{Name: "rollout", Variation: "on"},
				{Name: "access", Variation: "on"},
			}
			ctx := ffcontext.NewEvaluationContext("user")
			parents := flag.Parents[flag.Flag]{"rollout": tt.rollout, "access": tt.access}
			value, details := child.ValueWithParents("child", ctx, flag.Context{DefaultSdkValue: true}, parents)
			assert.Equal(t, true, value)
			assert.Equal(t, flag.ResolutionDetails{
				Variant:               flag.VariationSDKDefault,
				Reason:                flag.ReasonDisabled,
				Cacheable:             false,
				EvaluationContextUsed: ctx,
				Metadata: map[string]any{
					"unmetDependsOnFlagName": tt.wantParent,
					"unmetDependsOnReason":   tt.wantReason,
				},
			}, details)
		})
	}
}

func TestInternalFlag_ParentCacheability(t *testing.T) {
	static := newDependencyTestFlag("on")
	experiment := newDependencyTestFlag("on")
	experiment.Experimentation = &flag.ExperimentationRollout{}
	scheduled := newDependencyTestFlag("on")
	scheduled.Scheduled = &[]flag.ScheduledStep{{Date: testconvert.Time(time.Now().Add(time.Hour))}}
	parents := flag.Parents[*flag.InternalFlag]{
		"first": static, "second": static, "experiment": experiment, "scheduled": scheduled,
	}
	tests := []struct {
		name          string
		parentNames   []string
		wantCacheable bool
	}{
		{name: "no dependencies", wantCacheable: true},
		{name: "empty dependency list", parentNames: []string{}, wantCacheable: true},
		{name: "both parents are static", parentNames: []string{"first", "second"}},
		{name: "first parent is dynamic", parentNames: []string{"experiment", "second"}},
		{name: "second parent is scheduled", parentNames: []string{"first", "scheduled"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			child := newDependencyTestFlag("on")
			if tt.parentNames != nil {
				dependencies := make([]flag.FlagDependency, len(tt.parentNames))
				for i, name := range tt.parentNames {
					dependencies[i] = flag.FlagDependency{Name: name, Variation: "on"}
				}
				child.DependsOn = &dependencies
			}
			ctx := ffcontext.NewEvaluationContext("user")
			options := flag.Context{DefaultSdkValue: false}

			value, details := child.ValueWithParents("child", ctx, options, parents)
			assert.Equal(t, true, value)
			assert.Equal(t, flag.ReasonStatic, details.Reason)
			assert.Equal(t, tt.wantCacheable, details.Cacheable)

			child.Disable = testconvert.Bool(true)
			value, details = child.ValueWithParents("child", ctx, options, parents)
			assert.Equal(t, false, value)
			assert.Equal(t, flag.ReasonDisabled, details.Reason)
			assert.Equal(t, tt.wantCacheable, details.Cacheable)
		})
	}
}

func TestInternalFlag_ParentTargetingUsesEnrichedContext(t *testing.T) {
	parent := newDependencyTestFlag("off")
	parent.Rules = &[]flag.Rule{{
		Query:           testconvert.String(`plan eq "pro" and env eq "production"`),
		VariationResult: testconvert.String("on"),
	}}
	child := newDependencyTestFlag("on")
	child.DependsOn = &[]flag.FlagDependency{{Name: "parent", Variation: "on"}}
	child.Metadata = &map[string]any{"owner": "team"}
	parents := flag.Parents[*flag.InternalFlag]{"parent": parent}
	ctx := ffcontext.NewEvaluationContextBuilder("user").AddCustom("plan", "pro").Build()
	options := flag.Context{DefaultSdkValue: false}

	value, blocked := child.ValueWithParents("child", ctx, options, parents)
	assert.Equal(t, false, value)
	assert.False(t, blocked.Cacheable)
	assert.Equal(t, map[string]any{
		"owner":                  "team",
		"unmetDependsOnFlagName": "parent",
		"unmetDependsOnReason":   flag.DependencyReasonVariationNotMet,
	}, blocked.Metadata)

	// A later match must not inherit the previous evaluation's failure metadata.
	options.EvaluationContextEnrichment = map[string]any{"env": "production"}
	value, matched := child.ValueWithParents("child", ctx, options, parents)
	assert.Equal(t, true, value)
	assert.False(t, matched.Cacheable)
	assert.Equal(t, map[string]any{"owner": "team"}, matched.Metadata)
	require.NotNil(t, matched.EvaluationContextUsed)
	assert.Equal(t, "production", matched.EvaluationContextUsed.GetCustom()["env"])
	assert.NotContains(t, ctx.GetCustom(), "env")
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
