package flag_test

import (
	"fmt"
	"math/rand"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/modules/core/ffcontext"
	"github.com/thomaspoignant/go-feature-flag/modules/core/flag"
	"github.com/thomaspoignant/go-feature-flag/modules/core/testutils/testconvert"
)

func strPtr(s string) *string { return &s }

func boolVariations() *map[string]*any {
	t, f := any(true), any(false)
	return &map[string]*any{"enabled": &t, "disabled": &f}
}

// boolFlag builds a flag always serving the given variation.
func boolFlag(variation string, deps ...flag.FlagDependency) *flag.InternalFlag {
	f := &flag.InternalFlag{
		Variations:  boolVariations(),
		DefaultRule: &flag.Rule{VariationResult: strPtr(variation)},
	}
	if len(deps) > 0 {
		f.DependsOn = &deps
	}
	return f
}

func resolverOf(flags map[string]flag.Flag) flag.Context {
	return flag.Context{
		DefaultSdkValue: false,
		GetFlag: func(name string) (flag.Flag, bool) {
			f, ok := flags[name]
			return f, ok
		},
	}
}

func dep(parent string, variation, notVariation *string) flag.FlagDependency {
	return flag.FlagDependency{Flag: parent, Variation: variation, NotVariation: notVariation}
}

func TestInternalFlag_Value_Dependencies(t *testing.T) {
	disabled := true
	past := time.Now().Add(-time.Hour)

	// scheduledDisabledParent returns a parent flag disabled by a due scheduled rollout step.
	scheduledDisabledParent := func() *flag.InternalFlag {
		return &flag.InternalFlag{
			Variations:  boolVariations(),
			DefaultRule: &flag.Rule{VariationResult: strPtr("enabled")},
			Scheduled: &[]flag.ScheduledStep{{
				InternalFlag: flag.InternalFlag{Disable: &disabled},
				Date:         &past,
			}},
		}
	}

	tests := []struct {
		name          string
		child         *flag.InternalFlag
		flags         map[string]flag.Flag
		noResolver    bool
		wantValue     any
		wantVariant   string
		wantErrorCode flag.ErrorCode
		wantDisabled  bool
		wantCacheable bool
	}{
		{
			name:  "no dependency",
			child: boolFlag("enabled"), flags: map[string]flag.Flag{},
			wantValue: true, wantVariant: "enabled", wantCacheable: true,
		},
		{
			name:      "variation met",
			child:     boolFlag("enabled", dep("parent", strPtr("enabled"), nil)),
			flags:     map[string]flag.Flag{"parent": boolFlag("enabled")},
			wantValue: true, wantVariant: "enabled",
		},
		{
			name:      "variation not met",
			child:     boolFlag("enabled", dep("parent", strPtr("enabled"), nil)),
			flags:     map[string]flag.Flag{"parent": boolFlag("disabled")},
			wantValue: false, wantVariant: flag.VariationSDKDefault, wantDisabled: true,
		},
		{
			name:      "notVariation met",
			child:     boolFlag("enabled", dep("parent", nil, strPtr("disabled"))),
			flags:     map[string]flag.Flag{"parent": boolFlag("enabled")},
			wantValue: true, wantVariant: "enabled",
		},
		{
			name:      "notVariation not met",
			child:     boolFlag("enabled", dep("parent", nil, strPtr("disabled"))),
			flags:     map[string]flag.Flag{"parent": boolFlag("disabled")},
			wantValue: false, wantVariant: flag.VariationSDKDefault, wantDisabled: true,
		},
		{
			name: "all dependencies must be met",
			child: boolFlag("enabled",
				dep("p1", strPtr("enabled"), nil), dep("p2", strPtr("enabled"), nil)),
			flags:     map[string]flag.Flag{"p1": boolFlag("enabled"), "p2": boolFlag("disabled")},
			wantValue: false, wantVariant: flag.VariationSDKDefault, wantDisabled: true,
		},
		{
			name:      "missing parent",
			child:     boolFlag("enabled", dep("parent", strPtr("enabled"), nil)),
			flags:     map[string]flag.Flag{},
			wantValue: false, wantVariant: flag.VariationSDKDefault, wantDisabled: true,
		},
		{
			name:       "no resolver",
			child:      boolFlag("enabled", dep("parent", strPtr("enabled"), nil)),
			noResolver: true,
			wantValue:  false, wantVariant: flag.VariationSDKDefault, wantDisabled: true,
		},
		{
			name:  "disabled parent is not met",
			child: boolFlag("enabled", dep("parent", nil, strPtr("disabled"))),
			flags: map[string]flag.Flag{"parent": &flag.InternalFlag{
				Variations: boolVariations(), Disable: &disabled,
				DefaultRule: &flag.Rule{VariationResult: strPtr("enabled")},
			}},
			wantValue: false, wantVariant: flag.VariationSDKDefault, wantDisabled: true,
		},
		{
			name:      "parent disabled by a scheduled rollout step is not met",
			child:     boolFlag("enabled", dep("parent", strPtr("enabled"), nil)),
			flags:     map[string]flag.Flag{"parent": scheduledDisabledParent()},
			wantValue: false, wantVariant: flag.VariationSDKDefault, wantDisabled: true,
		},
		{
			name:  "chained dependencies met",
			child: boolFlag("enabled", dep("parent", strPtr("enabled"), nil)),
			flags: map[string]flag.Flag{
				"parent":      boolFlag("enabled", dep("grandparent", strPtr("enabled"), nil)),
				"grandparent": boolFlag("enabled"),
			},
			wantValue: true, wantVariant: "enabled",
		},
		{
			name:  "chained dependencies broken at the top",
			child: boolFlag("enabled", dep("parent", strPtr("enabled"), nil)),
			flags: map[string]flag.Flag{
				"parent":      boolFlag("enabled", dep("grandparent", strPtr("enabled"), nil)),
				"grandparent": boolFlag("disabled"),
			},
			wantValue: false, wantVariant: flag.VariationSDKDefault, wantDisabled: true,
		},
		{
			name:  "circular dependency",
			child: boolFlag("enabled", dep("other", strPtr("enabled"), nil)),
			flags: map[string]flag.Flag{
				"other": boolFlag("enabled", dep("child", strPtr("enabled"), nil)),
			},
			wantValue: false, wantVariant: flag.VariationSDKDefault, wantErrorCode: flag.ErrorFlagConfiguration,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			flagCtx := resolverOf(tt.flags)
			if tt.flags != nil {
				tt.flags["child"] = tt.child
			}
			if tt.noResolver {
				flagCtx.GetFlag = nil
			}
			got, details := tt.child.Value("child", ffcontext.NewEvaluationContext("user"), flagCtx)
			assert.Equal(t, tt.wantValue, got)
			assert.Equal(t, tt.wantVariant, details.Variant)
			assert.Equal(t, tt.wantErrorCode, details.ErrorCode)
			assert.Equal(t, tt.wantCacheable, details.Cacheable)
			if tt.wantErrorCode != "" {
				assert.Equal(t, flag.ReasonError, details.Reason)
				assert.NotEmpty(t, details.ErrorMessage)
			}
		})
	}
}

