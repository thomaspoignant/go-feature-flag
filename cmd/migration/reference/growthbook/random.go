//nolint:goconst // names of the documents of the vendor, written here without the code that they check
package growthbook

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"math/rand/v2"
)

type object = map[string]any

// Values used by the conditions. The contexts use the same ones.
var ( //nolint:gochecknoglobals
	countries = []any{"FR", "US", "BE", "fr", "ſ", "s", "É", "é", "", "🙂", "！"}
	plans     = []any{"free", "pro", "enterprise", "Pro", 1.0, true, nil}
	numbers   = []any{0.0, 1.0, 18.0, 18.5, 21.0, 65.0, -3.0, 1e21, 0.1}
	versions  = []any{
		"1.2.3", "1.2.3-beta", "1.2.3-beta.2", "1.10.0", "v1.2.3", "1.2.3+build.5", "2", "1.2", "", "10.0.0", "123456.1",
		"1.a.3", 2.0, 1.25,
	}
	emails  = []any{"ann@example.com", "bob@test.org", "CARL@EXAMPLE.COM", "é@example.com", "line\nbreak"}
	regexes = []any{
		"@example\\.com$", "^ann", "[a-z]+@", "(?=x)", "(", "^é", "a.b", "", "/", "\\d+", "break$",
	}
	tags = []any{"a", "b", "A", "beta", 1.0, 2.0, nil, true, "", object{"k": "v", "a": 1.0}, []any{1.0},
		[]any{object{"k": "v", "a": 1.0}}}
	ids    = []any{"id", "id", "id", "", "deviceId", "deviceId", "company", "company"}
	kinds  = []any{"string", "number", "boolean", "array", "object", "null", "undefined", "other"}
	fields = []string{"country", "plan", "age", "version", "email", "tags", "nested.age", "nested.list.0", "tags.length",
		"items", "beta", "country", "plan", "age", "tags"}
	nastyIDs = []any{0.5, 1e21, 12345678901.0, 1e-7, -4.0, 0.0, "", true, nil, "🙂", "é"}
)

func pick[T any](r *rand.Rand, list []T) T { return list[r.IntN(len(list))] }

func chance(r *rand.Rand, percent int) bool { return r.IntN(100) < percent }

// some gives between low and high values.
func some(r *rand.Rand, list []any, low, high int) []any {
	out := make([]any, low+r.IntN(high-low+1))
	for i := range out {
		out[i] = pick(r, list)
	}
	return out
}

type generator struct {
	r      *rand.Rand
	groups []string
	flags  int
	// served are the values of each feature, used by the features depending on it.
	served      [][]any
	savedGroups object
}

// useful retries until some users match and others do not, as told by the SDK. A few conditions stay as they are.
func (g *generator) useful(depth int) any {
	var c any
	for range 8 {
		c = g.condition(depth)
		if chance(g.r, 5) || g.splits(c) {
			break
		}
	}
	return c
}

func (g *generator) splits(condition any) bool {
	raw, err := json.Marshal(object{"savedGroups": g.savedGroups, "features": object{
		"x": object{"defaultValue": false, "rules": []any{object{"condition": condition, "force": true}}},
	}})
	if err != nil {
		return false
	}
	e, err := Reference{}.New(raw)
	if err != nil {
		return false
	}
	defer e.Close()
	users, err := Reference{}.Contexts(raw)
	if err != nil {
		return false
	}
	const tries = 60
	matches := 0
	for range tries {
		if e.Evaluate("x", users(g.r)).Value == true {
			matches++
		}
	}
	return matches > 1 && matches < tries
}

// RandomEnvironment implements prove.Reference.
func (Reference) RandomEnvironment(r *rand.Rand, flags int) []byte {
	g := &generator{r: r, flags: flags}
	for i := range 6 {
		g.groups = append(g.groups, fmt.Sprintf("grp_%d", i))
	}
	doc := object{"status": 200, "dateUpdated": "2026-01-02T03:04:05.678Z"}
	if !chance(r, 10) {
		groups := object{}
		for i, id := range g.groups {
			if !chance(r, 10) {
				groups[id] = g.group(i)
			}
		}
		doc["savedGroups"], g.savedGroups = groups, groups
	}
	features := object{}
	g.served = make([][]any, flags+1)
	for i := range flags {
		features[key(i)] = g.feature(i)
	}
	doc["features"] = features
	if !chance(r, 20) {
		bandits := object{}
		for _, name := range banditNames[:3] {
			bandits[name] = g.bandit()
		}
		doc["contextualBandits"] = bandits
	}
	return shuffled(r, doc)
}

