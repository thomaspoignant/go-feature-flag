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
}

// RandomEnvironment implements prove.Reference.
func (Reference) RandomEnvironment(r *rand.Rand, count int) []byte {
	g := &generator{r: r}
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
	return []any{obj{"a": 1, "b": []any{true, nil}}, "text", nil, 12, []any{}}
}

func (g *generator) index(n int) int {
	if g.chance(80) {
		return pick(g, n, -1, n+3)
	}
	return g.r.IntN(n)
}

func (g *generator) flag(i int, key string) obj {
	v := g.variations()
	f := obj{
		"key": key, "version": 1 + g.r.IntN(50), "on": !g.chance(25), "variations": v, "salt": fmt.Sprintf("s%x", g.r.Uint32()),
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
			if i > 0 && !g.chance(25) {
				parent = g.flags[g.r.IntN(i)] // no cycle, most of the time
			}
			list = append(list, obj{"key": parent, "variation": g.r.IntN(2)})
		}
		if g.chance(20) {
			list = append(list, obj{"key": "missing", "variation": 0})
		}
		f["prerequisites"] = list
	}
	if g.chance(2) {
		f["targets"] = []any{
			obj{"values": g.keys("user"), "variation": g.index(len(v))}, obj{"values": g.keys("user"), "variation": g.index(len(v))},
		}
		if g.chance(2) {
			f["contextTargets"] = []any{
				obj{"contextKind": "org", "values": g.keys("org"), "variation": g.index(len(v))},
				obj{"contextKind": "user", "values": []any{}, "variation": g.index(len(v))},
				obj{"contextKind": "user", "values": g.keys("user"), "variation": g.index(len(v))},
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
	return f
}

func (g *generator) keys(kind string) []any {
	out := []any{}
	for range g.r.IntN(6) {
		out = append(out, fmt.Sprintf("%s-key-%d", kind, g.r.IntN(30)))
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
		if i == n-1 && !g.chance(6) {
			w = left
		}
		left -= w
		wv := obj{"variation": g.index(n), "weight": w}
		if g.chance(5) {
			wv["untracked"] = true
		}
		list = append(list, wv)
	}
	if g.chance(100) {
		list = []any{}
	}
	ro["variations"] = list
	if g.chance(3) {
		ro["contextKind"] = pick(g, "user", "org", "device")
	}
	if g.chance(3) {
		ro["bucketBy"] = pick(g, "email", "country", "age", "/address/city", "key", "anonymous", "missing")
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
	if g.chance(30) {
		n = 0
	}
	for range n {
		out = append(out, g.clause(segment))
	}
	return out
}

func (g *generator) clause(segment int) obj {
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
		some(18, 18.5, 0, -3, 1e10, "18", nil)
	case 5:
		c["op"] = pick(g, "before", "after")
		attribute("signup", "last", "/stats/last")
		some("2024-02-29T12:00:00Z", "2023-01-01T00:00:00.123-07:00", "2023-13-01T00:00:00Z", 1700000000000, "2023-01-01",
			"0001-01-01T00:00:00Z", "1970-01-01T0:00:00Z", "2016-12-31T23:59:60Z")
	case 6:
		c["op"] = pick(g, "semVerEqual", "semVerLessThan", "semVerGreaterThan")
		attribute("version", "/device/os")
		some("1.2.3", "2", "2.1", "1.0.0-alpha.1", "1.0.0-alpha.beta", "1.0.0+x", "01.0.0", "v1.0.0", 2, "1.0.0-rc.10", "1.0.0-rc.9")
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
		"key": key, "version": 1, "salt": fmt.Sprintf("g%x", g.r.Uint32()), "included": g.keys("user"), "excluded": g.keys("user"),
	}
	if g.chance(3) {
		s["includedContexts"] = []any{obj{"contextKind": pick(g, "org", "user"), "values": g.keys("org")}}
		s["excludedContexts"] = []any{obj{"contextKind": pick(g, "device", "user"), "values": g.keys("user")}}
	}
	if g.chance(12) {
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
	return s
}
