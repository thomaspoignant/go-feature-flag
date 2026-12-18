package flag_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/thomaspoignant/go-feature-flag/modules/core/ffcontext"
	"github.com/thomaspoignant/go-feature-flag/modules/core/flag"
)

// chainOf builds c0 -> c1 -> ... -> c<parents>, every flag depending on the next one.
func chainOf(parents int) map[string]flag.Flag {
	flags := map[string]flag.Flag{}
	for i := 0; i <= parents; i++ {
		if i == parents {
			flags[fmt.Sprintf("c%d", i)] = boolFlag("enabled")
			continue
		}
		flags[fmt.Sprintf("c%d", i)] = boolFlag("enabled", dep(fmt.Sprintf("c%d", i+1), strPtr("enabled"), nil))
	}
	return flags
}

func toInternal(in map[string]flag.Flag) map[string]flag.InternalFlag {
	out := map[string]flag.InternalFlag{}
	for k, v := range in {
		out[k] = *(v.(*flag.InternalFlag))
	}
	return out
}

func TestInternalFlag_Value_DependencyDepthCap(t *testing.T) {
	tests := []struct {
		name      string
		parents   int
		wantError bool
	}{
		{name: "below the cap", parents: flag.MaxDependencyDepth - 1},
		{name: "exactly at the cap", parents: flag.MaxDependencyDepth},
		{name: "one over the cap", parents: flag.MaxDependencyDepth + 1, wantError: true},
		{name: "very long chain does not panic", parents: 5000, wantError: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			flags := chainOf(tt.parents)
			got, details := flags["c0"].Value("c0", ffcontext.NewEvaluationContext("user"), resolverOf(flags))
			if !tt.wantError {
				assert.Equal(t, true, got)
				assert.Empty(t, details.ErrorCode)
				return
			}
			assert.Equal(t, false, got)
			assert.Equal(t, flag.ErrorFlagConfiguration, details.ErrorCode)
			assert.Contains(t, details.ErrorMessage, "dependency chain too deep")
			assert.Contains(t, details.ErrorMessage, fmt.Sprint(flag.MaxDependencyDepth))
		})
	}
}

func TestInternalFlag_Value_DepthCutIsNotMemoized(t *testing.T) {
	flags := chainOf(flag.MaxDependencyDepth + 2)
	// the memo is shared by the whole pass, as in a bulk evaluation.
	flagCtx := resolverOf(flags).WithMemo()
	evaluationCtx := ffcontext.NewEvaluationContext("user")

	_, details := flags["c0"].Value("c0", evaluationCtx, flagCtx)
	assert.Equal(t, flag.ErrorFlagConfiguration, details.ErrorCode)

	// c2 is resolved from a position where the cap is not reached: the cut seen from c0 must not be remembered.
	got, details := flags["c2"].Value("c2", evaluationCtx, flagCtx)
	assert.Equal(t, true, got)
	assert.Empty(t, details.ErrorCode)

	// c0 must still hit the cap now that the parents c3 and c4 are memoized (no dependency on the order of the
	// evaluations), and the chain was cleaned after each evaluation.
	_, details = flags["c0"].Value("c0", evaluationCtx, flagCtx)
	assert.Equal(t, flag.ErrorFlagConfiguration, details.ErrorCode)
	assert.Contains(t, details.ErrorMessage, "dependency chain too deep")
}

