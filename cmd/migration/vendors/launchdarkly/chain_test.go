package launchdarkly

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/launchdarkly/go-sdk-common/v3/ldcontext"
	"github.com/launchdarkly/go-sdk-common/v3/ldreason"
	evaluation "github.com/launchdarkly/go-server-sdk-evaluation/v3"
	"github.com/launchdarkly/go-server-sdk-evaluation/v3/ldmodel"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/engine"
)

// graph is a project whose flags and segments need each other.
type graph struct {
	r               *rand.Rand
	size            int
	flags, segments map[string]map[string]any
}

func (g *graph) chance(oneIn int) bool { return g.r.IntN(oneIn) == 0 }

func (g *graph) name(kind string, i int) string { return kind + strconv.Itoa(i) }

// defined is the key written in a definition: its name, one that others have, the name of another one, or nothing.
func (g *graph) defined(kind string, i int, odd int) any {
	if !g.chance(odd) {
		return g.name(kind, i)
	}
	switch g.r.IntN(5) {
	case 0:
		return "alone" + strconv.Itoa(i)
	case 1:
		return g.name(kind, g.r.IntN(g.size))
	case 2:
		return ""
	}
	return "shared" + strconv.Itoa(g.r.IntN(2))
}

// needed is one that comes later most of the time. The others can make a circular reference.
func (g *graph) needed(kind string, i, back int) string {
	if g.chance(30) {
		return "missing"
	}
	if i+1 >= g.size || g.chance(back) {
		return g.name(kind, g.r.IntN(g.size))
	}
	return g.name(kind, i+1+g.r.IntN(min(3, g.size-i-1)))
}

//nolint:prealloc // null is not an empty list
func newGraph(r *rand.Rand) *graph {
	g := &graph{r: r, size: 2 + r.IntN(9), flags: map[string]map[string]any{}, segments: map[string]map[string]any{}}
	odd, back := 1+r.IntN(6), 5+r.IntN(60)
	inSegment := func(i, back int) map[string]any {
		values := []any{g.needed("s", i, back), g.needed("s", i, back)}[r.IntN(2):]
		return map[string]any{"op": "segmentMatch", "attribute": "", "values": values, "negate": g.chance(3)}
	}
	isUser := func() map[string]any {
		attribute := "key"
		if g.chance(25) {
			attribute = "/" // malformed
		}
		return map[string]any{
			"contextKind": "user", "op": "in", "attribute": attribute, "values": []any{"u0", "u1"}, "negate": g.chance(2),
		}
	}
	for i := range g.size {
		index := func() int {
			if g.chance(25) {
				return 7 // malformed
			}
			return r.IntN(2)
		}
		requires, rules, segmentRules := []any{}, []any{}, []any{}
		for range r.IntN(4) {
			if i+1 < g.size || g.chance(3) {
				requires = append(requires, map[string]any{"key": g.needed("f", i, back), "variation": r.IntN(4) / 3})
			}
		}
		for range r.IntN(3) {
			clause := isUser()
			if g.chance(2) {
				clause = inSegment(r.IntN(g.size), back)
			}
			rules = append(rules, map[string]any{"id": "r", "variation": index(), "clauses": []any{clause}})
		}
		for range r.IntN(3) {
			clauses := []any{inSegment(i, back)}
			if g.chance(3) {
				clauses = append(clauses, isUser())
			}
			segmentRules = append(segmentRules, map[string]any{"id": "r", "clauses": clauses})
		}
		serve := map[string]any{"variation": index()}
		if g.chance(30) {
			serve = map[string]any{"rollout": map[string]any{"variations": []any{}}} // malformed
		}
		f, s := g.name("f", i), g.name("s", i)
		g.flags[f] = map[string]any{
			"key": g.defined("f", i, odd), "version": 1, "on": !g.chance(12), "salt": f, "variations": []any{"a", "b"},
			"offVariation": index(), "fallthrough": serve, "prerequisites": requires, "rules": rules,
		}
		included := []any{}
		if g.chance(3) {
			included = append(included, "u1", "u2")
		}
		g.segments[s] = map[string]any{
			"key": g.defined("s", i, odd), "version": 1, "salt": s, "included": included, "rules": segmentRules,
		}
	}
	return g
}

func (g *graph) document(t *testing.T) []byte {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"flags": g.flags, "segments": g.segments})
	require.NoError(t, err)
	return raw
}

// official is the data of the evaluator of LaunchDarkly.
type official struct {
	flags    map[string]*ldmodel.FeatureFlag
	segments map[string]*ldmodel.Segment
}

