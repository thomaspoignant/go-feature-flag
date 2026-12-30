// Package growthbook runs the official GrowthBook Go SDK, to compare its answers with ours.
package growthbook

import (
	"context"
	"encoding/json"
	"log/slog"
	"reflect"
	"strconv"

	sdk "github.com/growthbook/growthbook-golang"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/prove"
)

// Reference implements prove.Reference.
type Reference struct{}

var _ prove.Reference = Reference{}

// Vendor implements prove.Reference.
func (Reference) Vendor() string { return "growthbook" }

// Version implements prove.Reference.
func (Reference) Version() string { return "github.com/growthbook/growthbook-golang" }

type evaluator struct {
	client *sdk.Client
	// The flags are evaluated one after the other for the same user.
	attributes map[string]any
	user       *sdk.Client
}

// New implements prove.Reference.
func (Reference) New(raw []byte) (prove.Evaluator, error) {
	client, err := sdk.NewClient(context.Background(), sdk.WithLogger(slog.New(slog.DiscardHandler)))
	if err != nil {
		return nil, err
	}
	var payload sdk.FeatureApiResponse
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, err
	}
	if err := client.UpdateFromApiResponse(&payload); err != nil {
		return nil, err
	}
	return &evaluator{client: client}, nil
}

// Close implements prove.Evaluator.
func (e *evaluator) Close() { _ = e.client.Close() }

// Evaluate implements prove.Evaluator.
func (e *evaluator) Evaluate(flag string, attributes map[string]any) prove.Outcome {
	r := e.result(flag, attributes)
	if r == nil {
		return prove.Outcome{Reason: "ERROR"}
	}
	out := prove.Outcome{Value: r.Value, Reason: string(r.Source)}
	if r.RuleId != "" {
		out.Reason += " " + r.RuleId
	}
	if x := r.ExperimentResult; x != nil {
		out.Variation = strconv.Itoa(x.VariationId) + " " + x.Key
	}
	return out
}

// result gives everything that the SDK tells to the application.
func (e *evaluator) result(flag string, attributes map[string]any) *sdk.FeatureResult {
	if e.user == nil || reflect.ValueOf(attributes).Pointer() != reflect.ValueOf(e.attributes).Pointer() {
		user, err := e.client.WithAttributes(attributes)
		if err != nil {
			return nil
		}
		e.attributes, e.user = attributes, user
	}
	return e.user.EvalFeature(context.Background(), flag)
}

// Normalize implements prove.Reference.
func (Reference) Normalize(file *flagfile.File, flag string, a engine.Answer) prove.Outcome {
	switch a.Reason {
	case engine.ReasonNotFound:
		return prove.Outcome{Value: a.Value, Reason: "unknownFeature"}
	case engine.ReasonDefault, engine.ReasonOff:
		return prove.Outcome{Value: a.Value, Reason: "defaultValue"}
	case engine.ReasonRule:
	default:
		if a.Error == engine.ErrCycle.Error() {
			return prove.Outcome{Reason: "cyclicPrerequisite"}
		}
		return prove.Outcome{Reason: "ERROR " + a.Error}
	}
	rule := file.Flags[flag].Targeting[a.Rule]
	if rule.Kind == "gate" {
		return prove.Outcome{Value: a.Value, Reason: "prerequisite"}
	}
	out := prove.Outcome{Value: a.Value, Reason: "force"}
	if rule.Kind == "experiment" && rule.Split != nil {
		out.Reason = "experiment"
		for i, b := range rule.Split.Buckets {
			if b.Variation == a.Variation {
				key, _ := b.Extra["key"].(string)
				if key == "" {
					key = strconv.Itoa(i)
				}
				out.Variation = strconv.Itoa(i) + " " + key
				break
			}
		}
	}
	if rule.Name != "" {
		out.Reason += " " + rule.Name
	}
	return out
}
