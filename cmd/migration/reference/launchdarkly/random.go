//nolint:goconst,prealloc // generated documents: names read best in place, and null is not an empty list
package launchdarkly

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
)

type obj = map[string]any

type generator struct {
	r        *rand.Rand
	flags    []string
	segments []string
	// odd adds what is invalid, contradictory or impossible to reach. Real projects have little of it, but the
	// evaluators must agree on it too.
	odd bool
}

// RandomEnvironment implements prove.Reference. One environment out of three is odd.
func (Reference) RandomEnvironment(r *rand.Rand, count int) []byte {
	g := &generator{r: r, odd: r.IntN(3) == 0}
	for i := range count {
		g.flags = append(g.flags, fmt.Sprintf("flag-%d", i))
	}
	for i := range 1 + count/3 {
		g.segments = append(g.segments, fmt.Sprintf("segment-%d", i))
	}
	flags, segments := obj{}, obj{}
	for i, k := range g.flags {
		flags[k] = g.flag(i, k)
	}
	for i, k := range g.segments {
		segments[k] = g.segment(i, k)
	}
	data, err := json.Marshal(obj{"flags": flags, "segments": segments})
	if err != nil {
		return []byte(`{"flags":{}}`)
	}
	return data
}

func pick[T any](g *generator, list ...T) T { return list[g.r.IntN(len(list))] }

func (g *generator) chance(oneIn int) bool { return g.r.IntN(oneIn) == 0 }

// rarely is chance, in odd environments only.
func (g *generator) rarely(oneIn int) bool { return g.odd && g.chance(oneIn) }

func (g *generator) variations() []any {
	switch g.r.IntN(5) {
	case 0:
		return []any{true, false}
	case 1:
		return []any{false, true}
	case 2:
		return []any{"red", "green", "a value with spaces", "red"}
	case 3:
		return []any{1, 2.5, -3, 1e21}
	}
	if g.rarely(3) {
		return []any{json.RawMessage("3e19"), obj{"big": json.RawMessage("-1.5e20")}, true}
	}
	return []any{obj{"a": 1, "b": []any{true, nil}}, "text", nil, 12, []any{}}
}

func (g *generator) index(n int) int {
	if g.rarely(80) {
		return pick(g, n, -1, n+3)
	}
	return g.r.IntN(n)
}

func (g *generator) flag(i int, key string) obj {
	v := g.variations()
	f := obj{
		"key": key, "version": 1 + g.r.IntN(50), "on": !g.chance(25), "variations": v,
		"salt":        fmt.Sprintf("s%x", g.r.Uint32()),
		"fallthrough": g.serve(len(v)), "trackEvents": g.chance(3), "trackEventsFallthrough": g.chance(4),
		"clientSideAvailability": obj{"usingMobileKey": g.chance(2), "usingEnvironmentId": g.chance(2)},
	}
	if !g.chance(8) {
		f["offVariation"] = g.index(len(v))
	}
	if g.chance(6) {
		var list []any
		for range 1 + g.r.IntN(2) {
			parent := pick(g, g.flags...)
			if i > 0 && !g.rarely(25) {
				parent = g.flags[g.r.IntN(i)] // no cycle, most of the time
			}
			if i > 0 || g.odd {
				list = append(list, obj{"key": parent, "variation": g.r.IntN(2)})
			}
		}
		if g.rarely(20) {
			list = append(list, obj{"key": "missing", "variation": 0})
		}
		f["prerequisites"] = list
	}
	if g.chance(2) {
		first := g.index(len(v))
		second := (first + 1) % len(v)
		if g.odd {
			second = g.index(len(v))
		}
		f["targets"] = []any{
			obj{"values": g.keys("user"), "variation": first}, obj{"values": g.keys("user"), "variation": second},
		}
		if !g.odd && g.chance(2) {
			// An empty list for users stands for the one of "targets" with the same variation.
			f["contextTargets"] = []any{
				obj{"contextKind": "org", "values": g.keys("org"), "variation": g.index(len(v))},
				obj{"contextKind": "user", "values": []any{}, "variation": second},
				obj{"contextKind": "user", "values": []any{}, "variation": first},
			}
		}
		if g.rarely(2) {
			f["contextTargets"] = []any{
				obj{"contextKind": "org", "values": g.keys("org"), "variation": g.index(len(v))},
				obj{"contextKind": "user", "values": []any{}, "variation": g.index(len(v))},
				obj{"contextKind": "user", "values": g.keys("user"), "variation": g.index(len(v))},
				obj{"contextKind": "device", "values": g.keys("device"), "variation": g.index(len(v))},
				obj{"contextKind": "user", "values": []any{}, "variation": g.index(len(v))},
			}
		}
	}
	var rules []any
	for n := range g.r.IntN(5) {
		rule := g.serve(len(v))
		rule["id"], rule["clauses"], rule["trackEvents"] = fmt.Sprintf("rule-%d", n), g.clauses(-1), g.chance(3)
		rules = append(rules, rule)
	}
	f["rules"] = rules
	if g.rarely(12) {
		f["On"], f["Rules"], f["offvariation"] = false, []any{}, 0 // only the exact names count
	}
	if g.rarely(12) {
		f["key"] = pick(g, g.flags...) // the key used to place users
	}
	if g.rarely(20) {
		delete(f, "key")
	}
	return f
}