func (o official) GetFeatureFlag(key string) *ldmodel.FeatureFlag { return o.flags[key] }
func (o official) GetSegment(key string) *ldmodel.Segment         { return o.segments[key] }

// graphAnswer is all that an SDK sees: the answer, and the direct prerequisites in the order of their evaluation.
type graphAnswer struct {
	Value    any
	Kind     string
	Required []string
}

func (o official) answer(name, user string) graphAnswer {
	var required []string
	r := evaluation.NewEvaluator(o).Evaluate(o.flags[name], ldcontext.New(user), func(e evaluation.PrerequisiteFlagEvent) {
		// The key does not tell enough: another flag of the way can have the same one.
		if e.PrerequisiteFlag != nil {
			required = append(required, e.TargetFlagKey+" needs "+e.PrerequisiteFlag.Key)
		}
	})
	out := graphAnswer{Value: r.Detail.Value.AsArbitraryValue(), Required: required}
	reason := r.Detail.Reason
	out.Kind = string(reason.GetKind())
	switch reason.GetKind() {
	case ldreason.EvalReasonPrerequisiteFailed:
		out.Kind += " " + reason.GetPrerequisiteKey()
	case ldreason.EvalReasonRuleMatch:
		out.Kind += " " + strconv.Itoa(reason.GetRuleIndex())
	}
	return out
}

// direct keeps the events of the first flag. The nested ones come before the one of the prerequisite they belong to, so
// they can be told apart even when both have the same key.
func (o official) direct(t *testing.T, name, user string, events []string) []string {
	t.Helper()
	first, out := o.flags[name], []string{}
	position := 0
	for _, p := range first.Prerequisites {
		parent := o.flags[p.Key]
		if parent == nil {
			break
		}
		position += len(o.answer(p.Key, user).Required)
		if position >= len(events) {
			break
		}
		assert.Equal(t, first.Key+" needs "+parent.Key, events[position])
		out = append(out, parent.Key)
		position++
	}
	return out
}

func ourAnswer(e *engine.Eval, name string) graphAnswer {
	ctx := prepared(e)
	ctx.required = nil
	a, _ := e.Flag(name)
	out := graphAnswer{Value: a.Value, Required: append([]string{}, ctx.required...)}
	switch a.Reason {
	case engine.ReasonDefault:
		out.Kind = "FALLTHROUGH"
	case engine.ReasonRequirement:
		out.Kind = "PREREQUISITE_FAILED " + a.Requirement
	case engine.ReasonRule:
		out.Kind = "RULE_MATCH " + strconv.Itoa(a.Rule)
	default:
		out.Kind = a.Reason
	}
	return out
}

func newEval(t *testing.T, en *engine.Engine, user string) *engine.Eval {
	t.Helper()
	attrs := map[string]any{"kind": "user", "key": user}
	ctx, err := parseContext(attrs)
	require.NoError(t, err)
	return &engine.Eval{Engine: en, Context: attrs, Prepared: ctx, Now: time.Now()}
}

func compiled(t *testing.T, raw []byte) (*engine.Engine, official) {
	t.Helper()
	file, _, err := Vendor{}.Import(raw)
	require.NoError(t, err)
	en, err := engine.New(file, Vendor{}.Dialect())
	require.NoError(t, err)
	var d struct {
		Flags    map[string]json.RawMessage `json:"flags"`
		Segments map[string]json.RawMessage `json:"segments"`
	}
	require.NoError(t, json.Unmarshal(raw, &d))
	theirs := official{map[string]*ldmodel.FeatureFlag{}, map[string]*ldmodel.Segment{}}
	s := ldmodel.NewJSONDataModelSerialization()
	for key, data := range d.Flags {
		f, err := s.UnmarshalFeatureFlag(data)
		require.NoError(t, err)
		theirs.flags[key] = &f
	}
	for key, data := range d.Segments {
		sg, err := s.UnmarshalSegment(data)
		require.NoError(t, err)
		theirs.segments[key] = &sg
	}
	return en, theirs
}