// evaluationCtxAt returns an evaluation context evaluated at the given date.
func evaluationCtxAt(date time.Time) ffcontext.Context {
	ctx := ffcontext.NewEvaluationContext("user")
	ctx.AddCustomAttribute("gofeatureflag", map[string]any{"currentDateTime": date})
	return ctx
}

func TestInternalFlag_IsValid_Dependencies(t *testing.T) {
	tests := []struct {
		name    string
		dep     flag.FlagDependency
		wantErr bool
	}{
		{name: "variation", dep: flag.FlagDependency{Flag: "p", Variation: strPtr("enabled")}},
		{name: "notVariation", dep: flag.FlagDependency{Flag: "p", NotVariation: strPtr("enabled")}},
		{name: "missing flag name", dep: flag.FlagDependency{Variation: strPtr("enabled")}, wantErr: true},
		{name: "no condition", dep: flag.FlagDependency{Flag: "p"}, wantErr: true},
		{name: "both conditions", dep: flag.FlagDependency{Flag: "p", Variation: strPtr("a"), NotVariation: strPtr("b")}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := boolFlag("enabled", tt.dep)
			if tt.wantErr {
				assert.Error(t, f.IsValid())
				return
			}
			assert.NoError(t, f.IsValid())
		})
	}
}

func TestInternalFlag_Value_CircularDependencies(t *testing.T) {
	tests := []struct {
		name        string
		flags       map[string]flag.Flag
		wantMessage string
	}{
		{
			name: "self dependency",
			flags: map[string]flag.Flag{
				"a": boolFlag("enabled", dep("a", strPtr("enabled"), nil)),
			},
			wantMessage: `circular dependency between flags: "a" depends on itself`,
		},
		{
			name: "cycle error is kept through the chain",
			flags: map[string]flag.Flag{
				"a": boolFlag("enabled", dep("b", strPtr("enabled"), nil)),
				"b": boolFlag("enabled", dep("c", strPtr("enabled"), nil)),
				"c": boolFlag("enabled", dep("a", strPtr("enabled"), nil)),
			},
			wantMessage: `circular dependency between flags "c" and "a"`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, details := tt.flags["a"].Value("a", ffcontext.NewEvaluationContext("user"), resolverOf(tt.flags))
			assert.Equal(t, false, got)
			assert.Equal(t, flag.ErrorFlagConfiguration, details.ErrorCode)
			// the error of the chain is given as is, it is not wrapped as the error of a parent.
			assert.Equal(t, tt.wantMessage, details.ErrorMessage)
		})
	}
}

// a resolver that says it found a flag but gives none is a missing parent: no panic.
func TestInternalFlag_Value_ResolverGivingANilFlagIsAMissingParent(t *testing.T) {
	child := boolFlag("enabled", dep("p", strPtr("enabled"), nil))
	for name, nilFlag := range map[string]flag.Flag{"nil": nil, "typed nil": (*flag.InternalFlag)(nil)} {
		t.Run(name, func(t *testing.T) {
			flagCtx := flag.Context{GetFlag: func(string) (flag.Flag, bool) { return nilFlag, true }}
			_, details := child.Value("child", ffcontext.NewEvaluationContext("user"), flagCtx)
			assert.Equal(t, flag.ReasonDisabled, details.Reason)
			assert.Empty(t, details.ErrorCode)
		})
	}
}

