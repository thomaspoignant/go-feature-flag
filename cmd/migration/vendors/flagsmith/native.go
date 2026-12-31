package flagsmith

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"strings"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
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
	ID       nativeValue           `json:"django_id"`
	UUID     string                `json:"featurestate_uuid,omitempty"`
	Feature  *nativeFeature        `json:"feature"`
	Enabled  bool                  `json:"enabled"`
	Value    nativeValue           `json:"feature_state_value"`
	Segment  *nativeFeatureSegment `json:"feature_segment"`
	Options  []nativeOption        `json:"multivariate_feature_state_values"`
	Metadata map[string]any        `json:"metadata,omitempty"`
}

type nativeFeature struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
	Type string `json:"type"`
}

// UnmarshalJSON implements json.Unmarshaler. A name can be empty, but not missing.
func (f *nativeFeature) UnmarshalJSON(data []byte) error {
	var doc struct {
		ID   int     `json:"id"`
		Name *string `json:"name"`
		Type string  `json:"type"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return fmt.Errorf("feature: %w", err)
	}
	if doc.Name == nil {
		return errors.New("a feature has no name")
	}
	f.ID, f.Name, f.Type = doc.ID, *doc.Name, doc.Type
	return nil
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
	if err == nil && !bytes.ContainsAny(data, ".e") {
		data = append(data, ".0"...)
	}
	return data, err
}

type nativeOptionValue struct {
	ID    int         `json:"id,omitempty"`
	Value nativeValue `json:"value"`
	Key   *string     `json:"key,omitempty"`
}

// nativeValue is the value of a feature. It keeps every digit of the large whole numbers.
type nativeValue struct {
	v any
	// decimals says that a whole number is written with decimals, like 5.0: some languages give it another type.
	decimals bool
}

// UnmarshalJSON implements json.Unmarshaler.
func (n *nativeValue) UnmarshalJSON(data []byte) (err error) {
	if n.v, err = flagfile.DecodeValue(data); err != nil {
		return err
	}
	f, ok := n.v.(float64)
	n.decimals = ok && f == math.Trunc(f) && math.Abs(f) < 1e21 && bytes.ContainsAny(data, ".eE")
	return nil
}

// MarshalJSON implements json.Marshaler.
func (n nativeValue) MarshalJSON() ([]byte, error) {
	data, err := json.Marshal(n.v)
	if _, ok := n.v.(float64); ok && n.decimals && err == nil && !bytes.ContainsAny(data, ".e") {
		data = append(data, ".0"...)
	}
	return data, err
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
	Traits      []nativeTrait  `json:"identity_traits"`
	Features    []*nativeState `json:"identity_features"`
}

type nativeTrait struct {
	Key   string      `json:"trait_key"`
	Value nativeValue `json:"trait_value"`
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
			if s == nil || s.Feature == nil {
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
	switch id := s.ID.v.(type) {
	case float64:
		if id != 0 {
			return plain(id)
		}
	case json.Number:
		return id.String()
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

const fieldInExperiment = "in_experiment"

// completeExperiment gives the fields that every SDK needs. An empty experiment is none for them.
func completeExperiment(e map[string]any) map[string]any {
	if len(e) == 0 {
		return e
	}
	e = maps.Clone(e)
	for field, empty := range map[string]any{fieldID: 0.0, fieldName: "", fieldInExperiment: false} {
		if !experimentField(field, e[field]) {
			e[field] = empty
		}
	}
	return e
}

func checkExperiment(v any) (map[string]any, error) {
	e, ok := v.(map[string]any)
	if !ok {
		return nil, errors.New("extra.experiment needs the fields id, name and in_experiment")
	}
	if len(e) == 0 {
		return e, nil
	}
	for _, field := range []string{fieldID, fieldName, fieldInExperiment} {
		if !experimentField(field, e[field]) {
			return nil, fmt.Errorf("extra.experiment.%s is missing or invalid, the SDKs of Flagsmith would fail for every "+
				"user: id is a whole number, name a text and in_experiment true or false", field)
		}
	}
	return e, nil
}

func experimentField(field string, v any) (ok bool) {
	switch field {
	case fieldName:
		_, ok = v.(string)
	case fieldInExperiment:
		_, ok = v.(bool)
	default:
		switch n := v.(type) {
		case int:
			return true
		case float64:
			return n == math.Trunc(n) && math.Abs(n) <= maxWhole
		}
	}
	return ok
}

func isHex(s string) bool { return strings.Trim(s, "0123456789abcdefABCDEF") == "" }
