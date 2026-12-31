//nolint:goconst // names of the documents of the vendor, written here without the code that they check
package statsig

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// loose changes the details of a document that the Go SDK does not see, and that other SDKs read: missing, null and
// default fields, fields that only the other SDKs know, the way values are written. One field in oneIn is changed, none
// if oneIn is 0. With malformed, some fields get another type, which the Go SDK does not accept.
func (g *generator) loose(doc obj, oneIn int, malformed bool) {
	g.others(doc)
	for _, group := range []string{"feature_gates", "dynamic_configs", "layer_configs"} {
		specs, _ := doc[group].([]any)
		for i, s := range specs {
			spec, _ := s.(obj)
			if slices.ContainsFunc(specs[i+1:], func(o any) bool { return o.(obj)["name"] == spec["name"] }) {
				continue // only the last definition is kept
			}
			g.looseSpec(spec, group == "feature_gates", oneIn, malformed)
		}
	}
	autotunes, _ := doc["cmab_configs"].(obj)
	for _, name := range slices.Sorted(maps.Keys(autotunes)) {
		c, _ := autotunes[name].(obj)
		if g.chance(10) {
			g.looseFields(c, oneIn, malformed, "groups")
		}
	}
	except := []string{"has_updates", "time", "id_list_contents"}
	if !g.chance(4) { // many SDKs refuse the whole document
		except = append(except, "feature_gates", "dynamic_configs", "layer_configs", "cmab_configs")
	}
	g.looseFields(doc, oneIn, malformed, except...)
}

// others adds what the Go SDK does not know at all.
func (g *generator) others(doc obj) {
	if g.chance(3) {
		doc["default_environment"] = pick[any](g, "production", "staging", "dev", "", nil)
	}
	if g.chance(3) && len(g.gates) > 0 {
		static := obj{"ref_type": "static", "param_type": "string", "value": "static"}
		doc["param_stores"] = obj{"store": obj{"targetAppIDs": []any{}, "parameters": obj{
			"title": static,
			"color": obj{
				"ref_type": "gate", "param_type": "string", "gate_name": pick(g, g.gates...), "pass_value": "yes",
				"fail_value": "no",
			},
		}}}
	}
	if g.chance(3) && len(g.gates) > 1 {
		// A gate only uses the ones before it. The other way round makes a cycle, and the core never answers.
		doc["overrides"] = obj{g.gates[len(g.gates)-1]: []any{obj{
			"new_config_name": g.gates[0],
			"rules":           []any{obj{"rule_name": "override", "start_time": pick[any](g, 0, 1600000000000, 4000000000000)}},
		}}}
		rule := g.rule(true, false, false)
		rule["passPercentage"] = pick(g, 100, 50)
		conditions, _ := rule["conditions"].([]any)
		rule["conditions"] = slices.DeleteFunc(conditions, func(c any) bool {
			kind, _ := c.(obj)["type"].(string)
			return strings.HasSuffix(strings.ToLower(kind), "gate")
		})
		doc["override_rules"] = obj{"override": rule}
	}
	if g.chance(4) {
		doc["company_id"], doc["response_format"] = "company", "dcs-v1"
	}
}

func (g *generator) looseSpec(spec obj, gate bool, oneIn int, malformed bool) {
	if oneIn == 0 {
		return
	}
	if gate && g.chance(8) {
		spec["defaultValue"] = true // the Go SDK ignores it
	}
	rules, _ := spec["rules"].([]any)
	for _, r := range rules {
		rule, _ := r.(obj)
		switch {
		case gate && g.chance(10):
			rule["returnValue"] = false
		case !gate && g.chance(3):
			// The order of the keys, and the way numbers are written.
			rule["returnValue"] = json.RawMessage(pick(g, `{"z":1.0,"a":[2,{"y":1e2,"b":0.10}]}`, `{"size":"<é>","color":-0}`,
				`{"big":9007199254740993,"a":"\ud83d\ude00"}`))
		}
		conditions, _ := rule["conditions"].([]any)
		for i, c := range conditions {
			condition, _ := c.(obj)
			if g.chance(2) {
				condition["isDeviceBased"] = false
			}
			if g.chance(40) {
				g.looseFields(condition, oneIn, malformed)
			} else { // the shared core refuses the whole document without them
				g.looseFields(condition, oneIn, malformed, "type", "idType", "operator", "field", "additionalValues")
			}
			if malformed && g.chance(oneIn*20) {
				conditions[i] = pick[any](g, nil, "x", []any{})
			}
		}
		g.looseFields(rule, oneIn, malformed)
	}
	if malformed && len(rules) > 0 && g.chance(oneIn*2) {
		rules[g.r.IntN(len(rules))] = pick[any](g, nil, 5, []any{})
	}
	g.looseFields(spec, oneIn, malformed, "name")
}

// looseFields changes the fields of an object, except for some.
func (g *generator) looseFields(o obj, oneIn int, malformed bool, except ...string) {
	if oneIn == 0 {
		return
	}
	for _, name := range slices.Sorted(maps.Keys(o)) {
		if slices.Contains(except, name) || name == "hashed_sdk_key_used" || !g.chance(oneIn) {
			continue
		}
		switch n := g.r.IntN(12); {
		case malformed && n < 6:
			o[name] = pick[any](g, "text", 5, true, []any{"a"}, obj{"a": 1}, "", "true", 1.5, "100")
		case n < 7:
			delete(o, name)
		case n < 9:
			o[name] = nil
		case n < 10:
			o[name] = empty(o[name])
		case n < 11:
			o["new_"+name] = o[name]
		case slices.Contains([]string{ // no document has the flags or their rules under another name
			"rules", "conditions", "feature_gates", "dynamic_configs", "layer_configs", "cmab_configs",
		}, name):
		default: // only the Go SDK reads it
			o[strings.ToUpper(name[:1])+name[1:]] = o[name]
			delete(o, name)
		}
	}
	if g.chance(oneIn) {
		o["unknownField"] = pick[any](g, nil, "x", obj{"b": 1, "a": []any{}}, json.RawMessage(`{"b":1.0,"a":2}`))
	}
}

// empty gives the default value of a type.
func empty(v any) any {
	switch v := v.(type) {
	case string:
		return ""
	case bool:
		return false
	case []any, []string:
		return []any{}
	case obj:
		return obj{}
	case json.RawMessage, nil:
		return v
	}
	return json.RawMessage(fmt.Sprint(0))
}
