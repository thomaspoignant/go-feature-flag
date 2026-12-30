package statsig

import (
	"encoding/json"
	"fmt"
	"strconv"
)

// OriginalV2 writes a document of /v1/download_config_specs, plus its "id_list_contents", as the
// /v2/download_config_specs document that Statsig sends to the SDKs built on its shared core. It exists to check the
// one of vendors/statsig, and shares nothing with it. Statsig does not publish the format: this follows the types that
// the source of the core (statsig-python-core 0.26.0, spec_types.rs and cmab_types.rs) can read.
//
//   - specs are indexed by name, conditions are in one table and rules have their keys there;
//   - experiments have the name of their layer, instead of layers with the names of their experiments;
//   - an additional value is always a text;
//   - the core reads the rules of a disabled spec, so that Statsig cannot send any.
func OriginalV2(raw []byte) ([]byte, error) {
	var d obj
	if err := json.Unmarshal(raw, &d); err != nil {
		return nil, err
	}
	delete(d, "id_list_contents")
	conditions := obj{}
	for _, group := range []string{"feature_gates", "dynamic_configs", "layer_configs"} {
		specs, _ := d[group].([]any)
		byName := obj{}
		for _, one := range specs {
			s, ok := one.(obj)
			if !ok {
				return nil, fmt.Errorf("%s: a spec is not an object", group)
			}
			byName[fmt.Sprint(s["name"])] = s
			rules, _ := s["rules"].([]any)
			if s["enabled"] != true {
				rules = nil
			}
			kept := []any{}
			for _, one := range rules {
				r, ok := one.(obj)
				if !ok {
					return nil, fmt.Errorf("%s: a rule is not an object", group)
				}
				r["conditions"] = tableKeys(r["conditions"], conditions)
				kept = append(kept, r)
			}
			s["rules"] = kept
			delete(s, "name")
		}
		d[group] = byName
	}
	d["condition_map"] = conditions
	layerOf := obj{}
	layers, _ := d["layers"].(obj)
	for layer, experiments := range layers {
		list, _ := experiments.([]any)
		for _, e := range list {
			layerOf[fmt.Sprint(e)] = layer
		}
	}
	d["experiment_to_layer"] = layerOf
	delete(d, "layers")
	return json.Marshal(d)
}

func tableKeys(list any, table obj) []any {
	keys := []any{}
	conditions, _ := list.([]any)
	for _, one := range conditions {
		c, ok := one.(obj)
		if !ok {
			continue
		}
		if more, ok := c["additionalValues"].(obj); ok {
			for k, v := range more {
				more[k] = fmt.Sprint(v)
			}
		}
		key := strconv.Itoa(len(table))
		table[key] = c
		keys = append(keys, key)
	}
	return keys
}
