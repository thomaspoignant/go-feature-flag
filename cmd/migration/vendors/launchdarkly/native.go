package launchdarkly

import (
	"encoding/json"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
)

// The native types below follow the document that LaunchDarkly sends to its server SDKs (GET /sdk/latest-all).
// Numbers are float64 because the SDKs accept 1.0 where an integer is expected, and drop the decimals.

type nativeData struct {
	Flags    map[string]*nativeFlag    `json:"flags"`
	Segments map[string]*nativeSegment `json:"segments"`
}

type nativeFlag struct {
	Key                    string             `json:"key"`
	Version                float64            `json:"version"`
	On                     bool               `json:"on"`
	Prerequisites          []nativePrereq     `json:"prerequisites"`
	Targets                []nativeTarget     `json:"targets"`
	ContextTargets         []nativeTarget     `json:"contextTargets"`
	Rules                  []nativeRule       `json:"rules"`
	Fallthrough            nativeServe        `json:"fallthrough"`
	OffVariation           *float64           `json:"offVariation"`
	Variations             nativeValues       `json:"variations"`
	Salt                   string             `json:"salt"`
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

type nativePrereq struct {
	Key       string  `json:"key"`
	Variation float64 `json:"variation"`
}

type nativeTarget struct {
	ContextKind string   `json:"contextKind,omitempty"`
	Values      []string `json:"values"`
	Variation   float64  `json:"variation"`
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
	Variations  []nativeWeight `json:"variations"`
}

type nativeWeight struct {
	Variation float64 `json:"variation"`
	Weight    float64 `json:"weight"`
	Untracked bool    `json:"untracked,omitempty"`
}

type nativeRule struct {
	nativeServe
	ID          string         `json:"id,omitempty"`
	Clauses     []nativeClause `json:"clauses"`
	TrackEvents bool           `json:"trackEvents"`
}

type nativeClause struct {
	ContextKind string `json:"contextKind,omitempty"`
	Attribute   string `json:"attribute"`
	Op          string `json:"op"`
	Values      []any  `json:"values"`
	Negate      bool   `json:"negate"`
}

type nativeSegment struct {
	Key                  string                `json:"key"`
	Version              float64               `json:"version"`
	Included             []string              `json:"included"`
	Excluded             []string              `json:"excluded"`
	IncludedContexts     []nativeSegmentTarget `json:"includedContexts,omitempty"`
	ExcludedContexts     []nativeSegmentTarget `json:"excludedContexts,omitempty"`
	Salt                 string                `json:"salt"`
	Rules                []nativeSegmentRule   `json:"rules"`
	Unbounded            bool                  `json:"unbounded,omitempty"`
	UnboundedContextKind *string               `json:"unboundedContextKind,omitempty"`
	Generation           *float64              `json:"generation,omitempty"`
	Deleted              bool                  `json:"deleted"`
}

type nativeSegmentTarget struct {
	ContextKind string   `json:"contextKind,omitempty"`
	Values      []string `json:"values"`
}

type nativeSegmentRule struct {
	ID                 string         `json:"id,omitempty"`
	Clauses            []nativeClause `json:"clauses"`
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