// shuffled writes a value with the keys of the objects in any order: it matters for the JS SDK.
func shuffled(r *rand.Rand, v any) []byte {
	var out []byte
	switch v := v.(type) {
	case object:
		keys := sortedKeys(v)
		r.Shuffle(len(keys), func(i, j int) { keys[i], keys[j] = keys[j], keys[i] })
		for _, k := range keys {
			out = append(append(append(append(out, ','), shuffled(r, k)...), ':'), shuffled(r, v[k])...)
		}
		return append(append([]byte("{"), bytes.TrimPrefix(out, []byte(","))...), '}')
	case []any:
		for _, x := range v {
			out = append(append(out, ','), shuffled(r, x)...)
		}
		return append(append([]byte("["), bytes.TrimPrefix(out, []byte(","))...), ']')
	}
	out, err := json.Marshal(v)
	if err != nil {
		panic(err) // the document only contains JSON values
	}
	return out
}

func key(i int) string { return fmt.Sprintf("feature-%d", i) }

var banditNames = []string{"bandit_a", "bandit_b", "bandit_c", "bandit_missing"} //nolint:gochecknoglobals

func (g *generator) value() any {
	switch g.r.IntN(12) {
	case 0:
		return nil
	case 1:
		return ""
	case 2:
		return 0
	case 3:
		return object{"size": g.r.IntN(3), "color": pick(g.r, []any{"red", "blue"})}
	case 4:
		return []any{g.r.IntN(3), "x"}
	case 5:
		return g.r.Float64() * 100
	case 6, 7:
		return pick(g.r, []any{"on", "off", "true", "1", "null", "a <b> & c", "text"})
	}
	return chance(g.r, 50)
}

func (g *generator) serve(flag int) any {
	v := g.value()
	g.served[flag] = append(g.served[flag], v)
	return v
}

func (g *generator) feature(i int) object {
	out := object{}
	if !chance(g.r, 5) {
		out["defaultValue"] = g.serve(i)
	}
	if chance(g.r, 5) {
		return out
	}
	rules := make([]any, 1+g.r.IntN(5))
	for j := range rules {
		// A rule for everybody hides the next ones.
		last := j == len(rules)-1 || chance(g.r, 4)
		rule := g.rule(i, fmt.Sprintf("fr_%d_%d", i, j), last)
		if chance(g.r, 5) {
			g.unusual(rule)
		}
		rules[j] = rule
	}
	out["rules"] = rules
	return out
}

func (g *generator) rule(flag int, id string, last bool) object {
	out := object{}
	if !chance(g.r, 10) {
		out["id"] = id
	}
	if chance(g.r, 25) && (flag > 0 || chance(g.r, 5)) {
		list := make([]any, 1+g.r.IntN(2))
		for i := range list {
			list[i] = g.parent(flag)
		}
		out["parentConditions"] = list
		if chance(g.r, 30) {
			return out // only a gate
		}
	}
	if !last || chance(g.r, 65) {
		out["condition"] = g.useful(2)
	}
	if chance(g.r, 15) {
		out["filters"] = g.filters()
	}
	if chance(g.r, 3) {
		return out
	}
	if chance(g.r, 45) {
		out["force"] = g.serve(flag)
		switch g.r.IntN(5) {
		case 0, 1:
			out["coverage"] = g.coverage()
		case 2:
			out["range"] = g.span()
		}
		g.hashing(out)
		if chance(g.r, 5) {
			out["variations"] = []any{g.value(), g.value()}
		}
		return out
	}
	g.experiment(out, flag, id)
	return out
}