func (g *generator) keys(kind string) []any {
	out := []any{}
	keys := 200 // few keys in common between two lists
	if g.odd {
		keys = 30
	}
	count := g.r.IntN(6)
	if !g.odd {
		count = max(count, 1)
	}
	for range count {
		out = append(out, fmt.Sprintf("%s-key-%d", kind, g.r.IntN(keys)))
	}
	return out
}

func (g *generator) serve(n int) obj {
	if g.chance(2) {
		return obj{"variation": g.index(n)}
	}
	ro := obj{}
	var list []any
	left := 100000
	for i := range n {
		w := g.r.IntN(left + 1)
		if !g.odd {
			w = left/3 + g.r.IntN(left/3+1) // no bucket too small to be reached
		}
		if i == n-1 && !g.rarely(6) {
			w = left
		}
		left -= w
		wv := obj{"variation": g.index(n), "weight": w}
		if g.chance(5) {
			wv["untracked"] = true
		}
		list = append(list, wv)
	}
	if g.rarely(100) {
		list = []any{}
	}
	ro["variations"] = list
	if g.chance(3) {
		ro["contextKind"] = pick(g, "user", "org", "device")
	}
	if g.chance(3) {
		ro["bucketBy"] = pick(g, "email", "country", "age", "/address/city", "key")
		if g.rarely(3) {
			ro["bucketBy"] = pick(g, "anonymous", "missing")
		}
	}
	if g.chance(3) {
		ro["kind"] = pick(g, "experiment", "rollout")
	}
	if g.chance(4) {
		ro["seed"] = pick(g, 0, 61, -5, g.r.IntN(1e9))
	}
	return obj{"rollout": ro}
}

func (g *generator) clauses(segment int) []any {
	out := []any{}
	n := 1 + g.r.IntN(3)
	if g.rarely(30) {
		n = 0
	}
	used := map[any]bool{}
	for range n {
		c := g.clause(segment)
		if !g.odd {
			// Two conditions on the same attribute contradict each other most of the time.
			if used[c["attribute"]] {
				continue
			}
			used[c["attribute"]] = true
		}
		out = append(out, c)
	}
	return out
}

// clause gives a condition. Outside odd environments, it is one that some user can match.
func (g *generator) clause(segment int) obj {
	if g.odd {
		return g.oddClause(segment)
	}
	c := obj{"negate": g.chance(6), "op": "in"}
	if g.chance(2) {
		c["contextKind"] = pick(g, "user", "user", "org", "device")
	}
	is := func(op string, attributes []string, values ...any) {
		c["op"], c["attribute"] = op, pick(g, attributes...)
		list := []any{pick(g, values...)}
		for range g.r.IntN(3) {
			list = append(list, pick(g, values...))
		}
		c["values"] = list
	}
	text, dates := []string{"email", "name", "country"}, []any{"2024-02-29T12:00:00Z", 1700000000000}
	numbers, versions := []any{18, 18.5, 0, -3}, []any{"1.2.3", "2", "2.1", "1.0.0-alpha.1", "1.0.0+x", "1.0.0-rc.10"}
	switch g.r.IntN(9) {
	case 0:
		is("in", []string{"country", "plan", "/address/city", "/a~1b/c~0d"}, "FR", "US", "pro", "Paris", 42, true)
	case 1:
		is(pick(g, "startsWith", "endsWith", "contains"), text, "a", "@corp.com", "é", "admin")
	case 2:
		is("matches", text, `^admin.*`, `@corp\.com$`, `\d+`, `(red|green)`, `[a-z]+`)
	case 3:
		is(pick(g, "lessThan", "lessThanOrEqual", "greaterThan", "greaterThanOrEqual"),
			[]string{"age", "score", "/stats/score"}, numbers...)
	case 4:
		is(pick(g, "before", "after"), []string{"signup", "last", "/stats/last"}, dates...)
	case 5:
		is(pick(g, "semVerEqual", "semVerLessThan", "semVerGreaterThan"), []string{"version", "/device/os"}, versions...)
	case 6:
		is("in", []string{"kind"}, "org", "device")
	case 7:
		is("in", []string{"groups", "roles", "/profile/roles"}, "admin", "dev", 3)
	default:
		if segment == 0 {
			is("in", []string{"country"}, "FR", "US")
			break
		}
		segments := g.segments
		if segment > 0 {
			segments = segments[:segment] // no cycle
		}
		is("segmentMatch", []string{""}, pick(g, segments...))
	}
	return c
}

