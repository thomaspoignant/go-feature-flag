package engine

import (
	"errors"
	"fmt"
	"slices"
	"time"
)

// Kind is what a metric measures.
type Kind string

const (
	// KindErrors compares the share of failed outcomes.
	KindErrors Kind = "errors"
	// KindLatency compares the distribution of the durations.
	KindLatency Kind = "latency"
	// KindConversion compares the share of outcomes that convert, a drop is harmful.
	KindConversion Kind = "conversion"
	// kindTraffic is implicit: it notices a variation that stops reporting while the other one still does.
	kindTraffic Kind = "traffic"
)

// MetricPlan is what a metric of the release tolerates.
type MetricPlan struct {
	Name string
	Kind Kind
	// Tolerance is the relative degradation accepted, 0.5 accepts 50% more errors. 0 uses the default of the kind.
	Tolerance float64
	// MinChange is the smallest absolute degradation worth a rollback, 0.005 ignores less than half a point.
	MinChange float64
	// Delay is ignored after each step, for outcomes that come long after the exposure. At least 9 conversions out of 10
	// must come sooner: this is what tells the lost ones from the late ones. 0 when it is not known.
	Delay time.Duration
	// guessed is true when Delay is a default: nobody said how late the conversions are.
	guessed bool
}

// Plan describes a release. The zero value of every optional field has a default, see WithDefaults.
type Plan struct {
	// Steps are the percentages of the audience, in increasing order, the last one is 100.
	Steps []float64
	// StepDuration is the shortest time spent on each step.
	StepDuration time.Duration
	// MaxStepDuration is the longest time a step waits for MinSamples. Default: 4 times StepDuration.
	MaxStepDuration time.Duration
	// MinSamples is how many outcomes of the new variation a step needs to be trusted.
	MinSamples float64
	// Baseline is how long the telemetry is watched before anybody gets the new variation.
	Baseline time.Duration
	// Settle is the time a new percentage needs to reach every evaluation.
	Settle time.Duration
	// WarmUp is how long the latency is ignored after the first users get the new variation (cold caches).
	WarmUp time.Duration
	// Holdback is the percentage kept on the old variation while the last step is observed.
	Holdback float64
	// FalseRollback is the accepted probability to undo a harmless release.
	FalseRollback float64
	// BlindAfter is how long the telemetry can be silent before the release is held.
	BlindAfter time.Duration
	// RollbackWhenBlind undoes a release that has been blind for that long. 0 holds it forever.
	RollbackWhenBlind time.Duration
	// Probe is how long the new variation is withdrawn to find out if it causes a service-wide incident.
	Probe time.Duration
	// IgnoreTraffic disables the detection of a variation that stops reporting. It needs both variations to be
	// served by the rule of the release only.
	IgnoreTraffic bool
	// PerUser says that the telemetry counts a failing user once, not each of their requests. Without it the
	// evidence is discounted, because a single broken user can look like a broken release.
	PerUser bool
	Metrics []MetricPlan
}

// WithDefaults returns a copy of the plan with a value for every field.
func (p Plan) WithDefaults() Plan {
	if len(p.Steps) == 0 {
		p.Steps = []float64{1, 5, 25, 50, 100}
	}
	setDefault(&p.StepDuration, 5*time.Minute)
	setDefault(&p.MaxStepDuration, 4*p.StepDuration)
	setDefault(&p.Baseline, min(p.StepDuration, 30*time.Second))
	setDefault(&p.Settle, 5*time.Second)
	setDefault(&p.WarmUp, min(p.StepDuration/4, 15*time.Second))
	setDefault(&p.BlindAfter, 30*time.Second)
	setDefault(&p.Probe, 30*time.Second)
	setDefault(&p.MinSamples, 100)
	setDefault(&p.Holdback, 5)
	setDefault(&p.FalseRollback, 0.0005)
	p.Metrics = slices.Clone(p.Metrics)
	for i := range p.Metrics {
		m := &p.Metrics[i]
		switch m.Kind {
		case KindErrors:
			setDefault(&m.Tolerance, 0.5)
			setDefault(&m.MinChange, 0.005)
		case KindLatency:
			setDefault(&m.Tolerance, 0.2)
			setDefault(&m.MinChange, 0.02)
		case KindConversion:
			setDefault(&m.Tolerance, 0.15)
			m.guessed = m.guessed || m.Delay == 0
			setDefault(&m.Delay, 30*time.Second)
		}
	}
	return p
}

func setDefault[T comparable](field *T, value T) {
	var zero T
	if *field == zero {
		*field = value
	}
}

// Validate reports the first error of a plan.
func (p Plan) Validate() error {
	p = p.WithDefaults()
	last := 0.0
	for _, s := range p.Steps {
		if s <= last || s > 100 {
			return fmt.Errorf("invalid steps %v: they must increase from more than 0 to 100", p.Steps)
		}
		last = s
	}
	switch {
	case last != 100:
		return fmt.Errorf("invalid steps %v: the last one must be 100", p.Steps)
	case p.StepDuration < time.Second:
		return errors.New("stepDuration must be at least 1s")
	case p.MaxStepDuration < p.StepDuration:
		return errors.New("maxStepDuration must not be shorter than stepDuration")
	case p.FalseRollback < 0 || p.FalseRollback >= 0.5:
		return errors.New("falseRollback must be a probability below 0.5")
	case p.Holdback < 0 || p.Holdback >= 50:
		return errors.New("holdback must be between 0 and 50")
	case p.MinSamples < 0:
		return errors.New("minSamples must be positive")
	case len(p.Metrics) == 0:
		return errors.New("at least one metric is required")
	}
	for name, d := range map[string]time.Duration{"baseline": p.Baseline, "settle": p.Settle, "warmUp": p.WarmUp,
		"blindAfter": p.BlindAfter, "rollbackWhenBlind": p.RollbackWhenBlind, "probe": p.Probe} {
		if d < 0 {
			return fmt.Errorf("%s must be positive", name)
		}
	}
	return p.validateMetrics()
}

func (p Plan) validateMetrics() error {
	names := map[string]bool{}
	for _, m := range p.Metrics {
		if m.Name == "" || names[m.Name] {
			return fmt.Errorf("every metric needs a unique name, got %q", m.Name)
		}
		names[m.Name] = true
		if m.Kind != KindErrors && m.Kind != KindLatency && m.Kind != KindConversion {
			return fmt.Errorf("metric %s: unknown type %q, use errors, latency or conversion", m.Name, m.Kind)
		}
		if m.Tolerance < 0 || m.MinChange < 0 || m.Delay < 0 {
			return fmt.Errorf("metric %s: tolerance, minChange and delay must be positive", m.Name)
		}
	}
	return nil
}

// Percentage is the share of the audience of a step. The last step keeps a holdback until the release completes.
func (p Plan) Percentage(step int) float64 {
	if step < 0 || len(p.Steps) == 0 {
		return 0
	}
	percentage := p.Steps[min(step, len(p.Steps)-1)]
	if step < len(p.Steps)-1 {
		return percentage
	}
	floor := 0.0
	if len(p.Steps) > 1 {
		floor = p.Steps[len(p.Steps)-2]
	}
	return max(100-p.Holdback, floor)
}

const (
	// clusterTemper discounts the evidence when several outcomes can come from the same user.
	clusterTemper = 1.5
	// healthTemper does the same when a service is compared with its past.
	healthTemper = 3
)

func (p Plan) temper() float64 {
	if p.PerUser {
		return 1
	}
	return clusterTemper
}