// a circular dependency is reported as too deep only when the cap is reached before the cycle is closed.
func TestInternalFlag_Value_CircularDependencyReportedByDistanceAndLength(t *testing.T) {
	tests := []struct {
		name      string
		flags     map[string]string // flag -> parent
		evaluated string
		tooDeep   bool
	}{
		{"3-cycle evaluated from inside", map[string]string{"a": "b", "b": "c", "c": "a"}, "a", false},
		{"3-cycle entered from outside", map[string]string{"x": "a", "a": "b", "b": "c", "c": "a"}, "x", true},
		{"2-cycle entered from outside", map[string]string{"x": "a", "a": "b", "b": "a"}, "x", false},
		{"self-dependency entered from outside", map[string]string{"x": "a", "a": "a"}, "x", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			flags := map[string]flag.Flag{}
			for name, parent := range tt.flags {
				flags[name] = boolFlag("enabled", dep(parent, strPtr("enabled"), nil))
			}
			_, details := flags[tt.evaluated].Value(tt.evaluated, ffcontext.NewEvaluationContext("user"), resolverOf(flags))
			assert.Equal(t, flag.ErrorFlagConfiguration, details.ErrorCode)
			if tt.tooDeep {
				assert.Contains(t, details.ErrorMessage, "dependency chain too deep")
			} else {
				assert.Contains(t, details.ErrorMessage, "circular dependency between flags")
			}
		})
	}
}

func TestInternalFlag_Value_LongCircularDependencyIsCutByTheCap(t *testing.T) {
	// a -> b -> c -> d -> a: the cap is reached before the cycle is closed.
	flags := map[string]flag.Flag{}
	for i, name := range []string{"a", "b", "c", "d"} {
		next := []string{"b", "c", "d", "a"}[i]
		flags[name] = boolFlag("enabled", dep(next, strPtr("enabled"), nil))
	}
	_, details := flags["a"].Value("a", ffcontext.NewEvaluationContext("user"), resolverOf(flags))
	assert.Equal(t, flag.ErrorFlagConfiguration, details.ErrorCode)
	assert.Contains(t, details.ErrorMessage, "dependency chain too deep")
	assert.Contains(t, details.ErrorMessage, "circular dependency reached past this depth is reported the same way")
}

// the order of the dependencies does not change the result: an error is reported even if another dependency
// is unmet.
func TestInternalFlag_Value_DependencyOrderDoesNotChangeTheResult(t *testing.T) {
	failing := &flag.InternalFlag{
		Variations: boolVariations(), DefaultRule: &flag.Rule{VariationResult: strPtr("enabled")},
		BucketingKey: strPtr("teamId"),
	}
	unmet := dep("off", strPtr("enabled"), nil)
	erroring := dep("failing", strPtr("enabled"), nil)
	flags := map[string]flag.Flag{"off": boolFlag("disabled"), "failing": failing}
	for name, deps := range map[string][]flag.FlagDependency{
		"unmet first":     {unmet, erroring},
		"erroring first":  {erroring, unmet},
		"circular second": {unmet, dep("child", strPtr("enabled"), nil)},
	} {
		t.Run(name, func(t *testing.T) {
			child := boolFlag("enabled", deps...)
			flags["child"] = child
			got, details := child.Value("child", ffcontext.NewEvaluationContext("user"), resolverOf(flags))
			assert.Equal(t, false, got)
			assert.Equal(t, flag.ReasonError, details.Reason)
			assert.NotEmpty(t, details.ErrorCode)
		})
	}
}

func TestInternalFlag_Value_DepthMessageDoesNotDependOnTheEvaluationOrder(t *testing.T) {
	flags := chainOf(flag.MaxDependencyDepth + 1)
	evaluationCtx := ffcontext.NewEvaluationContext("user")
	_, fresh := flags["c0"].Value("c0", evaluationCtx, resolverOf(flags))

	flagCtx := resolverOf(flags).WithMemo()
	_, _ = flags["c1"].Value("c1", evaluationCtx, flagCtx)
	_, shared := flags["c0"].Value("c0", evaluationCtx, flagCtx)

	assert.Equal(t, flag.ErrorFlagConfiguration, fresh.ErrorCode)
	assert.Equal(t, fresh.ErrorMessage, shared.ErrorMessage)
	assert.Contains(t, fresh.ErrorMessage, `from flag "c0"`)
}

// randomDependencyGraph builds a random set of flags (up to 7), each depending on up to 2 flags of the set, some of
// them missing, some disabled and some that cannot be evaluated.
func randomDependencyGraph(rnd *rand.Rand) (map[string]flag.Flag, []string) {
	flags := map[string]flag.Flag{}
	names := make([]string, 1+rnd.Intn(7))
	for i := range names {
		names[i] = fmt.Sprintf("f%d", i)
	}
	for _, name := range names {
		var deps []flag.FlagDependency
		for n := rnd.Intn(3); n > 0; n-- {
			deps = append(deps, randomDependency(rnd, names))
		}
		f := boolFlag([]string{"enabled", "disabled"}[rnd.Intn(2)], deps...)
		switch rnd.Intn(8) {
		case 0:
			f.Disable = testconvert.Bool(true)
		case 1:
			f.BucketingKey = strPtr("teamId") // a flag that cannot be evaluated
		}
		flags[name] = f
	}
	return flags, names
}