// unusual adds what GrowthBook does not write itself. The SDKs read some of it in their own way.
func (g *generator) unusual(rule object) {
	malformed := []any{object{"$not": object{"id": object{"$all": "x"}}}, object{"$not": object{"id": object{"$type": 4}}},
		object{"$or": 4}, object{"country": object{"$elemMatch": 4}}}
	switch g.r.IntN(14) {
	case 0:
		rule["coverage"] = nil
	case 1:
		rule["ranges"] = []any{}
	case 2:
		rule["filters"], rule["namespace"] = []any{}, []any{"ns-1", 0, 0.5}
	case 3:
		rule["filters"] = []any{object{"hashVersion": 2, "ranges": []any{[]any{0, 0.6}}}}
	case 4:
		rule["filters"] = []any{object{"seed": "s", "hashVersion": 2, "ranges": pick(g.r, []any{nil, []any{}})}}
	case 5:
		rule["weights"] = []any{0.9, -0.4, 0.5}
	case 6, 7:
		rule["condition"] = pick(g.r, malformed)
	case 8:
		rule["parentConditions"] = []any{
			object{"id": key(0), "condition": object{"$not": object{"value": object{"$all": 4}}}},
		}
	case 9:
		rule["tracks"], rule["later"] = []any{}, object{"b": 1, "a": 2}
	case 10:
		rule["Condition"] = object{"country": "FR"}
	case 11:
		rule["meta"] = []any{object{"key": "only"}}
	case 12:
		rule["hashVersion"] = nil
	case 13:
		rule["namespace"] = nil
	}
}

func (g *generator) coverage() float64 {
	if chance(g.r, 25) {
		return pick(g.r, []float64{0, 1, 0.5, 1.5, -0.5, 0.001})
	}
	return math.Round(g.r.Float64()*1000) / 1000
}

func (g *generator) span() []any {
	a, b := math.Round(g.r.Float64()*100)/100, math.Round(g.r.Float64()*10000)/10000
	if a > b && !chance(g.r, 5) {
		a, b = b, a
	}
	if chance(g.r, 20) {
		a = 0
	}
	if chance(g.r, 20) {
		b = 1
	}
	return []any{a, b}
}

func (g *generator) hashing(out object) {
	if chance(g.r, 50) {
		out["hashAttribute"] = pick(g.r, ids)
	}
	if chance(g.r, 70) {
		out["hashVersion"] = pick(g.r, []int{0, 1, 2, 2, 2, 1})
	}
	if chance(g.r, 2) {
		out["hashVersion"] = pick(g.r, []int{3, -1})
	}
	if chance(g.r, 40) {
		out["seed"] = pick(g.r, []any{"seed-1", "seed-2", "é🙂", ""})
	}
	if chance(g.r, 10) {
		out["fallbackAttribute"] = "deviceId"
		out["disableStickyBucketing"] = chance(g.r, 50)
		// A minimum above the version makes the sticky buckets depend on the number of evaluations.
		version := g.r.IntN(3)
		out["bucketVersion"], out["minBucketVersion"] = version, g.r.IntN(version+1)
	}
}

func (g *generator) experiment(out object, flag int, id string) {
	count := 2 + g.r.IntN(3)
	if chance(g.r, 3) {
		count = g.r.IntN(2)
	}
	variations := make([]any, count)
	for i := range variations {
		variations[i] = g.serve(flag)
	}
	field := "variations"
	if chance(g.r, 25) {
		field = "contextualVariations"
		out["contextualBanditRef"] = pick(g.r, banditNames)
		if chance(g.r, 5) {
			out["variations"] = []any{true, false}
		}
	}
	out[field] = variations
	g.hashing(out)
	if chance(g.r, 60) {
		out["key"] = "exp-" + id
	}
	if chance(g.r, 30) {
		out["name"], out["phase"] = "Experiment "+id, "1"
	}
	if chance(g.r, 40) {
		out["coverage"] = g.coverage()
	}
	if chance(g.r, 60) {
		out["weights"] = g.weights(count)
	}
	if chance(g.r, 20) {
		// Usually as many ranges as variations.
		ranges := make([]any, max(0, count+pick(g.r, []int{0, 0, 0, 0, 1, -1})))
		start := 0.0
		for i := range ranges {
			end := math.Round((start+(1-start)*g.r.Float64())*10000) / 10000
			ranges[i] = []any{start, end}
			start = end
			if chance(g.r, 10) {
				ranges[i] = g.span()
			}
		}
		out["ranges"] = ranges
	}
	if chance(g.r, 20) {
		out["namespace"] = append([]any{pick(g.r, []any{"ns-1", "ns-2"})}, g.span()...)
	}
	if chance(g.r, 40) {
		meta := make([]any, max(0, count+pick(g.r, []int{0, 0, 0, 0, 1, -1})))
		for i := range meta {
			m := object{}
			if !chance(g.r, 20) {
				m["key"] = pick(g.r, []any{fmt.Sprint(i), "control", "treatment", ""})
			}
			if chance(g.r, 50) {
				m["name"] = fmt.Sprintf("Variation %d", i)
			}
			if chance(g.r, 15) {
				m["passthrough"] = true
			}
			meta[i] = m
		}
		out["meta"] = meta
	}
}