func TestInternalFlag_Value_MissingParentDoesNotChangeOtherFlags(t *testing.T) {
	// c1 -> ... -> c<MaxDependencyDepth> -> p -> missing (p sits at the last level the cap allows), and f depends on p.
	flags := map[string]flag.Flag{
		"p": boolFlag("enabled", dep("missing", strPtr("enabled"), nil)),
		"f": boolFlag("enabled", dep("p", strPtr("enabled"), nil)),
	}
	last := "p"
	for i := flag.MaxDependencyDepth; i >= 1; i-- {
		name := fmt.Sprintf("c%d", i)
		flags[name] = boolFlag("enabled", dep(last, strPtr("enabled"), nil))
		last = name
	}
	evaluationCtx := ffcontext.NewEvaluationContext("user")

	// a fresh memo: the missing parent only disables the flag.
	_, fresh := flags["c1"].Value("c1", evaluationCtx, resolverOf(flags))
	assert.Equal(t, flag.ReasonDisabled, fresh.Reason)
	assert.Empty(t, fresh.ErrorCode)

	// same memo, p memoized by another flag first: the result must be the same (no dependency on the order).
	flagCtx := resolverOf(flags).WithMemo()
	_, details := flags["f"].Value("f", evaluationCtx, flagCtx)
	assert.Equal(t, flag.ReasonDisabled, details.Reason)
	_, details = flags["c1"].Value("c1", evaluationCtx, flagCtx)
	assert.Equal(t, fresh.Reason, details.Reason)
	assert.Empty(t, details.ErrorCode)
}

func TestInternalFlag_Value_SharedMemoAcrossAPass(t *testing.T) {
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

	tests := []struct {
		name   string
		shared bool
	}{
		{name: "a memo per flag", shared: false},
		{name: "one memo for the whole pass", shared: true},
	}
	counts := map[bool]int{}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			lookups := 0
			flagCtx := flag.Context{
				DefaultSdkValue: false,
				GetFlag: func(n string) (flag.Flag, bool) {
					lookups++
					f, ok := flags[n]
					return f, ok
				},
			}
			if tt.shared {
				flagCtx = flagCtx.WithMemo()
			}
			for n, f := range flags {
				got, details := f.Value(n, ffcontext.NewEvaluationContext("user"), flagCtx)
				assert.Equal(t, true, got, n)
				assert.Empty(t, details.ErrorCode, n)
			}
			counts[tt.shared] = lookups
		})
	}
	assert.Less(t, counts[true], counts[false])
	// shared: a parent is looked up once for the whole pass, never re-resolved.
	assert.LessOrEqual(t, counts[true], 2*layers)
}

func TestInternalFlag_Value_NoDependencyPaysNothing(t *testing.T) {
	lookups := 0
	flagCtx := flag.Context{GetFlag: func(string) (flag.Flag, bool) { lookups++; return nil, false }}
	f := boolFlag("enabled")
	got, details := f.Value("f", ffcontext.NewEvaluationContext("user"), flagCtx)
	assert.Equal(t, true, got)
	assert.True(t, details.Cacheable)
	assert.Zero(t, lookups)
}

func TestInternalFlag_IsValid_ScheduledStepDependsOn(t *testing.T) {
	date := time.Now().Add(-time.Hour)
	withStep := func(step flag.InternalFlag) *flag.InternalFlag {
		f := boolFlag("enabled")
		f.Scheduled = &[]flag.ScheduledStep{{InternalFlag: step, Date: &date}}
		return f
	}
	deps := []flag.FlagDependency{dep("p", strPtr("enabled"), nil)}
	const wantErr = "dependsOn is not supported in a scheduled step"
	tests := []struct {
		name    string
		flag    *flag.InternalFlag
		wantErr string
	}{
		{name: "step without dependsOn", flag: withStep(flag.InternalFlag{Version: strPtr("2")})},
		{name: "step with dependsOn", flag: withStep(flag.InternalFlag{DependsOn: &deps}), wantErr: wantErr},
		{
			name:    "step with an empty dependsOn",
			flag:    withStep(flag.InternalFlag{DependsOn: &[]flag.FlagDependency{}}),
			wantErr: wantErr,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.flag.IsValid()
			if tt.wantErr == "" {
				assert.NoError(t, err)
				return
			}
			assert.ErrorContains(t, err, tt.wantErr)
		})
	}
}