// randomDependency returns a dependency on one of the names (or on a flag that does not exist, sometimes), with
// a variation or a notVariation.
func randomDependency(rnd *rand.Rand, names []string) flag.FlagDependency {
	parent := names[rnd.Intn(len(names))]
	if rnd.Intn(8) == 0 {
		parent = "missing"
	}
	if rnd.Intn(2) == 0 {
		return dep(parent, strPtr([]string{"enabled", "disabled"}[rnd.Intn(2)]), nil)
	}
	return dep(parent, nil, strPtr([]string{"enabled", "disabled"}[rnd.Intn(2)]))
}

// a memo shared by a pass gives, for every flag and in any order, the result of a fresh evaluation.
func TestInternalFlag_Value_SharedMemoGivesTheResultOfAFreshEvaluation(t *testing.T) {
	rnd := rand.New(rand.NewSource(1))
	evaluationCtx := ffcontext.NewEvaluationContext("user")
	for graph := 0; graph < 2000; graph++ {
		flags, names := randomDependencyGraph(rnd)

		type result struct {
			value   any
			details flag.ResolutionDetails
		}
		fresh := map[string]result{}
		for _, name := range names {
			v, d := flags[name].Value(name, evaluationCtx, resolverOf(flags))
			fresh[name] = result{v, d}
		}
		shared := resolverOf(flags).WithMemo()
		for _, i := range rnd.Perm(len(names)) {
			name := names[i]
			v, d := flags[name].Value(name, evaluationCtx, shared)
			assert.Equal(t, fresh[name], result{v, d}, "graph %d, flag %s", graph, name)
		}
	}
}

func TestInternalFlag_Value_SharedParentsAreResolvedOnce(t *testing.T) {
	const layers = flag.MaxDependencyDepth + 1 // the deepest chain the cap allows
	flags := map[string]flag.Flag{}
	name := func(layer, i int) string { return fmt.Sprintf("flag-%d-%d", layer, i) }
	for layer := 0; layer < layers; layer++ {
		for i := 0; i < 2; i++ {
			if layer == layers-1 {
				flags[name(layer, i)] = boolFlag("enabled")
				continue
			}
			flags[name(layer, i)] = boolFlag("enabled",
				dep(name(layer+1, 0), strPtr("enabled"), nil),
				dep(name(layer+1, 1), strPtr("enabled"), nil))
		}
	}
	lookups := 0
	flagCtx := flag.Context{
		DefaultSdkValue: false,
		GetFlag: func(n string) (flag.Flag, bool) {
			lookups++
			f, ok := flags[n]
			return f, ok
		},
	}
	got, details := flags[name(0, 0)].Value(name(0, 0), ffcontext.NewEvaluationContext("user"), flagCtx)
	assert.Equal(t, true, got)
	assert.Empty(t, details.ErrorCode)
	// a parent is looked up once, however many flags of the layer above depend on it.
	assert.Equal(t, 2*(layers-1), lookups)
}

func TestInternalFlag_Value_MissingParentIsLookedUpOnce(t *testing.T) {
	flags := map[string]flag.Flag{}
	children := []string{"child-a", "child-b", "child-c"}
	for _, name := range children {
		flags[name] = boolFlag("enabled", dep("missing", strPtr("enabled"), nil))
	}
	lookups := map[string]int{}
	shared := flag.Context{
		DefaultSdkValue: false,
		GetFlag: func(n string) (flag.Flag, bool) {
			lookups[n]++
			f, ok := flags[n]
			return f, ok
		},
	}.WithMemo()
	for _, name := range children {
		got, details := flags[name].Value(name, ffcontext.NewEvaluationContext("user"), shared)
		assert.Equal(t, false, got)
		assert.Equal(t, flag.ReasonDisabled, details.Reason)
		assert.Equal(t, "missing", details.Metadata[flag.MetadataDependency])
		assert.Equal(t, flag.DependencyReasonParentNotFound, details.Metadata[flag.MetadataDependencyReason])
	}
	// the parent is looked up once for the whole pass, however many flags depend on it.
	assert.Equal(t, 1, lookups["missing"])
}

func TestInternalFlag_Value_ParentInErrorIsSurfaced(t *testing.T) {
	enabledRule := &flag.Rule{VariationResult: strPtr("enabled")}
	// notVariation would be satisfied by the SDK default variant of a failed parent: the error must not be hidden.
	parent := &flag.InternalFlag{
		Variations: boolVariations(), DefaultRule: enabledRule, BucketingKey: strPtr("teamId"),
	}
	flags := map[string]flag.Flag{
		"parent":     parent,
		"child":      boolFlag("enabled", dep("parent", nil, strPtr("disabled"))),
		"grandchild": boolFlag("enabled", dep("child", strPtr("enabled"), nil)),
	}
	for _, name := range []string{"child", "grandchild"} {
		t.Run(name, func(t *testing.T) {
			got, details := flags[name].Value(name, ffcontext.NewEvaluationContext("user"), resolverOf(flags))
			assert.Equal(t, false, got)
			assert.Equal(t, flag.ReasonError, details.Reason)
			assert.Equal(t, flag.ErrorCodeTargetingKeyMissing, details.ErrorCode)
			assert.Equal(t, flag.VariationSDKDefault, details.Variant)
			assert.Contains(t, details.ErrorMessage, `dependency "parent" cannot be evaluated`)
			assert.False(t, details.Cacheable)
		})
	}
}

