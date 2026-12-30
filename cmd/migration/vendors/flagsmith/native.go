package flagsmith

import (
	"encoding/json"
	"fmt"
	"strings"
)

// Those types describe the environment document of Flagsmith (GET /api/v1/environment-document/).

type nativeEnvironment struct {
	ID                int              `json:"id"`
	Name              string           `json:"name"`
	APIKey            string           `json:"api_key"`
	UpdatedAt         string           `json:"updated_at"`
	Project           *nativeProject   `json:"project"`
	FeatureStates     []*nativeState   `json:"feature_states"`
	IdentityOverrides []nativeIdentity `json:"identity_overrides"`

	HideDisabledFlags *bool `json:"hide_disabled_flags,omitempty"`
	HideSensitiveData *bool `json:"hide_sensitive_data,omitempty"`
	AllowClientTraits *bool `json:"allow_client_traits,omitempty"`
	CompositeKey      *bool `json:"use_identity_composite_key_for_hashing,omitempty"`
}

type nativeProject struct {
	ID                int                 `json:"id"`
	Name              string              `json:"name"`
	HideDisabledFlags bool                `json:"hide_disabled_flags"`
	ServerOnlyIDs     []int               `json:"server_key_only_feature_ids,omitempty"`
	Organisation      *nativeOrganisation `json:"organisation"`
	Segments          []*nativeSegment    `json:"segments"`
}

type nativeOrganisation struct {
	ID               int    `json:"id"`
	Name             string `json:"name"`
	FeatureAnalytics bool   `json:"feature_analytics"`
	StopServingFlags bool   `json:"stop_serving_flags"`
	PersistTraitData bool   `json:"persist_trait_data"`
}

type nativeState struct {
	ID       any                   `json:"django_id"`
	UUID     string                `json:"featurestate_uuid,omitempty"`
	Feature  *nativeFeature        `json:"feature"`
	Enabled  bool                  `json:"enabled"`
	Value    any                   `json:"feature_state_value"`
	Segment  *nativeFeatureSegment `json:"feature_segment"`
	Options  []nativeOption        `json:"multivariate_feature_state_values"`
	Metadata map[string]any        `json:"metadata,omitempty"`
}

type nativeFeature struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
	Type string `json:"type"`
}

type nativeFeatureSegment struct {
	Priority *float64 `json:"priority"`
}

type nativeOption struct {
	ID     *int               `json:"id"`
	UUID   string             `json:"mv_fs_value_uuid,omitempty"`
	Weight weight             `json:"percentage_allocation"`
	Option *nativeOptionValue `json:"multivariate_feature_option"`
}

// weight is always written with decimals, like Flagsmith does: some SDKs copy it in the reason they give.
type weight float64

// MarshalJSON implements json.Marshaler.
func (w weight) MarshalJSON() ([]byte, error) {
	data, err := json.Marshal(float64(w))
	if err == nil && !strings.ContainsAny(string(data), ".e") {
		data = append(data, ".0"...)
	}
	return data, err
}

type nativeOptionValue struct {
	ID    int    `json:"id,omitempty"`
	Value any    `json:"value"`
	Key   string `json:"key,omitempty"`
}

type nativeSegment struct {
	ID     int            `json:"id"`
	Name   string         `json:"name"`
	Rules  []nativeRule   `json:"rules"`
	States []*nativeState `json:"feature_states"`
}

type nativeRule struct {
	Type       string            `json:"type"`
	Rules      []nativeRule      `json:"rules"`
	Conditions []nativeCondition `json:"conditions"`
}

type nativeCondition struct {
	Operator string `json:"operator"`
	Value    any    `json:"value"`
	Property string `json:"property_"`
}

type nativeIdentity struct {
	Identifier  string         `json:"identifier"`
	Environment string         `json:"environment_api_key"`
	CreatedDate string         `json:"created_date"`
	UUID        string         `json:"identity_uuid"`
	Composite   string         `json:"composite_key"`
	Traits      []any          `json:"identity_traits"`
	Features    []*nativeState `json:"identity_features"`
}

func parseNative(raw []byte) (*nativeEnvironment, error) {
	var env nativeEnvironment
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, err
	}
	if env.Project == nil {
		return nil, fmt.Errorf(`no "project"`)
	}
	if env.APIKey == "" {
		return nil, fmt.Errorf(`no "api_key"`)
	}
	states := func(where string, list []*nativeState) error {
		for i, s := range list {
			if s == nil || s.Feature == nil || s.Feature.Name == "" {
				return fmt.Errorf("%s: feature state %d has no feature", where, i)
			}
			for _, o := range s.Options {
				if o.Option == nil {
					return fmt.Errorf("%s: feature %q has an empty multivariate option", where, s.Feature.Name)
				}
			}
		}
		return nil
	}
	if err := states("environment", env.FeatureStates); err != nil {
		return nil, err
	}
	for i, s := range env.Project.Segments {
		if s == nil {
			return nil, fmt.Errorf("segment %d is empty", i)
		}
		if err := states(fmt.Sprintf("segment %d", s.ID), s.States); err != nil {
			return nil, err
		}
	}
	for _, id := range env.IdentityOverrides {
		if err := states("identity override", id.Features); err != nil {
			return nil, err
		}
	}
	return &env, nil
}

// hashKey is what the bucketing of the multivariate options starts from.
func (s *nativeState) hashKey() string {
	switch id := s.ID.(type) {
	case float64:
		if id != 0 {
			return plain(id)
		}
	case string:
		if id != "" {
			return id
		}
	}
	return s.UUID
}

func (s *nativeState) experiment() map[string]any {
	e, _ := s.Metadata[extraExperiment].(map[string]any)
	return e
}

func isHex(s string) bool { return strings.Trim(s, "0123456789abcdefABCDEF") == "" }
