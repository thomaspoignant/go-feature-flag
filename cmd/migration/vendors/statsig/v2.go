package statsig

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
)

// The SDKs built on the shared core (statsig-node-core, statsig-python-core, statsig-go-core, ...) use another
// layout, "v2": specs are indexed by name, and the conditions are stored once and referenced by the rules.

type specsV2 struct {
	HasUpdates        bool                       `json:"has_updates"`
	Time              int64                      `json:"time"`
	FeatureGates      map[string]specV2          `json:"feature_gates"`
	DynamicConfigs    map[string]specV2          `json:"dynamic_configs"`
	LayerConfigs      map[string]specV2          `json:"layer_configs"`
	CMABConfigs       map[string]nativeCMAB      `json:"cmab_configs,omitempty"`
	ConditionMap      map[string]nativeCondition `json:"condition_map"`
	ExperimentToLayer map[string]string          `json:"experiment_to_layer"`
	IDLists           map[string]bool            `json:"id_lists"`
	nativeSettings
}

type specV2 struct {
	nativeSpec
	Rules []ruleV2 `json:"rules"`
}

type ruleV2 struct {
	nativeRule
	Conditions []string `json:"conditions"`
}

func renderV2(file *flagfile.File, now int64) ([]byte, error) {
	d, err := render(file)
	if err != nil {
		return nil, err
	}
	out := specsV2{
		HasUpdates: true, Time: now, CMABConfigs: autotunesV2(d.CMABConfigs), IDLists: d.IDLists,
		nativeSettings: d.nativeSettings,
		ConditionMap:   map[string]nativeCondition{}, ExperimentToLayer: map[string]string{},
	}
	for layer, experiments := range d.Layers {
		for _, e := range experiments {
			out.ExperimentToLayer[e] = layer
		}
	}
	for _, group := range []struct {
		to   *map[string]specV2
		from []nativeSpec
	}{{&out.FeatureGates, d.FeatureGates}, {&out.DynamicConfigs, d.DynamicConfigs}, {&out.LayerConfigs, d.LayerConfigs}} {
		*group.to = make(map[string]specV2, len(group.from))
		for i := range group.from {
			s, err := out.spec(&group.from[i])
			if err != nil {
				return nil, err
			}
			(*group.to)[s.Name] = s
		}
	}
	return json.Marshal(out)
}

// autotunesV2 adds what the core cannot do without: it refuses the whole document when one of these fields is missing.
func autotunesV2(all map[string]nativeCMAB) map[string]nativeCMAB {
	for name, c := range all {
		if c.Version == nil {
			c.Version = flagfile.Ptr(0)
		}
		for id, stats := range c.Config {
			if stats.WeightsNumerical == nil {
				stats.WeightsNumerical = map[string]float64{}
			}
			if stats.WeightsCategorical == nil {
				stats.WeightsCategorical = map[string]map[string]float64{}
			}
			c.Config[id] = stats
		}
		all[name] = c
	}
	return all
}

func (d *specsV2) spec(s *nativeSpec) (specV2, error) {
	out := specV2{nativeSpec: *s, Rules: []ruleV2{}}
	if !s.Enabled {
		return out, nil // the core reads the rules of a disabled spec
	}
	for i := range s.Rules {
		r := ruleV2{nativeRule: s.Rules[i], Conditions: []string{}}
		for _, c := range s.Rules[i].Conditions {
			data, err := json.Marshal(c)
			if err != nil {
				return out, fmt.Errorf("condition of %q: %w", s.Name, err)
			}
			sum := sha256.Sum256(data)
			id := hex.EncodeToString(sum[:8])
			d.ConditionMap[id] = c
			r.Conditions = append(r.Conditions, id)
		}
		out.Rules = append(out.Rules, r)
	}
	return out, nil
}
