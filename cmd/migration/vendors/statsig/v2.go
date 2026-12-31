package statsig

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strconv"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
)

// The SDKs built on the shared core (statsig-node-core, statsig-python-core, statsig-go-core, ...) use another
// layout, "v2": the flags are indexed by name, and the conditions are stored once and referenced by the rules. The rest
// is the same, so the texts are only moved: whatever they contain, the core reads what Statsig wrote.
const (
	fieldConditionMap = "condition_map"
	fieldToLayer      = "experiment_to_layer"
	fieldLayers       = "layers"
	fieldOverrides    = "override_rules"
)

//nolint:gocognit // the parts of the document share one table of conditions, filled in order
func renderV2(file *flagfile.File, now int64) ([]byte, error) {
	d, err := render(file)
	if err != nil {
		return nil, err
	}
	d["time"] = []byte(strconv.FormatInt(now, 10))
	table := map[string]json.RawMessage{}
	for prefix, field := range specFields {
		var list []fields
		if json.Unmarshal(d[field], &list) != nil || list == nil {
			continue // Statsig did not write a list of flags
		}
		specs := make(fields, len(list))
		for _, spec := range list {
			if spec == nil {
				specs[""] = json.RawMessage(jsonNull)
				continue
			}
			name := ""
			_ = json.Unmarshal(spec["name"], &name)
			if f := file.Flags[prefix+name]; f != nil && switchedOff(f) {
				spec["rules"] = json.RawMessage("[]") // the core reads the rules of a disabled flag
			}
			spec["rules"] = shareConditions(spec["rules"], table)
			if len(spec["rules"]) == 0 {
				delete(spec, "rules")
			}
			specs[name] = spec.text()
		}
		d[field] = specs.text()
	}
	overrideRules(d, func(rule json.RawMessage) json.RawMessage {
		var rules []struct {
			Conditions []fields `json:"conditions"`
		}
		if json.Unmarshal(rule, &rules) != nil {
			return rule // it has keys already
		}
		return shareConditions(rule, table)
	})
	if _, ok := d[fieldConditionMap]; !ok || len(table) > 0 {
		if d[fieldConditionMap], err = json.Marshal(table); err != nil {
			return nil, err
		}
	}
	if _, ok := d[fieldToLayer]; !ok {
		var layers map[string][]string
		_ = json.Unmarshal(d[fieldLayers], &layers) // it can only be wrong in the document of Statsig
		to := map[string]string{}
		for _, layer := range slices.Sorted(maps.Keys(layers)) {
			for _, e := range layers[layer] {
				to[e] = layer
			}
		}
		if d[fieldToLayer], err = json.Marshal(to); err != nil {
			return nil, err
		}
	}
	autotunesV2(d)
	return d.text(), nil
}

// overrideRules changes the rules that say which users have another flag: "overrides" has their names. They are the
// only rules outside a flag, and their conditions are in the table too. change gets a list of one rule.
func overrideRules(d fields, change func(json.RawMessage) json.RawMessage) {
	all := fieldsOf(d[fieldOverrides])
	for name, rule := range all {
		var out []json.RawMessage
		list, _ := json.Marshal([]json.RawMessage{rule})
		if json.Unmarshal(change(list), &out) == nil && len(out) == 1 {
			all[name] = out[0]
		}
	}
	if all != nil {
		d[fieldOverrides] = all.text()
	}
}

// shareConditions replaces the conditions of the rules by their key in the table.
func shareConditions(text json.RawMessage, table map[string]json.RawMessage) json.RawMessage {
	var rules []json.RawMessage
	if json.Unmarshal(text, &rules) != nil || rules == nil {
		return text
	}
	for i := range rules {
		rule := fieldsOf(rules[i])
		var conditions []json.RawMessage
		if json.Unmarshal(rule[fieldConditions], &conditions) != nil || conditions == nil {
			continue
		}
		keys := make([]string, len(conditions))
		for j, c := range conditions {
			c = textValues(c)
			sum := sha256.Sum256(c)
			keys[j] = hex.EncodeToString(sum[:8])
			table[keys[j]] = c
		}
		rule[fieldConditions], _ = json.Marshal(keys)
		rules[i] = rule.text()
	}
	out, err := json.Marshal(rules)
	if err != nil {
		return text
	}
	return out
}

