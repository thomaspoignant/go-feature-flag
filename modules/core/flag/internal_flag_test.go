package flag_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/stretchr/testify/assert"
	"github.com/thomaspoignant/go-feature-flag/modules/core/ffcontext"
	"github.com/thomaspoignant/go-feature-flag/modules/core/flag"
	"github.com/thomaspoignant/go-feature-flag/modules/core/testutils/testconvert"
)

func TestInternalFlag_Value(t *testing.T) {
	type args struct {
		flagName    string
		user        ffcontext.Context
		flagContext flag.Context
		parents     flag.ParentLookup
	}
	type wrappedFlag struct{ flag.Flag }
	withLookup := func(parents flag.ParentLookup) args {
		return args{
			flagName:    "child",
			user:        ffcontext.NewEvaluationContext("user"),
			flagContext: flag.Context{DefaultSdkValue: false},
			parents:     parents,
		}
	}
	withParents := func(rollout, access flag.Flag) args {
		return withLookup(flag.Parents[flag.Flag]{"rollout": rollout, "access": access})
	}
	unmet := func(name string, reason flag.UnmetDependencyReason) flag.ResolutionDetails {
		return flag.ResolutionDetails{
			Variant:  flag.VariationSDKDefault,
			Reason:   flag.ReasonDisabled,
			Metadata: map[string]any{"unmetDependsOnFlagName": name, "unmetDependsOnReason": reason},
		}
	}
	on, off := newDependencyTestFlag("on"), newDependencyTestFlag("off")
	disabled := newDependencyTestFlag("on")
	disabled.Disable = testconvert.Bool(true)
	nested := newDependencyTestFlag("on")
	nested.DependsOn = &[]flag.FlagDependency{{Name: "access", Variation: "on"}}
	experiment := newDependencyTestFlag("on")
	experiment.Experimentation = &flag.ExperimentationRollout{}
	scheduled := newDependencyTestFlag("on")
	scheduled.Scheduled = &[]flag.ScheduledStep{{Date: testconvert.Time(time.Now().Add(time.Hour))}}
	child := *newDependencyTestFlag("on")
	child.DependsOn = &[]flag.FlagDependency{{Name: "rollout", Variation: "on"}, {Name: "access", Variation: "on"}}
	disabledChild := child
	disabledChild.Disable = testconvert.Bool(true)
	emptyDeps := *newDependencyTestFlag("on")
	emptyDeps.DependsOn = &[]flag.FlagDependency{}
	missing := unmet("rollout", flag.DependencyReasonParentNotFound)
	matched := flag.ResolutionDetails{Variant: "on", Reason: flag.ReasonStatic, Cacheable: false}

	tests := []struct {
		name  string
		flag  flag.InternalFlag
		args  args
		want  any
		want1 flag.ResolutionDetails
	}{
		{
			name:  "empty dependency list leaves a static flag cacheable",
			flag:  emptyDeps,
			args:  withLookup(nil),
			want:  true,
			want1: flag.ResolutionDetails{Variant: "on", Reason: flag.ReasonStatic, Cacheable: true},
		},
		{
			name:  "matching static parents prevent caching",
			flag:  child,
			args:  withParents(on, on),
			want:  true,
			want1: matched,
		},
		{
			name:  "matching experimental parent",
			flag:  child,
			args:  withParents(experiment, on),
			want:  true,
			want1: matched,
		},
		{
			name:  "matching scheduled parent",
			flag:  child,
			args:  withParents(on, scheduled),
			want:  true,
			want1: matched,
		},
		{
			name:  "disabled child with matching parents is not cacheable",
			flag:  disabledChild,
			args:  withParents(on, on),
			want:  false,
			want1: flag.ResolutionDetails{Variant: flag.VariationSDKDefault, Reason: flag.ReasonDisabled, Cacheable: false},
		},
		{
			name:  "non-pointer parent is evaluated normally",
			flag:  child,
			args:  withParents(wrappedFlag{on}, on),
			want:  true,
			want1: matched,
		},
		{
			name:  "no parent lookup",
			flag:  child,
			args:  withLookup(nil),
			want:  false,
			want1: missing,
		},
		{
			name:  "nil parent map",
			flag:  child,
			args:  withLookup(flag.Parents[*flag.InternalFlag](nil)),
			want:  false,
			want1: missing,
		},
		{
			name:  "missing parent",
			flag:  child,
			args:  withLookup(flag.Parents[flag.Flag]{}),
			want:  false,
			want1: missing,
		},
		{
			name:  "missing value in a map of non-pointer flags",
			flag:  child,
			args:  withLookup(flag.Parents[wrappedFlag]{}),
			want:  false,
			want1: missing,
		},
		{
			name:  "nil parent entry",
			flag:  child,
			args:  withParents(nil, on),
			want:  false,
			want1: missing,
		},
		{
			name:  "typed nil parent entry",
			flag:  child,
			args:  withParents((*flag.InternalFlag)(nil), on),
			want:  false,
			want1: missing,
		},
		{
			name:  "typed nil custom parent",
			flag:  child,
			args:  withParents((*wrappedFlag)(nil), on),
			want:  false,
			want1: missing,
		},
		{
			name:  "second parent has the wrong variation",
			flag:  child,
			args:  withParents(on, off),
			want:  false,
			want1: unmet("access", flag.DependencyReasonVariationNotMet),
		},
		{
			name:  "first failure in declaration order wins",
			flag:  child,
			args:  withParents(off, disabled),
			want:  false,
			want1: unmet("rollout", flag.DependencyReasonVariationNotMet),
		},
		{
			name:  "parent is disabled",
			flag:  child,
			args:  withParents(disabled, on),
			want:  false,
			want1: unmet("rollout", flag.DependencyReasonParentDisabled),
		},
		{
			name:  "parent is missing a default rule",
			flag:  child,
			args:  withParents(&flag.InternalFlag{}, on),
			want:  false,
			want1: unmet("rollout", flag.DependencyReasonParentErrored),
		},
		{
			name:  "matching parent reports an error code without a reason",
			flag:  child,
			args:  withParents(parentWithError{Flag: on, errorCode: flag.ErrorFlagConfiguration}, on),
			want:  false,
			want1: unmet("rollout", flag.DependencyReasonParentErrored),
		},
		{
			name:  "error code takes precedence over a disabled reason",
			flag:  child,
			args:  withParents(parentWithError{Flag: on, reason: flag.ReasonDisabled, errorCode: flag.ErrorCodeGeneral}, on),
			want:  false,
			want1: unmet("rollout", flag.DependencyReasonParentErrored),
		},
		{
			name:  "matching parent reports an error reason without a code",
			flag:  child,
			args:  withParents(on, parentWithError{Flag: on, reason: flag.ReasonError}),
			want:  false,
			want1: unmet("access", flag.DependencyReasonParentErrored),
		},
		{
			name:  "a parent cannot resolve its own dependency even when it is available",
			flag:  child,
			args:  withParents(nested, on),
			want:  false,
			want1: unmet("rollout", flag.DependencyReasonParentDisabled),
		},
		{
			name: "Should use default value if no targeting",
			flag: flag.InternalFlag{
				Variations: &map[string]*any{
					"variation_A": testconvert.Interface(true),
					"variation_B": testconvert.Interface(false),
				},
				DefaultRule: &flag.Rule{
					VariationResult: testconvert.String("variation_A"),
				},
				Metadata: &map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
			},
			args: args{
				flagName: "my-flag",
				user:     ffcontext.NewEvaluationContext("user-key"),
				flagContext: flag.Context{
					DefaultSdkValue: false,
				},
			},
			want: true,
			want1: flag.ResolutionDetails{
				Variant:   "variation_A",
				Reason:    flag.ReasonStatic,
				Cacheable: true,
				Metadata: map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
			},
		},
		{
			name: "Should use default value if percentages are empty",
			flag: flag.InternalFlag{
				Variations: &map[string]*any{
					"variation_A": testconvert.Interface(true),
					"variation_B": testconvert.Interface(false),
				},
				DefaultRule: &flag.Rule{
					VariationResult: testconvert.String("variation_A"),
					Percentages:     &map[string]float64{},
				},
				Metadata: &map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
			},
			args: args{
				flagName: "my-flag",
				user:     ffcontext.NewEvaluationContext("user-key"),
				flagContext: flag.Context{
					DefaultSdkValue: false,
				},
			},
			want: true,
			want1: flag.ResolutionDetails{
				Variant:   "variation_A",
				Reason:    flag.ReasonStatic,
				Cacheable: true,
				Metadata: map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
			},
		},
		{
			name: "Should return sdk default value when flag is disabled",
			flag: flag.InternalFlag{
				Disable: testconvert.Bool(true),
				Metadata: &map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
			},
			args: args{
				flagName: "my-flag",
				user:     ffcontext.NewEvaluationContext("user-key"),
				flagContext: flag.Context{
					DefaultSdkValue: "default-sdk",
				},
			},
			want: "default-sdk",
			want1: flag.ResolutionDetails{
				Variant:   "SdkDefault",
				Reason:    flag.ReasonDisabled,
				Cacheable: true,
				Metadata: map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
			},
		},
		{
			name: "Should return sdk default value when experimentation rollout not started",
			flag: flag.InternalFlag{
				Experimentation: &flag.ExperimentationRollout{
					Start: testconvert.Time(time.Now().Add(1 * time.Second)),
					End:   testconvert.Time(time.Now().Add(5 * time.Second)),
				},
				Metadata: &map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
			},
			args: args{
				flagName: "my-flag",
				user:     ffcontext.NewEvaluationContext("user-key"),
				flagContext: flag.Context{
					DefaultSdkValue: "default-sdk",
				},
			},
			want: "default-sdk",
			want1: flag.ResolutionDetails{
				Variant:   "SdkDefault",
				Reason:    flag.ReasonDisabled,
				Cacheable: false,
				Metadata: map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
			},
		},
		{
			name: "Should return sdk default value when experimentation rollout is now, but context date override",
			flag: flag.InternalFlag{
				Experimentation: &flag.ExperimentationRollout{
					Start: testconvert.Time(time.Now().Add(-5 * time.Second)),
					End:   testconvert.Time(time.Now().Add(5 * time.Second)),
				},
				Metadata: &map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
			},
			args: args{
				flagName: "my-flag",
				user: ffcontext.NewEvaluationContextBuilder("user-key").
					AddCustom("gofeatureflag", map[string]any{
						"currentDateTime": time.Now().Add(6 * time.Second).Format(time.RFC3339),
					}).
					Build(),
				flagContext: flag.Context{
					DefaultSdkValue: "default-sdk",
				},
			},
			want: "default-sdk",
			want1: flag.ResolutionDetails{
				Variant:   "SdkDefault",
				Reason:    flag.ReasonDisabled,
				Cacheable: false,
				Metadata: map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
			},
		},
		{
			name: "Should return sdk default value when experimentation rollout ended",
			flag: flag.InternalFlag{
				Experimentation: &flag.ExperimentationRollout{
					Start: testconvert.Time(time.Now().Add(-15 * time.Second)),
					End:   testconvert.Time(time.Now().Add(-5 * time.Second)),
				},
				Metadata: &map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
			},
			args: args{
				flagName: "my-flag",
				user:     ffcontext.NewEvaluationContext("user-key"),
				flagContext: flag.Context{
					DefaultSdkValue: "default-sdk",
				},
			},
			want: "default-sdk",
			want1: flag.ResolutionDetails{
				Variant:   "SdkDefault",
				Reason:    flag.ReasonDisabled,
				Cacheable: false,
				Metadata: map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
			},
		},
		{
			name: "Should return the variation specified in the rule if rule match",
			flag: flag.InternalFlag{
				Variations: &map[string]*any{
					"variation_A": testconvert.Interface(true),
					"variation_B": testconvert.Interface(false),
				},
				Rules: &[]flag.Rule{
					{
						Name:            testconvert.String("rule1"),
						Query:           testconvert.String("key eq \"user-key\""),
						VariationResult: testconvert.String("variation_B"),
					},
				},
				DefaultRule: &flag.Rule{
					VariationResult: testconvert.String("variation_A"),
				},
				Metadata: &map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
			},
			args: args{
				flagName: "my-flag",
				user:     ffcontext.NewEvaluationContext("user-key"),
				flagContext: flag.Context{
					DefaultSdkValue: false,
				},
			},
			want: false,
			want1: flag.ResolutionDetails{
				Variant:   "variation_B",
				Reason:    flag.ReasonTargetingMatch,
				RuleIndex: testconvert.Int(0),
				RuleName:  testconvert.String("rule1"),
				Cacheable: true,
				Metadata: map[string]any{
					"description":       "this is a flag",
					"issue-link":        "https://issue.link/GOFF-1",
					"evaluatedRuleName": "rule1",
				},
			},
		},
		{
			name: "Should return the variation specified in the rule if rule match (jsonLogic)",
			flag: flag.InternalFlag{
				Variations: &map[string]*any{
					"variation_A": testconvert.Interface(true),
					"variation_B": testconvert.Interface(false),
				},
				Rules: &[]flag.Rule{
					{
						Name:            testconvert.String("rule1"),
						Query:           testconvert.String(`{"==":[{"var":"key"},"user-key"]}`),
						VariationResult: testconvert.String("variation_B"),
					},
				},
				DefaultRule: &flag.Rule{
					VariationResult: testconvert.String("variation_A"),
				},
				Metadata: &map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
			},
			args: args{
				flagName: "my-flag",
				user:     ffcontext.NewEvaluationContext("user-key"),
				flagContext: flag.Context{
					DefaultSdkValue: false,
				},
			},
			want: false,
			want1: flag.ResolutionDetails{
				Variant:   "variation_B",
				Reason:    flag.ReasonTargetingMatch,
				RuleIndex: testconvert.Int(0),
				RuleName:  testconvert.String("rule1"),
				Cacheable: true,
				Metadata: map[string]any{
					"description":       "this is a flag",
					"issue-link":        "https://issue.link/GOFF-1",
					"evaluatedRuleName": "rule1",
				},
			},
		},
		{
			name: "Should match the 2nd rule",
			flag: flag.InternalFlag{
				Variations: &map[string]*any{
					"variation_A": testconvert.Interface("value_A"),
					"variation_B": testconvert.Interface("value_B"),
					"variation_C": testconvert.Interface("value_C"),
				},
				Rules: &[]flag.Rule{
					{
						Name:            testconvert.String("rule1"),
						Query:           testconvert.String("key eq \"not-user-key\""),
						VariationResult: testconvert.String("variation_C"),
					},
					{
						Name:            testconvert.String("rule2"),
						Query:           testconvert.String("key eq \"user-key\""),
						VariationResult: testconvert.String("variation_C"),
					},
				},
				DefaultRule: &flag.Rule{
					VariationResult: testconvert.String("variation_A"),
				},
				Metadata: &map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
			},
			args: args{
				flagName: "my-flag",
				user:     ffcontext.NewEvaluationContext("user-key"),
				flagContext: flag.Context{
					DefaultSdkValue: "value_default",
				},
			},
			want: "value_C",
			want1: flag.ResolutionDetails{
				Variant:   "variation_C",
				Reason:    flag.ReasonTargetingMatch,
				RuleIndex: testconvert.Int(1),
				RuleName:  testconvert.String("rule2"),
				Cacheable: true,
				Metadata: map[string]any{
					"description":       "this is a flag",
					"issue-link":        "https://issue.link/GOFF-1",
					"evaluatedRuleName": "rule2",
				},
			},
		},
		{
			name: "Should match the 2nd rule (jsonLogic)",
			flag: flag.InternalFlag{
				Variations: &map[string]*any{
					"variation_A": testconvert.Interface("value_A"),
					"variation_B": testconvert.Interface("value_B"),
					"variation_C": testconvert.Interface("value_C"),
				},
				Rules: &[]flag.Rule{
					{
						Name: testconvert.String("rule1"),
						Query: testconvert.String(
							`{"==":[{"var":"key"},"not-user-key"]}`,
						),
						VariationResult: testconvert.String("variation_C"),
					},
					{
						Name:            testconvert.String("rule2"),
						Query:           testconvert.String(`{"==":[{"var":"key"},"user-key"]}`),
						VariationResult: testconvert.String("variation_C"),
					},
				},
				DefaultRule: &flag.Rule{
					VariationResult: testconvert.String("variation_A"),
				},
				Metadata: &map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
			},
			args: args{
				flagName: "my-flag",
				user:     ffcontext.NewEvaluationContext("user-key"),
				flagContext: flag.Context{
					DefaultSdkValue: "value_default",
				},
			},
			want: "value_C",
			want1: flag.ResolutionDetails{
				Variant:   "variation_C",
				Reason:    flag.ReasonTargetingMatch,
				RuleIndex: testconvert.Int(1),
				RuleName:  testconvert.String("rule2"),
				Cacheable: true,
				Metadata: map[string]any{
					"description":       "this is a flag",
					"issue-link":        "https://issue.link/GOFF-1",
					"evaluatedRuleName": "rule2",
				},
			},
		},
		{
			name: "Should match a rule with no name",
			flag: flag.InternalFlag{
				Variations: &map[string]*any{
					"variation_A": testconvert.Interface("value_A"),
					"variation_B": testconvert.Interface("value_B"),
					"variation_C": testconvert.Interface("value_C"),
				},
				Rules: &[]flag.Rule{
					{
						Query:           testconvert.String("key eq \"not-user-key\""),
						VariationResult: testconvert.String("variation_C"),
					},
					{
						Query:           testconvert.String("key eq \"user-key\""),
						VariationResult: testconvert.String("variation_C"),
					},
				},
				DefaultRule: &flag.Rule{
					VariationResult: testconvert.String("variation_A"),
				},
				Metadata: &map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
			},
			args: args{
				flagName: "my-flag",
				user:     ffcontext.NewEvaluationContext("user-key"),
				flagContext: flag.Context{
					DefaultSdkValue: "value_default",
				},
			},
			want: "value_C",
			want1: flag.ResolutionDetails{
				Variant:   "variation_C",
				Reason:    flag.ReasonTargetingMatch,
				RuleIndex: testconvert.Int(1),
				Cacheable: true,
				Metadata: map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
			},
		},
		{
			name: "Should match a rule with no name (jsonLogic)",
			flag: flag.InternalFlag{
				Variations: &map[string]*any{
					"variation_A": testconvert.Interface("value_A"),
					"variation_B": testconvert.Interface("value_B"),
					"variation_C": testconvert.Interface("value_C"),
				},
				Rules: &[]flag.Rule{
					{
						Query: testconvert.String(
							`{"==":[{"var":"key"},"not-user-key"]}`,
						),
						VariationResult: testconvert.String("variation_C"),
					},
					{
						Query:           testconvert.String(`{"==":[{"var":"key"},"user-key"]}`),
						VariationResult: testconvert.String("variation_C"),
					},
				},
				DefaultRule: &flag.Rule{
					VariationResult: testconvert.String("variation_A"),
				},
				Metadata: &map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
			},
			args: args{
				flagName: "my-flag",
				user:     ffcontext.NewEvaluationContext("user-key"),
				flagContext: flag.Context{
					DefaultSdkValue: "value_default",
				},
			},
			want: "value_C",
			want1: flag.ResolutionDetails{
				Variant:   "variation_C",
				Reason:    flag.ReasonTargetingMatch,
				RuleIndex: testconvert.Int(1),
				Cacheable: true,
				Metadata: map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
			},
		},
		{
			name: "Should match only the first rule that apply (even if more than one can apply)",
			flag: flag.InternalFlag{
				Variations: &map[string]*any{
					"variation_A": testconvert.Interface("value_A"),
					"variation_B": testconvert.Interface("value_B"),
					"variation_C": testconvert.Interface("value_C"),
					"variation_D": testconvert.Interface("value_D"),
				},
				Rules: &[]flag.Rule{
					{
						Query:           testconvert.String("key eq \"not-user-key\""),
						VariationResult: testconvert.String("variation_C"),
					},
					{
						Query:           testconvert.String("company eq \"go-feature-flag\""),
						VariationResult: testconvert.String("variation_D"),
					},
					{
						Query:           testconvert.String("key eq \"user-key\""),
						VariationResult: testconvert.String("variation_C"),
					},
				},
				DefaultRule: &flag.Rule{
					VariationResult: testconvert.String("variation_A"),
				},
				Metadata: &map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
			},
			args: args{
				flagName: "my-flag",
				user: ffcontext.NewEvaluationContextBuilder("user-key").
					AddCustom("company", "go-feature-flag").
					Build(),
				flagContext: flag.Context{
					DefaultSdkValue: "value_default",
				},
			},
			want: "value_D",
			want1: flag.ResolutionDetails{
				Variant:   "variation_D",
				Reason:    flag.ReasonTargetingMatch,
				RuleIndex: testconvert.Int(1),
				Cacheable: true,
				Metadata: map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
			},
		},
		{
			name: "Should match only the first rule that apply (even if more than one can apply) (jsonLogic)",
			flag: flag.InternalFlag{
				Variations: &map[string]*any{
					"variation_A": testconvert.Interface("value_A"),
					"variation_B": testconvert.Interface("value_B"),
					"variation_C": testconvert.Interface("value_C"),
					"variation_D": testconvert.Interface("value_D"),
				},
				Rules: &[]flag.Rule{
					{
						Query: testconvert.String(
							`{"==":[{"var":"key"},"not-user-key"]}`,
						),
						VariationResult: testconvert.String("variation_C"),
					},
					{
						Query: testconvert.String(
							`{"==":[{"var":"company"},"go-feature-flag"]}`,
						),
						VariationResult: testconvert.String("variation_D"),
					},
					{
						Query:           testconvert.String(`{"==":[{"var":"key"},"user-key"]}`),
						VariationResult: testconvert.String("variation_C"),
					},
				},
				DefaultRule: &flag.Rule{
					VariationResult: testconvert.String("variation_A"),
				},
				Metadata: &map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
			},
			args: args{
				flagName: "my-flag",
				user: ffcontext.NewEvaluationContextBuilder("user-key").
					AddCustom("company", "go-feature-flag").
					Build(),
				flagContext: flag.Context{
					DefaultSdkValue: "value_default",
				},
			},
			want: "value_D",
			want1: flag.ResolutionDetails{
				Variant:   "variation_D",
				Reason:    flag.ReasonTargetingMatch,
				RuleIndex: testconvert.Int(1),
				Cacheable: true,
				Metadata: map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
			},
		},
		{
			name: "Should ignore a rule that is disabled",
			flag: flag.InternalFlag{
				Variations: &map[string]*any{
					"variation_A": testconvert.Interface("value_A"),
					"variation_B": testconvert.Interface("value_B"),
					"variation_C": testconvert.Interface("value_C"),
					"variation_D": testconvert.Interface("value_D"),
				},
				Rules: &[]flag.Rule{
					{
						Query:           testconvert.String("key eq \"not-user-key\""),
						VariationResult: testconvert.String("variation_C"),
					},
					{
						Query:           testconvert.String("company eq \"go-feature-flag\""),
						VariationResult: testconvert.String("variation_D"),
						Disable:         testconvert.Bool(true),
					},
					{
						Query:           testconvert.String("key eq \"user-key\""),
						VariationResult: testconvert.String("variation_C"),
					},
				},
				DefaultRule: &flag.Rule{
					VariationResult: testconvert.String("variation_A"),
				},
				Metadata: &map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
			},
			args: args{
				flagName: "my-flag",
				user: ffcontext.NewEvaluationContextBuilder("user-key").
					AddCustom("company", "go-feature-flag").
					Build(),
				flagContext: flag.Context{
					DefaultSdkValue: "value_default",
				},
			},
			want: "value_C",
			want1: flag.ResolutionDetails{
				Variant:   "variation_C",
				Reason:    flag.ReasonTargetingMatch,
				RuleIndex: testconvert.Int(2),
				Cacheable: true,
				Metadata: map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
			},
		},
		{
			name: "Should return an error if rule is invalid",
			flag: flag.InternalFlag{
				Variations: &map[string]*any{
					"variation_A": testconvert.Interface("value_A"),
					"variation_B": testconvert.Interface("value_B"),
					"variation_C": testconvert.Interface("value_C"),
					"variation_D": testconvert.Interface("value_D"),
				},
				Rules: &[]flag.Rule{
					{
						Query:       testconvert.String("key eq \"user-key\""),
						Percentages: &map[string]float64{},
					},
				},
				DefaultRule: &flag.Rule{
					VariationResult: testconvert.String("variation_A"),
				},
				Metadata: &map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
			},
			args: args{
				flagName: "my-flag",
				user:     ffcontext.NewEvaluationContextBuilder("user-key").Build(),
				flagContext: flag.Context{
					DefaultSdkValue: "value_default",
				},
			},
			want: "value_default",
			want1: flag.ResolutionDetails{
				Variant:   flag.VariationSDKDefault,
				Reason:    flag.ReasonError,
				ErrorCode: flag.ErrorFlagConfiguration,
				Metadata: map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
				ErrorMessage: "error in the configuration, no variation available for this rule",
			},
		},
		{
			name: "Should return an error if rule is invalid (jsonLogic)",
			flag: flag.InternalFlag{
				Variations: &map[string]*any{
					"variation_A": testconvert.Interface("value_A"),
					"variation_B": testconvert.Interface("value_B"),
					"variation_C": testconvert.Interface("value_C"),
					"variation_D": testconvert.Interface("value_D"),
				},
				Rules: &[]flag.Rule{
					{
						Query:       testconvert.String(`{"==":[{"var":"key"},"user-key"]}`),
						Percentages: &map[string]float64{},
					},
				},
				DefaultRule: &flag.Rule{
					VariationResult: testconvert.String("variation_A"),
				},
				Metadata: &map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
			},
			args: args{
				flagName: "my-flag",
				user:     ffcontext.NewEvaluationContextBuilder("user-key").Build(),
				flagContext: flag.Context{
					DefaultSdkValue: "value_default",
				},
			},
			want: "value_default",
			want1: flag.ResolutionDetails{
				Variant:   flag.VariationSDKDefault,
				Reason:    flag.ReasonError,
				ErrorCode: flag.ErrorFlagConfiguration,
				Metadata: map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
				ErrorMessage: "error in the configuration, no variation available for this rule",
			},
		},
		{
			name: "Should return an error if no targeting match and we have no default rule",
			flag: flag.InternalFlag{
				Variations: &map[string]*any{
					"variation_A": testconvert.Interface("value_A"),
					"variation_B": testconvert.Interface("value_B"),
					"variation_C": testconvert.Interface("value_C"),
					"variation_D": testconvert.Interface("value_D"),
				},
				Rules: &[]flag.Rule{
					{
						Query: testconvert.String("key eq \"not-user-key\""),
						Percentages: &map[string]float64{
							"variation_A": 10,
							"variation_B": 100,
						},
					},
				},
				Metadata: &map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
			},
			args: args{
				flagName: "my-flag",
				user:     ffcontext.NewEvaluationContextBuilder("user-key").Build(),
				flagContext: flag.Context{
					DefaultSdkValue: "value_default",
				},
			},
			want: "value_default",
			want1: flag.ResolutionDetails{
				Variant:   flag.VariationSDKDefault,
				Reason:    flag.ReasonError,
				ErrorCode: flag.ErrorFlagConfiguration,
				Metadata: map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
				ErrorMessage: "no default targeting for the flag",
			},
		},
		{
			name: "Should return an error if default rule is invalid",
			flag: flag.InternalFlag{
				Variations: &map[string]*any{
					"variation_A": testconvert.Interface("value_A"),
					"variation_B": testconvert.Interface("value_B"),
					"variation_C": testconvert.Interface("value_C"),
					"variation_D": testconvert.Interface("value_D"),
				},
				DefaultRule: &flag.Rule{
					Percentages: &map[string]float64{},
				},
				Metadata: &map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
			},
			args: args{
				flagName: "my-flag",
				user:     ffcontext.NewEvaluationContextBuilder("user-key").Build(),
				flagContext: flag.Context{
					DefaultSdkValue: "value_default",
				},
			},
			want: "value_default",
			want1: flag.ResolutionDetails{
				Variant:   flag.VariationSDKDefault,
				Reason:    flag.ReasonError,
				ErrorCode: flag.ErrorFlagConfiguration,
				Metadata: map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
				ErrorMessage: "error in the configuration, no variation available for this rule",
			},
		},
		{
			name: "Should not have any change if all scheduled steps are in the future",
			flag: flag.InternalFlag{
				Variations: &map[string]*any{
					"variation_A": testconvert.Interface("value_A"),
					"variation_B": testconvert.Interface("value_B"),
				},
				DefaultRule: &flag.Rule{
					VariationResult: testconvert.String("variation_A"),
				},
				Metadata: &map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
				Scheduled: &[]flag.ScheduledStep{
					{
						InternalFlag: flag.InternalFlag{
							DefaultRule: &flag.Rule{
								VariationResult: testconvert.String("variation_B"),
							},
						},
						Date: testconvert.Time(time.Now().Add(1 * time.Second)),
					},
					{
						InternalFlag: flag.InternalFlag{
							Variations: &map[string]*any{
								"variation_A": testconvert.Interface("value_QWERTY"),
							},
						},
						Date: testconvert.Time(time.Now().Add(2 * time.Second)),
					},
				},
			},
			args: args{
				flagName: "my-flag",
				user:     ffcontext.NewEvaluationContextBuilder("user-key").Build(),
				flagContext: flag.Context{
					DefaultSdkValue: "value_default",
				},
			},
			want: "value_A",
			want1: flag.ResolutionDetails{
				Variant: "variation_A",
				Reason:  flag.ReasonStatic,
				Metadata: map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
			},
		},
		{
			name: "Should change if all scheduled steps are in the future BUT context override is in the future too",
			flag: flag.InternalFlag{
				Variations: &map[string]*any{
					"variation_A": testconvert.Interface("value_A"),
					"variation_B": testconvert.Interface("value_B"),
				},
				DefaultRule: &flag.Rule{
					VariationResult: testconvert.String("variation_A"),
				},
				Metadata: &map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
				Scheduled: &[]flag.ScheduledStep{
					{
						InternalFlag: flag.InternalFlag{
							DefaultRule: &flag.Rule{
								VariationResult: testconvert.String("variation_B"),
							},
						},
						Date: testconvert.Time(time.Now().Add(1 * time.Second)),
					},
					{
						InternalFlag: flag.InternalFlag{
							Variations: &map[string]*any{
								"variation_A": testconvert.Interface("value_QWERTY"),
							},
						},
						Date: testconvert.Time(time.Now().Add(2 * time.Second)),
					},
				},
			},
			args: args{
				flagName: "my-flag",
				user: ffcontext.NewEvaluationContextBuilder("user-key").
					AddCustom("gofeatureflag", map[string]string{
						"currentDateTime": time.Now().Add(1 * time.Minute).Format(time.RFC3339),
					}).
					Build(),
				flagContext: flag.Context{
					DefaultSdkValue: "value_default",
				},
			},
			want: "value_B",
			want1: flag.ResolutionDetails{
				Variant: "variation_B",
				Reason:  flag.ReasonStatic,
				Metadata: map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
			},
		},
		{
			name: "Should only apply 1 scheduled step",
			flag: flag.InternalFlag{
				Variations: &map[string]*any{
					"variation_A": testconvert.Interface("value_A"),
					"variation_B": testconvert.Interface("value_B"),
				},
				DefaultRule: &flag.Rule{
					VariationResult: testconvert.String("variation_A"),
				},
				Metadata: &map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
				Scheduled: &[]flag.ScheduledStep{
					{
						InternalFlag: flag.InternalFlag{
							DefaultRule: &flag.Rule{
								VariationResult: testconvert.String("variation_B"),
							},
						},
						Date: testconvert.Time(time.Now().Add(-1 * time.Second)),
					},
					{
						InternalFlag: flag.InternalFlag{
							Variations: &map[string]*any{
								"variation_B": testconvert.Interface("value_QWERTY"),
							},
						},
						Date: testconvert.Time(time.Now().Add(2 * time.Second)),
					},
				},
			},
			args: args{
				flagName: "my-flag",
				user:     ffcontext.NewEvaluationContextBuilder("user-key").Build(),
				flagContext: flag.Context{
					DefaultSdkValue: "value_default",
				},
			},
			want: "value_B",
			want1: flag.ResolutionDetails{
				Variant: "variation_B",
				Reason:  flag.ReasonStatic,
				Metadata: map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
			},
		},
		{
			name: "Should only apply 1 scheduled step if step at the exact same time",
			flag: flag.InternalFlag{
				Variations: &map[string]*any{
					"variation_A": testconvert.Interface("value_A"),
					"variation_B": testconvert.Interface("value_B"),
				},
				DefaultRule: &flag.Rule{
					VariationResult: testconvert.String("variation_A"),
				},
				Metadata: &map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
				Scheduled: &[]flag.ScheduledStep{
					{
						InternalFlag: flag.InternalFlag{
							DefaultRule: &flag.Rule{
								VariationResult: testconvert.String("variation_B"),
							},
						},
						Date: testconvert.Time(time.Date(2022, 1, 1, 12, 12, 12, 12, time.UTC)),
					},
					{
						InternalFlag: flag.InternalFlag{
							Variations: &map[string]*any{
								"variation_B": testconvert.Interface("value_QWERTY"),
							},
						},
						Date: testconvert.Time(time.Now().Add(2 * time.Second)),
					},
				},
			},
			args: args{
				flagName: "my-flag",
				user: ffcontext.NewEvaluationContextBuilder("user-key").
					AddCustom("gofeatureflag", ffcontext.GoffContextSpecifics{
						CurrentDateTime: testconvert.Time(
							time.Date(2022, 1, 1, 12, 12, 12, 12, time.UTC),
						),
					}).
					Build(),
				flagContext: flag.Context{
					DefaultSdkValue: "value_default",
				},
			},
			want: "value_B",
			want1: flag.ResolutionDetails{
				Variant: "variation_B",
				Reason:  flag.ReasonStatic,
				Metadata: map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
			},
		},
		{
			name: "Should apply all scheduled steps in the past",
			flag: flag.InternalFlag{
				Variations: &map[string]*any{
					"variation_A": testconvert.Interface("value_A"),
					"variation_B": testconvert.Interface("value_B"),
				},
				DefaultRule: &flag.Rule{
					VariationResult: testconvert.String("variation_A"),
				},
				Metadata: &map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
				Scheduled: &[]flag.ScheduledStep{
					{
						InternalFlag: flag.InternalFlag{
							DefaultRule: &flag.Rule{
								VariationResult: testconvert.String("variation_B"),
							},
						},
						Date: testconvert.Time(time.Now().Add(-2 * time.Second)),
					},
					{
						InternalFlag: flag.InternalFlag{
							Variations: &map[string]*any{
								"variation_B": testconvert.Interface("value_QWERTY"),
							},
						},
						Date: testconvert.Time(time.Now().Add(-1 * time.Second)),
					},
				},
			},
			args: args{
				flagName: "my-flag",
				user:     ffcontext.NewEvaluationContextBuilder("user-key").Build(),
				flagContext: flag.Context{
					DefaultSdkValue: "value_default",
				},
			},
			want: "value_QWERTY",
			want1: flag.ResolutionDetails{
				Variant: "variation_B",
				Reason:  flag.ReasonStatic,
				Metadata: map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
			},
		},
		{
			name: "Should apply the most recent scheduled step when two steps edit the same rule name (newest date wins)",
			flag: flag.InternalFlag{
				Variations: &map[string]*any{
					"variationTrue":  testconvert.Interface(true),
					"variationFalse": testconvert.Interface(false),
				},
				Rules: &[]flag.Rule{
					{
						Name:            testconvert.String("DEV environment"),
						Query:           testconvert.String(`{"===":[{"var":"EnvironmentUUID"},"0ffcc8da-1f70-4229-8ef7-b5a3130cdd52"]}`),
						VariationResult: testconvert.String("variationFalse"),
					},
				},
				DefaultRule: &flag.Rule{
					Name:            testconvert.String("Default"),
					VariationResult: testconvert.String("variationFalse"),
				},
				Metadata: &map[string]any{
					"type":       "ADVANCED_FLAG",
					"metadataId": "5cbd0920-7b2c-4186-9cca-3313de925fe2",
				},
				Scheduled: &[]flag.ScheduledStep{
					{ // newest date, listed first
						InternalFlag: flag.InternalFlag{
							Rules: &[]flag.Rule{
								{
									Name:            testconvert.String("DEV environment"),
									Query:           testconvert.String(`{"===":[{"var":"EnvironmentUUID"},"0ffcc8da-1f70-4229-8ef7-b5a3130cdd52"]}`),
									VariationResult: testconvert.String("variationFalse"),
								},
							},
						},
						Date: testconvert.Time(time.Date(2026, 6, 11, 9, 50, 0, 0, time.UTC)),
					},
					{ // oldest date, listed second
						InternalFlag: flag.InternalFlag{
							Rules: &[]flag.Rule{
								{
									Name:            testconvert.String("DEV environment"),
									Query:           testconvert.String(`{"===":[{"var":"EnvironmentUUID"},"0ffcc8da-1f70-4229-8ef7-b5a3130cdd52"]}`),
									VariationResult: testconvert.String("variationTrue"),
								},
							},
						},
						Date: testconvert.Time(time.Date(2026, 6, 11, 9, 49, 0, 0, time.UTC)),
					},
				},
			},
			args: args{
				flagName: "my-flag",
				user: ffcontext.NewEvaluationContextBuilder("user-key").
					AddCustom("EnvironmentUUID", "0ffcc8da-1f70-4229-8ef7-b5a3130cdd52").
					AddCustom("gofeatureflag", ffcontext.GoffContextSpecifics{
						CurrentDateTime: testconvert.Time(
							time.Date(2026, 6, 11, 9, 51, 0, 0, time.UTC),
						),
					}).
					Build(),
				flagContext: flag.Context{
					DefaultSdkValue: false,
				},
			},
			// Newest scheduled step (09:50, variationFalse) must win over the
			// older one (09:49, variationTrue).
			want: false,
			want1: flag.ResolutionDetails{
				Variant:   "variationFalse",
				Reason:    flag.ReasonTargetingMatch,
				RuleIndex: testconvert.Int(0),
				RuleName:  testconvert.String("DEV environment"),
				Metadata: map[string]any{
					"type":              "ADVANCED_FLAG",
					"metadataId":        "5cbd0920-7b2c-4186-9cca-3313de925fe2",
					"evaluatedRuleName": "DEV environment",
				},
			},
		},
		{
			name: "Should keep rules added by an earlier scheduled step when a later step adds another rule",
			flag: flag.InternalFlag{
				Variations: &map[string]*any{
					"variation_A": testconvert.Interface("value_A"),
					"variation_B": testconvert.Interface("value_B"),
					"variation_C": testconvert.Interface("value_C"),
				},
				DefaultRule: &flag.Rule{
					VariationResult: testconvert.String("variation_A"),
				},
				Metadata: &map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
				Scheduled: &[]flag.ScheduledStep{
					{ // older step adds rule-a
						InternalFlag: flag.InternalFlag{
							Rules: &[]flag.Rule{
								{
									Name:            testconvert.String("rule-a"),
									Query:           testconvert.String("key eq \"user-a\""),
									VariationResult: testconvert.String("variation_B"),
								},
							},
						},
						Date: testconvert.Time(time.Date(2026, 6, 11, 9, 49, 0, 0, time.UTC)),
					},
					{ // newer step adds a different rule-b
						InternalFlag: flag.InternalFlag{
							Rules: &[]flag.Rule{
								{
									Name:            testconvert.String("rule-b"),
									Query:           testconvert.String("key eq \"user-b\""),
									VariationResult: testconvert.String("variation_C"),
								},
							},
						},
						Date: testconvert.Time(time.Date(2026, 6, 11, 9, 50, 0, 0, time.UTC)),
					},
				},
			},
			args: args{
				flagName: "my-flag",
				user: ffcontext.NewEvaluationContextBuilder("user-a").
					AddCustom("gofeatureflag", ffcontext.GoffContextSpecifics{
						CurrentDateTime: testconvert.Time(
							time.Date(2026, 6, 11, 9, 51, 0, 0, time.UTC),
						),
					}).
					Build(),
				flagContext: flag.Context{
					DefaultSdkValue: "value_default",
				},
			},
			// rule-a (added by the older step) must survive after the newer step
			// adds rule-b, so a "user-a" context still matches rule-a.
			want: "value_B",
			want1: flag.ResolutionDetails{
				Variant:   "variation_B",
				Reason:    flag.ReasonTargetingMatch,
				RuleIndex: testconvert.Int(0),
				RuleName:  testconvert.String("rule-a"),
				Metadata: map[string]any{
					"description":       "this is a flag",
					"issue-link":        "https://issue.link/GOFF-1",
					"evaluatedRuleName": "rule-a",
				},
			},
		},
		{
			name: "Should ignore scheduled steps with no dates",
			flag: flag.InternalFlag{
				Variations: &map[string]*any{
					"variation_A": testconvert.Interface("value_A"),
					"variation_B": testconvert.Interface("value_B"),
				},
				DefaultRule: &flag.Rule{
					VariationResult: testconvert.String("variation_A"),
				},
				Metadata: &map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
				Scheduled: &[]flag.ScheduledStep{
					{
						InternalFlag: flag.InternalFlag{
							Variations: &map[string]*any{
								"variation_A": testconvert.Interface("value_QWERTY"),
							},
						},
					},
				},
			},
			args: args{
				flagName: "my-flag",
				user:     ffcontext.NewEvaluationContextBuilder("user-key").Build(),
				flagContext: flag.Context{
					DefaultSdkValue: "value_default",
				},
			},
			want: "value_A",
			want1: flag.ResolutionDetails{
				Variant: "variation_A",
				Reason:  flag.ReasonStatic,
				Metadata: map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
			},
		},
		{
			name: "Should update a rule that exists with a scheduled step",
			flag: flag.InternalFlag{
				Variations: &map[string]*any{
					"variation_A": testconvert.Interface("value_A"),
					"variation_B": testconvert.Interface("value_B"),
				},
				Rules: &[]flag.Rule{
					{
						Name:            testconvert.String("rule1"),
						Query:           testconvert.String("key eq \"user-key\""),
						VariationResult: testconvert.String("variation_B"),
					},
				},
				DefaultRule: &flag.Rule{
					VariationResult: testconvert.String("variation_A"),
				},
				Metadata: &map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
				Scheduled: &[]flag.ScheduledStep{
					{
						Date: testconvert.Time(time.Now().Add(-1 * time.Second)),
						InternalFlag: flag.InternalFlag{
							Variations: &map[string]*any{
								"variation_C": testconvert.Interface("value_C"),
							},
							Rules: &[]flag.Rule{
								{
									Name:            testconvert.String("rule1"),
									VariationResult: testconvert.String("variation_C"),
								},
							},
						},
					},
				},
			},
			args: args{
				flagName: "my-flag",
				user:     ffcontext.NewEvaluationContextBuilder("user-key").Build(),
				flagContext: flag.Context{
					DefaultSdkValue: "value_default",
				},
			},
			want: "value_C",
			want1: flag.ResolutionDetails{
				Variant:   "variation_C",
				Reason:    flag.ReasonTargetingMatch,
				RuleIndex: testconvert.Int(0),
				RuleName:  testconvert.String("rule1"),
				Metadata: map[string]any{
					"description":       "this is a flag",
					"issue-link":        "https://issue.link/GOFF-1",
					"evaluatedRuleName": "rule1",
				},
			},
		},
		{
			name: "Should update default rule with a scheduled step",
			flag: flag.InternalFlag{
				Variations: &map[string]*any{
					"variation_A": testconvert.Interface("value_A"),
					"variation_B": testconvert.Interface("value_B"),
					"variation_C": testconvert.Interface("value_C"),
				},
				DefaultRule: &flag.Rule{
					VariationResult: testconvert.String("variation_C"),
				},
				Metadata: &map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
				Scheduled: &[]flag.ScheduledStep{
					{
						Date: testconvert.Time(time.Now().Add(-2 * time.Second)),
						InternalFlag: flag.InternalFlag{
							DefaultRule: &flag.Rule{
								Percentages: &map[string]float64{
									"variation_B": 30,
									"variation_C": 70,
								},
							},
						},
					},
				},
			},
			args: args{
				flagName: "my-flag",
				user:     ffcontext.NewEvaluationContextBuilder("user-key-123").Build(),
				flagContext: flag.Context{
					DefaultSdkValue: "value_default",
				},
			},
			want: "value_C",
			want1: flag.ResolutionDetails{
				Variant: "variation_C",
				Reason:  flag.ReasonSplit,
				Metadata: map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
			},
		},
		{
			name: "Should add a new rule with a scheduled step",
			flag: flag.InternalFlag{
				Variations: &map[string]*any{
					"variation_A": testconvert.Interface("value_A"),
					"variation_B": testconvert.Interface("value_B"),
				},
				Rules: &[]flag.Rule{
					{
						Name:            testconvert.String("rule1"),
						Query:           testconvert.String("key eq \"user-key\""),
						VariationResult: testconvert.String("variation_B"),
					},
				},
				Metadata: &map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
				DefaultRule: &flag.Rule{
					VariationResult: testconvert.String("variation_A"),
				},
				Scheduled: &[]flag.ScheduledStep{
					{
						Date: testconvert.Time(time.Now().Add(-1 * time.Second)),
						InternalFlag: flag.InternalFlag{
							Variations: &map[string]*any{
								"variation_C": testconvert.Interface("value_C"),
							},
							Rules: &[]flag.Rule{
								{
									Name:            testconvert.String("rule2"),
									Query:           testconvert.String("key eq \"user-key-123\""),
									VariationResult: testconvert.String("variation_C"),
								},
							},
						},
					},
				},
			},
			args: args{
				flagName: "my-flag",
				user:     ffcontext.NewEvaluationContextBuilder("user-key-123").Build(),
				flagContext: flag.Context{
					DefaultSdkValue: "value_default",
				},
			},
			want: "value_C",
			want1: flag.ResolutionDetails{
				Variant:   "variation_C",
				Reason:    flag.ReasonTargetingMatch,
				RuleIndex: testconvert.Int(1),
				RuleName:  testconvert.String("rule2"),
				Metadata: map[string]any{
					"description":       "this is a flag",
					"issue-link":        "https://issue.link/GOFF-1",
					"evaluatedRuleName": "rule2",
				},
			},
		},
		{
			name: "Should apply all the changes if all scheduled steps are in the past",
			flag: flag.InternalFlag{
				Variations: &map[string]*any{
					"variation_A": testconvert.Interface("value_A"),
					"variation_B": testconvert.Interface("value_B"),
				},
				DefaultRule: &flag.Rule{
					VariationResult: testconvert.String("variation_A"),
				},
				Metadata: &map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
				Scheduled: &[]flag.ScheduledStep{
					{
						InternalFlag: flag.InternalFlag{
							DefaultRule: &flag.Rule{
								VariationResult: testconvert.String("variation_B"),
							},
						},
						Date: testconvert.Time(time.Now().Add(-2 * time.Second)),
					},
					{
						InternalFlag: flag.InternalFlag{
							Variations: &map[string]*any{
								"variation_B": testconvert.Interface("value_QWERTY"),
							},
						},
						Date: testconvert.Time(time.Now().Add(-1 * time.Second)),
					},
				},
			},
			args: args{
				flagName: "my-flag",
				user:     ffcontext.NewEvaluationContextBuilder("user-key").Build(),
				flagContext: flag.Context{
					DefaultSdkValue: "value_default",
				},
			},
			want: "value_QWERTY",
			want1: flag.ResolutionDetails{
				Variant: "variation_B",
				Reason:  flag.ReasonStatic,
				Metadata: map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
			},
		},
		{
			name: "Should disable the flag with a scheduled step",
			flag: flag.InternalFlag{
				Variations: &map[string]*any{
					"variation_A": testconvert.Interface("value_A"),
					"variation_B": testconvert.Interface("value_B"),
				},
				DefaultRule: &flag.Rule{
					VariationResult: testconvert.String("variation_A"),
				},
				Metadata: &map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
				Scheduled: &[]flag.ScheduledStep{
					{
						InternalFlag: flag.InternalFlag{
							Disable:     testconvert.Bool(true),
							TrackEvents: testconvert.Bool(false),
							Version:     testconvert.String("1.0.0"),
						},
						Date: testconvert.Time(time.Now().Add(-2 * time.Second)),
					},
				},
			},
			args: args{
				flagName: "my-flag",
				user:     ffcontext.NewEvaluationContextBuilder("user-key").Build(),
				flagContext: flag.Context{
					DefaultSdkValue: "value_default",
				},
			},
			want: "value_default",
			want1: flag.ResolutionDetails{
				Variant: flag.VariationSDKDefault,
				Reason:  flag.ReasonDisabled,
				Metadata: map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
			},
		},
		{
			name: "Should create an experimentation for a dedicated time",
			flag: flag.InternalFlag{
				Variations: &map[string]*any{
					"variation_A": testconvert.Interface("value_A"),
					"variation_B": testconvert.Interface("value_B"),
				},
				DefaultRule: &flag.Rule{
					VariationResult: testconvert.String("variation_A"),
				},
				Metadata: &map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
				Scheduled: &[]flag.ScheduledStep{
					{
						InternalFlag: flag.InternalFlag{
							Experimentation: &flag.ExperimentationRollout{
								Start: testconvert.Time(time.Now().Add(-2 * time.Second)),
								End:   testconvert.Time(time.Now().Add(2 * time.Second)),
							},
						},
						Date: testconvert.Time(time.Now().Add(-1 * time.Second)),
					},
				},
			},
			args: args{
				flagName: "my-flag",
				user:     ffcontext.NewEvaluationContextBuilder("user-key").Build(),
				flagContext: flag.Context{
					DefaultSdkValue: "value_default",
				},
			},
			want: "value_A",
			want1: flag.ResolutionDetails{
				Variant: "variation_A",
				Reason:  flag.ReasonStatic,
				Metadata: map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
			},
		},
		{
			name: "Should not apply a scheduled step inside another scheduled step",
			flag: flag.InternalFlag{
				Variations: &map[string]*any{
					"variation_A": testconvert.Interface("value_A"),
					"variation_B": testconvert.Interface("value_B"),
				},
				DefaultRule: &flag.Rule{
					VariationResult: testconvert.String("variation_A"),
				},
				Metadata: &map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
				Scheduled: &[]flag.ScheduledStep{
					{
						InternalFlag: flag.InternalFlag{
							Variations: &map[string]*any{
								"variation_A": testconvert.Interface("value_AB"),
								"variation_B": testconvert.Interface("value_B"),
							},
							Scheduled: &[]flag.ScheduledStep{
								{
									InternalFlag: flag.InternalFlag{
										Variations: &map[string]*any{
											"variation_A": testconvert.Interface("value_ABC"),
										},
									},
									Date: testconvert.Time(time.Now().Add(-3 * time.Second)),
								},
							},
						},
						Date: testconvert.Time(time.Now().Add(-2 * time.Second)),
					},
				},
			},
			args: args{
				flagName: "my-flag",
				user:     ffcontext.NewEvaluationContextBuilder("user-key").Build(),
				flagContext: flag.Context{
					DefaultSdkValue: "value_default",
				},
			},
			want: "value_AB",
			want1: flag.ResolutionDetails{
				Variant: "variation_A",
				Reason:  flag.ReasonStatic,
				Metadata: map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
			},
		},
		{
			name: "Should return the false value if not in between initial and end percentage",
			flag: flag.InternalFlag{
				Variations: &map[string]*any{
					"variation_A": testconvert.Interface("value_A"),
					"variation_B": testconvert.Interface("value_B"),
				},
				DefaultRule: &flag.Rule{
					ProgressiveRollout: &flag.ProgressiveRollout{
						Initial: &flag.ProgressiveRolloutStep{
							Variation:  testconvert.String("variation_A"),
							Percentage: testconvert.Float64(0),
							Date:       testconvert.Time(time.Now().Add(-10 * time.Second)),
						},
						End: &flag.ProgressiveRolloutStep{
							Variation:  testconvert.String("variation_B"),
							Percentage: testconvert.Float64(5),
							Date:       testconvert.Time(time.Now().Add(-1 * time.Second)),
						},
					},
				},
				Metadata: &map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
			},
			args: args{
				flagName: "my-flag",
				user:     ffcontext.NewEvaluationContextBuilder("user-key").Build(),
				flagContext: flag.Context{
					DefaultSdkValue: "value_default",
				},
			},
			want: "value_A",
			want1: flag.ResolutionDetails{
				Variant:   "variation_A",
				Reason:    flag.ReasonSplit,
				Cacheable: false,
				Metadata: map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
			},
		},
		{
			name: "Should return the reason TARGETING_MATCH if rule apply and return a simple variation",
			flag: flag.InternalFlag{
				Variations: &map[string]*any{
					"variation_A": testconvert.Interface("value_A"),
					"variation_B": testconvert.Interface("value_B"),
				},
				Rules: &[]flag.Rule{
					{
						Name:            testconvert.String("test-rule"),
						Query:           testconvert.String("key eq \"user-key\""),
						VariationResult: testconvert.String("variation_A"),
					},
				},
				DefaultRule: &flag.Rule{
					VariationResult: testconvert.String("variation_A"),
				},
				Metadata: &map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
			},
			args: args{
				flagName: "my-flag",
				user:     ffcontext.NewEvaluationContextBuilder("user-key").Build(),
				flagContext: flag.Context{
					DefaultSdkValue: "value_default",
				},
			},
			want: "value_A",
			want1: flag.ResolutionDetails{
				Variant:   "variation_A",
				Reason:    flag.ReasonTargetingMatch,
				RuleIndex: testconvert.Int(0),
				RuleName:  testconvert.String("test-rule"),
				Cacheable: true,
				Metadata: map[string]any{
					"description":       "this is a flag",
					"issue-link":        "https://issue.link/GOFF-1",
					"evaluatedRuleName": "test-rule",
				},
			},
		},
		{
			name: "Should return the reason TARGETING_MATCH_SPLIT if rule apply and has percentage",
			flag: flag.InternalFlag{
				Variations: &map[string]*any{
					"variation_A": testconvert.Interface("value_A"),
					"variation_B": testconvert.Interface("value_B"),
				},
				Rules: &[]flag.Rule{
					{
						Name:  testconvert.String("test-rule"),
						Query: testconvert.String("key eq \"user-key\""),
						Percentages: &map[string]float64{
							"variation_A": 50,
							"variation_B": 50,
						},
					},
				},
				DefaultRule: &flag.Rule{
					VariationResult: testconvert.String("variation_A"),
				},
				Metadata: &map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
			},
			args: args{
				flagName: "my-flag",
				user:     ffcontext.NewEvaluationContextBuilder("user-key").Build(),
				flagContext: flag.Context{
					DefaultSdkValue: "value_default",
				},
			},
			want: "value_A",
			want1: flag.ResolutionDetails{
				Variant:   "variation_A",
				Reason:    flag.ReasonTargetingMatchSplit,
				RuleIndex: testconvert.Int(0),
				RuleName:  testconvert.String("test-rule"),
				Cacheable: true,
				Metadata: map[string]any{
					"description":       "this is a flag",
					"issue-link":        "https://issue.link/GOFF-1",
					"evaluatedRuleName": "test-rule",
				},
			},
		},
		{
			name: "Should return the reason TARGETING_MATCH_SPLIT if rule apply and has progressive rollout",
			flag: flag.InternalFlag{
				Variations: &map[string]*any{
					"variation_A": testconvert.Interface("value_A"),
					"variation_B": testconvert.Interface("value_B"),
				},
				Rules: &[]flag.Rule{
					{
						Name:  testconvert.String("test-rule"),
						Query: testconvert.String("key eq \"user-key\""),
						ProgressiveRollout: &flag.ProgressiveRollout{
							Initial: &flag.ProgressiveRolloutStep{
								Variation:  testconvert.String("variation_A"),
								Percentage: testconvert.Float64(0),
								Date:       testconvert.Time(time.Now()),
							},
							End: &flag.ProgressiveRolloutStep{
								Variation:  testconvert.String("variation_B"),
								Percentage: testconvert.Float64(100),
								Date:       testconvert.Time(time.Now().Add(1 * time.Minute)),
							},
						},
					},
				},
				DefaultRule: &flag.Rule{
					VariationResult: testconvert.String("variation_A"),
				},
				Metadata: &map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
			},
			args: args{
				flagName: "my-flag",
				user:     ffcontext.NewEvaluationContextBuilder("user-key").Build(),
				flagContext: flag.Context{
					DefaultSdkValue: "value_default",
				},
			},
			want: "value_A",
			want1: flag.ResolutionDetails{
				Variant:   "variation_A",
				Reason:    flag.ReasonTargetingMatchSplit,
				RuleIndex: testconvert.Int(0),
				RuleName:  testconvert.String("test-rule"),
				Cacheable: false,
				Metadata: map[string]any{
					"description":       "this is a flag",
					"issue-link":        "https://issue.link/GOFF-1",
					"evaluatedRuleName": "test-rule",
				},
			},
		},
		{
			name: "Should return the reason SPLIT if rule not apply and has percentage",
			flag: flag.InternalFlag{
				Variations: &map[string]*any{
					"variation_A": testconvert.Interface("value_A"),
					"variation_B": testconvert.Interface("value_B"),
				},
				Rules: &[]flag.Rule{
					{
						Name:            testconvert.String("test-rule"),
						Query:           testconvert.String("key eq \"user-key2\""),
						VariationResult: testconvert.String("variation_B"),
					},
				},
				DefaultRule: &flag.Rule{
					Percentages: &map[string]float64{
						"variation_A": 50,
						"variation_B": 50,
					},
				},
				Metadata: &map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
			},
			args: args{
				flagName: "my-flag",
				user:     ffcontext.NewEvaluationContextBuilder("user-key").Build(),
				flagContext: flag.Context{
					DefaultSdkValue: "value_default",
				},
			},
			want: "value_A",
			want1: flag.ResolutionDetails{
				Variant:   "variation_A",
				Reason:    flag.ReasonSplit,
				Cacheable: true,
				Metadata: map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
			},
		},
		{
			name: "Should return the reason DEFAULT if rule not apply and has default variation",
			flag: flag.InternalFlag{
				Variations: &map[string]*any{
					"variation_A": testconvert.Interface("value_A"),
					"variation_B": testconvert.Interface("value_B"),
				},
				Rules: &[]flag.Rule{
					{
						Name:            testconvert.String("test-rule"),
						Query:           testconvert.String("key eq \"user-key2\""),
						VariationResult: testconvert.String("variation_B"),
					},
				},
				DefaultRule: &flag.Rule{
					VariationResult: testconvert.String("variation_A"),
				},
				Metadata: &map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
			},
			args: args{
				flagName: "my-flag",
				user:     ffcontext.NewEvaluationContextBuilder("user-key").Build(),
				flagContext: flag.Context{
					DefaultSdkValue: "value_default",
				},
			},
			want: "value_A",
			want1: flag.ResolutionDetails{
				Variant:   "variation_A",
				Reason:    flag.ReasonDefault,
				Cacheable: true,
				Metadata: map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
			},
		},
		{
			name: "Should return the reason STATIC if no rule and has default variation",
			flag: flag.InternalFlag{
				Variations: &map[string]*any{
					"variation_A": testconvert.Interface("value_A"),
					"variation_B": testconvert.Interface("value_B"),
				},
				DefaultRule: &flag.Rule{
					VariationResult: testconvert.String("variation_A"),
				},
				Metadata: &map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
			},
			args: args{
				flagName: "my-flag",
				user:     ffcontext.NewEvaluationContextBuilder("user-key").Build(),
				flagContext: flag.Context{
					DefaultSdkValue: "value_default",
				},
			},
			want: "value_A",
			want1: flag.ResolutionDetails{
				Variant:   "variation_A",
				Reason:    flag.ReasonStatic,
				Cacheable: true,
				Metadata: map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
			},
		},
		{
			name: "Should return the reason STATIC if no rule and has default percentage to 100%",
			flag: flag.InternalFlag{
				Variations: &map[string]*any{
					"variation_A": testconvert.Interface("value_A"),
					"variation_B": testconvert.Interface("value_B"),
				},
				DefaultRule: &flag.Rule{
					Percentages: &map[string]float64{
						"variation_A": 100,
						"variation_B": 0,
					},
				},
				Metadata: &map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
			},
			args: args{
				flagName: "my-flag",
				user:     ffcontext.NewEvaluationContextBuilder("user-key").Build(),
				flagContext: flag.Context{
					DefaultSdkValue: "value_default",
				},
			},
			want: "value_A",
			want1: flag.ResolutionDetails{
				Variant:   "variation_A",
				Reason:    flag.ReasonStatic,
				Cacheable: true,
				Metadata: map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
			},
		},
		{
			name: "Should use the environment as a rule criteria",
			flag: flag.InternalFlag{
				Variations: &map[string]*any{
					"A": testconvert.Interface(false),
					"B": testconvert.Interface(true),
				},
				Rules: &[]flag.Rule{
					{
						Query:           testconvert.String("env == \"development\""),
						VariationResult: testconvert.String("A"),
					},
					{
						Query: testconvert.String("(env == \"production\") " +
							"or (env == \"staging\") or (env == \"qa\")"),
						VariationResult: testconvert.String("B"),
					},
				},
				DefaultRule: &flag.Rule{
					VariationResult: testconvert.String("B"),
				},
				Metadata: &map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
			},
			args: args{
				flagName: "feature",
				user:     ffcontext.NewEvaluationContextBuilder("1").Build(),
				flagContext: flag.Context{
					DefaultSdkValue: true,
					EvaluationContextEnrichment: map[string]any{
						"env": "development",
					},
				},
			},
			want: false,
			want1: flag.ResolutionDetails{
				Variant:   "A",
				Reason:    flag.ReasonTargetingMatch,
				Cacheable: true,
				RuleIndex: testconvert.Int(0),
				Metadata: map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
			},
		},
		{
			name: "Should have a targeting match if common evaluation context match",
			flag: flag.InternalFlag{
				Variations: &map[string]*any{
					"A": testconvert.Interface("A"),
					"B": testconvert.Interface("B"),
				},
				Rules: &[]flag.Rule{
					{
						Query:           testconvert.String("environment eq \"prod\""),
						VariationResult: testconvert.String("A"),
					},
				},
				DefaultRule: &flag.Rule{
					VariationResult: testconvert.String("B"),
				},
			},
			args: args{
				flagName: "my-flag",
				user:     ffcontext.NewEvaluationContext("user-key"),
				flagContext: flag.Context{
					DefaultSdkValue: "default-sdk",
					EvaluationContextEnrichment: map[string]any{
						"environment": "prod",
					},
				},
			},
			want: "A",
			want1: flag.ResolutionDetails{
				Variant:   "A",
				Reason:    flag.ReasonTargetingMatch,
				RuleIndex: testconvert.Int(0),
				Cacheable: true,
			},
		},
		{
			name: "EvaluationContextEnrichment should override request evaluation context",
			flag: flag.InternalFlag{
				Variations: &map[string]*any{
					"A": testconvert.Interface("A"),
					"B": testconvert.Interface("B"),
				},
				Rules: &[]flag.Rule{
					{
						Query:           testconvert.String("environment eq \"prod\""),
						VariationResult: testconvert.String("A"),
					},
				},
				DefaultRule: &flag.Rule{
					VariationResult: testconvert.String("B"),
				},
			},
			args: args{
				flagName: "my-flag",
				user: ffcontext.NewEvaluationContextBuilder("key1").
					AddCustom("environment", "dev").
					Build(),
				flagContext: flag.Context{
					DefaultSdkValue: "default-sdk",
					EvaluationContextEnrichment: map[string]any{
						"environment": "prod",
					},
				},
			},
			want: "A",
			want1: flag.ResolutionDetails{
				Variant:   "A",
				Reason:    flag.ReasonTargetingMatch,
				RuleIndex: testconvert.Int(0),
				Cacheable: true,
			},
		},
		{
			name: "Should return sdk default value when we have an error in the deep copy",
			flag: flag.InternalFlag{
				Experimentation: &flag.ExperimentationRollout{
					Start: testconvert.Time(time.Now().Add(-15 * time.Second)),
					End:   testconvert.Time(time.Now().Add(-5 * time.Second)),
				},
				Metadata: &map[string]any{
					"description": make(chan int),
					"issue-link":  "https://issue.link/GOFF-1",
				},
				Scheduled: &[]flag.ScheduledStep{
					{
						Date: testconvert.Time(time.Now().Add(-10 * time.Second)),
						InternalFlag: flag.InternalFlag{
							Experimentation: &flag.ExperimentationRollout{
								Start: testconvert.Time(time.Now().Add(-5 * time.Second)),
								End:   testconvert.Time(time.Now().Add(5 * time.Second)),
							},
						},
					},
				},
			},
			args: args{
				flagName: "my-flag",
				user:     ffcontext.NewEvaluationContext("user-key"),
				flagContext: flag.Context{
					DefaultSdkValue: "default-sdk",
				},
			},
			want: "default-sdk",
			want1: flag.ResolutionDetails{
				Variant:      "SdkDefault",
				Reason:       flag.ReasonError,
				ErrorCode:    flag.ErrorCodeGeneral,
				ErrorMessage: "json: unsupported type: chan int",
			},
		},
		{
			name: "Empty targeting key for static flag should succeed",
			flag: flag.InternalFlag{
				Variations: &map[string]*any{
					"variation_A": testconvert.Interface(true),
					"variation_B": testconvert.Interface(false),
				},
				DefaultRule: &flag.Rule{
					VariationResult: testconvert.String("variation_A"),
				},
				Metadata: &map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
			},
			args: args{
				flagName: "my-flag",
				user:     ffcontext.NewEvaluationContext(""),
				flagContext: flag.Context{
					DefaultSdkValue: false,
				},
			},
			want: true,
			want1: flag.ResolutionDetails{
				Variant:   "variation_A",
				Reason:    flag.ReasonStatic,
				Cacheable: true,
				Metadata: map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
			},
		},
		{
			name: "Empty bucketing key for static flag should succeed",
			flag: flag.InternalFlag{
				Variations: &map[string]*any{
					"variation_A": testconvert.Interface(true),
					"variation_B": testconvert.Interface(false),
				},
				DefaultRule: &flag.Rule{
					VariationResult: testconvert.String("variation_A"),
				},
				Metadata: &map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
				BucketingKey: testconvert.String("teamId"),
			},
			args: args{
				flagName: "my-flag",
				user: ffcontext.NewEvaluationContextBuilder("toto").
					AddCustom("teamId", "").
					Build(),
				flagContext: flag.Context{
					DefaultSdkValue: false,
				},
			},
			want: true,
			want1: flag.ResolutionDetails{
				Variant:   "variation_A",
				Reason:    flag.ReasonStatic,
				Cacheable: true,
				Metadata: map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
			},
		},
		{
			name: "Empty targeting key for percentage flag should fail",
			flag: flag.InternalFlag{
				Variations: &map[string]*any{
					"variation_A": testconvert.Interface(true),
					"variation_B": testconvert.Interface(false),
				},
				DefaultRule: &flag.Rule{
					Percentages: &map[string]float64{
						"variation_A": 50,
						"variation_B": 50,
					},
				},
				Metadata: &map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
			},
			args: args{
				flagName: "my-flag",
				user:     ffcontext.NewEvaluationContext(""),
				flagContext: flag.Context{
					DefaultSdkValue: false,
				},
			},
			want: false,
			want1: flag.ResolutionDetails{
				Variant:      "SdkDefault",
				Reason:       flag.ReasonError,
				ErrorCode:    flag.ErrorCodeTargetingKeyMissing,
				ErrorMessage: "Error: Empty targeting key",
				Cacheable:    false,
				Metadata: map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got any
			var got1 flag.ResolutionDetails
			if tt.args.parents == nil {
				got, got1 = tt.flag.Value(tt.args.flagName, tt.args.user, tt.args.flagContext)
			} else {
				got, got1 = tt.flag.ValueWithParents(tt.args.flagName, tt.args.user, tt.args.flagContext, tt.args.parents)
			}
			// The context used is covered by TestInternalFlag_Value_EvaluationContextUsed.
			assert.NotNil(t, got1.EvaluationContextUsed)
			got1.EvaluationContextUsed = nil
			assert.Equalf(t, tt.want, got, "not expected value: %s", cmp.Diff(tt.want, got))
			assert.Equalf(t, tt.want1, got1, "not expected value: %s", cmp.Diff(tt.want1, got1))
		})
	}
}

