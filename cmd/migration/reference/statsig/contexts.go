package statsig

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
)

type nativeCondition struct {
	Type     string `json:"type"`
	Operator string `json:"operator"`
	Field    string `json:"field"`
	Target   any    `json:"targetValue"`
	IDType   string `json:"idType"`
	More     obj    `json:"additionalValues"`
}

type nativeRule struct {
	IDType     string            `json:"idType"`
	Conditions []nativeCondition `json:"conditions"`
	Delegate   string            `json:"configDelegate"`
}

type nativeSpec struct {
	Name  string       `json:"name"`
	Rules []nativeRule `json:"rules"`
}

type aim struct {
	*generator
	gates, configs map[string][]nativeRule
	targets        [][]nativeRule
	idTypes        []string
}

// Contexts implements prove.Reference. Most users aim at one rule: their attributes are taken from its conditions, and
// from the ones of the gates it depends on.
func (Reference) Contexts(raw []byte) (func(r *rand.Rand) map[string]any, error) {
	var d struct {
		Gates   []nativeSpec `json:"feature_gates"`
		Configs []nativeSpec `json:"dynamic_configs"`
		Layers  []nativeSpec `json:"layer_configs"`
	}
	if err := json.Unmarshal(raw, &d); err != nil {
		return nil, err
	}
	base := aim{gates: map[string][]nativeRule{}, configs: map[string][]nativeRule{}}
	seen := map[string]bool{"": true}
	add := func(specs []nativeSpec, into map[string][]nativeRule) {
		for _, s := range specs {
			if into != nil {
				into[s.Name] = s.Rules
			}
			if len(s.Rules) > 0 {
				base.targets = append(base.targets, s.Rules)
			}
			for _, r := range s.Rules {
				for _, id := range append([]string{r.IDType}, idTypes(r.Conditions)...) {
					if !seen[id] && !strings.EqualFold(id, "userid") {
						seen[id] = true
						base.idTypes = append(base.idTypes, id)
					}
				}
			}
		}
	}
	add(d.Gates, base.gates)
	add(d.Configs, base.configs)
	add(d.Layers, nil)
	return func(r *rand.Rand) map[string]any {
		a := base
		a.generator = &generator{r: r}
		return a.user()
	}, nil
}

func idTypes(list []nativeCondition) []string {
	out := make([]string, 0, len(list))
	for _, c := range list {
		if c.Type == "unit_id" || c.Type == "user_bucket" {
			out = append(out, c.IDType)
		}
	}
	return out
}

func (a *aim) id(prefix string) string {
	if a.chance(3) {
		return fmt.Sprintf("%s-%d", prefix, a.r.IntN(40))
	}
	return fmt.Sprintf("%x", a.r.Uint64())
}

func (a *aim) user() obj {
	u := obj{
		"userID": a.id("user"), "custom": obj{}, "privateAttributes": obj{}, "customIDs": obj{},
		"statsigEnvironment": obj{},
	}
	for _, t := range a.idTypes {
		if !a.chance(4) {
			if a.chance(4) {
				t = strings.ToLower(t)
			}
			u["customIDs"].(obj)[t] = a.id("user")
		}
	}
	noise := func(key string, values ...any) {
		if a.chance(3) {
			u[key] = pick(a.generator, values...)
		}
	}
	noise("email", "admin@corp.com", "someone@example.com", "", "É@corp.com")
	noise("country", "FR", "US", "us", "")
	noise("locale", "fr_FR", "en")
	noise("appVersion", "1.2.3", "1.10", "2", "")
	noise("userAgent", someAgents[a.r.IntN(len(someAgents))])
	noise("ip", someIPs[a.r.IntN(len(someIPs))])
	for _, k := range []string{"plan", "age", "score", "version", "signup", "tags"} {
		if a.chance(4) {
			a.set(u, k, pick[any](a.generator, "pro", 18, 42.0, "1.2.3", "42", true, nil, []any{"a", 1.0},
				1600000000.0, obj{"x": 1.0}))
		}
	}
	if a.chance(3) {
		field := pick(a.generator, "tier", "Tier", "region")
		u["statsigEnvironment"].(obj)[field] = pick[any](a.generator, "production", "staging")
	}
	if len(a.targets) > 0 && !a.chance(8) {
		for range 1 + a.r.IntN(2) {
			a.rule(u, a.targets[a.r.IntN(len(a.targets))], 0)
		}
	}
	switch a.r.IntN(60) {
	case 0:
		delete(u, "userID")
	case 1:
		delete(u, "userID")
		delete(u, "customIDs")
	case 2:
		u["userID"] = ""
	}
	return clone(u)
}

// clone gives the types that a user has when it comes from JSON.
func clone(u obj) obj {
	data, err := json.Marshal(u)
	if err != nil {
		return u
	}
	var out obj
	if json.Unmarshal(data, &out) != nil {
		return u
	}
	return out
}

func (a *aim) rule(u obj, rules []nativeRule, depth int) {
	if len(rules) == 0 || depth > 6 {
		return
	}
	// The user must also miss the rules before the target: they are aimed first, for their negation.
	i := a.r.IntN(len(rules))
	if a.chance(2) {
		for _, r := range rules[:i] {
			if len(r.Conditions) > 0 {
				a.condition(u, &r.Conditions[a.r.IntN(len(r.Conditions))], false, depth)
			}
		}
	}
	for j := range rules[i].Conditions {
		a.condition(u, &rules[i].Conditions[j], true, depth)
	}
	if d := rules[i].Delegate; d != "" {
		a.rule(u, a.configs[d], depth+1)
	}
}

