//nolint:goconst,prealloc // generated documents: names read best in place, and null is not an empty list
package statsig

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
)

type obj = map[string]any

type generator struct {
	r *rand.Rand
	// gates and configs that can be referenced without a cycle.
	gates, configs []string
	lists          []string
	// tables is true for the few environments using the IP and user agent tables, which are slow to load.
	tables bool
	// app is the target app of the document.
	app   string
	rules int
}

// RandomEnvironment implements prove.Reference. The same names are used by gates, configs and layers.
func (Reference) RandomEnvironment(r *rand.Rand, count int) []byte {
	g := &generator{r: r, tables: r.IntN(12) == 0}
	doc := g.document(count)
	g.loose(doc, pick(g, 0, 0, 200, 30), false)
	g.shapes(doc)
	return document(doc)
}

// shapes gives a few conditions one value where the operator needs a list, or a list where it needs one value, and lets
// some trained autotunes explore. It comes last, so that the rest of the document of a seed does not change.
func (g *generator) shapes(doc obj) {
	for _, group := range []string{"feature_gates", "dynamic_configs", "layer_configs"} {
		specs, _ := doc[group].([]any)
		for _, s := range specs {
			spec, _ := s.(obj)
			rules, _ := spec["rules"].([]any)
			for _, r := range rules {
				rule, _ := r.(obj)
				conditions, _ := rule["conditions"].([]any)
				for _, c := range conditions {
					if condition, ok := c.(obj); ok && g.chance(40) {
						g.shape(condition)
					}
				}
			}
		}
	}
	autotunes, _ := doc["cmab_configs"].(obj)
	for _, name := range slices.Sorted(maps.Keys(autotunes)) {
		if a, ok := autotunes[name].(obj); ok && a["config"] != nil && g.chance(3) {
			a["sampleRate"] = pick(g, 0.1, 0.5, 1)
		}
	}
}

func (g *generator) shape(c obj) {
	switch v := c["targetValue"].(type) {
	case []any:
		if len(v) > 0 {
			c["targetValue"] = v[g.r.IntN(len(v))]
		}
	default:
		// The SDK does not start with a list of buckets that has something else than numbers.
		kind, _ := c["type"].(string)
		if !strings.HasSuffix(kind, "gate") && kind != "user_bucket" && c["operator"] != "in_segment_list" {
			c["targetValue"] = []any{v}
		}
	}
}

// MalformedEnvironment has fields with a wrong type. The Go SDK refuses the whole document, others accept it.
func (Reference) MalformedEnvironment(r *rand.Rand, count int) []byte {
	g := &generator{r: r, tables: r.IntN(12) == 0}
	doc := g.document(count)
	g.loose(doc, pick(g, 200, 50), true)
	return document(doc)
}

// UsualEnvironment only has what the console of Statsig writes.
func (Reference) UsualEnvironment(r *rand.Rand, count int) []byte {
	g := &generator{r: r, tables: r.IntN(12) == 0}
	return document(g.document(count))
}

func (g *generator) document(count int) obj {
	g.app = pick(g, "app-1", "app-2", "")
	lists := obj{}
	for i := range 3 {
		name := fmt.Sprintf("list-%d", i)
		g.lists = append(g.lists, name)
		ids := []string{}
		for n := range g.r.IntN(25) {
			ids = append(ids, hashID(fmt.Sprintf("user-%d", (n*7+i)%40)))
		}
		lists[name] = ids
	}
	gates, configs, layers, autotunes, layerMap := []any{}, []any{}, []any{}, obj{}, obj{}
	for i := range count {
		name := fmt.Sprintf("item-%d", i/3)
		switch {
		case i%9 == 8:
			autotunes[name+"-auto"] = g.autotune()
		case i%3 == 0:
			if g.chance(5) {
				name = "segment:" + name
			}
			gates = append(gates, g.spec(name, "gate"))
			g.gates = append(g.gates, name)
		case i%3 == 1:
			configs = append(configs, g.spec(name, "config"))
			g.configs = append(g.configs, name)
		default:
			layers = append(layers, g.spec(name, "layer"))
			layerMap[name] = g.configs[max(0, len(g.configs)-1):]
		}
	}
	if g.chance(25) && len(gates) > 0 {
		gates = append(gates, g.spec(g.gates[0], "gate")) // a second definition of the same gate
	}
	return obj{
		"has_updates": true, "time": 1700000000000 + g.r.Int64N(1e9), "feature_gates": gates, "dynamic_configs": configs,
		"layer_configs": layers, "layers": layerMap, "app_id": g.app,
		"id_lists": obj{"list-0": true}, "id_list_contents": lists, "cmab_configs": autotunes,
		"sdk_configs": obj{"sampling_mode": "none"}, "diagnostics": obj{"dcs": 0}, "hashed_sdk_key_used": "123",
	}
}

