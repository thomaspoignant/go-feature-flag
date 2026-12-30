package flagsmith

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"strconv"
	"strings"
)

type obj = map[string]any

type generator struct {
	r     *rand.Rand
	goSDK bool
}

func pick[T any](g *generator, list ...T) T { return list[g.r.IntN(len(list))] }

func (g *generator) chance(oneIn int) bool { return g.r.IntN(oneIn) == 0 }

//nolint:gochecknoglobals
var (
	traitNames = []string{"plan", "age", "vip", "email", "version", "country", "a-b", "score", "été"}
	texts      = []any{
		"", "pro", "Pro", "pro\n", "xpro", "admin@corp.com", "bob@example.org", "FR", "été", "42", "abc123", "a b", "red",
		"None", "١٢",
	}
	versions = []any{
		"1.2.3", "1.2.4", "1.2.3-alpha", "1.2.3-alpha.1", "1.2.3-alpha.beta", "1.2.3+build", "2.0.0", "1.2", "01.2.3",
		"v1.2.3",
		"1.2.3-01", "1.10.0", "1.9.0", "1.2.3-rc.10", "1.2.3-rc.9", "18446744073709551616.0.0", 1.2, 3,
	}
	odd = []any{
		"", "pro", "free", "true", "false", "True", "False", "t", "0", "1", true, false, nil, 0, 1, -1, 5, 5.5, 18, 42,
		"42", "42.0",
		"42.50", "007", "-7", "-0", "1e3", "1_000", " 42", "42 ", "inf", "NaN", "0x10", "nan", ".5", "5.", "+5", "FR", "été",
		"12345678901234567890", 1e15, 1e16, 1e21, 1e-5, 0.1, 9007199254740993.0, "red",
	}
	values = []any{"red", "blue", "", 5, 0, true, false, nil, `{"a": 1}`, "5", 12.5, 1000000,
		json.Number("9007199254740993")}
)

// RandomEnvironment implements prove.Reference.
func (Reference) RandomEnvironment(r *rand.Rand, count int) []byte {
	g := &generator{r: r, goSDK: python() == ""}
	features := make([]obj, count)
	states := make([]any, count)
	for i := range features {
		features[i] = obj{"id": 100 + i, "name": fmt.Sprintf("feature-%d", i), "type": "STANDARD"}
		if g.chance(6) {
			features[i]["name"] = fmt.Sprintf("feature_%d", i)
		}
		states[i] = g.state(features[i])
	}
	var segments []any
	for i := range 1 + count {
		// The segment reads the features before floor, and overrides the next ones: there is no circular reference.
		floor := g.r.IntN(count)
		overrides := []any{}
		for range g.r.IntN(4) {
			fs := g.state(features[floor+g.r.IntN(count-floor)])
			if !g.chance(12) {
				fs["feature_segment"] = obj{"priority": g.r.IntN(6)}
			}
			overrides = append(overrides, fs)
		}
		rules := []any{}
		for range 1 + g.r.IntN(2) {
			rules = append(rules, g.rule(2, features[:floor]))
		}
		if g.chance(25) {
			rules = []any{}
		}
		segments = append(segments, obj{
			"id": 1 + i*7, "name": fmt.Sprintf("segment %d", i), "rules": rules, "feature_states": overrides,
		})
	}
	var identities []any
	for i := range g.r.IntN(8) {
		id := fmt.Sprintf("identity-%d", i)
		if g.chance(3) {
			id = strconv.Itoa(1000 + i)
		} else if g.goSDK && g.chance(4) {
			id = fmt.Sprintf("a%d,b%d", i, i)
		}
		list := []any{}
		for _, f := range features {
			if g.chance(3) {
				list = append(list, obj{
					"feature": f, "enabled": g.chance(2), "feature_state_value": pick(g, values...), "feature_segment": nil,
					"django_id": nil, "featurestate_uuid": g.uuid(), "multivariate_feature_state_values": []any{},
				})
			}
		}
		traits := []any{}
		for g.chance(3) {
			traits = append(traits, obj{"trait_key": pick(g, traitNames...), "trait_value": pick(g, odd...)})
		}
		identities = append(identities, obj{
			"identifier": id, "environment_api_key": "client-key", "created_date": "2024-01-01T00:00:00Z",
			"identity_uuid": g.uuid(), "composite_key": "client-key_" + id, "identity_traits": traits,
			"identity_features": list,
		})
	}
	data, err := json.Marshal(obj{
		"id": 1, "name": "Production", "api_key": "client-key", "updated_at": "2024-05-01T10:00:00.123456Z",
		"project": obj{
			"id": 2, "name": "Shop", "hide_disabled_flags": false, "segments": segments,
			"organisation": obj{"id": 3, "name": "Corp", "persist_trait_data": true},
		},
		"feature_states": states, "identity_overrides": identities,
	})
	if err != nil {
		return []byte(`{}`)
	}
	return data
}

func (g *generator) uuid() string {
	return fmt.Sprintf("%08x-%04x-4%03x-8%03x-%012x", g.r.Uint32(), g.r.IntN(1<<16), g.r.IntN(1<<12), g.r.IntN(1<<12),
		g.r.Uint64()>>16)
}

