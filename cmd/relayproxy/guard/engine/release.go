package engine

import (
	"fmt"
	"time"
)

// Status is where a release is. It is stored in the flag file, next to the rule it explains.
type Status string

const (
	// StatusWatching observes the telemetry before anybody gets the new variation.
	StatusWatching Status = "watching"
	// StatusRamping serves the percentage of the current step.
	StatusRamping Status = "ramping"
	// StatusProbing withdrew the new variation for a moment, to find out if it causes a service-wide incident.
	StatusProbing Status = "probing"
	// StatusRolledBack is final: the old variation is served to everybody.
	StatusRolledBack Status = "rolledBack"
	// StatusCompleted is final: the new variation is served to everybody.
	StatusCompleted Status = "completed"
)

// Final is true when the release does not need to be watched anymore.
func (s Status) Final() bool { return s == StatusRolledBack || s == StatusCompleted }

// State is everything that survives a restart of the controller.
type State struct {
	Status Status `json:"status" yaml:"status"`
	// Step is the index of the current step.
	Step int `json:"step" yaml:"step"`
	// Percentage is the share of the audience served with the new variation.
	Percentage float64 `json:"percentage" yaml:"percentage"`
	// Started is when the first user got the new variation.
	Started time.Time `json:"started" yaml:"started"`
	// Since is when the percentage was applied.
	Since time.Time `json:"since" yaml:"since"`
	// Reason explains the last change.
	Reason string `json:"reason" yaml:"reason"`
}

// Observation is the telemetry of a tick. Samples has no entry for a metric that could not be read.
type Observation struct {
	At      time.Time
	Samples map[string]Sample
	// Exposures is how many times each variation was served, when it is known.
	Exposures *Exposures
	// Reports is how many outcomes each variation reported, when a metric counts a user once.
	Reports *Exposures
}

// Exposures counts the evaluations of a tick.
type Exposures struct {
	Control   float64 `json:"control"`
	Treatment float64 `json:"treatment"`
}

// Decision is the outcome of a tick.
type Decision struct {
	// Change is true when Next must be written to the flag file. The release only moves on once Commit is called.
	Change bool
	Next   State
	// Waiting explains why the release stays on its step.
	Waiting string
	// Evidence is the strongest evidence of harm at this time, one entry per metric.
	Evidence []Evidence
	// Cause is the evidence that undid the release.
	Cause *Evidence
}

// Release runs the state machine of one guarded rollout.
type Release struct {
	plan     Plan
	tick     time.Duration
	state    State
	monitors []*monitor
	health   []*health

	created   time.Time
	lastData  time.Time
	seen      bool
	samples   float64 // outcomes of the new variation in the current step
	latched   *Decision
	incident  time.Time // start of the current service-wide incident
	probed    bool      // the current incident has been probed
	confirm   bool      // the service recovered once when the new variation was withdrawn
	recovered time.Time
	excess    float64 // size of the incident before the probe
	symptom   int     // the metric that showed it
}

// suspicious delays a step: about 1 harmless step out of 20 waits a bit more.
const suspicious = 3.0

// silentStep is the highest percentage that can be left without a single outcome of the new variation: in a small
// audience, nobody may be in the first percents.
const silentStep = 10

// The incident is over when less than this share of it remains, and it is back when most of it returned.
const (
	cured    = 0.25
	returned = 0.6
)

// attributable is how long a service-wide incident is left to the comparison of the variations when one looks worse.
const attributable = 10 * time.Second

func strongest(all []Evidence) float64 {
	out := 0.0
	for _, e := range all {
		out = max(out, e.suspicion)
	}
	return out
}

// NewRelease starts or resumes a release. tick is the expected time between two observations.
func NewRelease(plan Plan, state State, tick time.Duration) *Release {
	plan = plan.WithDefaults()
	r := &Release{plan: plan, tick: tick, state: state}
	if r.state.Status == "" {
		r.state.Status = StatusWatching
	}
	metrics := plan.Metrics
	if !plan.IgnoreTraffic {
		for _, m := range plan.Metrics {
			if m.Kind != KindConversion {
				metrics = append(metrics[:len(metrics):len(metrics)], MetricPlan{Name: m.Name + " traffic", Kind: kindTraffic})
				break
			}
		}
	}
	ticks := float64(plan.StepDuration) * float64(len(plan.Steps)) / float64(tick)
	for _, m := range metrics {
		r.monitors = append(r.monitors, newMonitor(plan, m, ticks, len(metrics)))
		r.health = append(r.health, newHealth(tick))
	}
	return r
}