func document(doc obj) []byte {
	data, err := json.Marshal(doc)
	if err != nil {
		return []byte(`{"has_updates":true}`)
	}
	return data
}

func hashID(id string) string {
	sum := sha256.Sum256([]byte(id))
	return base64.StdEncoding.EncodeToString(sum[:])[:8]
}

func pick[T any](g *generator, list ...T) T { return list[g.r.IntN(len(list))] }

func (g *generator) chance(oneIn int) bool { return g.r.IntN(oneIn) == 0 }

func (g *generator) value() any {
	if g.chance(40) {
		return pick[any](g, nil, true, []any{}, "text")
	}
	return obj{
		pick(g, "color", "size", "on"): pick[any](g, "red", "blue", 12, 1.5, true, nil),
		"nested":                       obj{"list": []any{1, "a", false}, "n": g.r.IntN(1000)},
	}
}

func (g *generator) idType() string {
	return pick(g, "userID", "userID", "UserID", "stableID", "companyID", "", "stableid", "missingID")
}

func (g *generator) spec(name, kind string) obj {
	gate := kind == "gate"
	s := obj{
		"name": name, "salt": fmt.Sprintf("s%x", g.r.Uint32()), "enabled": !g.chance(20), "idType": g.idType(),
		"type": "dynamic_config", "defaultValue": g.value(), "version": g.r.IntN(50),
		"entity": pick(g, "dynamic_config", "experiment"),
	}
	switch kind {
	case "gate":
		s["type"], s["defaultValue"], s["entity"] = "feature_gate", false, pick(g, "feature_gate", "holdout", "segment")
	case "layer":
		s["entity"], s["explicitParameters"] = "layer", []string{"color"}
	}
	if s["entity"] == "experiment" {
		s["isActive"], s["hasSharedParams"], s["explicitParameters"] = g.chance(2), g.chance(2), []string{"color", "size"}
	}
	if g.chance(5) {
		s["targetAppIDs"] = []string{pick(g, "app-1", "app-2")}
	}
	if g.chance(100) {
		s["type"] = "something_else"
	}
	rules := []any{}
	n := g.r.IntN(6)
	for i := range n {
		rules = append(rules, g.rule(gate, kind == "layer", i == n-1))
	}
	s["rules"] = rules
	return s
}

func (g *generator) rule(gate, layer, last bool) obj {
	g.rules++
	id := fmt.Sprintf("r%x", g.r.Uint32())
	r := obj{
		"name": fmt.Sprintf("rule %d", g.rules), "id": id, "salt": pick(g, id, "", "other salt"), "idType": g.idType(),
		"passPercentage": pick[any](g, 100, 100, 100, 50, 0, 10, 33.33, 0.5, 99.99, float64(g.r.IntN(10001))/100, 120, -5),
		"returnValue":    true,
	}
	if !gate {
		r["returnValue"] = g.value()
		if g.chance(2) {
			r["groupName"] = pick(g, "Control", "Test", "Test 2")
			r["isExperimentGroup"] = g.chance(2)
			r["isControlGroup"] = r["groupName"] == "Control"
		}
	}
	if !gate && len(g.configs) > 0 && (g.chance(12) || (layer && !g.chance(3))) {
		r["configDelegate"] = pick(g, append([]string{"missing-config"}, append(g.configs, g.configs...)...)...)
	}
	if g.chance(6) {
		r["samplingRate"] = 10
	}
	conditions := []any{}
	switch {
	case last && g.chance(2):
		conditions = append(conditions, g.condition("public"))
	case g.chance(300):
	default:
		for range pick(g, 1, 1, 2, 2, 3) {
			c := g.condition("")
			if c["type"] == "current_time" || c["type"] == "target_app" || c["type"] == "public" {
				// It gives the same answer to everybody, and would hide the next rules.
				conditions = append(conditions, g.condition("user_field"))
			}
			conditions = append(conditions, c)
		}
	}
	r["conditions"] = conditions
	return r
}