// textValues writes the additional values of a condition as texts: the core refuses the whole document otherwise.
func textValues(condition json.RawMessage) json.RawMessage {
	c := fieldsOf(condition)
	more := fieldsOf(c["additionalValues"])
	changed := false
	for name, v := range more {
		if v[0] != '"' {
			more[name], _ = json.Marshal(string(v))
			changed = true
		}
	}
	if !changed {
		return condition
	}
	c["additionalValues"] = more.text()
	return c.text()
}

// autotunesV2 adds what the core cannot do without: it refuses the whole document when one of these fields is missing.
func autotunesV2(d fields) {
	all := fieldsOf(d[fieldAutotunes])
	missing := func(f fields, name, value string) {
		if f != nil && (len(f[name]) == 0 || string(f[name]) == jsonNull) {
			f[name] = json.RawMessage(value)
		}
	}
	for name, text := range all {
		c := fieldsOf(text)
		if c == nil {
			continue
		}
		missing(c, "version", "0")
		stats := fieldsOf(c["config"])
		for id, text := range stats {
			if s := fieldsOf(text); s != nil {
				missing(s, "weightsNumerical", "{}")
				missing(s, "weightsCategorical", "{}")
				stats[id] = s.text()
			}
		}
		if stats != nil {
			c["config"] = stats.text()
		}
		all[name] = c.text()
	}
	if all != nil {
		d[fieldAutotunes] = all.text()
	}
}

// withoutOverrides removes the overrides of the flags that are switched off in the file: they come before the rules.
func withoutOverrides(d fields, file *flagfile.File) {
	overrides := fieldsOf(d["overrides"])
	if overrides == nil {
		return
	}
	for key, f := range file.Flags {
		if _, name := splitKey(key); offByHand(f) {
			delete(overrides, name)
		}
	}
	d["overrides"] = overrides.text()
}

// fromV2 writes a document of /v2 like the one of /v1. The flags that are not objects are lost, the core ignores them.
func fromV2(raw []byte) (v1 []byte, lost []string, err error) {
	d := fieldsOf(raw)
	table := fieldsOf(d[fieldConditionMap])
	if table == nil {
		return raw, nil, nil
	}
	delete(d, fieldConditionMap)
	for _, field := range specFields {
		specs := fieldsOf(d[field])
		if specs == nil {
			continue
		}
		list := make([]json.RawMessage, 0, len(specs))
		for _, name := range slices.Sorted(maps.Keys(specs)) {
			spec := fieldsOf(specs[name])
			if spec == nil {
				lost = append(lost, field+"."+name)
				continue
			}
			spec["name"], _ = json.Marshal(name)
			if rules := inlineConditions(spec["rules"], table); len(rules) > 0 {
				spec["rules"] = rules
			}
			list = append(list, spec.text())
		}
		if d[field], err = json.Marshal(list); err != nil {
			return nil, nil, err
		}
	}
	overrideRules(d, func(rule json.RawMessage) json.RawMessage { return inlineConditions(rule, table) })
	var to map[string]string
	if _, ok := d[fieldLayers]; !ok && json.Unmarshal(d[fieldToLayer], &to) == nil {
		layers := map[string][]string{}
		for _, e := range slices.Sorted(maps.Keys(to)) {
			layers[to[e]] = append(layers[to[e]], e)
		}
		d[fieldLayers], _ = json.Marshal(layers)
	}
	out := d.text()
	if out == nil {
		return nil, nil, errors.New("the /v2 document cannot be read")
	}
	return out, lost, nil
}

func inlineConditions(text json.RawMessage, table fields) json.RawMessage {
	var rules []json.RawMessage
	if json.Unmarshal(text, &rules) != nil || rules == nil {
		return text
	}
	for i := range rules {
		rule := fieldsOf(rules[i])
		var keys []string
		if json.Unmarshal(rule[fieldConditions], &keys) != nil || keys == nil {
			continue
		}
		conditions := make([]json.RawMessage, len(keys))
		for j, k := range keys {
			if conditions[j] = table[k]; len(conditions[j]) == 0 {
				conditions[j] = json.RawMessage(`{"type":"missing_condition"}`)
			}
		}
		rule[fieldConditions], _ = json.Marshal(conditions)
		rules[i] = rule.text()
	}
	out, err := json.Marshal(rules)
	if err != nil {
		return text
	}
	return out
}
