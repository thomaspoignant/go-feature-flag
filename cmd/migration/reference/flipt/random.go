//nolint:goconst // names of the documents of the vendor, written here without the code that they check
package flipt

import (
	"encoding/json"
	"math"
	"math/rand/v2"
	"slices"
	"strconv"
)

type (
	generator struct{ r *rand.Rand }
	obj       = map[string]any
	array     = []any
)

func (g *generator) chance(n int) bool { return g.r.IntN(n) == 0 }

func pick[T any](g *generator, list ...T) T { return list[g.r.IntN(len(list))] }

//nolint:gochecknoglobals
var (
	properties = []string{"country", "plan", "age", "since", "beta", "email", "with space", "é"}
	words      = []string{"fr", "us", "pro", "FR", "a@b.co", "", " ", "é", "fr ", " fr", "true", "1", `"q"`}
	numbers    = []string{
		"0", "1", "5", "18", "-3", "007", "+5", "1.5", "18.0", "1e1", "", "abc", " 5", "2147483647", "2147483648",
		"-2147483648", "-0", "1_0", "0x1", "NaN", "Infinity",
	}
	dates = []string{
		"2024-01-01T00:00:00Z", "2024-02-29T12:30:00Z", "2024-01-01T02:00:00+02:00", "2024-01-01", "",
		"2023-02-29T00:00:00Z", "2024-01-01T00:00:00.5Z", "yesterday", "2016-12-31T23:59:60Z", "2024-01-01 00:00:00Z",
		"1700000000", "2024-01-01T00:00:00", "2024-01-01t00:00:00z",
	}
	textLists = []string{
		`["fr","us"]`, `["pro"]`, `[]`, `[""]`, `["fr",1]`, `fr,us`, `null`, ``, ` [ "a@b.co" , "é" ] `, `["\u0066r"]`,
		`[" "]`,
	}
	numberLists = []string{
		`[1,5]`, `[18]`, `[]`, `["1"]`, `[1.0]`, `[1.5,1]`, `null`, `1,2`, `[2147483648]`, `[-3, 0]`, `[1e1]`, `[-0]`,
	}
	booleans = []string{"true", "false", "TRUE", "True", "1", "0", "t", "yes", " true"}
	odd      = slices.Concat(words, numbers, dates, booleans, []string{"\x00", "x\ny"})
	texted   = []string{"eq", "neq", "empty", "notempty", "prefix", "suffix", "contains", "notcontains", "isoneof",
		"isnotoneof"}
	compared  = []string{"eq", "neq", "lt", "lte", "gt", "gte", "present", "notpresent"}
	operators = map[string][]string{
		"STRING": texted, "ENTITY_ID": texted, "NUMBER": append(slices.Clone(compared), "isoneof", "isnotoneof"),
		"BOOLEAN": {"true", "false", "present", "notpresent"}, "DATETIME": compared,
	}
)

// RandomEnvironment implements prove.Reference.
func (Reference) RandomEnvironment(r *rand.Rand, flags int) []byte {
	g := &generator{r}
	segments := make(array, 3+g.r.IntN(6))
	for i := range segments {
		segments[i] = g.segment("segment-" + strconv.Itoa(i+1))
	}
	list := make(array, flags)
	for i := range list {
		list[i] = g.flag("flag-"+strconv.Itoa(i+1), segments)
	}
	doc := obj{"namespace": obj{"key": pick(g, "default", "default", "mobile")}, "flags": list}
	if version := pick(g, "", "1.38.0", "1.62.2", "2.14.3"); version != "" {
		doc["serverVersion"] = version // added by the import
	}
	data, _ := json.Marshal(doc) // only plain values
	return data
}

func (g *generator) segment(key string) obj {
	constraints := make(array, g.r.IntN(4))
	for i := range constraints {
		constraints[i] = g.constraint(i)
	}
	return obj{
		"key": key, "name": "Name of " + key, "description": pick(g, "", "about "+key), "createdAt": nil, "updatedAt": nil,
		"matchType": pick(g, "ALL_SEGMENT_MATCH_TYPE", "ANY_SEGMENT_MATCH_TYPE"), "constraints": constraints,
	}
}

func (g *generator) constraint(i int) obj {
	kind := pick(g, "STRING", "STRING", "STRING", "NUMBER", "NUMBER", "BOOLEAN", "DATETIME", "ENTITY_ID")
	operator := pick(g, operators[kind]...)
	if g.chance(40) {
		operator = pick(g, "matches", "", "lt", "contains", "true", "present")
	}
	value, name := "", ""
	list := operator == "isoneof" || operator == "isnotoneof"
	switch kind {
	case "STRING", "ENTITY_ID":
		value, name = g.first(words, 4), pick(g, "country", "plan", "email", "é")
		if list {
			value = g.first(textLists, 2)
		}
	case "NUMBER":
		value, name = g.first(numbers, 5), "age"
		if list {
			value = g.first(numberLists, 2)
		}
	case "BOOLEAN":
		value, name = pick(g, "", "true"), "beta"
	case "DATETIME":
		value, name = g.first(dates, 3), "since"
	}
	switch {
	case kind == "ENTITY_ID":
		name = pick(g, "entityId", "")
		if operator == "prefix" && g.chance(2) {
			value = "user-" + strconv.Itoa(g.r.IntN(10))
		}
	case g.chance(12):
		name = pick(g, properties...)
	}
	kind += "_CONSTRAINT_COMPARISON_TYPE"
	if g.chance(100) {
		kind = "UNKNOWN_CONSTRAINT_COMPARISON_TYPE"
	}
	return obj{"id": strconv.Itoa(i), "type": kind, "property": name, "operator": operator, "value": value}
}

