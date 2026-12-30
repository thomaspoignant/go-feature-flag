package statsig

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
)

// The native types below follow the document that Statsig sends to its server SDKs
// (GET /v1/download_config_specs). The types of the fields are those of the official Go SDK, so that a document it
// refuses is refused here too.

type nativeSpecs struct {
	HasUpdates     bool                  `json:"has_updates"`
	Time           int64                 `json:"time"`
	FeatureGates   []nativeSpec          `json:"feature_gates"`
	DynamicConfigs []nativeSpec          `json:"dynamic_configs"`
	LayerConfigs   []nativeSpec          `json:"layer_configs"`
	CMABConfigs    map[string]nativeCMAB `json:"cmab_configs,omitempty"`
	IDLists        map[string]bool       `json:"id_lists"`
	nativeSettings
	// IDListContents is not sent by Statsig, which has one more endpoint for the lists. The import command adds it:
	// for each list, the hashed ids in their order.
	IDListContents map[string][]string `json:"id_list_contents,omitempty"`
}

// nativeSettings are the fields kept as they are in the extra fields of the flag file.
type nativeSettings struct {
	Layers                  map[string][]string       `json:"layers,omitempty"`
	Diagnostics             map[string]int            `json:"diagnostics,omitempty"`
	SDKKeysToAppIDs         map[string]string         `json:"sdk_keys_to_app_ids,omitempty"`
	HashedSDKKeysToAppIDs   map[string]string         `json:"hashed_sdk_keys_to_app_ids,omitempty"`
	HashedSDKKeysToEntities map[string]nativeEntities `json:"hashed_sdk_keys_to_entities,omitempty"`
	SDKFlags                map[string]bool           `json:"sdk_flags,omitempty"`
	SDKConfigs              map[string]any            `json:"sdk_configs,omitempty"`
	AppID                   *string                   `json:"app_id,omitempty"`
	SessionReplayInfo       *nativeReplay             `json:"session_replay_info,omitempty"`
}

type nativeEntities struct {
	Configs []string `json:"configs"`
	Gates   []string `json:"gates"`
}

type nativeReplay struct {
	SamplingRate     *float64                       `json:"sampling_rate,omitempty"`
	TargetingGate    *string                        `json:"targeting_gate,omitempty"`
	RecordingBlocked *bool                          `json:"recording_blocked,omitempty"`
	EventTriggers    map[string]nativeReplayTrigger `json:"session_recording_event_triggers,omitempty"`
	ExposureTriggers map[string]nativeReplayTrigger `json:"session_recording_exposure_triggers,omitempty"`
}

type nativeReplayTrigger struct {
	SamplingRate *float64  `json:"sampling_rate,omitempty"`
	Values       *[]string `json:"values,omitempty"`
}

type nativeSpec struct {
	Name         string          `json:"name"`
	Type         string          `json:"type"`
	Enabled      bool            `json:"enabled"`
	Rules        []nativeRule    `json:"rules"`
	DefaultValue json.RawMessage `json:"defaultValue"`
	nativeSpecSettings
}

// nativeSpecSettings are the fields kept as they are in the extra fields of the flag.
type nativeSpecSettings struct {
	Salt                string   `json:"salt"`
	IDType              string   `json:"idType"`
	Entity              string   `json:"entity"`
	ExplicitParameters  []string `json:"explicitParameters,omitempty"`
	IsActive            *bool    `json:"isActive,omitempty"`
	HasSharedParams     *bool    `json:"hasSharedParams,omitempty"`
	TargetAppIDs        []string `json:"targetAppIDs,omitempty"`
	ForwardAllExposures *bool    `json:"forwardAllExposures,omitempty"`
	Version             *int     `json:"version,omitempty"`
	// UseNewLayerEval only exists for the SDKs built on the shared core.
	UseNewLayerEval *bool `json:"useNewLayerEval,omitempty"`
}

type nativeRule struct {
	Name           string            `json:"name"`
	Salt           *string           `json:"salt,omitempty"`
	PassPercentage float64           `json:"passPercentage"`
	Conditions     []nativeCondition `json:"conditions"`
	ReturnValue    json.RawMessage   `json:"returnValue"`
	IDType         string            `json:"idType"`
	ConfigDelegate string            `json:"configDelegate,omitempty"`
	nativeRuleSettings
}

// nativeRuleSettings are the fields kept as they are in the extra fields of the rule.
type nativeRuleSettings struct {
	ID                string `json:"id"`
	GroupName         string `json:"groupName,omitempty"`
	IsExperimentGroup *bool  `json:"isExperimentGroup,omitempty"`
	IsControlGroup    *bool  `json:"isControlGroup,omitempty"`
	SamplingRate      *int   `json:"samplingRate,omitempty"`
	// EmptySalt is not a field of Statsig: the document has an empty salt, that SDKs do not understand the same way.
	EmptySalt bool `json:"emptySalt,omitempty"`
}

type nativeCondition struct {
	Type             string         `json:"type"`
	Operator         string         `json:"operator"`
	Field            string         `json:"field"`
	TargetValue      any            `json:"targetValue"`
	AdditionalValues map[string]any `json:"additionalValues"`
	IDType           string         `json:"idType"`
}

