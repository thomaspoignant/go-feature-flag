package flipt

import (
	"encoding/json"
	"errors"
	"fmt"
)

const (
	typeVariant = "VARIANT_FLAG_TYPE"
	typeBoolean = "BOOLEAN_FLAG_TYPE"

	matchAll = "ALL_SEGMENT_MATCH_TYPE"
	matchAny = "ANY_SEGMENT_MATCH_TYPE"

	operatorAnd = "AND_SEGMENT_OPERATOR"
	operatorOr  = "OR_SEGMENT_OPERATOR"

	rolloutSegment   = "SEGMENT_ROLLOUT_TYPE"
	rolloutThreshold = "THRESHOLD_ROLLOUT_TYPE"
)

// The snapshot of a namespace, as downloaded by the SDKs that evaluate locally.
type (
	nativeSnapshot struct {
		Namespace *nativeNamespace `json:"namespace"`
		Flags     []*nativeFlag    `json:"flags"`
		// Version is written by Fetch, Flipt does not send it.
		Version string `json:"serverVersion,omitempty"`
		// Digest identifies the content. Some applications refuse a snapshot without it.
		Digest string `json:"digest,omitempty"`
	}
	nativeNamespace struct {
		Key string `json:"key"`
	}
	nativeFlag struct {
		Key         *string          `json:"key"`
		Name        *string          `json:"name"`
		Description *string          `json:"description,omitempty"`
		Enabled     *bool            `json:"enabled"`
		Type        string           `json:"type"`
		CreatedAt   lax              `json:"createdAt,omitempty"` // when the file was written, like Flipt with its files
		UpdatedAt   lax              `json:"updatedAt,omitempty"`
		Rules       []nativeRule     `json:"rules"`
		Rollouts    []*nativeRollout `json:"rollouts"`
		Default     *nativeVariant   `json:"defaultVariant,omitempty"`
	}
	nativeVariant struct {
		ID         *string `json:"id"`
		Key        *string `json:"key"`
		Attachment *string `json:"attachment,omitempty"`
	}
	nativeRule struct {
		ID            lax                  `json:"id"`
		Segments      []nativeSegment      `json:"segments"`
		Rank          rank                 `json:"rank"`
		Operator      *string              `json:"segmentOperator"`
		Distributions []nativeDistribution `json:"distributions"`
	}
	nativeSegment struct {
		Key         *string            `json:"key"`
		Name        lax                `json:"name"`
		Description lax                `json:"description"`
		MatchType   *string            `json:"matchType"`
		Constraints []nativeConstraint `json:"constraints"`
	}
	nativeConstraint struct {
		ID       lax     `json:"id"`
		Type     *string `json:"type"`
		Property *string `json:"property"`
		Operator *string `json:"operator"`
		Value    *string `json:"value"`
	}
	nativeDistribution struct {
		ID         lax      `json:"id"`
		RuleID     lax      `json:"ruleId"`
		VariantID  lax      `json:"variantId"`
		VariantKey *string  `json:"variantKey"`
		Attachment *string  `json:"variantAttachment,omitempty"`
		Rollout    *float64 `json:"rollout"`
	}
	nativeRollout struct {
		Type      lax                   `json:"type"`
		Rank      rank                  `json:"rank"`
		Segment   *nativeRolloutSegment `json:"segment,omitempty"`
		Threshold *nativeThreshold      `json:"threshold,omitempty"`
	}
	nativeRolloutSegment struct {
		Value    *bool           `json:"value"`
		Operator *string         `json:"segmentOperator"`
		Segments []nativeSegment `json:"segments"`
	}
	nativeThreshold struct {
		Percentage *float64 `json:"percentage"`
		Value      *bool    `json:"value"`
	}
)

// lax is a text that the official engine does not read: anything else than a text is read as an empty one.
type lax string

// UnmarshalJSON implements json.Unmarshaler.
func (l *lax) UnmarshalJSON(data []byte) error {
	var s string
	if json.Unmarshal(data, &s) != nil {
		s = ""
	}
	*l = lax(s)
	return nil
}

// rank is only written: the engine goes through the rules in the order of the document.
type rank int

// UnmarshalJSON implements json.Unmarshaler.
func (*rank) UnmarshalJSON([]byte) error { return nil }

// parseNative reads a snapshot. Like the official engine, it refuses a document where a needed field is missing.
func parseNative(raw []byte) (*nativeSnapshot, error) {
	var doc *nativeSnapshot
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	if doc == nil || doc.Namespace == nil || doc.Namespace.Key == "" {
		return nil, errors.New(`the field "namespace" is missing`)
	}
	if doc.Flags == nil {
		return nil, errors.New(`the field "flags" is missing`)
	}
	for i, f := range doc.Flags {
		if f == nil || f.Key == nil || f.Enabled == nil || f.Name == nil {
			return nil, fmt.Errorf(`flag %d: the fields "key", "name" and "enabled" are needed`, i+1)
		}
		if err := f.check(); err != nil {
			return nil, fmt.Errorf("flag %q: %w", *f.Key, err)
		}
	}
	return doc, nil
}

//nolint:gocognit // a flat list of checks
func (f *nativeFlag) check() error {
	if d := f.Default; d != nil && (d.ID == nil || d.Key == nil) {
		return errors.New("the default variant has no id or key")
	}
	for i := range f.Rules {
		r := &f.Rules[i]
		if r.Operator == nil || r.Distributions == nil {
			return fmt.Errorf("rule %d: segmentOperator and distributions are needed", i+1)
		}
		for _, d := range r.Distributions {
			if d.VariantKey == nil || d.Rollout == nil {
				return fmt.Errorf("rule %d: a distribution has no variantKey or rollout", i+1)
			}
		}
		if err := checkSegments(r.Segments); err != nil {
			return fmt.Errorf("rule %d: %w", i+1, err)
		}
	}
	for i := range f.Rollouts {
		r := f.Rollouts[i]
		if r == nil {
			return fmt.Errorf("rollout %d is empty", i+1)
		}
		if t := r.Threshold; t != nil && (t.Percentage == nil || t.Value == nil) {
			return fmt.Errorf("rollout %d: a threshold has no percentage or value", i+1)
		}
		if s := r.Segment; s != nil {
			if s.Value == nil || s.Segments == nil {
				return fmt.Errorf("rollout %d: a segment rollout needs value and segments", i+1)
			}
			if err := checkSegments(s.Segments); err != nil {
				return fmt.Errorf("rollout %d: %w", i+1, err)
			}
		}
	}
	return nil
}

func checkSegments(list []nativeSegment) error {
	for _, s := range list {
		if s.Key == nil || s.MatchType == nil || s.Constraints == nil {
			return errors.New("a segment has no key, matchType or list of constraints")
		}
		for i, c := range s.Constraints {
			if c.Type == nil || c.Property == nil || c.Operator == nil || c.Value == nil {
				return fmt.Errorf("segment %q, constraint %d: type, property, operator and value are needed", *s.Key, i+1)
			}
		}
	}
	return nil
}