//nolint:gochecknoglobals
var (
	someTexts = []any{"FR", "us", "admin@corp.com", "É", "pro", "42"}
	oddTexts  = []any{"", 42, "42", true, 1.5, nil}
	someTimes = []any{
		1600000000, 1600000000000, "2020-09-13T12:26:40Z", "1600000000", 4000000000, 4000000000000, "never",
	}
	someIPs = []string{
		"8.8.8.8", "91.198.174.192", "133.11.0.1", "1.1.1.1", "127.0.0.1", "not an ip", "2001:db8::1", "300.1.1.1",
	}
	someRegexes = []any{`^admin`, `@corp\.com$`, `\d+`, `(?i)PRO`, `[`, ``, 5, nil}
	someAgents  = []string{
		"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) " +
			"Chrome/120.0.6099.71 Safari/537.36",
		"Mozilla/5.0 (iPhone; CPU iPhone OS 17_1_2 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.1.2 " +
			"Mobile/15E148 Safari/604.1",
		"Mozilla/5.0 (X11; Linux x86_64; rv:121.0) Gecko/20100101 Firefox/121.0", "curl/8.4.0", "unknown",
		"Mozilla/5.0 (Linux; Android 14; Pixel 8) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/119.0.6045.193 Mobile " +
			"Safari/537.36",
	}
)

// text is a value that most conditions can match; an odd one is often impossible to match.
func (g *generator) text() any {
	if g.chance(10) {
		return pick(g, oddTexts...)
	}
	return pick(g, someTexts...)
}

func (g *generator) some(values ...any) []any {
	out := []any{}
	for range 1 + g.r.IntN(4) {
		out = append(out, pick(g, values...))
	}
	return out
}

// condition generates a condition of a type, or of a random one.
//
//nolint:funlen,gocognit,gocyclo // one case per type; the order of the draws must not change
func (g *generator) condition(kind string) obj {
	if kind == "" {
		kind = pick(g, "pass_gate", "pass_gate", "fail_gate", "user_field", "user_field", "user_field", "user_field",
			"environment_field", "current_time", "user_bucket", "unit_id", "target_app", "ip_based", "ua_based", "public")
		if g.chance(150) {
			kind = pick(g, "multi_pass_gate", "new_type")
		}
	}
	if !g.tables && (kind == "ip_based" || kind == "ua_based") {
		kind = "user_field"
	}
	c := obj{
		"type": kind, "idType": g.idType(), "additionalValues": obj{}, "operator": nil, "field": nil, "targetValue": nil,
	}
	set := func(op string, target any) { c["operator"], c["targetValue"] = op, target }
	switch kind {
	case "pass_gate", "fail_gate":
		c["targetValue"] = pick[any](g, "missing-gate", 5)
		if len(g.gates) == 0 && g.chance(10) {
			break
		}
		if len(g.gates) == 0 {
			return g.condition("user_field")
		}
		if !g.chance(40) {
			c["targetValue"] = pick(g, g.gates...)
		}
		if g.chance(150) {
			c["targetValue"] = "item-0" // perhaps a cycle
		}
	case "multi_pass_gate", "new_type":
		set("any", []any{"item-0"})
	case "user_field":
		g.userField(c)
	case "environment_field":
		c["field"] = pick(g, "tier", "Tier", "region")
		set(pick(g, "any", "none", "any_case_sensitive"), g.some("production", "Staging", "dev"))
	case "current_time":
		set("after", pick(g, someTimes[:4]...))
		switch g.r.IntN(12) {
		case 0:
			set(pick(g, "gt", "lt", "on", "before"), pick(g, someTimes...))
		case 1, 2, 3:
			set("before", pick(g, someTimes[4:6]...))
		case 4, 5:
			set("gt", someTimes[0])
		}
	case "user_bucket":
		buckets := []any{}
		for i := g.r.IntN(500); i < 1000 && len(buckets) < 400; i++ {
			buckets = append(buckets, i)
		}
		c["additionalValues"] = obj{"salt": pick[any](g, "bucket salt", "x", "", 7)}
		if g.chance(30) {
			c["additionalValues"] = nil
		}
		set(pick(g, "any", "any", "none", "Any"), buckets)
		if g.chance(4) {
			set(pick(g, "gt", "lte", "gte", "lt", "neq"), 100+g.r.IntN(800))
		}
		if g.chance(40) {
			set("eq", 7) // never true, the types are different
		}
	case "unit_id":
		set(pick(g, "in_segment_list", "in_segment_list", "not_in_segment_list"), pick(g, g.lists...))
		if g.chance(30) {
			c["targetValue"] = "missing"
		}
		if g.chance(4) {
			set("any", []any{"user-1", "user-2", "device-3"})
		}
	case "target_app":
		// Mostly true: the answer is the same for all users.
		set("any", []any{g.app})
		if g.chance(2) {
			set("none", []any{"app-3"})
		}
		if g.chance(10) {
			set("any", []any{"app-3"})
		}
	case "ip_based":
		c["field"] = pick(g, "country", "ip", "other")
		set(pick(g, "any", "none"), g.some("US", "FR", "NL", "JP", "8.8.8.8"))
	case "ua_based":
		c["field"] = pick(g, "os_name", "osVersion", "browser_name", "browser_version", "other")
		switch c["field"] {
		case "osVersion", "browser_version":
			set(pick(g, "version_gt", "version_lte", "version_neq"), pick[any](g, "17", "120.0", "14.0.0"))
		default:
			set(pick(g, "any", "none"), g.some("Windows", "iOS", "Android", "Chrome", "Firefox", "Other", "Linux"))
		}
	}
	return c
}

