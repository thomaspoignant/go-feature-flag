package launchdarkly

import (
	"encoding/json"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
)

// The native types below follow the document that LaunchDarkly sends to its server SDKs (GET /sdk/latest-all).
// Numbers are float64 because the SDKs accept 1.0 where an integer is expected, and drop the decimals.
// LaunchDarkly always sends the fields marked as required, and at least one SDK needs each of them.
// The Rust one answers with an error when a field marked as not null is null.

type nativeData struct {
	Flags    map[string]*nativeFlag    `json:"flags"`
	Segments map[string]*nativeSegment `json:"segments"`
}

type nativeFlag struct {
	Key                    string             `json:"key" sdk:"required"`
	Version                float64            `json:"version" sdk:"required"`
	On                     bool               `json:"on" sdk:"required"`
	Prerequisites          []nativePrereq     `json:"prerequisites"`
	Targets                []nativeTarget     `json:"targets"`
	ContextTargets         []nativeTarget     `json:"contextTargets"`
	Rules                  []nativeRule       `json:"rules"`
	Fallthrough            nativeServe        `json:"fallthrough" sdk:"required"`
	OffVariation           *float64           `json:"offVariation"`
	Variations             nativeValues       `json:"variations"`
	Salt                   string             `json:"salt" sdk:"required"`
	ClientSideAvailability map[string]any     `json:"clientSideAvailability,omitzero"`
	ClientSide             bool               `json:"clientSide"`
	TrackEvents            bool               `json:"trackEvents"`
	TrackEventsFallthrough bool               `json:"trackEventsFallthrough"`
	DebugEventsUntilDate   *float64           `json:"debugEventsUntilDate"`
	Deleted                bool               `json:"deleted"`
	ExcludeFromSummaries   bool               `json:"excludeFromSummaries,omitempty"`
	SamplingRatio          *float64           `json:"samplingRatio,omitempty"`
	Migration              map[string]float64 `json:"migration,omitempty"`
}

// nativeValues are the values of a flag, with every digit of their numbers.
type nativeValues []any

// UnmarshalJSON implements json.Unmarshaler.
func (v *nativeValues) UnmarshalJSON(data []byte) error {
	var list []json.RawMessage
	if err := json.Unmarshal(data, &list); err != nil {
		return err
	}
	*v = make(nativeValues, len(list))
	for i, raw := range list {
		value, err := flagfile.DecodeValue(raw)
		if err != nil {
			return err
		}
		(*v)[i] = value
	}
	return nil
}

// clauseValues are the values of a condition. The whole numbers that a float64 cannot give back stay a json.Number.
type clauseValues []any

// UnmarshalJSON implements json.Unmarshaler.
func (v *clauseValues) UnmarshalJSON(data []byte) error {
	var list []json.RawMessage
	if err := json.Unmarshal(data, &list); err != nil || list == nil {
		*v = nil
		return err
	}
	*v = make(clauseValues, len(list))
	for i, raw := range list {
		value, err := flagfile.DecodeValue(raw)
		if err != nil {
			return err
		}
		if text := string(raw); hugeInteger(text) {
			value = json.Number(text)
		}
		if _, ok := value.(json.Number); !ok {
			value = flagfile.Rounded(value)
		}
		(*v)[i] = value
	}
	return nil
}

type nativePrereq struct {
	Key       string  `json:"key" sdk:"required"`
	Variation float64 `json:"variation" sdk:"required"`
}

type nativeTarget struct {
	ContextKind string   `json:"contextKind,omitempty"`
	Values      []string `json:"values" sdk:"required"`
	Variation   float64  `json:"variation" sdk:"required"`
}

type nativeServe struct {
	Variation *float64       `json:"variation,omitempty"`
	Rollout   *nativeRollout `json:"rollout,omitempty"`
}

type nativeRollout struct {
	Kind        string         `json:"kind,omitempty"`
	ContextKind string         `json:"contextKind,omitempty"`
	BucketBy    string         `json:"bucketBy,omitempty"`
	Seed        *float64       `json:"seed,omitempty"`
	Variations  []nativeWeight `json:"variations" sdk:"required"`
}

type nativeWeight struct {
	Variation float64 `json:"variation" sdk:"required"`
	Weight    float64 `json:"weight" sdk:"required"`
	Untracked bool    `json:"untracked,omitempty" sdk:"not null"`
}

type nativeRule struct {
	nativeServe
	ID          string         `json:"id,omitempty"`
	Clauses     []nativeClause `json:"clauses" sdk:"required"`
	TrackEvents bool           `json:"trackEvents"`
}

type nativeClause struct {
	ContextKind string       `json:"contextKind,omitempty"`
	Attribute   string       `json:"attribute" sdk:"required"`
	Op          string       `json:"op" sdk:"required"`
	Values      clauseValues `json:"values" sdk:"required"`
	Negate      bool         `json:"negate"`
}

type nativeSegment struct {
	Key                  string                `json:"key" sdk:"required"`
	Version              float64               `json:"version" sdk:"required"`
	Included             []string              `json:"included"`
	Excluded             []string              `json:"excluded"`
	IncludedContexts     []nativeSegmentTarget `json:"includedContexts,omitempty"`
	ExcludedContexts     []nativeSegmentTarget `json:"excludedContexts,omitempty"`
	Salt                 string                `json:"salt" sdk:"required"`
	Rules                []nativeSegmentRule   `json:"rules"`
	Unbounded            bool                  `json:"unbounded,omitempty"`
	UnboundedContextKind *string               `json:"unboundedContextKind,omitempty"`
	Generation           *float64              `json:"generation,omitempty"`
	Deleted              bool                  `json:"deleted"`
}

type nativeSegmentTarget struct {
	ContextKind string   `json:"contextKind,omitempty"`
	Values      []string `json:"values" sdk:"required"`
}

type nativeSegmentRule struct {
	ID                 string         `json:"id,omitempty"`
	Clauses            []nativeClause `json:"clauses" sdk:"required"`
	Weight             *float64       `json:"weight,omitempty"`
	BucketBy           string         `json:"bucketBy,omitempty"`
	RolloutContextKind string         `json:"rolloutContextKind,omitempty"`
}

func parseNative(raw []byte) (*nativeData, error) {
	var d nativeData
	if err := json.Unmarshal(raw, &d); err != nil {
		return nil, err
	}
	return &d, nil
}