// State is the last committed state.
func (r *Release) State() State { return r.state }

// Plan is the plan of the release, with its defaults.
func (r *Release) Plan() Plan { return r.plan }

// Commit records that the state of a decision has been written to the flag file.
func (r *Release) Commit(next State) {
	if next.Step != r.state.Step || next.Status != r.state.Status {
		r.samples = 0
	}
	r.state = next
	r.latched = nil
}

// Tick adds the telemetry of a tick and decides what to do.
func (r *Release) Tick(o Observation) Decision {
	if r.created.IsZero() {
		r.created, r.lastData = o.At, o.At
	}
	if r.state.Status.Final() {
		return Decision{Next: r.state}
	}
	fresh := r.observe(o)
	if fresh {
		r.lastData = o.At
	}
	d := Decision{Next: r.state}
	for _, m := range r.monitors {
		d.Evidence = append(d.Evidence, m.evidence())
	}
	if r.latched != nil {
		// A rollback that could not be written stays decided, whatever the telemetry says afterwards.
		r.latched.Evidence = d.Evidence
		return *r.latched
	}
	switch {
	case r.state.Status == StatusWatching:
		r.watch(o.At, &d)
	case r.concluded(o.At, &d):
	case r.state.Status == StatusProbing:
		r.probe(o.At, &d)
	default:
		r.ramp(o.At, fresh, &d)
	}
	if d.Change && d.Next.Status == StatusRolledBack {
		latched := d
		r.latched = &latched
	}
	return d
}

func (r *Release) observe(o Observation) bool {
	ph := phase{percentage: r.state.Percentage, sinceStep: o.At.Sub(r.state.Since), sinceStart: o.At.Sub(r.state.Started)}
	fresh, counted := false, false
	var traffic Sample
	for i, m := range r.monitors {
		if m.metric.Kind == kindTraffic {
			if o.Reports != nil {
				traffic.Control.Total, traffic.Treatment.Total = o.Reports.Control, o.Reports.Treatment
			}
			if fresh {
				m.observeTraffic(o.At, traffic, o.Exposures, ph)
			}
			continue
		}
		s, ok := o.Samples[m.metric.Name]
		if !ok {
			continue
		}
		if s.Control.Total+s.Treatment.Total > 0 {
			fresh = true
		}
		if m.metric.Kind != KindConversion && !counted {
			traffic, counted = s, true
			r.samples += s.Treatment.Total
		}
		m.observe(o.At, s, ph)
		r.health[i].observe(m, s)
	}
	if !counted {
		for _, s := range o.Samples {
			r.samples += s.Treatment.Total
		}
	}
	r.seen = r.seen || fresh
	return fresh
}

func (r *Release) change(d *Decision, at time.Time, status Status, step int, reason string) {
	d.Change = true
	d.Waiting = ""
	d.Next = State{Status: status, Step: step, Started: r.state.Started, Since: at, Reason: reason}
	switch status {
	case StatusRamping:
		d.Next.Percentage = r.plan.Percentage(step)
		if d.Next.Started.IsZero() {
			d.Next.Started = at
		}
	case StatusCompleted:
		d.Next.Percentage = 100
	}
}

func (r *Release) watch(at time.Time, d *Decision) {
	switch {
	case !r.seen:
		d.Waiting = "no telemetry yet, nobody gets the new variation until it can be watched"
	case at.Sub(r.lastData) > r.plan.BlindAfter:
		d.Waiting = "the telemetry stopped"
	case at.Sub(r.created) < r.plan.Baseline:
		d.Waiting = "learning what is normal"
	case r.sick() != "":
		d.Waiting = "the service is unhealthy before the release: " + r.sick()
	default:
		r.change(d, at, StatusRamping, 0, "the telemetry is flowing")
	}
}

// concluded undoes the release when a metric proves the harm.
func (r *Release) concluded(at time.Time, d *Decision) bool {
	for i := range d.Evidence {
		if d.Evidence[i].conclude {
			d.Cause = &d.Evidence[i]
			r.change(d, at, StatusRolledBack, r.state.Step, d.Cause.String())
			return true
		}
	}
	return false
}

