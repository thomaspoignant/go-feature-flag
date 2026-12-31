//nolint:goconst // names of the documents of the vendor, written here without the code that they check
package statsig

import (
	"encoding/json"
	"strconv"
)

type raws = map[string]json.RawMessage

// OriginalV2 writes a document of /v1/download_config_specs, plus its "id_list_contents", as the
// /v2/download_config_specs document that Statsig sends to the SDKs built on its shared core. It exists to check the
// one of vendors/statsig, and shares nothing with it. Statsig does not publish the format, this is the layout that the
// core (statsig-python-core 0.26.0) reads.
//
// It only moves texts: specs are indexed by name, conditions are in one table and rules have their keys there, and
// experiments have the name of their layer. Whatever is in the original, null, missing or of a wrong type, stays.
func OriginalV2(raw []byte) ([]byte, error) {
	var d raws
	if err := json.Unmarshal(raw, &d); err != nil {
		return nil, err
	}
	delete(d, "id_list_contents")
	delete(d, "hashed_sdk_key_used")
	table := raws{}
	for _, group := range []string{"feature_gates", "dynamic_configs", "layer_configs"} {
		var specs []raws
		if json.Unmarshal(d[group], &specs) != nil || specs == nil {
			continue
		}
		byName := raws{}
		for _, s := range specs {
			var name string
			_ = json.Unmarshal(s["name"], &name)
			if rules, ok := s["rules"]; ok {
				s["rules"] = rulesV2(rules, table)
			}
			byName[name] = text(s)
		}
		d[group] = text(byName)
	}
	var overrides raws // the rules that give another flag to some users
	if json.Unmarshal(d["override_rules"], &overrides) == nil && overrides != nil {
		for name, rule := range overrides {
			var one []json.RawMessage
			if json.Unmarshal(rulesV2(text([]json.RawMessage{rule}), table), &one) == nil && len(one) == 1 {
				overrides[name] = one[0]
			}
		}
		d["override_rules"] = text(overrides)
	}
	d["condition_map"] = text(table)
	var layers map[string][]string
	_ = json.Unmarshal(d["layers"], &layers)
	layerOf := map[string]string{}
	for layer, experiments := range layers {
		for _, e := range experiments {
			layerOf[e] = layer
		}
	}
	d["experiment_to_layer"] = text(layerOf)
	var autotunes map[string]raws
	if json.Unmarshal(d["cmab_configs"], &autotunes) == nil && autotunes != nil {
		for _, a := range autotunes {
			completeAutotune(a)
		}
		d["cmab_configs"] = text(autotunes)
	}
	return json.Marshal(d)
}

func text(v any) json.RawMessage {
	out, err := json.Marshal(v)
	if err != nil {
		return json.RawMessage("null")
	}
	return out
}

func rulesV2(list json.RawMessage, table raws) json.RawMessage {
	var rules []json.RawMessage
	if json.Unmarshal(list, &rules) != nil || rules == nil {
		return list
	}
	for i := range rules {
		var rule raws
		if json.Unmarshal(rules[i], &rule) != nil || rule == nil {
			continue
		}
		var conditions []json.RawMessage
		if json.Unmarshal(rule["conditions"], &conditions) != nil || conditions == nil {
			continue
		}
		keys := []string{}
		for _, c := range conditions {
			key := strconv.Itoa(len(table))
			table[key] = textValues(c)
			keys = append(keys, key)
		}
		rule["conditions"] = text(keys)
		rules[i] = text(rule)
	}
	return text(rules)
}

// textValues writes the additional values as texts, a document of /v2 cannot have anything else.
func textValues(c json.RawMessage) json.RawMessage {
	var all, more raws
	if json.Unmarshal(c, &all) != nil || json.Unmarshal(all["additionalValues"], &more) != nil || more == nil {
		return c
	}
	for k, v := range more {
		var s string
		if json.Unmarshal(v, &s) != nil || string(v) == "null" {
			more[k] = text(string(v))
		}
	}
	all["additionalValues"] = text(more)
	return text(all)
}

// completeAutotune adds what a document of /v2 always has: the core refuses the whole document without it.
func completeAutotune(a raws) {
	if v := string(a["version"]); v == "" || v == "null" {
		a["version"] = json.RawMessage("0")
	}
	var config map[string]raws
	if json.Unmarshal(a["config"], &config) != nil || config == nil {
		return
	}
	for _, s := range config {
		for _, k := range []string{"weightsNumerical", "weightsCategorical"} {
			if v := string(s[k]); s != nil && (v == "" || v == "null") {
				s[k] = json.RawMessage("{}")
			}
		}
	}
	a["config"] = text(config)
}
