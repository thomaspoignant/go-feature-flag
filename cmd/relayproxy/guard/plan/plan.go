// Package plan is the format of a guarded rollout in the flag file.
//
// The evaluation never reads it. A guarded rollout is executed by writing ordinary fields next to it, one approved
// step at a time: `progressiveRollout` while the release ramps, `variation` once it is over. Every relay proxy and
// every SDK, of any version, online or not, therefore agrees on the evaluation, and a controller that dies leaves the
// release on the last percentage it approved.
package plan

import (
	"fmt"
	"time"

	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard/engine"
)

// GuardedRollout is the `guardedRollout` field of a rule.
type GuardedRollout struct {
	// From is the variation served today, To the one being released.
	From string `json:"from" yaml:"from"`
	To   string `json:"to" yaml:"to"`

	Steps             []float64 `json:"steps,omitempty" yaml:"steps,omitempty"`
	StepDuration      Duration  `json:"stepDuration,omitempty" yaml:"stepDuration,omitempty"`
	MaxStepDuration   Duration  `json:"maxStepDuration,omitempty" yaml:"maxStepDuration,omitempty"`
	MinSamples        float64   `json:"minSamples,omitempty" yaml:"minSamples,omitempty"`
	Baseline          Duration  `json:"baseline,omitempty" yaml:"baseline,omitempty"`
	Settle            Duration  `json:"settle,omitempty" yaml:"settle,omitempty"`
	Holdback          float64   `json:"holdback,omitempty" yaml:"holdback,omitempty"`
	FalseRollback     float64   `json:"falseRollback,omitempty" yaml:"falseRollback,omitempty"`
	BlindAfter        Duration  `json:"blindAfter,omitempty" yaml:"blindAfter,omitempty"`
	RollbackWhenBlind Duration  `json:"rollbackWhenBlind,omitempty" yaml:"rollbackWhenBlind,omitempty"`
	Metrics           []Metric  `json:"metrics" yaml:"metrics"`
	// Exposures (optional) selects a Prometheus counter of the evaluations of this flag, with the label "variation".
	// It notices a new variation that is served but never reports.
	// The relay proxy exposes gofeatureflag_flag_variation_total.
	Exposures string `json:"exposures,omitempty" yaml:"exposures,omitempty"`

	// State is written by the controller. Removing it starts the release again, as long as the rule serves From.
	State *engine.State `json:"state,omitempty" yaml:"state,omitempty"`
}

// Metric is one of the outcomes that are compared between the variations.
type Metric struct {
	Name string      `json:"name" yaml:"name"`
	Type engine.Kind `json:"type" yaml:"type"`

	// Total, Bad and Converted are PromQL selectors of counters, Histogram is a selector of the _bucket series.
	Total     string `json:"total,omitempty" yaml:"total,omitempty"`
	Bad       string `json:"bad,omitempty" yaml:"bad,omitempty"`
	Converted string `json:"converted,omitempty" yaml:"converted,omitempty"`
	Histogram string `json:"histogram,omitempty" yaml:"histogram,omitempty"`
	// Label is the label holding the name of the variation. Default: variation
	Label string `json:"label,omitempty" yaml:"label,omitempty"`

	// Traces reads the metric from the traces received by the relay proxy instead of Prometheus.
	Traces *Traces `json:"traces,omitempty" yaml:"traces,omitempty"`

	Tolerance float64  `json:"tolerance,omitempty" yaml:"tolerance,omitempty"`
	MinChange float64  `json:"minChange,omitempty" yaml:"minChange,omitempty"`
	Delay     Duration `json:"delay,omitempty" yaml:"delay,omitempty"`
}

// Traces selects the outcomes in the traces where the flag was evaluated. The variation and the user come from the
// feature_flag.* attributes that the OpenTelemetry hooks of OpenFeature add to the spans.
type Traces struct {
	// Service (optional) only considers the spans of this service.
	Service string `json:"service,omitempty" yaml:"service,omitempty"`
	// Span (optional) is the name of the span that is an outcome. Default: the root span of the trace.
	Span string `json:"span,omitempty" yaml:"span,omitempty"`
	// Converted is the name of the span or of the span event that is a conversion.
	Converted string `json:"converted,omitempty" yaml:"converted,omitempty"`
}

// FromTraces is true when at least one metric reads the traces.
func (g GuardedRollout) FromTraces() bool {
	for _, m := range g.Metrics {
		if m.Traces != nil {
			return true
		}
	}
	return false
}

// FromPrometheus is true when at least one metric reads Prometheus.
func (g GuardedRollout) FromPrometheus() bool {
	for _, m := range g.Metrics {
		if m.Traces == nil {
			return true
		}
	}
	return false
}

// Engine converts the plan for the engine.
func (g GuardedRollout) Engine() engine.Plan {
	out := engine.Plan{
		Steps: g.Steps, StepDuration: time.Duration(g.StepDuration), MaxStepDuration: time.Duration(g.MaxStepDuration),
		MinSamples: g.MinSamples, Baseline: time.Duration(g.Baseline), Settle: time.Duration(g.Settle),
		Holdback: g.Holdback, FalseRollback: g.FalseRollback, BlindAfter: time.Duration(g.BlindAfter),
		RollbackWhenBlind: time.Duration(g.RollbackWhenBlind), PerUser: true,
	}
	for _, m := range g.Metrics {
		if m.Traces == nil {
			out.PerUser = false
		}
		out.Metrics = append(out.Metrics, engine.MetricPlan{Name: m.Name, Kind: m.Type, Tolerance: m.Tolerance,
			MinChange: m.MinChange, Delay: time.Duration(m.Delay)})
	}
	return out
}

// Validate reports the first error of the guarded rollout. variations are the ones of the flag.
func (g GuardedRollout) Validate(variations map[string]bool) error {
	for _, v := range []string{g.From, g.To} {
		if !variations[v] {
			return fmt.Errorf("invalid guardedRollout: variation %q does not exist", v)
		}
	}
	if g.From == g.To {
		return fmt.Errorf("invalid guardedRollout: from and to are the same variation")
	}
	for _, m := range g.Metrics {
		if err := m.validate(); err != nil {
			return fmt.Errorf("invalid guardedRollout: metric %s: %w", m.Name, err)
		}
	}
	if err := g.Engine().Validate(); err != nil {
		return fmt.Errorf("invalid guardedRollout: %w", err)
	}
	return nil
}

func (m Metric) validate() error {
	if m.Traces != nil {
		if m.Type == engine.KindConversion && m.Traces.Converted == "" {
			return fmt.Errorf("traces.converted is required")
		}
		return nil
	}
	switch {
	case m.Type == engine.KindErrors && (m.Total == "" || m.Bad == ""):
		return fmt.Errorf("total and bad are required")
	case m.Type == engine.KindConversion && (m.Total == "" || m.Converted == ""):
		return fmt.Errorf("total and converted are required")
	case m.Type == engine.KindLatency && m.Histogram == "":
		return fmt.Errorf("histogram is required")
	}
	return nil
}

// Duration is a time.Duration written like "5m".
type Duration time.Duration

// MarshalText implements encoding.TextMarshaler.
func (d Duration) MarshalText() ([]byte, error) { return []byte(time.Duration(d).String()), nil }

// UnmarshalText implements encoding.TextUnmarshaler.
func (d *Duration) UnmarshalText(b []byte) error {
	v, err := time.ParseDuration(string(b))
	*d = Duration(v)
	return err
}
