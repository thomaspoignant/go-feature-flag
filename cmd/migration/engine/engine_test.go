package engine_test

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
)

var errCondition = errors.New("invalid condition")

// dialect is a small one: "is" compares the user, "segment" and "fail" do what they say, a split always gives its
// first bucket, and none when it has no bucket.
type dialect struct{ exhaustive bool }

func (d dialect) Exhaustive() bool { return d.exhaustive }

func (dialect) Prepare(ctx map[string]any) (any, error) {
	if ctx["user"] == nil {
		return nil, errors.New("no user")
	}
	return ctx["user"], nil
}

func (dialect) CompileOp(c *flagfile.Condition, _ engine.Scope) (engine.Matcher, error) {
	switch c.Op {
	case "is":
		return func(e *engine.Eval) (bool, error) { return e.Prepared == c.Values[0], nil }, nil
	case "segment":
		return func(e *engine.Eval) (bool, error) { return e.Segment(c.Attribute) }, nil
	case "fail":
		return func(*engine.Eval) (bool, error) { return false, errCondition }, nil
	}
	return nil, errors.New("unknown operator")
}

func (dialect) CompileSplit(s *flagfile.Split, _ engine.Scope) (engine.Splitter, error) {
	if s.Method != "first" {
		return nil, errors.New("unknown method")
	}
	return func(*engine.Eval) (engine.Outcome, bool, error) {
		if len(s.Buckets) == 0 {
			return engine.Outcome{}, false, nil
		}
		return engine.Outcome{Variation: s.Buckets[0].Variation, InExperiment: true}, true, nil
	}, nil
}

func (dialect) CheckRequirement(e *engine.Eval, r *flagfile.Requirement) (bool, error) {
	a, err := e.Flag(r.Flag)
	return a.Variation == r.Variations[0], err
}

const flags = `
formatVersion: 1
segments:
  staff: {rules: [{if: {op: is, values: [eve]}, exclude: true}, {if: {any: [{op: is, values: [eve]}, {op: is, values: [bob]}]}}]}
  loop: {rules: [{if: {op: segment, attribute: loop}}]}
flags:
  off: {disable: true, offVariation: b, variations: &v {a: 1, b: 2}, defaultRule: {variation: a}}
  off-default: {disable: true, variations: *v}
  rules:
    variations: *v
    targeting:
      - {name: staff, kind: k, if: {op: segment, attribute: staff}, variation: b}
      - {name: not-ann, if: {all: [{not: {op: is, values: [ann]}}, {op: is, values: [dan]}]}, variation: b}
    defaultRule: {variation: a}
  no-default: {variations: *v}
  requires-ok: {variations: *v, offVariation: b, requires: [{flag: rules, variations: [a]}], defaultRule: {split: {method: first, buckets: [{variation: a}]}}}
  requires-no: {variations: *v, offVariation: b, requires: [{flag: off, variations: [a]}], defaultRule: {variation: a}}
  cycle: {variations: *v, requires: [{flag: cycle-2, variations: [a]}], defaultRule: {variation: a}}
  cycle-2: {variations: *v, requires: [{flag: cycle, variations: [a]}], defaultRule: {variation: a}}
  segment-cycle: {variations: *v, targeting: [{if: {op: segment, attribute: loop}, variation: a}]}
  miss-next: {variations: *v, offVariation: b, targeting: [{split: {method: first}}, {variation: b}], defaultRule: {variation: a}}
  miss-default: {variations: *v, targeting: [{split: {method: first}, onMiss: default}, {variation: b}], defaultRule: {variation: a}}
  miss-off: {variations: *v, offVariation: b, targeting: [{split: {method: first}, onMiss: "off"}], defaultRule: {variation: a}}
  default-miss: {variations: *v, offVariation: b, defaultRule: {split: {method: first}}}
  delegate: {variations: {}, defaultRule: {flag: rules}}
  delegate-missing: {variations: *v, defaultRule: {flag: nothing, variation: b}}
  bad-variation: {variations: *v, defaultRule: {variation: z}}
  short-circuit: {variations: *v, targeting: [{if: {all: [{op: is, values: [zed]}, {op: fail}]}, variation: b}], defaultRule: {variation: a}}
`