// first prefers the usual values, which are the first ones.
func (g *generator) first(list []string, usual int) string {
	if g.chance(4) {
		return pick(g, list...)
	}
	return pick(g, list[:usual]...)
}

func (g *generator) flag(key string, segments array) obj {
	f := obj{
		"key": key, "name": pick(g, key, "Name of "+key), "description": pick(g, "", "text"), "enabled": !g.chance(6),
		"createdAt": "2024-01-01T00:00:00Z", "updatedAt": "2024-01-01T00:00:00Z",
	}
	if g.chance(2) {
		f["type"] = "BOOLEAN_FLAG_TYPE"
		rollouts := make(array, g.r.IntN(4))
		for i := range rollouts {
			rollouts[i] = g.rollout(i+1, segments)
		}
		f["rollouts"], f["rules"] = rollouts, pick(g, any(nil), any(array{}))
		return f
	}
	f["type"] = "VARIANT_FLAG_TYPE"
	if g.chance(30) {
		delete(f, "type")
	}
	attachments := map[string]string{}
	variants := []string{"on", "off", "blue", "é", "with space"}[:1+g.r.IntN(5)]
	for _, v := range variants {
		attachments[v] = pick(g, "", "", "null", `{"color":"red","n":[1,2.50]}`, `"text"`, `{"é": "<b>"}`)
	}
	rules := make(array, g.r.IntN(5))
	for i := range rules {
		list, operator := g.audience(segments)
		rules[i] = obj{
			"id": key + "-" + strconv.Itoa(i), "rank": i + 1, "segments": list, "segmentOperator": operator,
			"distributions": g.distributions(variants, attachments),
		}
	}
	f["rules"] = rules
	if g.chance(3) {
		v := pick(g, variants...)
		f["defaultVariant"] = obj{"id": "id-" + v, "key": v, "attachment": attachments[v]}
		if g.chance(6) {
			f["defaultVariant"] = obj{"id": "other", "key": v, "attachment": `{"other":true}`}
		}
	}
	return f
}

func (g *generator) audience(segments array) (array, string) {
	n := pick(g, 1, 1, 1, 2, 2, 3)
	if g.chance(30) {
		n = 0
	}
	list := make(array, 0, n)
	for range n {
		list = append(list, pick(g, segments...))
	}
	if n > 0 && g.chance(15) { // the same key with another definition
		s, _ := list[0].(obj)
		key, _ := s["key"].(string)
		list = append(list, g.segment(key))
	}
	return list, pick(g, "OR_SEGMENT_OPERATOR", "AND_SEGMENT_OPERATOR")
}

func (g *generator) distributions(variants []string, attachments map[string]string) array {
	n := 1 + g.r.IntN(len(variants))
	if g.chance(12) {
		n = 0
	}
	shares := make([]float64, n)
	mode := g.r.IntN(6)
	for i := range shares {
		switch mode {
		case 0, 1: // equal shares, on two decimals like in the user interface
			shares[i] = math.Floor(10000/float64(n)) / 100
		case 2:
			shares[i] = float64(g.r.IntN(101))
		case 3:
			shares[i] = float64(g.r.IntN(10001)) / 100
		case 4:
			shares[i] = pick(g, 0, 0.01, 0.05, 0.1, 1, 33.3333, 50, 99.99, 100)
		default:
			shares[i] = 0
			if i == 0 {
				shares[i] = 100
			}
		}
	}
	out := make(array, n)
	for i, share := range shares {
		v := variants[i]
		if g.chance(10) {
			v = pick(g, variants...)
		}
		out[i] = obj{
			"id": strconv.Itoa(i), "ruleId": "", "variantId": "id-" + v, "variantKey": v,
			"variantAttachment": attachments[v], "rollout": share,
		}
	}
	return out
}

func (g *generator) rollout(rank int, segments array) obj {
	if g.chance(2) {
		percentage := pick(g, 0, 1, 10, 30.5, 50, 50, 99.9, 100, float64(g.r.IntN(101)))
		return obj{"type": "THRESHOLD_ROLLOUT_TYPE", "rank": rank, "threshold": obj{
			"percentage": percentage, "value": !g.chance(4),
		}}
	}
	list, operator := g.audience(segments)
	if g.chance(3) { // like the snapshot of the server
		for i, s := range list {
			s, _ := s.(obj)
			anonymous := obj{}
			for k, v := range s {
				anonymous[k] = v
			}
			anonymous["key"], anonymous["name"] = "", ""
			list[i] = anonymous
		}
	}
	return obj{"type": "SEGMENT_ROLLOUT_TYPE", "rank": rank, "segment": obj{
		"value": !g.chance(4), "segmentOperator": operator, "segments": list,
	}}
}