func (r *Release) ramp(at time.Time, fresh bool, d *Decision) {
	inStep := at.Sub(r.state.Since)
	silent := at.Sub(r.lastData)
	if !fresh && silent > r.plan.BlindAfter {
		if r.plan.RollbackWhenBlind > 0 && silent > r.plan.RollbackWhenBlind {
			r.change(d, at, StatusRolledBack, r.state.Step,
				fmt.Sprintf("no telemetry for %s, the release cannot be watched", silent.Round(time.Second)))
			return
		}
		d.Waiting = "the telemetry stopped, the percentage does not move"
		return
	}
	if r.shared(at, d) {
		return
	}
	for _, e := range d.Evidence {
		// It either becomes a proof or fades out. A small persistent difference must not block the release forever.
		if e.suspicion > suspicious && inStep < r.plan.MaxStepDuration {
			d.Waiting = "checking " + e.String()
			return
		}
	}
	switch {
	case inStep < r.plan.StepDuration:
		d.Waiting = "observing the step"
	case r.samples < r.plan.MinSamples && (inStep < r.plan.MaxStepDuration || (r.samples == 0 && r.state.Percentage > silentStep)):
		d.Waiting = fmt.Sprintf("%.0f outcomes of the new variation, %.0f are needed", r.samples, r.plan.MinSamples)
	case r.state.Step < len(r.plan.Steps)-1:
		r.change(d, at, StatusRamping, r.state.Step+1,
			fmt.Sprintf("no harm in %.0f outcomes at %g%%", r.samples, r.state.Percentage))
	default:
		r.change(d, at, StatusCompleted, r.state.Step,
			fmt.Sprintf("no harm in %.0f outcomes at %g%%", r.samples, r.state.Percentage))
	}
}

// shared handles the incidents that hurt both variations: comparing them says nothing. If the new variation is the
// cause (it saturates a database, it fills a queue), withdrawing it cures the service.
func (r *Release) shared(at time.Time, d *Decision) bool {
	symptom := r.sick()
	if r.confirm && symptom != "" && r.health[r.symptom].excess() < returned*r.excess {
		symptom = "" // too small to be the same incident
	}
	if symptom == "" {
		if !r.incident.IsZero() && r.recovered.IsZero() {
			r.recovered = at
		}
		if !r.incident.IsZero() && at.Sub(r.recovered) > r.plan.Settle+healthWindow+r.plan.Probe {
			r.incident, r.probed, r.confirm = time.Time{}, false, false
		}
		if !r.incident.IsZero() {
			d.Waiting = "the service just recovered from an incident"
			return true
		}
		return false
	}
	r.recovered = time.Time{}
	if r.incident.IsZero() {
		r.incident = at
	}
	switch {
	case at.Sub(r.incident) < attributable && strongest(d.Evidence) > 2*suspicious:
		d.Waiting = "the new variation looks worse than the old one, confirming"
	case r.confirm:
		r.change(d, at, StatusRolledBack, r.state.Step,
			"the whole service degrades each time the new variation is served: "+symptom)
	case !r.probed:
		r.probed, r.excess = true, r.health[r.symptom].excess()
		r.change(d, at, StatusProbing, r.state.Step,
			"the whole service degraded, withdrawing the new variation to find out if it is the cause: "+symptom)
	default:
		d.Waiting = "a service-wide incident that the release does not cause: " + symptom
	}
	return true
}

func (r *Release) probe(at time.Time, d *Decision) {
	elapsed := at.Sub(r.state.Since)
	cured := r.health[r.symptom].excess() < cured*r.excess
	switch {
	case elapsed < r.plan.Settle+healthWindow:
		d.Waiting = "measuring the service without the new variation"
	case cured:
		r.confirm, r.recovered = true, at
		r.change(d, at, StatusRamping, r.state.Step, "the service recovered, serving the new variation again to confirm")
	case elapsed > r.plan.Probe+r.plan.Settle:
		r.change(d, at, StatusRamping, r.state.Step, "still degraded without the new variation, the release is not the cause")
	default:
		d.Waiting = "measuring the service without the new variation"
	}
}

func (r *Release) sick() string {
	for i, h := range r.health {
		if s := h.symptom(r.monitors[i]); s != "" {
			if !r.probed {
				r.symptom = i
			}
			return s
		}
	}
	return ""
}