func TestEvaluate(t *testing.T) {
	file, err := flagfile.Parse([]byte(flags))
	require.NoError(t, err)
	en, err := engine.New(file, dialect{})
	require.NoError(t, err)
	tests := []struct {
		flag, user, variation, reason string
		rule                          int
	}{
		{"unknown", "ann", "", engine.ReasonNotFound, -1},
		{"rules", "", "", engine.ReasonError, -1},
		{"off", "ann", "b", engine.ReasonOff, -1},
		{"off-default", "ann", "", engine.ReasonOff, -1},
		{"rules", "ann", "a", engine.ReasonDefault, -1},
		{"rules", "bob", "b", engine.ReasonRule, 0},
		{"rules", "eve", "a", engine.ReasonDefault, -1},
		{"rules", "dan", "b", engine.ReasonRule, 1},
		{"no-default", "ann", "", engine.ReasonDefault, -1},
		{"requires-ok", "ann", "a", engine.ReasonDefault, -1},
		{"requires-ok", "bob", "b", engine.ReasonRequirement, -1},
		{"requires-no", "ann", "b", engine.ReasonRequirement, -1},
		{"cycle", "ann", "", engine.ReasonError, -1},
		{"segment-cycle", "ann", "", engine.ReasonError, -1},
		{"miss-next", "ann", "b", engine.ReasonRule, 1},
		{"miss-default", "ann", "a", engine.ReasonDefault, -1},
		{"miss-off", "ann", "b", engine.ReasonRule, 0},
		{"default-miss", "ann", "b", engine.ReasonDefault, -1},
		{"delegate", "bob", "b", engine.ReasonDefault, -1},
		{"delegate-missing", "ann", "b", engine.ReasonDefault, -1},
		{"bad-variation", "ann", "", engine.ReasonError, -1},
		{"short-circuit", "ann", "a", engine.ReasonDefault, -1},
	}
	for _, tt := range tests {
		t.Run(tt.flag+"/"+tt.user, func(t *testing.T) {
			ctx := map[string]any{}
			if tt.user != "" {
				ctx["user"] = tt.user
			}
			a := en.Evaluate(tt.flag, ctx)
			assert.Equal(t, tt.variation, a.Variation)
			assert.Equal(t, tt.reason, a.Reason)
			assert.Equal(t, tt.rule, a.Rule)
			assert.Equal(t, tt.reason == engine.ReasonError, a.Error != "")
			if tt.variation != "" {
				assert.InEpsilon(t, map[string]float64{"a": 1, "b": 2}[tt.variation], a.Value, 0)
			}
		})
	}

	delegated := en.Evaluate("delegate", map[string]any{"user": "bob"})
	require.NotNil(t, delegated.Delegate)
	assert.Equal(t, "staff", delegated.Delegate.RuleName)
	assert.True(t, en.Evaluate("requires-ok", map[string]any{"user": "ann"}).InExperiment)

	for flag, want := range map[string][]int{
		"rules": nil, "miss-next": {0}, "miss-default": {0}, "miss-off": {0}, "default-miss": {-1},
	} {
		assert.Equal(t, want, en.Evaluate(flag, map[string]any{"user": "ann"}).LeftOut, flag)
	}

	strict, err := engine.New(file, dialect{exhaustive: true})
	require.NoError(t, err)
	assert.Equal(t, engine.ReasonError, strict.Evaluate("short-circuit", map[string]any{"user": "ann"}).Reason)
}

func TestInvalidFile(t *testing.T) {
	tests := map[string]string{
		"unknown operator":             "flags: {a: {targeting: [{if: {op: what}}]}}",
		"unknown operator inside":      "flags: {a: {targeting: [{if: {all: [{any: [{not: {op: what}}]}]}}]}}",
		"unknown method":               "flags: {a: {defaultRule: {split: {method: what}}}}",
		"operator beside all":          "flags: {a: {targeting: [{if: {op: is, values: [x], all: [{op: is, values: [y]}]}}]}}",
		"operator beside not, inside":  "flags: {a: {targeting: [{if: {any: [{op: is, values: [x], not: {op: is, values: [y]}}]}}]}}",
		"all beside any":               "flags: {a: {targeting: [{if: {all: [{op: is, values: [x]}], any: [{op: is, values: [y]}]}}]}}",
		"values without operator":      "flags: {a: {targeting: [{if: {attribute: plan, values: [x]}}]}}",
		"operator beside any, segment": "segments: {a: {rules: [{if: {op: is, values: [x], any: [{op: is, values: [y]}]}}]}}",
		"empty any":                    "flags: {a: {targeting: [{if: {any: []}}]}}",
		"variation and split":          "flags: {a: {targeting: [{variation: x, split: {method: first}}]}}",
		"default rule with if":         "flags: {a: {defaultRule: {if: {op: is, values: [x]}, variation: x}}}",
		"empty flag":                   "flags: {a: }",
		"empty segment":                "segments: {a: }",
		"unknown operator of segments": "segments: {a: {rules: [{if: {op: what}}]}}",
	}
	for name, in := range tests {
		t.Run(name, func(t *testing.T) {
			file, err := flagfile.Parse([]byte("formatVersion: 1\n" + in))
			require.NoError(t, err)
			_, err = engine.New(file, dialect{})
			require.ErrorContains(t, err, `"a"`)
		})
	}
}
