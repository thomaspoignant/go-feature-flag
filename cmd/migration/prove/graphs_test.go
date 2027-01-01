package prove_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"slices"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/prove"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors"
)

// graph writes flags that need each other at random: cycles, flags that do not exist, malformed ones, and conditions
// that some users match.
type graph struct {
	r    *rand.Rand
	size int
	// loops allows a flag to need one before it.
	loops bool
}

const graphUsers = 3

func (g graph) name(i int) string { return fmt.Sprintf("f%d", i) }

// need picks another flag, or itself, or one that does not exist.
func (g graph) need(from int) string {
	switch {
	case g.r.IntN(12) == 0:
		return "missing"
	case g.loops && g.r.IntN(3) == 0:
		return g.name(g.r.IntN(g.size))
	}
	return g.name(min(from+1+g.r.IntN(3), g.size))
}

// each writes the conditions of one rule with the writer of a vendor.
func (g graph) each(i int, need func(key string, yes bool) object, own func(user string) object, bad func(n int) object) []object {
	var out []object
	for range g.r.IntN(4) {
		switch g.r.IntN(8) {
		case 0:
			out = append(out, own(fmt.Sprintf("u%d", g.r.IntN(graphUsers))))
		case 1:
			if g.r.IntN(2) == 0 {
				out = append(out, bad(g.r.IntN(4)))
			}
		default:
			out = append(out, need(g.need(i), g.r.IntN(3) > 0))
		}
	}
	return out
}

func (g graph) configCat() object {
	flags := object{}
	for i := range g.size + 1 {
		some := 1 + g.r.IntN(2)
		rules := make([]object, 0, some)
		for range some {
			rules = append(rules, object{"s": object{"v": object{"b": g.r.IntN(3) > 0}, "i": "r"}, "c": g.each(i,
				func(key string, yes bool) object {
					return object{"p": object{"f": key, "c": g.r.IntN(2), "v": object{"b": yes}}}
				},
				func(user string) object { return object{"u": object{"a": "Identifier", "c": 28, "l": []string{user}}} },
				func(n int) object {
					return []object{
						{"p": object{"f": g.need(i), "c": 0, "v": object{"s": "text"}}}, {"p": object{"f": g.need(i), "c": 9, "v": object{"b": true}}},
						{"u": object{"a": "Identifier", "c": 99, "s": "x"}}, {"u": object{"a": "Identifier", "c": 0}},
					}[n]
				})})
		}
		flags[g.name(i)] = object{"t": 0, "v": object{"b": g.r.IntN(2) == 0}, "i": "d", "r": rules}
	}
	return object{"p": object{"u": "https://example.com", "r": 0, "s": "salt"}, "s": []object{}, "f": flags}
}

func (g graph) growthBook() object {
	features := object{}
	for i := range g.size + 1 {
		some := 1 + g.r.IntN(2)
		rules := make([]object, 0, some)
		for n := range some {
			rule := object{"id": fmt.Sprintf("r%d", n), "force": g.r.IntN(3) > 0}
			if list := g.each(i,
				func(key string, yes bool) object {
					return object{"id": key, "condition": object{"value": yes}, "gate": g.r.IntN(2) == 0}
				},
				func(user string) object { rule["condition"] = object{"id": user}; return nil },
				func(n int) object {
					return []object{
						{"id": g.need(i), "condition": object{"value": object{"$unknown": 1}}}, {"id": g.need(i)},
						{"id": g.need(i), "condition": object{"value": object{"$not": 1}}}, {"id": g.need(i), "condition": object{"value": object{"$in": 4}}},
					}[n]
				}); len(list) > 0 {
				var parents []object
				for _, p := range list {
					if p != nil {
						parents = append(parents, p)
					}
				}
				rule["parentConditions"] = parents
			}
			rules = append(rules, rule)
		}
		features[g.name(i)] = object{"defaultValue": g.r.IntN(2) == 0, "rules": rules}
	}
	return object{"features": features}
}