func TestInternalFlag_Value_UnmetParents(t *testing.T) {
	now := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	disabled := true
	past := now.Add(-time.Hour)
	enabledRule := &flag.Rule{VariationResult: strPtr("enabled")}
	tests := []struct {
		name  string
		child *flag.InternalFlag
		flags map[string]flag.Flag
	}{
		{
			name:  "parent disabled by a due scheduled step",
			child: boolFlag("enabled", dep("parent", strPtr("enabled"), nil)),
			flags: map[string]flag.Flag{"parent": &flag.InternalFlag{
				Variations: boolVariations(), DefaultRule: enabledRule,
				Scheduled: &[]flag.ScheduledStep{{InternalFlag: flag.InternalFlag{Disable: &disabled}, Date: &past}},
			}},
		},
		{
			name:  "parent disabled by its disable field",
			child: boolFlag("enabled", dep("parent", strPtr("enabled"), nil)),
			flags: map[string]flag.Flag{"parent": &flag.InternalFlag{
				Variations: boolVariations(), DefaultRule: enabledRule, Disable: &disabled,
			}},
		},
		{
			name:  "parent in an expired experimentation window",
			child: boolFlag("enabled", dep("parent", nil, strPtr("disabled"))),
			flags: map[string]flag.Flag{"parent": &flag.InternalFlag{
				Variations: boolVariations(), DefaultRule: enabledRule,
				Experimentation: &flag.ExperimentationRollout{
					Start: testconvert.Time(now.Add(-2 * time.Hour)), End: testconvert.Time(past),
				},
			}},
		},
		{
			name:  "parent in an experimentation window not started",
			child: boolFlag("enabled", dep("parent", nil, strPtr("disabled"))),
			flags: map[string]flag.Flag{"parent": &flag.InternalFlag{
				Variations: boolVariations(), DefaultRule: enabledRule,
				Experimentation: &flag.ExperimentationRollout{
					Start: testconvert.Time(now.Add(time.Hour)), End: testconvert.Time(now.Add(2 * time.Hour)),
				},
			}},
		},
		{
			name:  "missing parent",
			child: boolFlag("enabled", dep("parent", strPtr("enabled"), nil)),
			flags: map[string]flag.Flag{},
		},
		{
			name:  "dependency without variation condition is not satisfied",
			child: boolFlag("enabled", flag.FlagDependency{Flag: "parent"}),
			flags: map[string]flag.Flag{"parent": boolFlag("enabled")},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.flags["child"] = tt.child
			got, details := tt.child.Value("child", evaluationCtxAt(now), resolverOf(tt.flags))
			assert.Equal(t, flag.ReasonDisabled, details.Reason)
			assert.Equal(t, flag.VariationSDKDefault, details.Variant)
			assert.Equal(t, false, got)
			assert.Empty(t, details.ErrorCode)
			assert.False(t, details.Cacheable)
		})
	}
}

// erroringParent is a Flag that reports an evaluation error without an error code.
type erroringParent struct{ flag.Flag }

func (erroringParent) Value(string, ffcontext.Context, flag.Context) (any, flag.ResolutionDetails) {
	return nil, flag.ResolutionDetails{Reason: flag.ReasonError, Variant: "disabled"}
}

func TestInternalFlag_Value_DependencyParentErrorWithoutCode(t *testing.T) {
	// the child only needs a variation the parent is not "serving": without a code, the error used to be
	// read as a met dependency.
	child := boolFlag("enabled", dep("p", nil, strPtr("enabled")))
	got, details := child.Value(
		"child",
		ffcontext.NewEvaluationContext("user"),
		resolverOf(map[string]flag.Flag{"p": erroringParent{}}),
	)
	assert.Equal(t, false, got)
	assert.Equal(t, flag.ReasonError, details.Reason)
	assert.Equal(t, flag.ErrorCodeGeneral, details.ErrorCode)
	assert.Contains(t, details.ErrorMessage, `dependency "p" cannot be evaluated`)
}

// dependsOn is a property of the flag, not of a scheduled step: a step that carries one is rejected, so
// the dependencies of the flag are never replaced by the ones of a step.
func TestInternalFlag_Value_ScheduledStepDoesNotReplaceDependsOn(t *testing.T) {
	date := time.Now().Add(-time.Hour)
	child := boolFlag("enabled", dep("off", strPtr("enabled"), nil))
	child.Scheduled = &[]flag.ScheduledStep{{
		InternalFlag: flag.InternalFlag{DefaultRule: &flag.Rule{VariationResult: strPtr("disabled")}},
		Date:         &date,
	}}
	flags := map[string]flag.Flag{"off": boolFlag("disabled"), "child": child}
	_, details := child.Value("child", ffcontext.NewEvaluationContext("user"), resolverOf(flags))
	assert.Equal(t, flag.ReasonDisabled, details.Reason)
}