func (a *aim) condition(u obj, c *nativeCondition, match bool, depth int) {
	kind := strings.ToLower(c.Type)
	switch kind {
	case "pass_gate", "fail_gate":
		if name, ok := c.Target.(string); ok && (kind == "pass_gate") == match {
			a.rule(u, a.gates[name], depth+1)
		}
		return
	case "user_bucket":
		a.bucket(u, c, match)
		return
	case "user_field", "environment_field", "ip_based", "ua_based", "unit_id":
	default:
		return
	}
	v, ok := a.value(strings.ToLower(c.Operator), c.Target, match)
	if !ok {
		return
	}
	switch kind {
	case "environment_field":
		u["statsigEnvironment"].(obj)[c.Field] = fmt.Sprint(v)
	case "unit_id":
		a.setID(u, c.IDType, fmt.Sprint(v))
	case "ip_based", "ua_based":
		if a.chance(2) {
			a.set(u, c.Field, v)
			return
		}
		delete(u, strings.ToLower(c.Field))
		u["userAgent"], u["ip"] = someAgents[a.r.IntN(len(someAgents))], someIPs[a.r.IntN(len(someIPs))]
	default:
		a.set(u, c.Field, v)
	}
}

// bucket tries ids until one is in the wanted buckets.
func (a *aim) bucket(u obj, c *nativeCondition, match bool) {
	list, _ := c.Target.([]any)
	limit, isNumber := c.Target.(float64)
	for range 40 {
		id := a.id("user")
		sum := sha256.Sum256(fmt.Appendf(nil, "%s.%s", c.More["salt"], id))
		n := float64(binary.BigEndian.Uint64(sum[:8]) % 1000)
		in := slices.Contains(list, any(n)) != strings.EqualFold(c.Operator, "none")
		if isNumber {
			in = (n > limit) == strings.HasPrefix(c.Operator, "g")
		}
		if in == match {
			a.setID(u, c.IDType, id)
			return
		}
	}
}

func (a *aim) setID(u obj, idType, id string) {
	if strings.EqualFold(idType, "userid") || idType == "" {
		u["userID"] = id
	} else if ids, ok := u["customIDs"].(obj); ok {
		ids[idType] = id
	}
}

// set writes an attribute where the SDK looks for it.
func (a *aim) set(u obj, field string, v any) {
	standard := map[string]string{
		"userid": "userID", "user_id": "userID", "email": "email", "ip": "ip", "ipaddress": "ip", "ip_address": "ip",
		"useragent": "userAgent", "user_agent": "userAgent", "country": "country", "locale": "locale",
		"appversion": "appVersion", "app_version": "appVersion",
	}
	if key := standard[strings.ToLower(field)]; key != "" {
		if s, ok := v.(string); ok && !a.chance(8) {
			u[key] = s
			return
		}
		if key != "userID" {
			delete(u, key) // the custom attribute is only read without it
		}
	}
	if a.chance(4) {
		field = strings.ToLower(field)
	}
	u[pick(a.generator, "custom", "custom", "custom", "privateAttributes")].(obj)[field] = v
}

// value finds a value that satisfies the operator, or that does not.
func (a *aim) value(op string, target any, match bool) (any, bool) {
	if a.chance(25) {
		return nil, true
	}
	for _, negative := range []string{"none", "neq", "not_"} {
		if strings.Contains(op, negative) {
			match = !match
		}
	}
	list, isList := target.([]any)
	one := target
	if isList && len(list) > 0 {
		one = list[a.r.IntN(len(list))]
	}
	switch {
	case strings.Contains(op, "segment_list"):
		return fmt.Sprintf("user-%d", a.r.IntN(40)), true
	case strings.Contains(op, "array_contains"):
		if !match {
			return []any{"z"}, true
		}
		if a.chance(4) {
			return []any{one}, true
		}
		return append([]any{"z"}, list...), true
	case op == "str_matches":
		return pick[any](a.generator, "admin@corp.com", "x12", "Pro", "", 5), true
	case op == "gt" || op == "gte" || op == "lt" || op == "lte" || op == "before" || op == "after" || op == "on":
		return a.near(target), true
	case strings.HasPrefix(op, "version"):
		return pick[any](a.generator, target, fmt.Sprint(target)+".1", "0.9", "1.1.9", "1.3-rc", "99", "1.x", 1.2), true
	}
	if !match {
		return pick[any](a.generator, "something else", 7, "", false), true
	}
	s := fmt.Sprint(one)
	switch op {
	case "str_starts_with_any":
		return strings.ToUpper(s) + "x", true
	case "str_ends_with_any":
		return "x" + s, true
	case "str_contains_any", "str_contains_none":
		return "x" + s + "y", true
	case "eq", "neq":
		return target, true
	}
	if a.chance(3) {
		return pick(a.generator, strings.ToUpper(s), strings.ToLower(s)), true
	}
	return one, true
}

func (a *aim) near(target any) any {
	n, ok := target.(float64)
	if !ok {
		return pick(a.generator, target, 1600000000, "2020-09-13T20:00:00+02:00", 17, 18, "18.7", 1)
	}
	return pick[any](a.generator, n, n+1, n-1, n*2, n/2, fmt.Sprint(int64(n)), n+3600, "x")
}
