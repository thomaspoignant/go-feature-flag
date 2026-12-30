package unleash

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
)

// Constraint operators of Unleash.
const (
	opIn           = "IN"
	opNotIn        = "NOT_IN"
	opStrContains  = "STR_CONTAINS"
	opStrStarts    = "STR_STARTS_WITH"
	opStrEnds      = "STR_ENDS_WITH"
	opNumEq        = "NUM_EQ"
	opNumLt        = "NUM_LT"
	opNumLte       = "NUM_LTE"
	opNumGt        = "NUM_GT"
	opNumGte       = "NUM_GTE"
	opDateBefore   = "DATE_BEFORE"
	opDateAfter    = "DATE_AFTER"
	opSemverEq     = "SEMVER_EQ"
	opSemverLt     = "SEMVER_LT"
	opSemverGt     = "SEMVER_GT"
	opSemverLte    = "SEMVER_LTE"
	opSemverGte    = "SEMVER_GTE"
	opRegex        = "REGEX"
	opInCIDR       = "IN_CIDR"
	strategyHost   = "applicationHostname"
	strategyFlex   = "flexibleRollout"
	strategyUsers  = "userWithId"
	strategyRemote = "remoteAddress"
	strategyRandom = "gradualRolloutRandom"
	strategyGrUser = "gradualRolloutUserId"
	strategyGrSess = "gradualRolloutSessionId"
	strategyAll    = "default"
)

// Names of the standard context fields.
const (
	fieldUserID        = "userId"
	fieldSessionID     = "sessionId"
	fieldRemoteAddress = "remoteAddress"
	fieldEnvironment   = "environment"
	fieldAppName       = "appName"
	fieldCurrentTime   = "currentTime"
)

const (
	stickinessDefault = "default"
	stickinessRandom  = "random"
)

// document is what GET /api/client/features returns.
type document struct {
	Version  int               `json:"version"`
	Features []json.RawMessage `json:"features"`
	Segments []json.RawMessage `json:"segments"`
	Query    *struct {
		Environment string `json:"environment"`
	} `json:"query"`
}

type nativeFeature struct {
	Name         string             `json:"name"`
	Enabled      bool               `json:"enabled"`
	Strategies   []json.RawMessage  `json:"strategies"`
	Variants     []nativeVariant    `json:"variants"`
	Dependencies []nativeDependency `json:"dependencies"`
}

type nativeStrategy struct {
	Name        string             `json:"name"`
	Title       *string            `json:"title"`
	Constraints []nativeConstraint `json:"constraints"`
	Parameters  map[string]any     `json:"parameters"`
	Segments    []int              `json:"segments"`
	Variants    []nativeVariant    `json:"variants"`
}

type nativeConstraint struct {
	ContextName     string   `json:"contextName"`
	Operator        string   `json:"operator"`
	Values          []string `json:"values"`
	Value           string   `json:"value"`
	CaseInsensitive bool     `json:"caseInsensitive"`
	Inverted        bool     `json:"inverted"`
}

type nativeSegment struct {
	ID          int                `json:"id"`
	Name        string             `json:"name"`
	Constraints []nativeConstraint `json:"constraints"`
}

type nativeVariant struct {
	Name       string           `json:"name"`
	Weight     int              `json:"weight"`
	WeightType string           `json:"weightType,omitempty"`
	Stickiness string           `json:"stickiness,omitempty"`
	Payload    *nativePayload   `json:"payload,omitempty"`
	Overrides  []nativeOverride `json:"overrides,omitempty"`
}

type nativePayload struct {
	Type  string `json:"type"`
	Value string `json:"value"`
}

type nativeOverride struct {
	ContextName string   `json:"contextName"`
	Values      []string `json:"values"`
}

type nativeDependency struct {
	Feature  string   `json:"feature"`
	Enabled  *bool    `json:"enabled,omitempty"`
	Variants []string `json:"variants,omitempty"`
}

var errNoFeatures = errors.New(`not a document of the Unleash client API: "features" is missing`)

func parseDocument(raw []byte) (*document, error) {
	var d document
	if err := json.Unmarshal(raw, &d); err != nil {
		return nil, fmt.Errorf("invalid Unleash document: %w", err)
	}
	if d.Features == nil {
		return nil, errNoFeatures
	}
	return &d, nil
}

// unmarshalObject decodes an object in v, and returns its fields that are not in known.
func unmarshalObject(raw json.RawMessage, v any, known ...string) (map[string]any, error) {
	if err := json.Unmarshal(raw, v); err != nil {
		return nil, err
	}
	var all map[string]any
	if err := json.Unmarshal(raw, &all); err != nil {
		return nil, err
	}
	for k, value := range all {
		// As encoding/json, which does not look at the case.
		if value == nil || slices.ContainsFunc(known, func(s string) bool { return strings.EqualFold(s, k) }) {
			delete(all, k)
		}
	}
	return all, nil
}

// text writes a scalar as the SDKs written in JavaScript do. ok is false for null, lists and objects.
func text(v any) (s string, ok bool) {
	switch t := v.(type) {
	case string:
		return t, true
	case bool:
		return strconv.FormatBool(t), true
	case float64:
		if math.Abs(t) >= 1e21 || math.IsNaN(t) {
			return strconv.FormatFloat(t, 'g', -1, 64), true
		}
		return strconv.FormatFloat(t, 'f', -1, 64), true
	case int:
		return strconv.Itoa(t), true
	case int64:
		return strconv.FormatInt(t, 10), true
	case json.Number:
		return t.String(), true
	}
	return "", false
}

// texts converts the values of a condition, that an operator may have written without quotes.
func texts(values []any) ([]string, error) {
	out := make([]string, 0, len(values))
	for _, v := range values {
		s, ok := text(v)
		if !ok {
			return nil, fmt.Errorf("value %v is not a text", v)
		}
		out = append(out, s)
	}
	return out, nil
}

func anys(values []string) []any {
	if len(values) == 0 {
		return nil
	}
	out := make([]any, len(values))
	for i, v := range values {
		out[i] = v
	}
	return out
}

// listOperator tells if the operator uses "values"; the others use "value".
func listOperator(op string) bool {
	switch op {
	case opIn, opNotIn, opStrContains, opStrStarts, opStrEnds, opInCIDR:
		return true
	}
	return false
}