// A dependency is evaluated on every call and nothing is remembered between two evaluations:
// the child follows its parent when the parent is disabled and then enabled again.
func TestInternalFlag_Value_ChildFollowsItsParentWhenReenabled(t *testing.T) {
	disable := true
	parent := boolFlag("enabled")
	child := boolFlag("enabled", dep("parent", strPtr("enabled"), nil))
	flagCtx := resolverOf(map[string]flag.Flag{"parent": parent, "child": child})

	evaluate := func() (any, flag.ResolutionDetails) {
		return child.Value("child", ffcontext.NewEvaluationContext("user"), flagCtx)
	}

	got, details := evaluate()
	assert.Equal(t, true, got, "parent enabled")
	assert.Equal(t, "enabled", details.Variant)

	parent.Disable = &disable
	got, details = evaluate()
	assert.Equal(t, false, got, "parent disabled")
	assert.Equal(t, flag.VariationSDKDefault, details.Variant)
	assert.Equal(t, flag.ReasonDisabled, details.Reason)
	assert.False(t, details.Cacheable, "a result depending on a parent must not be cached")

	parent.Disable = nil
	got, details = evaluate()
	assert.Equal(t, true, got, "parent enabled again")
	assert.Equal(t, "enabled", details.Variant)
	assert.NotEqual(t, flag.ReasonDisabled, details.Reason)
}

// A flag disabled by an unmet dependency tells which parent and why in its metadata, so that the history of the
// evaluations can tell it from a flag disabled by its own configuration.
func TestInternalFlag_Value_UnmetDependencyIsGivenInTheMetadata(t *testing.T) {
	disable := true
	disabledParent := boolFlag("enabled")
	disabledParent.Disable = &disable

	tests := []struct {
		name       string
		deps       []flag.FlagDependency
		flags      map[string]flag.Flag
		wantParent string
		wantReason string
	}{
		{
			name:       "parent not found",
			deps:       []flag.FlagDependency{dep("parent", strPtr("enabled"), nil)},
			flags:      map[string]flag.Flag{},
			wantParent: "parent", wantReason: flag.DependencyReasonParentNotFound,
		},
		{
			name:       "parent disabled",
			deps:       []flag.FlagDependency{dep("parent", strPtr("enabled"), nil)},
			flags:      map[string]flag.Flag{"parent": disabledParent},
			wantParent: "parent", wantReason: flag.DependencyReasonParentDisabled,
		},
		{
			name:       "variation not met",
			deps:       []flag.FlagDependency{dep("parent", strPtr("enabled"), nil)},
			flags:      map[string]flag.Flag{"parent": boolFlag("disabled")},
			wantParent: "parent", wantReason: flag.DependencyReasonVariationNotMet,
		},
		{
			name:       "notVariation not met",
			deps:       []flag.FlagDependency{dep("parent", nil, strPtr("enabled"))},
			flags:      map[string]flag.Flag{"parent": boolFlag("enabled")},
			wantParent: "parent", wantReason: flag.DependencyReasonVariationNotMet,
		},
		{
			name: "the first unmet dependency of the list is reported",
			deps: []flag.FlagDependency{
				dep("ok", strPtr("enabled"), nil),
				dep("first", strPtr("enabled"), nil),
				dep("second", strPtr("enabled"), nil),
			},
			flags: map[string]flag.Flag{
				"ok": boolFlag("enabled"), "first": boolFlag("disabled"), "second": disabledParent,
			},
			wantParent: "first", wantReason: flag.DependencyReasonVariationNotMet,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			child := boolFlag("enabled", tt.deps...)
			own := map[string]any{"owner": "team-a"}
			child.Metadata = &own
			flags := tt.flags
			flags["child"] = child

			got, details := child.Value("child", ffcontext.NewEvaluationContext("user"), resolverOf(flags))
			assert.Equal(t, false, got)
			assert.Equal(t, flag.ReasonDisabled, details.Reason)
			assert.Equal(t, tt.wantParent, details.Metadata[flag.MetadataDependency])
			assert.Equal(t, tt.wantReason, details.Metadata[flag.MetadataDependencyReason])
			assert.Equal(t, "team-a", details.Metadata["owner"], "the metadata of the flag is kept")
			assert.Equal(t, map[string]any{"owner": "team-a"}, own, "the metadata of the flag is not modified")
		})
	}

	t.Run("a met dependency adds nothing", func(t *testing.T) {
		child := boolFlag("enabled", dep("parent", strPtr("enabled"), nil))
		flags := map[string]flag.Flag{"parent": boolFlag("enabled"), "child": child}
		_, details := child.Value("child", ffcontext.NewEvaluationContext("user"), resolverOf(flags))
		assert.NotContains(t, details.Metadata, flag.MetadataDependency)
		assert.NotContains(t, details.Metadata, flag.MetadataDependencyReason)
	})

	t.Run("a flag disabled by itself adds nothing", func(t *testing.T) {
		child := boolFlag("enabled", dep("parent", strPtr("enabled"), nil))
		child.Disable = &disable
		flags := map[string]flag.Flag{"parent": boolFlag("disabled"), "child": child}
		_, details := child.Value("child", ffcontext.NewEvaluationContext("user"), resolverOf(flags))
		assert.Equal(t, flag.ReasonDisabled, details.Reason)
		assert.NotContains(t, details.Metadata, flag.MetadataDependency)
	})
}