func TestInternalFlag_WeightedRolloutReasons(t *testing.T) {
	tests := []struct {
		name          string
		weights       map[string]float64
		wantDefault   flag.ResolutionReason
		wantTargeting flag.ResolutionReason
	}{
		{
			name:          "two weights of 100",
			weights:       map[string]float64{"on": 100, "off": 100},
			wantDefault:   flag.ReasonSplit,
			wantTargeting: flag.ReasonTargetingMatchSplit,
		},
		{
			name:          "100 alongside another positive weight",
			weights:       map[string]float64{"on": 100, "off": 25},
			wantDefault:   flag.ReasonSplit,
			wantTargeting: flag.ReasonTargetingMatchSplit,
		},
		{
			name:          "only one positive weight below 100",
			weights:       map[string]float64{"on": 25, "off": 0},
			wantDefault:   flag.ReasonStatic,
			wantTargeting: flag.ReasonTargetingMatch,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := ffcontext.NewEvaluationContext("user-key")
			f := flag.InternalFlag{
				Variations: &map[string]*any{
					"on":  testconvert.Interface(true),
					"off": testconvert.Interface(false),
				},
				DefaultRule: &flag.Rule{Percentages: &tt.weights},
			}
			_, details := f.Value("parent", ctx, flag.Context{})
			assert.Equal(t, tt.wantDefault, details.Reason)

			f.Rules = &[]flag.Rule{{
				Query:       testconvert.String(`key eq "user-key"`),
				Percentages: &tt.weights,
			}}
			f.DefaultRule = &flag.Rule{VariationResult: testconvert.String("off")}
			_, details = f.Value("parent", ctx, flag.Context{})
			assert.Equal(t, tt.wantTargeting, details.Reason)
		})
	}
}