func (g *generator) weights(count int) []any {
	out := make([]any, count)
	left := 1.0
	for i := range out {
		w := math.Round(left*g.r.Float64()*1000) / 1000
		if i == count-1 {
			w = left
		}
		out[i] = w
		left -= w
	}
	if chance(g.r, 15) && count > 0 {
		out[0] = pick(g.r, []float64{0.3, -0.2, 2, 0.5, 0.005})
	}
	if chance(g.r, 5) {
		out = append(out, 0.0) //nolint:makezero // one weight too many, on purpose
	}
	return out
}

func (g *generator) filters() []any {
	out := make([]any, g.r.IntN(3))
	for i := range out {
		f := object{"seed": pick(g.r, []any{"filter-1", "filter-2", ""})}
		ranges := make([]any, 1+g.r.IntN(2))
		for j := range ranges {
			ranges[j] = pick(g.r, [][]any{g.span(), {0, 0.6}, {0.3, 1}})
		}
		f["ranges"] = ranges
		if chance(g.r, 50) {
			f["attribute"] = pick(g.r, ids)
		}
		if chance(g.r, 60) {
			f["hashVersion"] = pick(g.r, []int{0, 1, 2, 2, 2})
		}
		if chance(g.r, 1) {
			f["hashVersion"] = 5
		}
		out[i] = f
	}
	return out
}

func (g *generator) parent(flag int) object {
	// Usually a feature defined before, sometimes any: it can be itself, or make a cycle.
	id := g.r.IntN(max(flag, 1))
	if chance(g.r, 5) {
		id = g.r.IntN(g.flags + 1)
	}
	out := object{"id": key(id)}
	if chance(g.r, 50) {
		out["gate"] = chance(g.r, 80)
	}
	value := func() any {
		if values := g.served[id]; len(values) > 0 {
			return pick(g.r, values)
		}
		return g.value()
	}
	switch g.r.IntN(11) {
	case 0:
	case 1:
		out["condition"] = nil
	case 2:
		out["condition"] = object{"value": object{"$exists": true}}
	case 3, 4, 5:
		out["condition"] = object{"value": value()}
	case 6:
		out["condition"] = object{"value": object{"$ne": value()}}
	case 7:
		out["condition"] = object{"$or": []any{object{"value.color": "red"}, object{"value": value()}}}
	case 8, 9:
		out["condition"] = object{"value": object{"$in": []any{value(), value(), value()}}}
	case 10:
		out["condition"] = g.odd()
	}
	return out
}

func (g *generator) group(i int) any {
	switch g.r.IntN(12) {
	case 0:
		return object{"type": "remote", "attributeKey": "id"}
	case 1:
		return pick(g.r, []any{object{"type": "future", "x": 1}, object{}, 5, nil, "text", object{"type": 4}})
	case 2:
		return pick(g.r, []any{
			object{"type": "list", "values": 4, "attributeKey": "id"},
			object{"type": "list", "values": some(g.r, countries, 1, 5)},
			object{"type": "condition", "condition": 4}, object{"type": "condition"},
			object{"type": "list", "attributeKey": "", "values": some(g.r, countries, 1, 5)},
		})
	case 3, 4, 5:
		return some(g.r, append(append([]any{}, countries...), plans...), 0, 6)
	case 6, 7, 8:
		return object{"type": "condition", "condition": g.condition(1 + i%2)}
	}
	return object{
		"type": "list", "attributeKey": pick(g.r, []any{"country", "tags", "plan", "nested.age"}),
		"values": some(g.r, append(append(append([]any{}, countries...), tags...), numbers...), 0, 8),
	}
}

