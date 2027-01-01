package statsig

import (
	"bytes"
	"encoding/json"
	"errors"
	"maps"
	"slices"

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
	part
}

// part is what we keep of an object of the document next to its native fields.
type part struct {
	text  json.RawMessage
	wrong []string // the fields that the Go SDK cannot read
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
	part
}

func (s *nativeSpec) UnmarshalJSON(data []byte) error {
	type plain nativeSpec
	wrong := lenient(data, (*plain)(s))
	s.part = part{slices.Clone(data), wrong}
	return nil
}

// nativeSpecSettings are the fields kept as they are in the extra fields of the flag.
type nativeSpecSettings struct {
	Salt                string   `json:"salt"`
	IDType              string   `json:"idType"`
	Entity              string   `json:"entity"`
	ExplicitParameters  []string `json:"explicitParameters,omitzero"` // empty is not the same as none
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
	part
}

func (r *nativeRule) UnmarshalJSON(data []byte) error {
	type plain nativeRule
	wrong := lenient(data, (*plain)(r))
	r.part = part{slices.Clone(data), wrong}
	return nil
}

// nativeRuleSettings are the fields kept as they are in the extra fields of the rule.
type nativeRuleSettings struct {
	ID                string `json:"id"`
	GroupName         string `json:"groupName,omitempty"`
	IsExperimentGroup *bool  `json:"isExperimentGroup,omitempty"`
	IsControlGroup    *bool  `json:"isControlGroup,omitempty"`
	SamplingRate      *int   `json:"samplingRate,omitempty"`
}

type nativeCondition struct {
	Type             string         `json:"type"`
	Operator         orNull         `json:"operator"`
	Field            orNull         `json:"field"`
	TargetValue      any            `json:"targetValue"`
	AdditionalValues map[string]any `json:"additionalValues"`
	IDType           string         `json:"idType"`
	part
	// noBuckets is set for a list of buckets that the Go SDK compares as texts. See readBuckets.
	noBuckets bool
}

func (c *nativeCondition) UnmarshalJSON(data []byte) error {
	type plain nativeCondition
	wrong := lenient(data, (*plain)(c))
	c.part = part{slices.Clone(data), wrong}
	return nil
}

// orNull is a text that Statsig writes null when it is empty. The Python SDK drops the flags whose operator is "".
type orNull string

func (t orNull) MarshalJSON() ([]byte, error) {
	if t == "" {
		return []byte(jsonNull), nil
	}
	return json.Marshal(string(t))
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
	part
}

func (c *nativeCMAB) UnmarshalJSON(data []byte) error {
	type plain nativeCMAB
	wrong := lenient(data, (*plain)(c))
	c.part = part{slices.Clone(data), wrong}
	return nil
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
	raw, lost, err := fromV2(raw)
	if err != nil {
		return nil, err
	}
	d := nativeSpecs{}
	d.wrong = append(lenient(raw, &d), lost...)
	d.text = raw
	if slices.Contains(d.wrong, "") {
		return nil, errors.New("it is not a JSON object")
	}
	if !d.HasUpdates {
		return nil, errors.New(`"has_updates" is not true, the SDKs ignore such a document`)
	}
	return &d, nil
}

// Fields that the Go SDK knows, in lower case.
const (
	// The key in hashed_sdk_key_used is the one of the application that downloaded the document: SDKs refuse a
	// document made for another key, but not one without this field.
	knownTop = " has_updates time feature_gates dynamic_configs layer_configs cmab_configs id_lists layers diagnostics" +
		" sdk_keys_to_app_ids hashed_sdk_keys_to_app_ids hashed_sdk_keys_to_entities hashed_sdk_key_used" +
		" sdk_flags sdk_configs app_id session_replay_info id_list_contents "
	knownSpec = " name type salt enabled rules defaultvalue idtype explicitparameters entity isactive hassharedparams" +
		" targetappids forwardallexposures version usenewlayereval "
	knownAutotune = knownSpec + "samplerate higherisbetter targetinggatename groups config "
	knownRule     = " name id groupname salt passpercentage conditions returnvalue idtype configdelegate" +
		" isexperimentgroup samplingrate iscontrolgroup "
	knownCondition = " type operator field targetvalue additionalvalues idtype "
)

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

// ownExtra are the extra fields that are not sent to the SDKs as they are.
//
//nolint:gochecknoglobals
var ownExtra = []string{extraOriginal, extraFields, extraSeal, extraDisabled, extraHidden, extraNotAList}

// fromExtra is the reverse of toExtra. A name that does not exist, or a wrong type, is an error.
func fromExtra(extra map[string]any, v any) error {
	sent := map[string]any{}
	maps.Copy(sent, extra)
	for _, name := range ownExtra {
		delete(sent, name)
	}
	data, err := json.Marshal(sent)
	if err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	return decoder.Decode(v)
}