// TestGraphs compares random projects with the evaluator of LaunchDarkly: each flag alone, then all of them for the same
// user and in any order, which remembers more. MIGRATION_GRAPHS makes it bigger and MIGRATION_SEED changes the projects.
func TestGraphs(t *testing.T) {
	graphs, first := 1500, 0
	if n, err := strconv.Atoi(os.Getenv("MIGRATION_GRAPHS")); err == nil {
		graphs = n
	}
	if n, err := strconv.Atoi(os.Getenv("MIGRATION_SEED")); err == nil {
		first = n
	}
	kinds, repeated := map[string]int{}, 0
	for i := range graphs {
		r := rand.New(rand.NewPCG(uint64(first+i), 40)) //nolint:gosec // reproducible
		g := newGraph(r)
		raw := g.document(t)
		en, theirs := compiled(t, raw)
		for _, user := range []string{"u0", "u2"} {
			together := newEval(t, en, user)
			for _, n := range append(r.Perm(g.size), r.Perm(g.size)...) {
				name := g.name("f", n)
				want := theirs.answer(name, user)
				want.Required = theirs.direct(t, name, user, want.Required)
				alone := newEval(t, en, user)
				got := ourAnswer(alone, name)
				require.Equal(t, want, got, "project %d, %s, alone, user %s\n%s", first+i, name, user, raw)
				got = ourAnswer(together, name)
				require.Equal(t, want, got, "project %d, %s, user %s\n%s", first+i, name, user, raw)
				kinds[want.Kind[:3]]++
				if alone.Evaluated() > 1 {
					repeated++
				}
			}
		}
	}
	t.Logf("%d projects, answers %v, %d with something else evaluated", graphs, kinds, repeated)
}

// TestDeepGraphs checks that the work does not double at each level, whatever the keys of the definitions.
func TestDeepGraphs(t *testing.T) {
	const levels = 40
	own := func(kind string, i int) any { return kind + strconv.Itoa(i) }
	tests := []struct {
		name    string
		defined func(kind string, i int) any
		// closed adds a circular reference at the end.
		closed bool
		want   any
	}{
		{"own keys", own, false, "a"},
		{"one other key", func(kind string, i int) any {
			if i == 7 {
				return "other"
			}
			return own(kind, i)
		}, false, "a"},
		{"key of an unused definition", func(kind string, i int) any {
			if i > levels {
				return own(kind, 3)
			}
			return own(kind, i)
		}, false, "a"},
		{"pairs", func(kind string, i int) any { return own(kind, i%(levels/2)) }, false, nil},
		{"no key", func(string, int) any { return "" }, false, nil},
		{"circular", own, true, nil},
		{"circular, one other key", func(kind string, i int) any {
			if i == levels-1 {
				return "other"
			}
			return own(kind, i)
		}, true, nil},
		{"key of the first one at the end", func(kind string, i int) any {
			if i == levels-1 {
				return own(kind, 0)
			}
			return own(kind, i)
		}, false, nil},
	}
	for _, tt := range tests {
		for _, kind := range []string{"f", "s"} {
			t.Run(tt.name+" "+kind, func(t *testing.T) {
				g := &graph{flags: map[string]map[string]any{}, segments: map[string]map[string]any{}}
				for i := range levels + 3 {
					names := []any{}
					for _, n := range []int{i + 1, i + 2} {
						if n < levels && i < levels {
							names = append(names, own(kind, n))
						}
					}
					if tt.closed && i == levels-1 {
						names = append(names, own(kind, 0))
					}
					def := map[string]any{"key": tt.defined(kind, i), "version": 1, "salt": "s"}
					if kind == "s" {
						// Nobody is in a segment, so that all of them are read.
						clause := map[string]any{"attribute": "", "op": "segmentMatch", "values": names}
						def["rules"] = []any{map[string]any{"clauses": []any{clause}}}
						g.segments[fmt.Sprint(own(kind, i))] = def
						continue
					}
					requires := []any{}
					for _, n := range names {
						requires = append(requires, map[string]any{"key": n, "variation": 0})
					}
					def["on"], def["variations"], def["offVariation"] = true, []any{"a", "b"}, 1
					def["fallthrough"], def["prerequisites"] = map[string]any{"variation": 0}, requires
					g.flags[fmt.Sprint(own(kind, i))] = def
				}
				first := "f0"
				if kind == "s" {
					first = "first"
					g.flags[first] = map[string]any{
						"key": first, "version": 1, "on": true, "salt": "", "variations": []any{"a", "b"},
						"fallthrough": map[string]any{"variation": 0}, "rules": []any{map[string]any{
							"variation": 1, "clauses": []any{map[string]any{
								"attribute": "", "op": "segmentMatch", "values": []any{"s0"},
							}},
						}},
					}
				}
				en, _ := compiled(t, g.document(t))
				e := newEval(t, en, "u")
				a, _ := e.Flag(first)
				assert.Equal(t, tt.want, a.Value)
				assert.LessOrEqual(t, e.Evaluated(), 3*levels)
				start := time.Now()
				for name := range g.flags {
					newEval(t, en, "u").Flag(name)
				}
				assert.Less(t, time.Since(start), 2*time.Second)
			})
		}
	}
}