func (g *generator) state(feature obj) obj {
	fs := obj{
		"feature": feature, "enabled": !g.chance(3), "feature_state_value": pick(g, values...), "feature_segment": nil,
		"django_id": 1 + g.r.IntN(100000), "featurestate_uuid": g.uuid(), "multivariate_feature_state_values": []any{},
	}
	if g.chance(4) {
		fs["django_id"] = nil
	}
	if !g.chance(2) {
		return fs
	}
	var options []any
	left := 100.0
	byUUID := g.chance(3)
	for i := range 1 + g.r.IntN(3) {
		w := pick(g, 0, 10, 25, 33.3, 50, 100, float64(g.r.IntN(1000))/10)
		if w > left && !g.chance(10) {
			w = left
		}
		left = max(0, left-w)
		o := obj{
			"id": g.r.IntN(1000)*10 + i + 1, "mv_fs_value_uuid": g.uuid(), "percentage_allocation": decimals(w),
			"multivariate_feature_option": obj{"id": i + 1, "value": pick(g, values...)},
		}
		if byUUID {
			o["id"] = nil
		}
		if g.chance(2) {
			o["multivariate_feature_option"] = obj{"id": i + 1, "value": pick(g, values...), "key": fmt.Sprintf("variant-%d",
				i)}
		}
		options = append(options, o)
	}
	fs["multivariate_feature_state_values"] = options
	return fs
}

// decimals writes a percentage like the server of Flagsmith: 50.0 and not 50.
func decimals(f float64) json.Number {
	s := strconv.FormatFloat(f, 'f', -1, 64)
	if !strings.Contains(s, ".") {
		s += ".0"
	}
	return json.Number(s)
}

func (g *generator) rule(depth int, readable []obj) obj {
	r := obj{"type": pick(g, "ALL", "ALL", "ANY", "ANY", "NONE"), "rules": []any{}, "conditions": []any{}}
	var conditions, rules []any
	if depth == 0 || g.chance(2) {
		for range 1 + g.r.IntN(2) {
			conditions = append(conditions, g.condition(readable))
		}
	}
	if depth > 0 && (len(conditions) == 0 || g.chance(3)) {
		for range 1 + g.r.IntN(2) {
			rules = append(rules, g.rule(depth-1, readable))
		}
	}
	if len(conditions) > 0 {
		r["conditions"] = conditions
	}
	if len(rules) > 0 {
		r["rules"] = rules
	}
	return r
}

func (g *generator) condition(readable []obj) obj {
	property := pick(g, traitNames...)
	if g.chance(6) {
		property = pick(g, "$.identity.traits."+property, "$.identity.traits['"+property+"']", "$.identity.identifier",
			"$.identity.key", "$.environment.name", "$.environment.key", "$.environment['name']", "$.identity.traits",
			"$.environment.missing")
	}
	c := func(operator string, value any) obj {
		return obj{"operator": operator, "value": value, "property_": property}
	}
	if len(readable) > 0 && g.chance(5) {
		name := pick(g, readable...)["name"].(string)
		field := pick(g, "enabled", "value", "variant", "reason", "name", "nothing")
		property = pick(g, "$.flags['"+name+"']."+field, "$.features['"+name+"'].enabled")
		if g.chance(30) {
			property = "$.flags.missing.enabled"
		}
		return c(pick(g, "EQUAL", "EQUAL", "NOT_EQUAL", "IS_SET", "IS_NOT_SET", "IN", "CONTAINS"),
			pick(g, "true", "false", "red", "variant-0", "5", "", "1000000", "9007199254740993", "DEFAULT",
				"STATIC", "SPLIT; weight=50.0", name))
	}
	switch g.r.IntN(9) {
	case 0:
		return c("IN", pick(g, "FR,US,42", "pro", "", "FR, US", `["FR", "42"]`, `["a,b", "pro"]`,
			`[42, "FR", true, null, 1.0]`, `[`, "5,5.5,true",
			"identity-1,1002", ` ["FR"]`, "null", "1000,1001"))
	case 1:
		if g.chance(3) {
			property = ""
		}
		return c("PERCENTAGE_SPLIT", pick(g, "0", "10", "50", "50.5", "99.9", "100", " 30 ", "x", "", "1e1"))
	case 2:
		patterns := []string{
			`^admin`, `@corp\.com$`, `\d+`, `pro$`, `(red|FR)`, `[a-z]+`, `^\w+$`, `.*42`, `(?i)PRO`, `[^\d]+$`, `a{3}`,
			`x{,2}pro`, `é`, `\s`, `{`, ``,
		}
		if g.goSDK {
			patterns = append(patterns, `[`, `(?=a)`, `\pN`)
		}
		return c("REGEX", pick(g, patterns...))
	case 3:
		list := []string{"2|0", "3|1", "2.5|0.5", "-3|-1", "5", "x|1", "2|1|0", "4|x", " 2 | 1 "}
		if g.goSDK {
			list = append(list, "0|0")
		}
		return c("MODULO", pick(g, list...))
	case 4:
		return c(pick(g, "IS_SET", "IS_NOT_SET"), pick[any](g, "", nil))
	case 5:
		return c(pick(g, "CONTAINS", "NOT_CONTAINS"), pick(g, "pro", "@corp", "", "4", "é"))
	case 6:
		return c(pick(g, "EQUAL", "NOT_EQUAL", "GREATER_THAN", "GREATER_THAN_INCLUSIVE", "LESS_THAN",
			"LESS_THAN_INCLUSIVE", "CONTAINS"),
			fmt.Sprint(pick(g, versions...))+":semver")
	case 7:
		if g.chance(10) {
			return c(pick(g, "UNKNOWN", ""), "pro")
		}
	}
	return c(pick(g, "EQUAL", "EQUAL", "NOT_EQUAL", "GREATER_THAN", "GREATER_THAN_INCLUSIVE", "LESS_THAN",
		"LESS_THAN_INCLUSIVE"),
		pick(g, "pro", "true", "false", "False", "1", "0", "5", "5.0", "5.5", "18", "42", "", "FR", "-1", "1e3", "1_000",
			" 42", "inf", "nan",
			"12345678901234567890", "007", "x"))
}