func TestDependencyCause(t *testing.T) {
	tests := []struct {
		name       string
		metadata   map[string]any
		wantParent string
		wantReason string
		wantOK     bool
	}{
		{name: "nil metadata"},
		{name: "no cause", metadata: map[string]any{"owner": "team-a"}},
		{
			name:       "cause",
			metadata:   map[string]any{"dependency": "parent", "dependencyReason": flag.DependencyReasonParentDisabled},
			wantParent: "parent", wantReason: flag.DependencyReasonParentDisabled, wantOK: true,
		},
		{
			name:     "a dependency key written on the flag is not a cause",
			metadata: map[string]any{"dependency": "JIRA-1"},
		},
		{
			name:     "an unknown reason is not a cause",
			metadata: map[string]any{"dependency": "parent", "dependencyReason": "because"},
		},
		{
			name:     "a reason without a parent is not a cause",
			metadata: map[string]any{"dependencyReason": flag.DependencyReasonParentDisabled},
		},
		{
			name:     "values that are not strings are not a cause",
			metadata: map[string]any{"dependency": 12, "dependencyReason": true},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			parent, reason, ok := flag.DependencyCause(tt.metadata)
			assert.Equal(t, tt.wantParent, parent)
			assert.Equal(t, tt.wantReason, reason)
			assert.Equal(t, tt.wantOK, ok)
		})
	}
}

func TestInternalFlag_Value_DependencyCauseWinsOverTheChildKeyError(t *testing.T) {
	// the child buckets on a key the context does not have, but a parent gates it before any evaluation.
	withBucketing := func(f *flag.InternalFlag) *flag.InternalFlag {
		f.BucketingKey = strPtr("teamId")
		return f
	}
	tests := []struct {
		name       string
		child      *flag.InternalFlag
		parents    map[string]flag.Flag
		wantReason string
		wantCode   string
		wantParent any
	}{
		{
			name:       "missing parent disables the child",
			child:      withBucketing(boolFlag("enabled", dep("missing", strPtr("enabled"), nil))),
			wantReason: flag.ReasonDisabled,
			wantParent: "missing",
		},
		{
			name:  "unmet parent disables the child",
			child: withBucketing(boolFlag("enabled", dep("parent", strPtr("enabled"), nil))),
			parents: map[string]flag.Flag{
				"parent": boolFlag("disabled"),
			},
			wantReason: flag.ReasonDisabled,
			wantParent: "parent",
		},
		{
			name:  "met parent keeps the key error of the child",
			child: withBucketing(boolFlag("enabled", dep("parent", strPtr("enabled"), nil))),
			parents: map[string]flag.Flag{
				"parent": boolFlag("enabled"),
			},
			wantReason: flag.ReasonError,
			wantCode:   flag.ErrorCodeTargetingKeyMissing,
		},
		{
			name: "disabled child keeps the key error of the child",
			child: func() *flag.InternalFlag {
				f := withBucketing(boolFlag("enabled", dep("missing", strPtr("enabled"), nil)))
				f.Disable = testconvert.Bool(true)
				return f
			}(),
			wantReason: flag.ReasonError,
			wantCode:   flag.ErrorCodeTargetingKeyMissing,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			flags := map[string]flag.Flag{"child": tt.child}
			for n, p := range tt.parents {
				flags[n] = p
			}
			got, details := tt.child.Value("child", ffcontext.NewEvaluationContext("user"), resolverOf(flags))
			assert.Equal(t, false, got)
			assert.Equal(t, tt.wantReason, details.Reason)
			assert.Equal(t, tt.wantCode, details.ErrorCode)
			assert.Equal(t, tt.wantParent, details.Metadata[flag.MetadataDependency])
		})
	}
}