func (g *generator) bandit() any {
	if chance(g.r, 8) {
		return pick(g.r, []any{nil, false, 0, "", "x", true, []any{}, object{}, object{"contexts": 4}})
	}
	contexts := make([]any, 1+g.r.IntN(4))
	for i := range contexts {
		count := 2 + g.r.IntN(3)
		c := object{"leafId": i, "weights": g.weights(count)}
		if !chance(g.r, 10) {
			c["condition"] = g.useful(1)
		}
		if chance(g.r, 3) {
			c["condition"] = object{"$not": object{"id": object{"$all": "x"}}}
		}
		switch g.r.IntN(25) {
		case 0:
			delete(c, "leafId")
		case 1:
			c["weights"] = []any{0.5, "x"}
		case 2:
			c["leafId"] = "x"
		}
		contexts[i] = c
		if chance(g.r, 3) {
			contexts[i] = pick(g.r, []any{nil, 4, "x"})
		}
	}
	return object{"banditVersion": g.r.IntN(5), "contexts": contexts}
}

// condition gives a condition on several attributes. depth limits the nested ones.
func (g *generator) condition(depth int) any {
	if chance(g.r, 3) {
		return g.odd()
	}
	out := object{}
	if depth > 0 && chance(g.r, 45) {
		op := pick(g.r, []string{"$and", "$or", "$or", "$nor", "$not"})
		if op == "$not" {
			out[op] = g.condition(depth - 1)
		} else {
			list := make([]any, 1+g.r.IntN(3))
			if chance(g.r, 10) {
				list = nil
			}
			for i := range list {
				list[i] = g.condition(depth - 1)
			}
			if list == nil {
				list = []any{}
			}
			out[op] = list
		}
	}
	if chance(g.r, 15) {
		reference := object{"id": pick(g.r, append([]string{"grp_missing"}, g.groups...))}
		if chance(g.r, 20) {
			reference["attributeKey"] = pick(g.r, []any{"country", "plan", "id", "", 4})
		}
		out["$savedGroup"] = reference
	}
	for range 1 + g.r.IntN(2) {
		if len(out) > 1 {
			break
		}
		field := pick(g.r, fields)
		if chance(g.r, 3) {
			field = pick(g.r, []string{"missing", ""})
		}
		out[field] = g.test(field, depth)
	}
	return out
}

// odd gives what an editor of the raw JSON could write.
func (g *generator) odd() any {
	return pick(g.r, []any{
		object{"$not": nil}, object{"$and": 4}, object{"$or": []any{4, object{"plan": "pro"}}}, 4, "x", object{}, nil,
		object{"plan": object{"$regex": 4}}, object{"country": object{"$type": 4}}, object{"$savedGroup": 4},
		object{"$nor": []any{object{"country": "FR"}, object{"$not": 4}}},
		object{"$not": object{"country": "FR", "plan": object{"$all": 4}}},
		object{"$and": []any{object{"country": "FR"}, object{"$not": nil}}}, object{"$savedGroups": []any{"grp_1"}},
		object{"plan": object{"$and": []any{}}}, object{"$foo": 4}, object{"plan": object{}},
		object{"$not": object{"$and": []any{object{"country": object{"$ne": "FR"}}, object{"$not": nil}}}},
	})
}

func (g *generator) test(field string, depth int) any {
	values := pool(field)
	if chance(g.r, 20) {
		return pick(g.r, append([]any{[]any{"a", "b"}, object{"k": "v", "a": 1.0}}, values...))
	}
	out := object{}
	for range 1 + g.r.IntN(5)/4 {
		op, arg := g.operator(field, values, depth)
		out[op] = arg
	}
	return out
}