// oddClause mixes types, operators and values without looking at the result.
func (g *generator) oddClause(segment int) obj { //nolint:funlen // a list of cases
	c := obj{"negate": g.chance(5)}
	if g.chance(2) {
		c["contextKind"] = pick(g, "user", "user", "org", "device")
	}
	attribute := func(names ...string) {
		c["attribute"] = pick(g, names...)
	}
	some := func(values ...any) {
		list := []any{}
		for range 1 + g.r.IntN(3) {
			list = append(list, pick(g, values...))
		}
		if g.chance(60) {
			list = []any{}
		}
		c["values"] = list
	}
	switch g.r.IntN(10) {
	case 0, 1:
		c["op"] = "in"
		attribute("country", "email", "plan", "age", "vip", "key", "name", "anonymous", "/address/city", "/a~1b/c~0d")
		some("FR", "US", "", "pro", 42, 42.5, true, false, "Paris", nil, []any{1}, "42")
		if g.chance(4) {
			c["values"] = []any{"FR", "US", "DE", "ES", "IT", "UK", "BE", "NL", "PT", 7, true}
		}
	case 2:
		c["op"] = pick(g, "startsWith", "endsWith", "contains")
		attribute("email", "name", "country", "key")
		some("a", "@corp.com", "é", "", "admin", "user", 3)
	case 3:
		c["op"] = "matches"
		attribute("email", "name", "key")
		some(`^admin.*`, `@corp\.com$`, `\d+`, `(red|green)`, `[a-z]+`, `[`, `(?i)abc`, 5)
	case 4:
		c["op"] = pick(g, "lessThan", "lessThanOrEqual", "greaterThan", "greaterThanOrEqual")
		attribute("age", "score", "/stats/score")
		some(18, 18.5, 0, -3, 1e10, "18", nil, json.RawMessage("3e19"))
	case 5:
		c["op"] = pick(g, "before", "after")
		attribute("signup", "last", "/stats/last")
		some("2024-02-29T12:00:00Z", "2023-01-01T00:00:00.123-07:00", "2023-13-01T00:00:00Z", 1700000000000, "2023-01-01",
			"0001-01-01T00:00:00Z", "1970-01-01T0:00:00Z", "2016-12-31T23:59:60Z")
	case 6:
		c["op"] = pick(g, "semVerEqual", "semVerLessThan", "semVerGreaterThan")
		attribute("version", "/device/os")
		some("1.2.3", "2", "2.1", "1.0.0-alpha.1", "1.0.0-alpha.beta", "1.0.0+x", "01.0.0", "v1.0.0", 2,
			"1.0.0-rc.10", "1.0.0-rc.9")
	case 7:
		c["op"], c["attribute"] = "in", "kind"
		some("user", "org", "device", "multi")
	case 8:
		c["op"], c["attribute"] = "segmentMatch", pick(g, "", "segmentMatch")
		var list []any
		for range 1 + g.r.IntN(2) {
			if segment < 0 || g.chance(40) {
				list = append(list, pick(g, g.segments...))
			} else if segment > 0 {
				list = append(list, g.segments[g.r.IntN(segment)])
			}
		}
		c["values"] = append(list, pick[any](g, "missing", 3))
	default:
		c["op"] = "in"
		attribute("groups", "roles", "/profile/roles")
		some("admin", "dev", 3)
		if g.chance(10) {
			c["op"] = "unknownOperator"
		}
		if g.chance(15) {
			attribute("", "/", "//a", "/a~2", "/missing/x")
		}
	}
	return c
}

func (g *generator) segment(i int, key string) obj {
	s := obj{
		"key": key, "version": 1, "salt": fmt.Sprintf("g%x", g.r.Uint32()),
		"included": g.keys("user"), "excluded": g.keys("user"),
	}
	if g.chance(3) {
		s["includedContexts"] = []any{obj{"contextKind": pick(g, "org", "user"), "values": g.keys("org")}}
		s["excludedContexts"] = []any{obj{"contextKind": pick(g, "device", "user"), "values": g.keys("user")}}
	}
	if g.rarely(12) {
		s["unbounded"] = true
		if !g.chance(3) {
			s["generation"] = 2
			s["unboundedContextKind"] = pick(g, "", "user", "org")
		}
	}
	var rules []any
	for n := range g.r.IntN(4) {
		rule := obj{"id": fmt.Sprintf("seg-rule-%d", n), "clauses": g.clauses(i)}
		if g.chance(3) {
			rule["weight"] = g.r.IntN(100001)
			if g.chance(2) {
				rule["bucketBy"] = pick(g, "email", "/address/city", "country", "age")
			}
			if g.chance(2) {
				rule["rolloutContextKind"] = pick(g, "user", "org", "device")
			}
		}
		rules = append(rules, rule)
	}
	s["rules"] = rules
	if g.rarely(4) {
		s["key"] = pick(g, g.segments...)
	}
	return s
}