func TestInternalFlag_Value_ChildKeyErrorWithDependencyDetails(t *testing.T) {
	past := time.Now().Add(-time.Hour)
	bucketed := func(deps ...flag.FlagDependency) *flag.InternalFlag {
		f := boolFlag("enabled", deps...)
		f.BucketingKey = strPtr("teamId")
		return f
	}
	keyError := func(t *testing.T, details flag.ResolutionDetails) {
		assert.Equal(t, flag.ReasonError, details.Reason)
		assert.Equal(t, flag.ErrorCodeTargetingKeyMissing, details.ErrorCode)
	}

	t.Run("unmet parent disables the child with its reason", func(t *testing.T) {
		child := bucketed(dep("parent", strPtr("enabled"), nil))
		flags := map[string]flag.Flag{"child": child, "parent": boolFlag("disabled")}
		_, details := child.Value("child", ffcontext.NewEvaluationContext("user"), resolverOf(flags))
		assert.Equal(t, flag.ReasonDisabled, details.Reason)
		assert.Equal(t, flag.VariationSDKDefault, details.Variant)
		assert.Equal(t, flag.DependencyReasonVariationNotMet, details.Metadata[flag.MetadataDependencyReason])
		assert.Empty(t, details.ErrorCode)
		assert.Empty(t, details.ErrorMessage)
	})

	t.Run("missing parent gives parent_not_found", func(t *testing.T) {
		child := bucketed(dep("missing", strPtr("enabled"), nil))
		_, details := child.Value("child", ffcontext.NewEvaluationContext("user"), aloneResolver(child))
		assert.Equal(t, flag.ReasonDisabled, details.Reason)
		assert.Equal(t, flag.DependencyReasonParentNotFound, details.Metadata[flag.MetadataDependencyReason])
	})

	t.Run("expired child keeps the key error", func(t *testing.T) {
		child := bucketed(dep("missing", strPtr("enabled"), nil))
		child.Experimentation = &flag.ExperimentationRollout{End: &past}
		_, details := child.Value("child", ffcontext.NewEvaluationContext("user"), aloneResolver(child))
		keyError(t, details)
		assert.Nil(t, details.Metadata[flag.MetadataDependency])
	})

	t.Run("a scheduled step that disables the child keeps the key error", func(t *testing.T) {
		child := bucketed(dep("missing", strPtr("enabled"), nil))
		child.Scheduled = &[]flag.ScheduledStep{{
			InternalFlag: flag.InternalFlag{Disable: testconvert.Bool(true)}, Date: &past,
		}}
		_, details := child.Value("child", ffcontext.NewEvaluationContext("user"), aloneResolver(child))
		keyError(t, details)
	})

	t.Run("a scheduled step that enables the child lets its parents gate it", func(t *testing.T) {
		child := bucketed(dep("missing", strPtr("enabled"), nil))
		child.Disable = testconvert.Bool(true)
		child.Scheduled = &[]flag.ScheduledStep{{
			InternalFlag: flag.InternalFlag{Disable: testconvert.Bool(false)}, Date: &past,
		}}
		_, details := child.Value("child", ffcontext.NewEvaluationContext("user"), aloneResolver(child))
		assert.Equal(t, flag.ReasonDisabled, details.Reason)
		assert.Equal(t, "missing", details.Metadata[flag.MetadataDependency])
	})

	t.Run("a parent that needs its own key reports it as the parent error", func(t *testing.T) {
		child := bucketed(dep("parent", strPtr("enabled"), nil))
		flags := map[string]flag.Flag{"child": child, "parent": bucketed()}
		_, details := child.Value("child", ffcontext.NewEvaluationContext("user"), resolverOf(flags))
		keyError(t, details)
		assert.Contains(t, details.ErrorMessage, `dependency "parent" cannot be evaluated`)
		assert.False(t, details.Cacheable)
	})

	t.Run("a circular dependency wins over the key error", func(t *testing.T) {
		a := bucketed(dep("b", strPtr("enabled"), nil))
		flags := map[string]flag.Flag{"a": a, "b": boolFlag("enabled", dep("a", strPtr("enabled"), nil))}
		_, details := a.Value("a", ffcontext.NewEvaluationContext("user"), resolverOf(flags))
		assert.Equal(t, flag.ReasonError, details.Reason)
		assert.Equal(t, flag.ErrorFlagConfiguration, details.ErrorCode)
	})

	t.Run("a grandchild sees the dependency cause of its child without key", func(t *testing.T) {
		child := bucketed(dep("missing", strPtr("enabled"), nil))
		grandchild := boolFlag("enabled", dep("child", strPtr("enabled"), nil))
		flags := map[string]flag.Flag{"child": child, "grandchild": grandchild}
		_, details := grandchild.Value("grandchild", ffcontext.NewEvaluationContext("user"), resolverOf(flags))
		assert.Equal(t, flag.ReasonDisabled, details.Reason)
		assert.Equal(t, "child", details.Metadata[flag.MetadataDependency])
	})
}

// aloneResolver resolves the flag under test as "child" and nothing else.
func aloneResolver(child *flag.InternalFlag) flag.Context {
	return resolverOf(map[string]flag.Flag{"child": child})
}

// the exported events are built from the evaluation context given back: a gate on the dependencies must give the
// context the flag was evaluated with, enrichment included, as every other result does.
func TestInternalFlag_Value_DependencyGateGivesTheEnrichedContext(t *testing.T) {
	tests := []struct {
		name       string
		parents    map[string]flag.Flag
		child      *flag.InternalFlag
		wantReason flag.ResolutionReason
		wantCode   string
	}{
		{
			name:       "unmet dependency",
			wantReason: flag.ReasonDisabled,
			child:      boolFlag("enabled", dep("parent", strPtr("enabled"), nil)),
			parents: map[string]flag.Flag{
				"parent": boolFlag("disabled"),
			},
		},
		{
			name:       "missing parent",
			wantReason: flag.ReasonDisabled,
			child:      boolFlag("enabled", dep("missing", strPtr("enabled"), nil)),
		},
		{
			name:       "dependency in error",
			wantReason: flag.ReasonError,
			wantCode:   flag.ErrorFlagConfiguration,
			child:      boolFlag("enabled", dep("child", strPtr("enabled"), nil)),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			flags := map[string]flag.Flag{"child": tt.child}
			for n, p := range tt.parents {
				flags[n] = p
			}
			flagCtx := resolverOf(flags)
			flagCtx.EvaluationContextEnrichment = map[string]any{"added": "yes"}
			_, details := tt.child.Value("child", ffcontext.NewEvaluationContext("user"), flagCtx)
			assert.Equal(t, tt.wantReason, details.Reason)
			assert.Equal(t, tt.wantCode, details.ErrorCode)
			require.NotNil(t, details.EvaluationContextUsed)
			assert.Equal(t, "yes", details.EvaluationContextUsed.GetCustom()["added"])
			assert.Equal(t, "user", details.EvaluationContextUsed.GetKey())
		})
	}
}