func (g *generator) userField(c obj) {
	set := func(op string, target any, fields ...string) {
		c["operator"], c["targetValue"], c["field"] = op, target, pick(g, fields...)
	}
	texts := []string{
		"email", "country", "Country", "locale", "plan", "Plan", "userID", "user_id", "app_version", "custom field",
	}
	switch g.r.IntN(12) {
	case 0, 1:
		set(pick(g, "any", "none", "any_case_sensitive", "none_case_sensitive", "ANY"), []any{g.text(),
			g.text(), g.text()}[:1+g.r.IntN(3)], texts...)
	case 2, 3:
		op := pick(g, "str_starts_with_any", "str_ends_with_any", "str_contains_any", "str_contains_none")
		set(op, g.some("admin", "@corp.com", "É", "f", 4, "", nil), texts...)
	case 4:
		set("str_matches", pick(g, someRegexes...), texts...)
	case 5:
		set(pick(g, "gt", "gte", "lt", "lte"), pick[any](g, 18, 18.5, "18", 0, -3, 1e10, 42, pick[any](g,
			nil, "x", 7)), "age", "score", "plan")
	case 6:
		op := pick(g, "version_gt", "version_gte", "version_lt", "version_lte", "version_eq", "version_neq")
		set(op, pick[any](g, "1.2.3", "1.2", "2", "1.10.0-beta", "1.0", pick[any](g, "a.b", "", 2, "1.2")),
			"appVersion", "version")
	case 7:
		set(pick(g, "before", "after", "on"), pick(g, someTimes...), "signup", "last")
	case 8:
		set(pick(g, "eq", "neq"), pick[any](g, g.text(), g.text(), g.text(), []any{"a", 1}), "plan", "email",
			"age", "tags", "country")
	case 9, 10:
		op := pick(g, "array_contains_any", "array_contains_none", "array_contains_all", "not_array_contains_all")
		set(op, g.some("a", "b", 1, 2.5, true, nil), "tags", "roles")
	default:
		set(pick(g, "in_segment_list", "not_in_segment_list"), pick(g, g.lists...), "userID", "email", "plan")
	}
	if g.chance(100) {
		c["targetValue"] = pick[any](g, "FR", nil, 3, []any{}, []any{"FR"})
	}
	if g.chance(200) {
		c["operator"] = "new_operator"
	}
}

func (g *generator) autotune() obj {
	groups := []any{}
	for i := range g.r.IntN(5) {
		groups = append(groups, obj{"name": pick(g, "A", "B", "C"), "id": fmt.Sprintf("group-%d", i),
			"parameterValues": g.value()})
	}
	c := obj{
		"salt": pick(g, "auto", ""), "enabled": !g.chance(8), "idType": g.idType(), "defaultValue": g.value(), "version": 3,
		"higherIsBetter": g.chance(2), "sampleRate": 0, "groups": groups, "config": nil, "targetingGateName": nil,
	}
	if len(g.gates) > 0 && g.chance(2) {
		c["targetingGateName"] = pick(g, g.gates...)
	}
	if len(groups) > 0 && g.chance(2) {
		// Without exploration, the answer is not random. At least one group needs weights for that.
		stats := obj{}
		for i := range groups {
			if i == 0 || g.chance(2) {
				stats[fmt.Sprintf("group-%d", i)] = obj{
					"alpha": g.r.Float64(), "intercept": g.r.Float64(), "records": g.r.IntN(1000),
					"weightsNumerical":   obj{"age": g.r.Float64()/10 - 0.05},
					"weightsCategorical": obj{"plan": obj{"pro": g.r.Float64() - 0.5}},
				}
			}
		}
		c["config"] = stats
	}
	return c
}