//nolint:funlen // a flat list of operators
func (g *generator) operator(field string, values []any, depth int) (string, any) {
	r := g.r
	if chance(r, 2) {
		return pick(r, []string{"$foo", "$or", "$in", "$nini", "$savedGroup"}), pick(r, []any{nil, 4, "x"})
	}
	if chance(r, 12) && depth > 0 {
		return "$not", g.test(field, depth-1)
	}
	if chance(r, 10) {
		return pick(r, []string{"$inGroup", "$notInGroup"}), pick(r, append([]string{"grp_missing"}, g.groups...))
	}
	switch field {
	case "version":
		if !chance(r, 20) {
			return pick(r, []string{"$veq", "$vne", "$vgt", "$vgte", "$vlt", "$vlte"}), pick(r, versions)
		}
	case "email":
		if chance(r, 70) {
			return pick(r, []string{"$regex", "$regexi"}), pick(r, regexes)
		}
	case "tags", "items":
		switch r.IntN(6) {
		case 0:
			return "$size", pick(r, []any{
				0, 1, 2, "x", object{"$gt": 1}, object{"$lt": 3, "$ne": 1}, object{}, object{"$not": 2},
			})
		case 1, 2:
			return pick(r, []string{"$all", "$alli"}), g.elements(values)
		case 3, 4:
			return "$elemMatch", g.element(values, depth)
		}
	}
	switch r.IntN(12) {
	case 0:
		return "$exists", pick(r, []any{true, false, 0, 1, "", "x", nil, []any{}})
	case 1:
		return "$type", pick(r, kinds)
	case 2, 3, 4, 5:
		return pick(r, []string{"$in", "$nin", "$ini", "$nini"}), some(r, values, 0, 5)
	case 6, 7, 8:
		if n, ok := values[0].(float64); ok && !chance(r, 10) {
			return pick(r, []string{"$lt", "$lte", "$gt", "$gte"}), n + 18
		}
		return pick(r, []string{"$lt", "$lte", "$gt", "$gte"}), pick(r, values)
	}
	return pick(r, []string{"$eq", "$ne"}), pick(r, append([]any{[]any{1}, object{}}, values...))
}

func (g *generator) elements(values []any) []any {
	out := some(g.r, values, 0, 3)
	if chance(g.r, 30) {
		out = append(out, pick(g.r, []any{
			object{"$in": some(g.r, values, 1, 3)}, object{"$gt": 1}, object{}, object{"$foo": 1}, object{"$not": "a"},
			object{"$regexi": "^B"},
		}))
	}
	return out
}

func (g *generator) element(values []any, depth int) any {
	if depth > 0 && chance(g.r, 50) {
		return pick(g.r, []any{
			object{"name": pick(g.r, tags)}, object{"count": object{"$gt": 2}, "name": object{"$in": []any{"a", "b"}}},
			object{"$or": []any{object{"name": "a"}, object{"count": 1}}}, object{"$not": object{"name": "a"}},
			object{"$and": []any{object{"$not": object{"name": "a"}}}}, object{"list.0": object{"$gte": 1}},
			object{"$nor": []any{object{"name": "a"}}, "count": object{"$exists": true}}, object{"length": 1},
			object{"$and": []any{object{"count": object{"$gt": 1}}, object{"count": object{"$gt": 0}}}},
			object{"$savedGroup": object{"id": pick(g.r, g.groups), "attributeKey": "name"}},
			object{"name": "a", "$not": nil},
		})
	}
	return pick(g.r, []any{
		object{"$eq": pick(g.r, values)}, object{"$in": some(g.r, values, 1, 3)}, object{"$gt": 0, "$lt": 2}, object{},
		object{"$not": object{"$in": some(g.r, values, 1, 2)}}, object{"$not": object{"name": "a", "count": 2}},
		object{"$regex": "^b"}, object{"$type": "string"}, 4, object{"$in": 4}, object{"$foo": 1},
		object{"$in": 4, "$nin": []any{"a"}},
	})
}

func pool(field string) []any {
	switch field {
	case "country":
		return countries
	case "age", "nested.age", "tags.length":
		return numbers
	case "version":
		return versions
	case "email":
		return emails
	case "tags", "items", "nested.list.0":
		return tags
	case "beta":
		return []any{true, false}
	}
	return plans
}