func TestDependencyDiagnostics(t *testing.T) {
	date := time.Now()
	extra := any(true)
	addsVariation := boolFlag("enabled")
	addsVariation.Scheduled = &[]flag.ScheduledStep{{
		InternalFlag: flag.InternalFlag{Variations: &map[string]*any{"extra": &extra}},
		Date:         &date,
	}}
	tests := []struct {
		name  string
		flags map[string]flag.Flag
		want  []string
	}{
		{name: "no problem", flags: map[string]flag.Flag{
			"p": boolFlag("enabled"), "c": boolFlag("enabled", dep("p", strPtr("enabled"), nil)),
		}},
		{name: "unknown parent", flags: map[string]flag.Flag{
			"c": boolFlag("enabled", dep("p", strPtr("enabled"), nil)),
		}, want: []string{`flag "c" depends on flag "p" which does not exist`}},
		{name: "notVariation typo", flags: map[string]flag.Flag{
			"p": boolFlag("enabled"), "c": boolFlag("enabled", dep("p", nil, strPtr("disable"))),
		}, want: []string{`flag "c": dependency on flag "p" uses variation "disable" which the parent does not define`}},
		{name: "variation defined by a scheduled step", flags: map[string]flag.Flag{
			"p": addsVariation, "c": boolFlag("enabled", dep("p", strPtr("extra"), nil)),
		}},
		{name: "cycle", flags: map[string]flag.Flag{
			"a": boolFlag("enabled", dep("b", strPtr("enabled"), nil)),
			"b": boolFlag("enabled", dep("a", strPtr("enabled"), nil)),
		}, want: []string{"circular dependency between flags: a -> b -> a"}},
		{name: "self dependency", flags: map[string]flag.Flag{
			"a": boolFlag("enabled", dep("a", strPtr("enabled"), nil)),
		}, want: []string{"circular dependency between flags: a -> a"}},
		{name: "chain at the cap", flags: chainOf(flag.MaxDependencyDepth)},
		{
			name:  "chain over the cap",
			flags: chainOf(flag.MaxDependencyDepth + 1),
			want: []string{fmt.Sprintf(`flag "c0": dependency chain too deep, %d levels of dependencies (maximum %d)`,
				flag.MaxDependencyDepth+1, flag.MaxDependencyDepth)},
		},
		{
			// every flag whose own evaluation fails is reported, even when it is also a parent.
			name: "chain over the cap hidden behind a cycle",
			flags: map[string]flag.Flag{
				"z": boolFlag("enabled", dep("w", strPtr("enabled"), nil)),
				"w": boolFlag("enabled", dep("z", strPtr("enabled"), nil), dep("y", strPtr("enabled"), nil)),
				"y": boolFlag("enabled", dep("b", strPtr("enabled"), nil)),
				"b": boolFlag("enabled", dep("c", strPtr("enabled"), nil)),
				"c": boolFlag("enabled", dep("e", strPtr("enabled"), nil)),
				"e": boolFlag("enabled"),
			},
			want: []string{
				"circular dependency between flags: w -> z -> w",
				`flag "w": dependency chain too deep, 4 levels of dependencies (maximum 2)`,
				`flag "y": dependency chain too deep, 3 levels of dependencies (maximum 2)`,
			},
		},
		{
			name: "the same cycle is reported once even if a parent is listed twice",
			flags: map[string]flag.Flag{
				"a": boolFlag("enabled", dep("b", strPtr("enabled"), nil)),
				"b": boolFlag("enabled", dep("a", strPtr("enabled"), nil), dep("a", nil, strPtr("disabled"))),
			},
			want: []string{"circular dependency between flags: a -> b -> a"},
		},
		{name: "messages are sorted", flags: map[string]flag.Flag{
			"a": boolFlag("enabled", dep("a", strPtr("enabled"), nil)),
			"z": boolFlag("enabled", dep("missing", strPtr("enabled"), nil)),
		}, want: []string{
			"circular dependency between flags: a -> a",
			`flag "z" depends on flag "missing" which does not exist`,
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, flag.DependencyDiagnostics(toInternal(tt.flags)))
		})
	}
}