func TestInternalFlag_ValueWithBucketingKey(t *testing.T) {
	type args struct {
		flagName    string
		user        ffcontext.Context
		flagContext flag.Context
	}
	tests := []struct {
		name                string
		flag                flag.InternalFlag
		args                args
		wantForTargetingKey string
		wantForTeamID       string
	}{
		{
			name: "Should use custom bucketing key when set",
			flag: flag.InternalFlag{
				Variations: &map[string]*any{
					"variation_A": testconvert.Interface("value_A"),
					"variation_B": testconvert.Interface("value_B"),
					"variation_C": testconvert.Interface("value_C"),
				},
				BucketingKey: testconvert.String("teamId"),
				DefaultRule: &flag.Rule{
					Percentages: &map[string]float64{
						"variation_A": 33,
						"variation_B": 67,
					},
				},
			},
			args: args{
				flagName: "my-flag",
				user: ffcontext.NewEvaluationContextBuilder("user-key").
					AddCustom("teamId", "team-123").
					Build(),
				flagContext: flag.Context{
					DefaultSdkValue: "value_default",
				},
			},
			wantForTargetingKey: "variation_A",
			wantForTeamID:       "variation_B",
		},
		{
			name: "Should use nested bucketing key when set",
			flag: flag.InternalFlag{
				Variations: &map[string]*any{
					"variation_A": testconvert.Interface("value_A"),
					"variation_B": testconvert.Interface("value_B"),
					"variation_C": testconvert.Interface("value_C"),
				},
				BucketingKey: testconvert.String("company.id"),
				DefaultRule: &flag.Rule{
					Percentages: &map[string]float64{
						"variation_A": 33,
						"variation_B": 67,
					},
				},
			},
			args: args{
				flagName: "my-flag",
				user: ffcontext.NewEvaluationContextBuilder("user-key").
					AddCustom("teamId", "team-123").
					AddCustom("company", map[string]any{
						"id": "company-456",
					}).
					Build(),
				flagContext: flag.Context{
					DefaultSdkValue: "value_default",
				},
			},
			wantForTargetingKey: "variation_A",
			wantForTeamID:       "variation_B",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			flagWithBucketingKey := tt.flag

			_, got := flagWithBucketingKey.Value(
				tt.args.flagName,
				tt.args.user,
				tt.args.flagContext,
			)
			assert.Equal(t, tt.wantForTeamID, got.Variant)

			flagWithoutBucketingKey := tt.flag
			flagWithoutBucketingKey.BucketingKey = testconvert.String("")
			_, got = flagWithoutBucketingKey.Value(
				tt.args.flagName,
				tt.args.user,
				tt.args.flagContext,
			)

			assert.Equal(t, tt.wantForTargetingKey, got.Variant)
		})
	}
}

