//nolint:goconst // names of the documents of the vendor, written here without the code that they check
package statsig

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/prove"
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
	ID         string            `json:"id"`
	Salt       string            `json:"salt"`
	Percentage float64           `json:"passPercentage"`
	IDType     string            `json:"idType"`
	Conditions []nativeCondition `json:"conditions"`
	Delegate   string            `json:"configDelegate"`
}

type nativeSpec struct {
	Name  string       `json:"name"`
	Salt  string       `json:"salt"`
	Rules []nativeRule `json:"rules"`
}

type aim struct {
	*generator
	gates, configs map[string]nativeSpec
	targets        []nativeSpec
	idTypes        []string
	// members and others are the known ids that are in each list, or not.
	members, others map[string][]string
}

// Contexts implements prove.Reference. Most users aim at one rule: their attributes are taken from its conditions, and
// from the ones of the gates it depends on.
func (Reference) Contexts(raw []byte) (func(r *rand.Rand) map[string]any, error) {
	var d struct {
		Gates   []nativeSpec        `json:"feature_gates"`
		Configs []nativeSpec        `json:"dynamic_configs"`
		Layers  []nativeSpec        `json:"layer_configs"`
		Lists   map[string][]string `json:"id_list_contents"`
	}
	// Fields with a wrong type are skipped.
	var wrong *json.UnmarshalTypeError
	if err := json.Unmarshal(raw, &d); err != nil && !errors.As(err, &wrong) {
		return nil, err
	}
	base := aim{
		gates: map[string]nativeSpec{}, configs: map[string]nativeSpec{},
		members: map[string][]string{}, others: map[string][]string{},
	}
	for name, hashes := range d.Lists {
		for i := range 40 {
			id := fmt.Sprintf("user-%d", i)
			if slices.Contains(hashes, hashID(id)) {
				base.members[name] = append(base.members[name], id)
			} else {
				base.others[name] = append(base.others[name], id)
			}
		}
	}
	seen := map[string]bool{"": true}
	add := func(specs []nativeSpec, into map[string]nativeSpec) {
		for _, s := range specs {
			if into != nil {
				into[s.Name] = s
			}
			if len(s.Rules) > 0 {
				base.targets = append(base.targets, s)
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

func (a *aim) id() string {
	if a.chance(3) {
		return fmt.Sprintf("user-%d", a.r.IntN(40))
	}
	return fmt.Sprintf("%x", a.r.Uint64())
}

func (a *aim) user() obj {
	u := obj{
		"userID": a.id(), "custom": obj{}, "privateAttributes": obj{}, "customIDs": obj{},
		"statsigEnvironment": obj{},
	}
	for _, t := range a.idTypes {
		if !a.chance(4) {
			if a.chance(4) {
				t = strings.ToLower(t)
			}
			u["customIDs"].(obj)[t] = a.id()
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
		for range pick(a.generator, 1, 1, 1, 2) {
			s := a.targets[a.r.IntN(len(a.targets))]
			a.rule(u, s, a.r.IntN(len(s.Rules)), 0)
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

// rule aims at a rule. The user must also miss the ones before it: they are aimed first, for their negation.
func (a *aim) rule(u obj, s nativeSpec, i, depth int) {
	if depth > 6 {
		return
	}
	if !a.chance(4) {
		a.miss(u, s.Rules[:i], depth)
	}
	r := &s.Rules[i]
	for j := range r.Conditions {
		a.condition(u, &r.Conditions[j], true, depth)
	}
	if d := a.configs[r.Delegate]; len(d.Rules) > 0 {
		a.rule(u, d, a.r.IntN(len(d.Rules)), depth+1)
	}
}

// miss breaks one condition of each rule.
func (a *aim) miss(u obj, rules []nativeRule, depth int) {
	for i := range rules {
		if c := rules[i].Conditions; len(c) > 0 {
			a.condition(u, &c[a.r.IntN(len(c))], false, depth)
		}
	}
}

// gate aims at an answer of a gate that a condition depends on.
func (a *aim) gate(u obj, name string, answer bool, depth int) {
	s := a.gates[name]
	if len(s.Rules) == 0 || depth > 6 {
		return
	}
	i := a.r.IntN(len(s.Rules))
	r := &s.Rules[i]
	partial := r.Percentage > 0 && r.Percentage < 100
	if !answer && (!partial || a.chance(2)) {
		a.miss(u, s.Rules, depth)
		return
	}
	a.rule(u, s, i, depth)
	if !partial {
		return
	}
	salt := r.Salt
	if salt == "" {
		salt = r.ID
	}
	for range 200 {
		in := float64(hash64(s.Salt+"."+salt+"."+a.unit(u, r.IDType))%10000) < r.Percentage*100
		if in == answer {
			return
		}
		a.setID(u, r.IDType, a.id())
	}
}

func (a *aim) condition(u obj, c *nativeCondition, match bool, depth int) {
	kind := strings.ToLower(c.Type)
	switch kind {
	case "pass_gate", "fail_gate":
		if name, ok := c.Target.(string); ok {
			a.gate(u, name, (kind == "pass_gate") == match, depth+1)
		}
		return
	case "user_bucket":
		a.bucket(u, c, match)
		return
	case "user_field", "environment_field", "ip_based", "ua_based", "unit_id":
	default:
		return
	}
	op := strings.ToLower(c.Operator)
	if kind == "unit_id" && strings.HasSuffix(op, "in_segment_list") {
		id, in := a.unit(u, c.IDType), match != strings.HasPrefix(op, "not_")
		if id == "" || slices.Contains(a.members[fmt.Sprint(c.Target)], id) != in {
			a.setID(u, c.IDType, a.member(fmt.Sprint(c.Target), in, id))
		}
		return // an id that was already right is kept, another condition can depend on it
	}
	v := a.value(op, c.Target, match)
	if list, ok := v.([]any); ok && len(list) > 1 {
		custom, _ := u["custom"].(obj)
		before, _ := custom[c.Field].([]any)
		v = append(slices.Clone(list), before...) // what another condition needed
	}
	switch kind {
	case "environment_field":
		env, _ := u["statsigEnvironment"].(obj)
		delete(env, strings.ToLower(c.Field)) // the SDK prefers it
		env[c.Field] = fmt.Sprint(v)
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
	for i := range 80 {
		id := a.unit(u, c.IDType)
		if i > 0 || id == "" {
			id = a.id()
		}
		n := float64(hash64(fmt.Sprintf("%s.%s", c.More["salt"], id)) % 1000)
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

func hash64(text string) uint64 {
	sum := sha256.Sum256([]byte(text))
	return binary.BigEndian.Uint64(sum[:8])
}

func (a *aim) unit(u obj, idType string) string {
	id := u["userID"]
	if ids, ok := u["customIDs"].(obj); ok && idType != "" && !strings.EqualFold(idType, "userid") {
		if id, ok = ids[idType]; !ok {
			id = ids[strings.ToLower(idType)]
		}
	}
	text, _ := id.(string)
	return text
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
	custom, _ := u["custom"].(obj)
	delete(custom, field)
	delete(custom, strings.ToLower(field))
	if a.chance(4) {
		custom, _ = u["privateAttributes"].(obj)
	}
	custom[field] = v
}

// value finds a value that satisfies the operator, or that does not.
func (a *aim) value(op string, target any, match bool) any {
	if a.chance(40) {
		return nil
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
		return a.member(fmt.Sprint(target), match, "")
	case strings.Contains(op, "array_contains"):
		if !match {
			return []any{"z"}
		}
		if a.chance(4) {
			return []any{one}
		}
		return append([]any{"z"}, list...)
	case op == "str_matches":
		return a.text(fmt.Sprint(target), match)
	case op == "gt" || op == "gte" || op == "lt" || op == "lte" || op == "before" || op == "after" || op == "on":
		return a.near(op, target, match)
	case strings.HasPrefix(op, "version"):
		return a.version(strings.TrimPrefix(op, "version_"), target, match)
	}
	if !match {
		return pick[any](a.generator, "something else", 7, "", false)
	}
	s := fmt.Sprint(one)
	switch op {
	case "str_starts_with_any":
		return strings.ToUpper(s) + "x"
	case "str_ends_with_any":
		return "x" + s
	case "str_contains_any", "str_contains_none":
		return "x" + s + "y"
	case "eq", "neq":
		return target
	}
	if a.chance(3) {
		return pick(a.generator, strings.ToUpper(s), strings.ToLower(s))
	}
	return one
}

// member finds an id that is in a list, or not. In the other lists, it tries to be like the id that it replaces.
func (a *aim) member(list string, in bool, old string) string {
	from := a.others[list]
	if in {
		from = a.members[list]
	}
	alike := slices.DeleteFunc(slices.Clone(from), func(id string) bool {
		for other, members := range a.members {
			if other != list && slices.Contains(members, id) != slices.Contains(members, old) {
				return true
			}
		}
		return false
	})
	if len(alike) > 0 && !a.chance(4) {
		from = alike
	}
	if len(from) == 0 || a.chance(8) {
		return fmt.Sprintf("user-%d", a.r.IntN(40))
	}
	return from[a.r.IntN(len(from))]
}

// text finds a text that a regular expression matches, or not.
func (a *aim) text(pattern string, match bool) any {
	texts := []string{"admin@corp.com", "x12", "Pro", "else", "someone@example.com"}
	expression, err := regexp.Compile(pattern)
	if err != nil || a.chance(8) {
		return pick[any](a.generator, "admin@corp.com", "", 5)
	}
	good := slices.DeleteFunc(texts, func(s string) bool { return expression.MatchString(s) != match })
	if len(good) == 0 {
		return ""
	}
	return good[a.r.IntN(len(good))]
}

// side tells if a value above the target is needed (1), below (-1), or equal to it (0).
func (a *aim) side(op string, match bool) int {
	switch op {
	case "gt", "after":
		if match {
			return 1
		}
		return -a.r.IntN(2)
	case "lt", "before":
		if match {
			return -1
		}
		return a.r.IntN(2)
	case "gte":
		if match {
			return a.r.IntN(2)
		}
		return -1
	case "lte":
		if match {
			return -a.r.IntN(2)
		}
		return 1
	}
	if match { // equal, neq was reversed
		return 0
	}
	return 1 - 2*a.r.IntN(2)
}

func (a *aim) version(op string, target any, match bool) any {
	s := fmt.Sprint(target)
	if a.chance(6) {
		return pick[any](a.generator, target, s+".1", "0.9", "1.1.9", "1.3-rc", "99", "1.x", 1.2)
	}
	if !strings.Contains(s, ".") {
		s += ".0"
	}
	near := prove.VersionsNear(s)
	switch side := a.side(op, match); {
	case side == 0 || len(near) == 0:
		return target
	case side < 0:
		return near[0]
	default:
		return near[1]
	}
}

func (a *aim) near(op string, target any, match bool) any {
	n, isNumber := target.(float64)
	if s, ok := target.(string); ok && !isNumber {
		v, err := strconv.ParseFloat(s, 64)
		n, isNumber = v, err == nil
	}
	side := a.side(op, match)
	if !isNumber {
		if side == 0 {
			return target
		}
		if side < 0 {
			return pick[any](a.generator, "2001-01-01T00:00:00Z", 1000000000, 1)
		}
		return pick[any](a.generator, "2101-01-01T00:00:00+02:00", 4133000000, 4133000000000)
	}
	if a.chance(6) {
		return pick[any](a.generator, n+1, n-1, n*2, n/2, fmt.Sprint(int64(n)), "x")
	}
	step := pick(a.generator, 1.0, 3600, 100000)
	if n > 1e11 { // milliseconds
		step *= 1000
	}
	return n + float64(side)*step
}