func (g graph) statsig() object {
	condition := func(kind, op string, target any) object {
		return object{"type": kind, "operator": op, "targetValue": target, "field": "userID", "additionalValues": object{},
			"idType": "userID"}
	}
	gates := make([]object, 0, g.size+1)
	for i := range g.size + 1 {
		some := 1 + g.r.IntN(2)
		rules := make([]object, 0, some)
		for n := range some {
			rule := statsigRule(fmt.Sprintf("r%d", n), g.each(i,
				func(key string, yes bool) object {
					return condition(map[bool]string{true: "pass_gate", false: "fail_gate"}[yes], "", key)
				},
				func(user string) object { return condition("user_field", "any", []string{user}) },
				func(n int) object {
					return []object{
						condition("new_type", "any", "x"), condition("user_field", "new_operator", "x"), condition("pass_gate", "", 7),
						condition("user_field", "str_matches", "("),
					}[n]
				})...)
			rule["returnValue"], rule["passPercentage"] = g.r.IntN(3) > 0, []int{100, 100, 0}[g.r.IntN(3)]
			rules = append(rules, rule)
		}
		gates = append(gates, object{"name": g.name(i), "type": "feature_gate", "salt": g.name(i), "enabled": g.r.IntN(10) > 0,
			"defaultValue": false, "idType": "userID", "entity": "feature_gate", "rules": rules})
	}
	autotunes := object{}
	for i := range g.size {
		autotunes[g.name(i)] = object{"enabled": true, "salt": "s", "idType": "userID", "defaultValue": object{"v": 0},
			"targetingGateName": g.need(i), "groups": []object{{"id": "a", "name": "A", "parameterValues": object{"v": 1}}}}
	}
	return object{"has_updates": true, "time": 1, "feature_gates": gates, "dynamic_configs": []object{},
		"layer_configs": []object{}, "cmab_configs": autotunes}
}

// plain writes a value without the types of Go.
func plain(t *testing.T, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	require.NoError(t, err)
	return string(data)
}

// Remembering an answer, or an error, never changes another one: each flag alone, then all of them in any order for the
// same user, give the answers of the vendor. MIGRATION_GRAPHS makes it longer, and MIGRATION_SEED changes the projects.
// The ones of LaunchDarkly are in its package.
func TestGraphs(t *testing.T) {
	setting := func(name string, usual int) int {
		if n, err := strconv.Atoi(os.Getenv(name)); err == nil {
			return n
		}
		return usual
	}
	graphs, first := setting("MIGRATION_GRAPHS", 400), setting("MIGRATION_SEED", 0)
	tests := map[string]struct {
		write func(g graph) object
		user  string // the attribute with the name of the user
	}{
		"configcat": {graph.configCat, "Identifier"}, "growthbook": {graph.growthBook, "id"}, "statsig": {graph.statsig, "userID"},
	}
	for vendor, tt := range tests {
		t.Run(vendor, func(t *testing.T) {
			v, err := vendors.Get(vendor)
			require.NoError(t, err)
			ref, err := prove.Get(vendor)
			require.NoError(t, err)
			kinds := map[string]int{}
			for i := range graphs {
				r := rand.New(rand.NewPCG(uint64(first+i), 50))
				g := graph{r: r, size: 2 + r.IntN(7), loops: i%2 == 0}
				raw, err := json.Marshal(tt.write(g))
				require.NoError(t, err)
				file, _, err := v.Import(raw)
				require.NoError(t, err)
				en, err := engine.New(file, v.Dialect())
				if err != nil {
					kinds["refused"]++
					continue
				}
				theirs, err := ref.New(raw)
				if err != nil {
					kinds["refused by the SDK"]++
					continue
				}
				without, flags := en.WithoutMemory(), slices.Sorted(maps.Keys(file.Flags))
				for n := range graphUsers {
					user := map[string]any{tt.user: fmt.Sprintf("u%d", n)}
					together := en.ForUser(user, fixed)
					for _, at := range append(r.Perm(len(flags)), r.Perm(len(flags))...) {
						flag := flags[at]
						at := fmt.Sprintf("project %d, %s, user %d\n%s", first+i, flag, n, raw)
						want := without.EvaluateAt(flag, user, fixed)
						require.Equal(t, want, en.EvaluateAt(flag, user, fixed), "alone, %s", at)
						got, _ := together(flag)
						require.Equal(t, want, got, "after others, %s", at)
						require.Equal(t, plain(t, theirs.Evaluate(flag, user)), plain(t, ref.Normalize(file, flag, got)), at)
						kinds[got.Reason]++
					}
				}
				theirs.Close()
			}
			t.Log(kinds)
			assert.Positive(t, kinds[engine.ReasonError])
			assert.Positive(t, kinds[engine.ReasonRule])
		})
	}
}