func TestInternalFlag_ValueWithInvalidBucketingKey(t *testing.T) {
	type args struct {
		flagName    string
		user        ffcontext.Context
		flagContext flag.Context
	}
	tests := []struct {
		name string
		flag flag.InternalFlag
		args args
		want flag.ResolutionDetails
	}{
		{
			name: "Should return error when bucketing key not found",
			flag: flag.InternalFlag{
				Variations: &map[string]*any{
					"variation_A": testconvert.Interface("value_A"),
					"variation_B": testconvert.Interface("value_B"),
					"variation_C": testconvert.Interface("value_C"),
				},
				BucketingKey: testconvert.String("teamId"),
				DefaultRule: &flag.Rule{
					Percentages: &map[string]float64{
						"variation_A": 33,
						"variation_B": 67,
					},
				},
			},
			args: args{
				flagName:    "my-flag",
				user:        ffcontext.NewEvaluationContextBuilder("user-key").Build(),
				flagContext: flag.Context{},
			},
			want: flag.ResolutionDetails{
				Variant:      "SdkDefault",
				Reason:       flag.ReasonError,
				ErrorCode:    flag.ErrorCodeTargetingKeyMissing,
				ErrorMessage: "impossible to find bucketingKey in context: nested key not found: teamId",
			},
		},
		{
			name: "Should return error when nested bucketing key not found",
			flag: flag.InternalFlag{
				Variations: &map[string]*any{
					"variation_A": testconvert.Interface("value_A"),
					"variation_B": testconvert.Interface("value_B"),
					"variation_C": testconvert.Interface("value_C"),
				},
				BucketingKey: testconvert.String("company.id"),
				DefaultRule: &flag.Rule{
					Percentages: &map[string]float64{
						"variation_A": 33,
						"variation_B": 67,
					},
				},
			},
			args: args{
				flagName: "my-flag",
				user: ffcontext.NewEvaluationContextBuilder("user-key").
					AddCustom("company", map[string]any{
						"name": "acme-corp",
					}).
					Build(),
				flagContext: flag.Context{},
			},
			want: flag.ResolutionDetails{
				Variant:      "SdkDefault",
				Reason:       flag.ReasonError,
				ErrorCode:    flag.ErrorCodeTargetingKeyMissing,
				ErrorMessage: "impossible to find bucketingKey in context: nested key not found: company.id",
			},
		},
		{
			name: "Should return error when nested bucketing key is not a string",
			flag: flag.InternalFlag{
				Variations: &map[string]*any{
					"variation_A": testconvert.Interface("value_A"),
					"variation_B": testconvert.Interface("value_B"),
					"variation_C": testconvert.Interface("value_C"),
				},
				BucketingKey: testconvert.String("company.id"),
				DefaultRule: &flag.Rule{
					Percentages: &map[string]float64{
						"variation_A": 33,
						"variation_B": 67,
					},
				},
			},
			args: args{
				flagName: "my-flag",
				user: ffcontext.NewEvaluationContextBuilder("user-key").
					AddCustom("company", map[string]any{
						"id": 12345,
					}).
					Build(),
				flagContext: flag.Context{},
			},
			want: flag.ResolutionDetails{
				Variant:      "SdkDefault",
				Reason:       flag.ReasonError,
				ErrorCode:    flag.ErrorCodeTargetingKeyMissing,
				ErrorMessage: "invalid bucketing key",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, got := tt.flag.Value(tt.args.flagName, tt.args.user, tt.args.flagContext)
			assert.NotNil(t, got.EvaluationContextUsed)
			got.EvaluationContextUsed = nil
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestFlag_ProgressiveRollout(t *testing.T) {
	f := &flag.InternalFlag{
		Variations: &map[string]*any{
			"variation_A": testconvert.Interface("value_A"),
			"variation_B": testconvert.Interface("value_B"),
		},
		DefaultRule: &flag.Rule{
			ProgressiveRollout: &flag.ProgressiveRollout{
				Initial: &flag.ProgressiveRolloutStep{
					Variation:  testconvert.String("variation_A"),
					Percentage: testconvert.Float64(0),
					Date:       testconvert.Time(time.Now().Add(1 * time.Second)),
				},
				End: &flag.ProgressiveRolloutStep{
					Variation:  testconvert.String("variation_B"),
					Percentage: testconvert.Float64(100),
					Date:       testconvert.Time(time.Now().Add(2 * time.Second)),
				},
			},
		},
	}

	user := ffcontext.NewEvaluationContextBuilder("test").AddCustom("anonymous", true).Build()
	flagName := "test-flag"

	// We evaluate the same flag multiple time overtime.
	v, _ := f.Value(flagName, user, flag.Context{})
	assert.Equal(t, f.GetVariationValue("variation_A"), v)

	time.Sleep(1 * time.Second)
	v2, _ := f.Value(flagName, user, flag.Context{})
	assert.Equal(t, f.GetVariationValue("variation_A"), v2)

	time.Sleep(1 * time.Second)
	v3, _ := f.Value(flagName, user, flag.Context{})
	assert.Equal(t, f.GetVariationValue("variation_B"), v3)
}

func TestInternalFlag_GetVariations(t *testing.T) {
	tests := []struct {
		name string
		flag flag.InternalFlag
		want map[string]*any
	}{
		{
			name: "Should return empty map if variations nil",
			flag: flag.InternalFlag{Variations: nil},
			want: map[string]*any{},
		},
		{
			name: "Should return empty map if variations empty map",
			flag: flag.InternalFlag{
				Variations: &map[string]*any{},
			},
			want: map[string]*any{},
		},
		{
			name: "Should return variations if map is not empty",
			flag: flag.InternalFlag{
				Variations: &map[string]*any{
					"varA": testconvert.Interface("valueA"),
					"varB": testconvert.Interface("valueB"),
				},
			},
			want: map[string]*any{
				"varA": testconvert.Interface("valueA"),
				"varB": testconvert.Interface("valueB"),
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equalf(t, tt.want, tt.flag.GetVariations(), "GetVariations()")
		})
	}
}

func TestInternalFlag_GetRuleIndexByName(t *testing.T) {
	tests := []struct {
		name     string
		flag     flag.InternalFlag
		ruleName string
		want     *int
	}{
		{
			name: "Should return nil if no rules in flag",
			flag: flag.InternalFlag{
				Rules: nil,
			},
			ruleName: "rule1",
			want:     nil,
		},
		{
			name: "Should return nil if empty slide of rule",
			flag: flag.InternalFlag{
				Rules: &[]flag.Rule{},
			},
			ruleName: "rule1",
			want:     nil,
		},
		{
			name: "Should return nil if empty slide of rule",
			flag: flag.InternalFlag{
				Rules: &[]flag.Rule{
					{
						Name: testconvert.String("rule0"),
					},
					{
						Name: testconvert.String("rule1"),
					},
				},
			},
			ruleName: "rule1",
			want:     testconvert.Int(1),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equalf(
				t,
				tt.want,
				tt.flag.GetRuleIndexByName(tt.ruleName),
				"GetRuleIndexByName(%v)",
				tt.ruleName,
			)
		})
	}
}

func TestInternalFlag_GetVariationValue(t *testing.T) {
	tests := []struct {
		name      string
		flag      flag.InternalFlag
		variation string
		want      any
	}{
		{
			name: "Should return nil if variation does not exist",
			flag: flag.InternalFlag{
				Variations: &map[string]*any{
					"varA": testconvert.Interface("valueA"),
					"varB": testconvert.Interface("valueB"),
				},
			},
			variation: "varC",
			want:      nil,
		},
		{
			name: "Should return variation value if exists",
			flag: flag.InternalFlag{
				Variations: &map[string]*any{
					"varA": testconvert.Interface("valueA"),
					"varB": testconvert.Interface("valueB"),
				},
			},
			variation: "varA",
			want:      "valueA",
		},
		{
			name: "Should return nil if variation value is nil",
			flag: flag.InternalFlag{
				Variations: &map[string]*any{
					"varA": testconvert.Interface(nil),
					"varB": testconvert.Interface("valueB"),
				},
			},
			variation: "varA",
			want:      nil,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equalf(
				t,
				tt.want,
				tt.flag.GetVariationValue(tt.variation),
				"GetVariationValue(%v)",
				tt.variation,
			)
		})
	}
}

func TestInternalFlag_IsValid(t *testing.T) {
	type fields = flag.InternalFlag
	withDependencies := func(deps ...flag.FlagDependency) fields {
		f := newDependencyTestFlag("on")
		f.DependsOn = &deps
		return *f
	}
	first := flag.FlagDependency{Name: "first", Variation: "on"}
	second := flag.FlagDependency{Name: "second", Variation: "on"}
	direct := *newDependencyTestFlag("on")
	direct.DependsOn = &[]flag.FlagDependency{}
	nested := withDependencies(first)
	parents := func(other *flag.InternalFlag) flag.ParentLookup {
		return flag.Parents[*flag.InternalFlag]{"first": &direct, "second": other}
	}
	now := time.Date(2027, 3, 1, 0, 0, 0, 0, time.UTC)
	past := flag.ScheduledStep{Date: testconvert.Time(now.Add(-time.Hour)), InternalFlag: nested}
	future := flag.ScheduledStep{Date: testconvert.Time(now.Add(time.Hour)), InternalFlag: nested}
	withSteps := func(f fields, steps ...flag.ScheduledStep) fields {
		f.Scheduled = &steps
		return f
	}
	tests := []struct {
		name       string
		fields     fields
		parents    flag.ParentLookup
		evaluateAt *time.Time
		wantErr    assert.ErrorAssertionFunc
		errorMsg   string
	}{
		{
			name:     "empty dependency",
			fields:   withDependencies(first, flag.FlagDependency{}),
			wantErr:  assert.Error,
			errorMsg: "invalid dependsOn entry 2: flag and variation are required",
		},
		{
			name:     "missing dependency flag",
			fields:   withDependencies(first, flag.FlagDependency{Variation: "on"}),
			wantErr:  assert.Error,
			errorMsg: "invalid dependsOn entry 2: flag and variation are required",
		},
		{
			name:     "missing dependency variation",
			fields:   withDependencies(first, flag.FlagDependency{Name: "second"}),
			wantErr:  assert.Error,
			errorMsg: "invalid dependsOn entry 2: flag and variation are required",
		},
		{
			name:     "same parent with different variations",
			fields:   withDependencies(first, flag.FlagDependency{Name: "first", Variation: "off"}),
			wantErr:  assert.Error,
			errorMsg: `invalid dependsOn entry 2: flag "first" is already listed`,
		},
		{
			name:     "same parent repeated later with the same variation",
			fields:   withDependencies(first, second, first),
			wantErr:  assert.Error,
			errorMsg: `invalid dependsOn entry 3: flag "first" is already listed`,
		},
		{
			name:    "different direct parents requiring the same variation",
			fields:  withDependencies(first, second),
			parents: parents(&direct),
			wantErr: assert.NoError,
		},
		{
			name:    "typed nil parent is handled at evaluation time",
			fields:  withDependencies(first, second),
			parents: parents(nil),
			wantErr: assert.NoError,
		},
		{
			name:     "second parent has its own dependency",
			fields:   withDependencies(first, second),
			parents:  parents(&nested),
			wantErr:  assert.Error,
			errorMsg: `cannot depend on flag "second" because it depends on "first"`,
		},
		{
			name:     "second parent does not define the required variation",
			fields:   withDependencies(first, second),
			parents:  parents(&flag.InternalFlag{Variations: &map[string]*any{"off": testconvert.Interface(false)}}),
			wantErr:  assert.Error,
			errorMsg: `cannot depend on variation "on" because flag "second" does not define it`,
		},
		{
			name:       "dependsOn in a past step",
			fields:     withSteps(*newDependencyTestFlag("on"), past),
			evaluateAt: &now,
			wantErr:    assert.Error,
			errorMsg:   "invalid scheduledRollout step 1: dependsOn must be defined at the flag level",
		},
		{
			name:       "dependsOn in a future step",
			fields:     withSteps(*newDependencyTestFlag("on"), future),
			evaluateAt: &now,
			wantErr:    assert.Error,
			errorMsg:   "invalid scheduledRollout step 1: dependsOn must be defined at the flag level",
		},
		{
			name:       "empty dependency list on an undated step",
			fields:     withSteps(*newDependencyTestFlag("on"), flag.ScheduledStep{InternalFlag: direct}),
			evaluateAt: &now,
			wantErr:    assert.Error,
			errorMsg:   "invalid scheduledRollout step 1: dependsOn must be defined at the flag level",
		},
		{
			name:       "original scheduled step number even when a root parent is missing",
			fields:     withSteps(nested, flag.ScheduledStep{Date: &now}, past),
			evaluateAt: &now,
			wantErr:    assert.Error,
			errorMsg:   "invalid scheduledRollout step 2: dependsOn must be defined at the flag level",
		},
		{
			name: "no variation",
			fields: fields{
				Variations: &map[string]*any{},
			},
			wantErr:  assert.Error,
			errorMsg: "no variation available",
		},
		{
			name: "different types in variation",
			fields: fields{
				Variations: &map[string]*any{
					"A": testconvert.Interface("A"),
					"C": testconvert.Interface("C"),
					"B": testconvert.Interface(120.1),
				},
				DefaultRule: &flag.Rule{
					VariationResult: testconvert.String("A"),
				},
				Metadata: &map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
			},
			errorMsg: "all variations should have the same type",
			wantErr:  assert.Error,
		},
		{
			name: "different types in variation int/float should be ok",
			fields: fields{
				Variations: &map[string]*any{
					"A": testconvert.Interface(120),
					"B": testconvert.Interface(120.1),
				},
				DefaultRule: &flag.Rule{
					VariationResult: testconvert.String("A"),
				},
				Metadata: &map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
			},
			wantErr: assert.NoError,
		},
		{
			name: "different types in variation float/int64 should be ok",
			fields: fields{
				Variations: &map[string]*any{
					"A": testconvert.Interface(120.1),
					"B": testconvert.Interface(int64(120)),
				},
				DefaultRule: &flag.Rule{
					VariationResult: testconvert.String("A"),
				},
			},
			wantErr: assert.NoError,
		},
		{
			name: "no default rule",
			fields: fields{
				Variations: &map[string]*any{
					"A": testconvert.Interface("A"),
				},
				Rules: &[]flag.Rule{
					{
						Name:            testconvert.String("Rule1"),
						Query:           testconvert.String("key eq 1"),
						VariationResult: testconvert.String("A"),
					},
				},
				Metadata: &map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
			},
			errorMsg: "missing default rule",
			wantErr:  assert.Error,
		},
		{
			name: "multiple rule with same name",
			fields: fields{
				Variations: &map[string]*any{
					"A": testconvert.Interface("A"),
				},
				DefaultRule: &flag.Rule{
					VariationResult: testconvert.String("A"),
				},
				Metadata: &map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
				Rules: &[]flag.Rule{
					{
						Name:            testconvert.String("Rule1"),
						Query:           testconvert.String("key eq 1"),
						VariationResult: testconvert.String("A"),
					},
					{
						Name:            testconvert.String(""),
						Query:           testconvert.String("key eq 3"),
						VariationResult: testconvert.String("A"),
					},
					{
						Name:            testconvert.String("Rule2"),
						Query:           testconvert.String("key eq 2"),
						VariationResult: testconvert.String("A"),
					},
					{
						Name:            testconvert.String(""),
						Query:           testconvert.String("key eq 3"),
						VariationResult: testconvert.String("A"),
					},
					{
						Name:            testconvert.String("Rule1"),
						Query:           testconvert.String("key eq 4"),
						VariationResult: testconvert.String("A"),
					},
					{
						Name:            testconvert.String(""),
						Query:           testconvert.String("key eq 5"),
						VariationResult: testconvert.String("A"),
					},
				},
			},
			errorMsg: "duplicated rule name: Rule1",
			wantErr:  assert.Error,
		},
		{
			name: "wrong percentages for default rule",
			fields: fields{
				Variations: &map[string]*any{
					"A": testconvert.Interface("A"),
					"B": testconvert.Interface("B"),
				},
				DefaultRule: &flag.Rule{
					Percentages: &map[string]float64{
						"A": 00,
						"B": 0,
					},
				},
				Metadata: &map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
			},
			errorMsg: "invalid percentages: should not be equal to 0",
			wantErr:  assert.Error,
		},
		{
			name: "empty percentages for default rule",
			fields: fields{
				Variations: &map[string]*any{
					"A": testconvert.Interface("A"),
					"B": testconvert.Interface("B"),
				},
				DefaultRule: &flag.Rule{
					Percentages: &map[string]float64{},
				},
				Metadata: &map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
			},
			errorMsg: "invalid percentages: should not be empty",
			wantErr:  assert.Error,
		},
		{
			name: "wrong percentages for targeting",
			fields: fields{
				Variations: &map[string]*any{
					"A": testconvert.Interface("A"),
					"B": testconvert.Interface("B"),
				},
				DefaultRule: &flag.Rule{
					Percentages: &map[string]float64{
						"A": 00,
						"B": 00,
					},
				},
				Metadata: &map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
				Rules: &[]flag.Rule{
					{
						Name:  testconvert.String("Rule1"),
						Query: testconvert.String("key eq 5"),
						Percentages: &map[string]float64{
							"A": 00,
							"B": 0,
						},
					},
				},
			},
			errorMsg: "invalid percentages: should not be equal to 0",
			wantErr:  assert.Error,
		},
		{
			name: "empty percentages for targeting",
			fields: fields{
				Variations: &map[string]*any{
					"A": testconvert.Interface("A"),
				},
				DefaultRule: &flag.Rule{
					Percentages: &map[string]float64{},
				},
				Metadata: &map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
				Rules: &[]flag.Rule{
					{
						Name:        testconvert.String("Rule1"),
						Query:       testconvert.String("key eq 5"),
						Percentages: &map[string]float64{},
					},
				},
			},
			errorMsg: "invalid percentages: should not be empty",
			wantErr:  assert.Error,
		},
		{
			name: "targeting without query",
			fields: fields{
				Variations: &map[string]*any{
					"A": testconvert.Interface("A"),
					"B": testconvert.Interface("B"),
				},
				DefaultRule: &flag.Rule{
					Percentages: &map[string]float64{
						"A": 90,
						"B": 10,
					},
				},
				Rules: &[]flag.Rule{
					{
						Name: testconvert.String("Rule1"),
						Percentages: &map[string]float64{
							"A": 90,
							"B": 10,
						},
					},
				},
				Metadata: &map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
			},
			errorMsg: "each targeting should have a query",
			wantErr:  assert.Error,
		},
		{
			name: "Nothing to return in rule",
			fields: fields{
				Variations: &map[string]*any{
					"A": testconvert.Interface("A"),
					"B": testconvert.Interface("B"),
				},
				Metadata: &map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
				DefaultRule: &flag.Rule{
					Name: testconvert.String("nothing to return"),
				},
			},
			errorMsg: "impossible to return value",
			wantErr:  assert.Error,
		},
		{
			name: "progressive rollout percentage initial > end",
			fields: fields{
				Variations: &map[string]*any{
					"A": testconvert.Interface("A"),
					"B": testconvert.Interface("B"),
				},
				Metadata: &map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
				DefaultRule: &flag.Rule{
					Name: testconvert.String("nothing to return"),
					ProgressiveRollout: &flag.ProgressiveRollout{
						Initial: &flag.ProgressiveRolloutStep{
							Variation:  testconvert.String("A"),
							Percentage: testconvert.Float64(30),
							Date:       testconvert.Time(time.Now().Add(-2 * time.Second)),
						},
						End: &flag.ProgressiveRolloutStep{
							Variation:  testconvert.String("A"),
							Percentage: testconvert.Float64(20),
							Date:       testconvert.Time(time.Now().Add(2 * time.Second)),
						},
					},
				},
			},
			errorMsg: "invalid progressive rollout, initial percentage should be lower than end percentage: 30/20",
			wantErr:  assert.Error,
		},
		{
			name: "ignore invalid rule if disabled",
			fields: fields{
				Variations: &map[string]*any{
					"A": testconvert.Interface("A"),
					"B": testconvert.Interface("B"),
				},
				Metadata: &map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
				Rules: &[]flag.Rule{
					{
						Name:    testconvert.String("Rule1"),
						Query:   testconvert.String("key eq 5"),
						Disable: testconvert.Bool(true),
						Percentages: &map[string]float64{
							"A": 90,
							"B": 20,
						},
					},
				},
				DefaultRule: &flag.Rule{
					Name:            testconvert.String("nothing to return"),
					VariationResult: testconvert.String("A"),
				},
			},
			errorMsg: "",
			wantErr:  assert.NoError,
		},
		{
			name: "should error if default rule referencing a variation that does not exist",
			fields: fields{
				Variations: &map[string]*any{
					"A": testconvert.Interface("A"),
					"B": testconvert.Interface("B"),
				},
				DefaultRule: &flag.Rule{
					VariationResult: testconvert.String("C"),
				},
			},
			errorMsg: "invalid variation: C does not exist",
			wantErr:  assert.Error,
		},
		{
			name: "should error if default percentage rule referencing a variation that does not exist",
			fields: fields{
				Variations: &map[string]*any{
					"A": testconvert.Interface("A"),
					"B": testconvert.Interface("B"),
				},
				DefaultRule: &flag.Rule{
					Percentages: &map[string]float64{
						"A": 90,
						"B": 5,
						"C": 5,
					},
				},
			},
			errorMsg: "invalid percentage: variation C does not exist",
			wantErr:  assert.Error,
		},
		{
			name: "should error if default progressive rule end rollout step referencing a variation that does not exist",
			fields: fields{
				Variations: &map[string]*any{
					"A": testconvert.Interface("A"),
					"B": testconvert.Interface("B"),
				},
				DefaultRule: &flag.Rule{
					ProgressiveRollout: &flag.ProgressiveRollout{
						Initial: &flag.ProgressiveRolloutStep{
							Variation:  testconvert.String("A"),
							Percentage: testconvert.Float64(0),
							Date:       testconvert.Time(time.Now().Add(1 * time.Second)),
						},
						End: &flag.ProgressiveRolloutStep{
							Variation:  testconvert.String("C"),
							Percentage: testconvert.Float64(100),
							Date:       testconvert.Time(time.Now().Add(2 * time.Second)),
						},
					},
				},
			},
			errorMsg: "invalid progressive rollout, end variation C does not exist",
			wantErr:  assert.Error,
		},
		{
			name: "should error if default progressive rule initial rollout step referencing a variation that does not exist",
			fields: fields{
				Variations: &map[string]*any{
					"A": testconvert.Interface("A"),
					"B": testconvert.Interface("B"),
				},
				DefaultRule: &flag.Rule{
					ProgressiveRollout: &flag.ProgressiveRollout{
						Initial: &flag.ProgressiveRolloutStep{
							Variation:  testconvert.String("C"),
							Percentage: testconvert.Float64(0),
							Date:       testconvert.Time(time.Now().Add(1 * time.Second)),
						},
						End: &flag.ProgressiveRolloutStep{
							Variation:  testconvert.String("A"),
							Percentage: testconvert.Float64(100),
							Date:       testconvert.Time(time.Now().Add(2 * time.Second)),
						},
					},
				},
			},
			errorMsg: "invalid progressive rollout, initial variation C does not exist",
			wantErr:  assert.Error,
		},
		{
			name: "should error if targeting rule referencing a variation that does not exist",
			fields: fields{
				Variations: &map[string]*any{
					"A": testconvert.Interface("A"),
					"B": testconvert.Interface("B"),
				},
				Rules: &[]flag.Rule{
					{
						Query:           testconvert.String("targetingKey eq 1"),
						VariationResult: testconvert.String("C"),
					},
				},
				DefaultRule: &flag.Rule{
					VariationResult: testconvert.String("A"),
				},
			},
			errorMsg: "invalid variation: C does not exist",
			wantErr:  assert.Error,
		},
		{
			name: "should error if percentage in targeting rule referencing a variation that does not exist",
			fields: fields{
				Variations: &map[string]*any{
					"A": testconvert.Interface("A"),
					"B": testconvert.Interface("B"),
				},
				Rules: &[]flag.Rule{
					{
						Query: testconvert.String("targetingKey eq 1"),
						Percentages: &map[string]float64{
							"A": 90,
							"B": 5,
							"C": 5,
						},
					},
				},
				DefaultRule: &flag.Rule{
					VariationResult: testconvert.String("A"),
				},
			},
			errorMsg: "invalid percentage: variation C does not exist",
			wantErr:  assert.Error,
		},
		{
			name: "should error if progressive rollout in targeting rule referencing an initial variation that does not exist",
			fields: fields{
				Variations: &map[string]*any{
					"A": testconvert.Interface("A"),
					"B": testconvert.Interface("B"),
				},
				Rules: &[]flag.Rule{
					{
						Query: testconvert.String("targetingKey eq 1"),
						ProgressiveRollout: &flag.ProgressiveRollout{
							Initial: &flag.ProgressiveRolloutStep{
								Variation:  testconvert.String("C"),
								Percentage: testconvert.Float64(0),
								Date:       testconvert.Time(time.Now().Add(1 * time.Second)),
							},
							End: &flag.ProgressiveRolloutStep{
								Variation:  testconvert.String("A"),
								Percentage: testconvert.Float64(100),
								Date:       testconvert.Time(time.Now().Add(2 * time.Second)),
							},
						},
					},
				},
				DefaultRule: &flag.Rule{
					VariationResult: testconvert.String("A"),
				},
			},
			errorMsg: "invalid progressive rollout, initial variation C does not exist",
			wantErr:  assert.Error,
		},
		{
			name: "should error if progressive rollout in targeting rule referencing an end variation that does not exist",
			fields: fields{
				Variations: &map[string]*any{
					"A": testconvert.Interface("A"),
					"B": testconvert.Interface("B"),
				},
				Rules: &[]flag.Rule{
					{
						Query: testconvert.String("targetingKey eq 1"),
						ProgressiveRollout: &flag.ProgressiveRollout{
							Initial: &flag.ProgressiveRolloutStep{
								Variation:  testconvert.String("A"),
								Percentage: testconvert.Float64(0),
								Date:       testconvert.Time(time.Now().Add(1 * time.Second)),
							},
							End: &flag.ProgressiveRolloutStep{
								Variation:  testconvert.String("C"),
								Percentage: testconvert.Float64(100),
								Date:       testconvert.Time(time.Now().Add(2 * time.Second)),
							},
						},
					},
				},
				DefaultRule: &flag.Rule{
					VariationResult: testconvert.String("A"),
				},
			},
			errorMsg: "invalid progressive rollout, end variation C does not exist",
			wantErr:  assert.Error,
		},
		{
			name: "should error if rule query is not valid for the parser",
			fields: fields{
				Variations: &map[string]*any{
					"A": testconvert.Interface("A"),
					"B": testconvert.Interface("B"),
				},
				Rules: &[]flag.Rule{
					{
						Query:           testconvert.String("invalid"),
						VariationResult: testconvert.String("A"),
					},
				},
				DefaultRule: &flag.Rule{
					VariationResult: testconvert.String("A"),
				},
			},
			errorMsg: "invalid query: invalid rule \"invalid\": line 1:7 no viable alternative at input 'invalid'",
			wantErr:  assert.Error,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.fields.IsValid()
			if tt.parents != nil {
				assert.NoError(t, err)
				assert.NoError(t, tt.fields.IsValidWithParents(nil))
				err = tt.fields.IsValidWithParents(tt.parents)
			}
			errMsg := ""
			if err != nil {
				errMsg = err.Error()
			}
			tt.wantErr(t, err, fmt.Sprintf("IsValid(): %s", err))
			assert.Equal(t, tt.errorMsg, errMsg)

			// Direct evaluators can receive scheduled flags that have never been validated.
			if tt.evaluateAt != nil {
				ctx := ffcontext.NewEvaluationContextBuilder("user").
					AddCustom("gofeatureflag", ffcontext.GoffContextSpecifics{CurrentDateTime: tt.evaluateAt}).Build()
				value, details := tt.fields.Value("child", ctx, flag.Context{DefaultSdkValue: false})
				assert.Equal(t, false, value)
				assert.Equal(t, flag.ResolutionDetails{
					Variant: flag.VariationSDKDefault, Reason: flag.ReasonError,
					ErrorCode: flag.ErrorFlagConfiguration, ErrorMessage: tt.errorMsg,
					EvaluationContextUsed: ctx, Cacheable: false,
				}, details)
			}
		})
	}
}
func TestInternalFlag_ApplySheduledRollout(t *testing.T) {
	cases := 1000
	internalFlag := flag.InternalFlag{
		Variations: &map[string]*any{
			"variation_A": testconvert.Interface("value_A"),
			"variation_B": testconvert.Interface("value_B"),
		},
		DefaultRule: &flag.Rule{
			VariationResult: testconvert.String("variation_A"),
		},
		Metadata: &map[string]any{
			"description": "this is a flag",
			"issue-link":  "https://issue.link/GOFF-1",
		},
		Scheduled: &[]flag.ScheduledStep{
			{
				InternalFlag: flag.InternalFlag{
					DefaultRule: &flag.Rule{
						VariationResult: testconvert.String("variation_B"),
					},
				},
				Date: testconvert.Time(time.Now().Add(-2 * time.Second)),
			},
			{
				InternalFlag: flag.InternalFlag{
					Variations: &map[string]*any{
						"variation_B": testconvert.Interface("value_QWERTY"),
					},
				},
				Date: testconvert.Time(time.Now().Add(-1 * time.Second)),
			},
		},
	}
	for i := 0; i < cases; i++ {
		t.Run("scheduledRollout", func(t *testing.T) {
			t.Parallel()

			wantResult := "value_QWERTY"
			wantDetails := flag.ResolutionDetails{
				Variant: "variation_B",
				Reason:  flag.ReasonStatic,
				Metadata: map[string]any{
					"description": "this is a flag",
					"issue-link":  "https://issue.link/GOFF-1",
				},
			}

			got, got1 := internalFlag.Value(
				"flag",
				ffcontext.NewEvaluationContextBuilder("user-key").Build(),
				flag.Context{
					DefaultSdkValue: "value_default",
				},
			)
			assert.Equalf(t, wantResult, got, "not expected value: %s", cmp.Diff(wantResult, got))
			assert.NotNil(t, got1.EvaluationContextUsed)
			got1.EvaluationContextUsed = nil
			assert.Equalf(
				t,
				wantDetails,
				got1,
				"not expected value: %s",
				cmp.Diff(wantDetails, got1),
			)
		})
	}
}

func TestInternalFlag_GetVersion(t *testing.T) {
	tests := []struct {
		name string
		flag flag.InternalFlag
		want string
	}{
		{
			name: "Should return empty string if version is nil",
			flag: flag.InternalFlag{
				Version: nil,
			},
			want: "",
		},
		{
			name: "Should return version if not nil",
			flag: flag.InternalFlag{
				Version: testconvert.String("1.0.0"),
			},
			want: "1.0.0",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equalf(t, tt.want, tt.flag.GetVersion(), "GetVersion()")
		})
	}
}

// Standalone (rule 7 exception): this asserts repeated-run determinism, which cannot share the
// table-driven setup of TestInternalFlag_IsValid.
func TestInternalFlag_IsValid_DeterministicError(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		variations map[string]*any
		wantErr    string
	}{
		{
			name: "type mismatch reported before later nil value",
			variations: map[string]*any{
				"a": testconvert.Interface(true),
				"b": testconvert.Interface("str"),
				"c": nil,
				"d": testconvert.Interface(12),
			},
			wantErr: "all variations should have the same type",
		},
		{
			name: "first nil variation in sorted order is reported",
			variations: map[string]*any{
				"a": testconvert.Interface(true),
				"b": nil,
				"c": nil,
				"d": nil,
				"e": testconvert.Interface("str"),
			},
			wantErr: "nil value for variation: b",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			for range 50 {
				f := &flag.InternalFlag{
					Variations:  &tt.variations,
					DefaultRule: &flag.Rule{VariationResult: testconvert.String("a")},
				}
				assert.EqualError(t, f.IsValid(), tt.wantErr)
			}
		})
	}
}
