// Package launchdarkly runs LaunchDarkly's own open source evaluator, to compare its answers with ours.
package launchdarkly

import (
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/launchdarkly/go-sdk-common/v3/ldcontext"
	"github.com/launchdarkly/go-sdk-common/v3/ldreason"
	evaluation "github.com/launchdarkly/go-server-sdk-evaluation/v3"
	"github.com/launchdarkly/go-server-sdk-evaluation/v3/ldmodel"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/prove"
)

// Reference implements prove.Reference.
type Reference struct{}

var _ prove.Reference = Reference{}

// Vendor implements prove.Reference.
func (Reference) Vendor() string { return "launchdarkly" }

// Version implements prove.Reference.
func (Reference) Version() string { return "github.com/launchdarkly/go-server-sdk-evaluation/v3" }

type evaluator struct {
	flags     map[string]*ldmodel.FeatureFlag
	segments  map[string]*ldmodel.Segment
	evaluator evaluation.Evaluator
}

// GetFeatureFlag implements evaluation.DataProvider.
func (e *evaluator) GetFeatureFlag(key string) *ldmodel.FeatureFlag { return e.flags[key] }

// GetSegment implements evaluation.DataProvider.
func (e *evaluator) GetSegment(key string) *ldmodel.Segment { return e.segments[key] }

// New implements prove.Reference.
func (Reference) New(raw []byte) (prove.Evaluator, error) {
	var d struct {
		Flags    map[string]json.RawMessage `json:"flags"`
		Segments map[string]json.RawMessage `json:"segments"`
	}
	if err := json.Unmarshal(raw, &d); err != nil {
		return nil, err
	}
	e := &evaluator{flags: map[string]*ldmodel.FeatureFlag{}, segments: map[string]*ldmodel.Segment{}}
	s := ldmodel.NewJSONDataModelSerialization()
	for k, v := range d.Flags {
		f, err := s.UnmarshalFeatureFlag(v)
		if err != nil {
			return nil, fmt.Errorf("flag %q: %w", k, err)
		}
		if !f.Deleted {
			e.flags[k] = &f
		}
	}
	for k, v := range d.Segments {
		sg, err := s.UnmarshalSegment(v)
		if err != nil {
			return nil, fmt.Errorf("segment %q: %w", k, err)
		}
		if !sg.Deleted {
			e.segments[k] = &sg
		}
	}
	e.evaluator = evaluation.NewEvaluator(e)
	return e, nil
}

// Close implements prove.Evaluator.
func (e *evaluator) Close() {}

// Evaluate implements prove.Evaluator.
func (e *evaluator) Evaluate(flag string, user map[string]any) prove.Outcome {
	f := e.flags[flag]
	if f == nil {
		return prove.Outcome{Reason: "ERROR FLAG_NOT_FOUND"}
	}
	var ctx ldcontext.Context
	data, err := json.Marshal(withExponents(user))
	if err == nil {
		err = json.Unmarshal(data, &ctx)
	}
	if err != nil {
		return prove.Outcome{Reason: "ERROR " + string(ldreason.EvalErrorUserNotSpecified)}
	}
	d := e.evaluator.Evaluate(f, ctx, nil).Detail
	out := prove.Outcome{Value: d.Value.AsArbitraryValue(), Reason: reason(d.Reason)}
	if i, ok := d.VariationIndex.Get(); ok {
		out.Variation = strconv.Itoa(i)
	}
	return out
}

// withExponents keeps the big numbers of a user right: an application gives numbers to its SDK, but here they go
// through a JSON text and the SDK misreads the integers that do not fit in 64 bits when all their digits are written.
func withExponents(v any) any {
	switch t := v.(type) {
	case float64:
		if math.Abs(t) >= 1<<63 {
			return json.RawMessage(strconv.FormatFloat(t, 'e', -1, 64))
		}
	case []any:
		out := make([]any, len(t))
		for i, e := range t {
			out[i] = withExponents(e)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, e := range t {
			out[k] = withExponents(e)
		}
		return out
	}
	return v
}

func reason(r ldreason.EvaluationReason) string {
	parts := []string{string(r.GetKind())}
	switch r.GetKind() {
	case ldreason.EvalReasonRuleMatch:
		parts = append(parts, strconv.Itoa(r.GetRuleIndex()), r.GetRuleID())
	case ldreason.EvalReasonPrerequisiteFailed:
		parts = append(parts, r.GetPrerequisiteKey())
	case ldreason.EvalReasonError:
		parts = append(parts, string(r.GetErrorKind()))
	}
	if r.IsInExperiment() {
		parts = append(parts, "EXPERIMENT")
	}
	return strings.Join(parts, " ")
}

// Normalize implements prove.Reference.
func (Reference) Normalize(file *flagfile.File, flag string, a engine.Answer) prove.Outcome {
	out := prove.Outcome{Value: a.Value}
	def := file.Flags[flag]
	if a.Variation != "" && def != nil {
		names := def.VariationOrder
		if len(names) == 0 { // a file written by hand: by name, with the value false of a disabled flag that had none
			names = slices.Collect(maps.Keys(def.Variations))
			if !slices.Contains(names, a.Variation) {
				names = append(names, a.Variation)
			}
			slices.Sort(names)
		}
		i := slices.Index(names, a.Variation)
		if i < 0 { // the value false of a disabled flag that had none comes last
			i = len(names)
		}
		out.Variation = strconv.Itoa(i)
	}
	var parts []string
	switch a.Reason {
	case engine.ReasonOff:
		parts = []string{"OFF"}
	case engine.ReasonRequirement:
		parts = []string{"PREREQUISITE_FAILED", a.Requirement}
	case engine.ReasonDefault:
		parts = []string{"FALLTHROUGH"}
	case engine.ReasonNotFound:
		parts = []string{"ERROR", "FLAG_NOT_FOUND"}
	case engine.ReasonError:
		kind := "MALFORMED_FLAG"
		if strings.HasPrefix(a.Error, "USER_NOT_SPECIFIED") {
			kind = "USER_NOT_SPECIFIED"
		}
		parts = []string{"ERROR", kind}
	case engine.ReasonRule:
		parts = []string{"TARGET_MATCH"}
		if a.RuleKind != "target" {
			i := a.Rule
			for _, r := range def.Targeting[:a.Rule] {
				if r.Kind == "target" {
					i--
				}
			}
			parts = []string{"RULE_MATCH", strconv.Itoa(i), a.RuleName}
		}
	}
	if a.InExperiment {
		parts = append(parts, "EXPERIMENT")
	}
	out.Reason = strings.Join(parts, " ")
	return out
}
