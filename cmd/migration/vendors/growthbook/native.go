package growthbook

import (
	"encoding/json"
	"errors"
	"fmt"
)

// nativePayload is the answer of /api/features. Its fields accept and refuse the same documents as the Go SDK.
type nativePayload struct {
	Features     map[string]*nativeFeature  `json:"features"`
	SavedGroups  map[string]json.RawMessage `json:"savedGroups"`
	Bandits      json.RawMessage            `json:"contextualBandits,omitempty"`
	Experiments  json.RawMessage            `json:"experiments,omitempty"`
	Interleaving json.RawMessage            `json:"interleavings,omitempty"`
}

type nativeFeature struct {
	Default  any             `json:"defaultValue"`
	Rules    []nativeRule    `json:"rules,omitempty"`
	Metadata json.RawMessage `json:"metadata,omitempty"`
}

type nativeRule struct {
	ID         string          `json:"id,omitempty"`
	Parents    []nativeParent  `json:"parentConditions,omitempty"`
	Filters    []nativeFilter  `json:"filters,omitempty"`
	Condition  json.RawMessage `json:"condition,omitempty"`
	Force      json.RawMessage `json:"force,omitempty"`
	Variations []any           `json:"variations,omitempty"`
	// Contextual replaces Variations in a contextual bandit, so that older SDKs skip the rule.
	Contextual []any            `json:"contextualVariations,omitempty"`
	Bandit     string           `json:"contextualBanditRef,omitempty"`
	Coverage   *float64         `json:"coverage,omitempty"`
	Weights    []float64        `json:"weights,omitempty"`
	Range      *[2]float64      `json:"range,omitempty"`
	Ranges     [][2]float64     `json:"ranges,omitempty"`
	Namespace  *nativeNamespace `json:"namespace,omitempty"`
	Meta       []nativeMeta     `json:"meta,omitempty"`
	Attribute  string           `json:"hashAttribute,omitempty"`
	Version    int              `json:"hashVersion,omitempty"`
	Seed       string           `json:"seed,omitempty"`
	Key        string           `json:"key,omitempty"`
	Name       string           `json:"name,omitempty"`
	Phase      string           `json:"phase,omitempty"`
	Tracks     json.RawMessage  `json:"tracks,omitempty"`

	Fallback         string `json:"fallbackAttribute,omitempty"`
	NoSticky         bool   `json:"disableStickyBucketing,omitempty"`
	BucketVersion    int    `json:"bucketVersion,omitempty"`
	MinBucketVersion int    `json:"minBucketVersion,omitempty"`
}

type nativeParent struct {
	ID        string          `json:"id"`
	Condition json.RawMessage `json:"condition,omitempty"`
	Gate      bool            `json:"gate,omitempty"`
}

type nativeFilter struct {
	Attribute string       `json:"attribute,omitempty"`
	Seed      string       `json:"seed"`
	Version   int          `json:"hashVersion"`
	Ranges    [][2]float64 `json:"ranges"`
}

type nativeMeta struct {
	Key         string `json:"key,omitempty"`
	Name        string `json:"name,omitempty"`
	Passthrough bool   `json:"passthrough,omitempty"`
}

// nativeNamespace is written as [id, start, end].
type nativeNamespace struct {
	id         string
	start, end float64
}

var errNamespace = errors.New("a namespace is a text and two numbers")

// UnmarshalJSON implements json.Unmarshaler.
func (n *nativeNamespace) UnmarshalJSON(data []byte) error {
	var list []any
	if err := json.Unmarshal(data, &list); err != nil {
		return err
	}
	if len(list) != 3 {
		return errNamespace
	}
	var ok [3]bool
	n.id, ok[0] = list[0].(string)
	n.start, ok[1] = list[1].(float64)
	n.end, ok[2] = list[2].(float64)
	if ok != [3]bool{true, true, true} {
		return errNamespace
	}
	return nil
}

// MarshalJSON implements json.Marshaler.
func (n nativeNamespace) MarshalJSON() ([]byte, error) {
	return json.Marshal([]any{n.id, n.start, n.end})
}

func parseNative(raw []byte) (*nativePayload, error) {
	var names map[string]json.RawMessage
	if err := json.Unmarshal(raw, &names); err != nil {
		return nil, err
	}
	for name := range encryptedSections {
		var text string
		if json.Unmarshal(names[name], &text) == nil && text != "" {
			return nil, fmt.Errorf("%s cannot be read: import with the decryption key of the SDK connection", name)
		}
	}
	var p nativePayload
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	if p.Features == nil {
		return nil, errors.New("there is no \"features\"")
	}
	return &p, nil
}

// decode reads any JSON value, nil when there is none.
func decode(raw json.RawMessage) any {
	var v any
	if len(raw) == 0 || json.Unmarshal(raw, &v) != nil {
		return nil
	}
	return v
}