// nativeCMAB is an Autotune AI experiment, a contextual multi-armed bandit.
type nativeCMAB struct {
	Name              string                     `json:"name,omitempty"`
	Enabled           bool                       `json:"enabled"`
	DefaultValue      json.RawMessage            `json:"defaultValue"`
	SampleRate        float64                    `json:"sampleRate"`
	HigherIsBetter    bool                       `json:"higherIsBetter"`
	TargetingGateName *string                    `json:"targetingGateName,omitempty"`
	Groups            []nativeGroup              `json:"groups"`
	Config            map[string]nativeGroupStat `json:"config,omitzero"` // empty is not the same as none
	nativeSpecSettings
}

type nativeGroup struct {
	Name            string          `json:"name"`
	ID              string          `json:"id"`
	ParameterValues json.RawMessage `json:"parameterValues"`
}

type nativeGroupStat struct {
	Alpha              float64                       `json:"alpha"`
	Intercept          float64                       `json:"intercept"`
	Records            int64                         `json:"records"`
	WeightsNumerical   map[string]float64            `json:"weightsNumerical"`
	WeightsCategorical map[string]map[string]float64 `json:"weightsCategorical"`
}

func parseNative(raw []byte) (*nativeSpecs, error) {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		return nil, err
	}
	if _, ok := top["condition_map"]; ok {
		return nil, errors.New("this is the v2 format, use the document of /v1/download_config_specs")
	}
	var d nativeSpecs
	if err := json.Unmarshal(raw, &d); err != nil {
		return nil, err
	}
	if !d.HasUpdates {
		return nil, errors.New(`"has_updates" is not true, the SDKs ignore such a document`)
	}
	return &d, nil
}

// unknownFields lists the fields of the document that are not kept, once each. It also tells if a condition has a whole
// number that a float64 rounds.
func unknownFields(raw []byte) (out []string, rounded bool) {
	known := map[string]string{
		"": " has_updates time feature_gates dynamic_configs layer_configs cmab_configs id_lists layers diagnostics" +
			" sdk_keys_to_app_ids hashed_sdk_keys_to_app_ids hashed_sdk_keys_to_entities hashed_sdk_key_used" +
			" sdk_flags sdk_configs app_id session_replay_info id_list_contents ",
		"spec": " name type salt enabled rules defaultvalue idtype explicitparameters entity isactive hassharedparams" +
			" targetappids forwardallexposures version usenewlayereval samplerate higherisbetter" +
			" targetinggatename groups config ",
		"rule": " name id groupname salt passpercentage conditions returnvalue idtype configdelegate" +
			" isexperimentgroup samplingrate iscontrolgroup ",
		"condition": " type operator field targetvalue additionalvalues idtype ",
	}
	seen := map[string]bool{}
	check := func(level string, o map[string]json.RawMessage) {
		for k := range o {
			if strings.Contains(known[level], " "+strings.ToLower(k)+" ") || seen[level+"."+k] {
				continue
			}
			seen[level+"."+k] = true
			out = append(out, strings.TrimPrefix(level+"."+k, "."))
		}
	}
	each := func(data json.RawMessage, visit func(map[string]json.RawMessage)) {
		var list []map[string]json.RawMessage
		if json.Unmarshal(data, &list) == nil {
			for _, o := range list {
				visit(o)
			}
		}
	}
	var top map[string]json.RawMessage
	_ = json.Unmarshal(raw, &top) // already parsed once
	check("", top)
	for _, k := range []string{"feature_gates", "dynamic_configs", "layer_configs"} {
		each(top[k], func(spec map[string]json.RawMessage) {
			check("spec", spec)
			each(spec["rules"], func(rule map[string]json.RawMessage) {
				check("rule", rule)
				each(rule["conditions"], func(c map[string]json.RawMessage) {
					check("condition", c)
					v, err := flagfile.DecodeValue(c["targetValue"])
					rounded = rounded || err == nil && !reflect.DeepEqual(v, flagfile.Rounded(v))
				})
			})
		})
	}
	return out, rounded
}

// object reads a value the way the SDK does: anything but an object becomes an empty object. It keeps every digit.
func object(raw json.RawMessage) map[string]any {
	v, err := flagfile.DecodeValue(raw)
	if m, ok := v.(map[string]any); err == nil && ok {
		return m
	}
	return map[string]any{}
}

// toExtra writes a struct as extra fields, without the empty ones. An empty target app is not the same as none.
func toExtra(v any) map[string]any {
	data, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	var m map[string]any
	if json.Unmarshal(data, &m) != nil {
		return nil
	}
	for k, x := range m {
		if (x == "" && k != "app_id") || x == nil {
			delete(m, k)
		}
	}
	if len(m) == 0 {
		return nil
	}
	return m
}

// fromExtra is the reverse of toExtra. An edited field with a wrong type is an error.
func fromExtra(extra map[string]any, v any) error {
	data, err := json.Marshal(extra)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, v)
}
