package engine

import (
	"fmt"
	"math"
	"slices"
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

	created  time.Time
	last     time.Time
	inState  time.Duration // how long the current state has been observed by this process, telemetry included
	lastData time.Time
	seen     bool
	samples  float64 // outcomes of the new variation in the current step
	latched  *Decision
	rose     bool // the last change served the new variation to more users
	incident *incident
	trial    *trial
	// acquitted are the monitors whose evidence was caused by a few users, until more users get the new variation.
	acquitted []bool
	trials    []int // on the current step, for each monitor
	checks    []*lastCheck
	refused   time.Time // when a check first refused to leave the step
	// unrelated are the metrics of the incidents that went on without the new variation, probing how long it has been
	// withdrawn for each metric. Both are for the current step.
	unrelated []bool
	probing   []time.Duration
	healthy   time.Duration // how long the service has been observed without an incident
	onsets    float64       // how many incidents started
}

// incident is a degradation of the whole service.
type incident struct {
	metric int
	excess float64 // its size before the probe
	start  time.Time
	over   time.Time // when it stopped, zero while it lasts
	probed time.Time // when the new variation was withdrawn, zero before
	// chance is the probability that an incident that has nothing to do with the release would have started and stopped
	// with the new variation as this one did.
	chance   float64
	innocent bool // it goes on without the new variation
}

const (
	// suspicious delays a step: about 1 harmless step out of 20 waits a bit more.
	suspicious = 3.0
	// silentStep is the highest percentage that can be left without a single outcome of the new variation: in a small
	// audience, nobody may be in the first percents.
	silentStep = 10
	// returned is the share of an incident that has to come back to be the same one.
	returned = 0.6
	// coincidence is the highest chance of an unrelated incident to be taken for an effect of the release. It is higher
	// than the accepted probability of a false rollback because few releases meet an incident.
	coincidence = 0.0005
	// patience is how long an incident that did not start with a step may last before the new variation is withdrawn.
	// Most of them have nothing to do with the release and many are over by then.
	patience = 45 * time.Second
	// rare is how often a service has an incident, when it has not been observed for long.
	rare = 10 * time.Minute
	// again is how often an incident that came once is assumed to come back at least: some come and go by themselves.
	again = time.Minute
	// probingLimit is how long the new variation can be withdrawn on a step for the same metric, in number of Probe.
	probingLimit = 5
	// attributable is how long a service-wide incident is left to the comparison of the variations when one looks worse.
	attributable = 10 * time.Second
)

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
	metrics := slices.Clone(plan.Metrics)
	if i := slices.IndexFunc(metrics, func(m MetricPlan) bool { return m.Kind != KindConversion }); i >= 0 &&
		!plan.IgnoreTraffic {
		metrics = append(metrics, MetricPlan{Name: metrics[i].Name + " traffic", Kind: kindTraffic})
	}
	r.acquitted, r.trials = make([]bool, len(metrics)), make([]int, len(metrics))
	for _, m := range metrics {
		r.monitors = append(r.monitors, newMonitor(plan, m, tick, len(metrics)))
		r.health = append(r.health, newHealth(plan, m))
		if m.Kind != kindTraffic {
			r.checks = append(r.checks, &lastCheck{metric: m})
		}
	}
	r.unrelated, r.probing = make([]bool, len(metrics)), make([]time.Duration, len(metrics))
	return r
}

// State is the last committed state.
func (r *Release) State() State { return r.state }

// Plan is the plan of the release, with its defaults.
func (r *Release) Plan() Plan { return r.plan }

// Commit records the state that is in the flag file. It is usually the one of the last decision, but another controller
// may have written its own: whatever it is, the release goes on from there.
func (r *Release) Commit(next State) {
	if next.Step != r.state.Step || next.Status != r.state.Status {
		r.samples = 0
	}
	r.adopt(next)
	if r.state.Status == StatusProbing && r.incident != nil {
		r.probing[r.incident.metric] += r.inState
	}
	if next.Step != r.state.Step || next.Status != r.state.Status || next.Percentage != r.state.Percentage ||
		!next.Since.Equal(r.state.Since) {
		r.inState = 0
	}
	if next.Step != r.state.Step {
		clear(r.acquitted)
		clear(r.trials)
		clear(r.unrelated)
		clear(r.probing)
		r.refused = time.Time{}
		for _, c := range r.checks {
			c.forget()
		}
	}
	if next.Percentage != r.state.Percentage {
		r.rose = next.Percentage > r.state.Percentage
		for _, m := range r.monitors {
			m.step()
		}
	}
	r.state = next
	if r.latched != nil && !next.Status.Final() {
		// Another controller moved on without the proof of this one: undo what it did.
		r.latched.Next.Step, r.latched.Next.Started = next.Step, next.Started
		return
	}
	r.latched = nil
}

// Tick adds the telemetry of a tick and decides what to do.
func (r *Release) Tick(o Observation) Decision {
	if r.created.IsZero() {
		r.created, r.last, r.lastData = o.At, o.At, o.At
	}
	if r.state.Status.Final() {
		return Decision{Next: r.state}
	}
	if o.At.Sub(r.lastData) <= r.plan.BlindAfter {
		r.inState += o.At.Sub(r.last) // nobody watched the rest of the time
	}
	r.last = o.At
	if r.observe(o) {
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
	case r.blind(o.At, &d):
	case r.state.Status == StatusProbing:
		r.probe(o.At, &d)
	default:
		r.ramp(o.At, &d)
	}
	rises := d.Next.Percentage > r.state.Percentage || d.Next.Status == StatusCompleted
	if stale := r.stale(o.At); d.Change && rises && stale != "" {
		d.Change, d.Next = false, r.state
		d.Waiting = "waiting for fresh telemetry: " + stale
	}
	if d.Change && (d.Next.Step > r.state.Step || d.Next.Status == StatusCompleted) {
		r.checkLast(o.At, &d)
	}
	if d.Change && d.Next.Status == StatusRolledBack {
		latched := d
		r.latched = &latched
	}
	return d
}

func (r *Release) observe(o Observation) bool {
	ph := phase{percentage: r.state.Percentage, sinceStep: r.inState, sinceStart: o.At.Sub(r.state.Started)}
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
		if r.state.Percentage > 0 && (m.metric.Kind != KindConversion || r.inState > r.settled(m)) {
			r.checks[i].observe(o.At, s, r.plan)
		}
		m.observe(o.At, s, ph)
		if r.health[i].observe(o.At, s); r.health[i].sickSince.IsZero() {
			m.remember(o.At, s)
		}
	}
	if !counted {
		for _, s := range o.Samples {
			r.samples += s.Treatment.Total
		}
	}
	r.seen = r.seen || fresh
	return fresh
}

// stale returns a metric whose last sample is older than usual: nobody gets the new variation without a fresh look.
func (r *Release) stale(at time.Time) string {
	for _, m := range r.monitors {
		if m.metric.Kind != kindTraffic && (m.fresh.IsZero() || at.Sub(m.fresh) > m.every+r.tick*3/2) {
			return m.metric.Name
		}
	}
	return ""
}

// checkLast refuses to leave a step while the new variation looks worse. If it goes on, the release is undone: the
// detectors blame a few users, but nobody can tell, and it can neither go on nor wait forever.
func (r *Release) checkLast(at time.Time, d *Decision) {
	for _, c := range r.checks {
		worse, certain := c.worse(r.plan.MinSamples)
		if worse == "" {
			continue
		}
		if !certain {
			r.refused = time.Time{}
		} else if r.refused.IsZero() {
			r.refused = at
		}
		d.Change, d.Next = false, r.state
		d.Waiting = "the new variation looks worse than the old one: " + worse
		if certain && at.Sub(r.refused) >= r.longestRefusal(c.metric.Kind) {
			for i := range d.Evidence {
				if d.Evidence[i].Metric == c.metric.Name {
					d.Cause = &d.Evidence[i]
				}
			}
			r.change(d, at, StatusRolledBack, r.state.Step, "the new variation still looks worse than the old one: "+worse)
		}
		return
	}
	r.refused = time.Time{}
}

// longestRefusal is short for the errors. Users differ much more by their speed and by what they buy: with the same
// evidence, the variations are often different because of who got them, and it fades out as users come and go.
func (r *Release) longestRefusal(kind Kind) time.Duration {
	if kind == KindErrors {
		return 2 * r.plan.StepDuration
	}
	return 3 * r.plan.MaxStepDuration
}

func (r *Release) change(d *Decision, at time.Time, status Status, step int, reason string) {
	d.Change = true
	d.Waiting = ""
	d.Next = State{Status: status, Step: step, Started: r.state.Started, Since: at, Reason: reason}
	switch status {
	case StatusRamping:
		d.Next.Percentage = r.plan.Percentage(step)
		if d.Next.Started.IsZero() || r.state.Status == StatusWatching {
			d.Next.Started = at
		}
	case StatusCompleted:
		d.Next.Percentage = 100
	}
}

func (r *Release) watch(at time.Time, d *Decision) {
	_, symptom := r.sick()
	if r.seen && symptom == "" {
		r.healthy += r.tick
	}
	switch {
	case !r.seen:
		d.Waiting = "no telemetry yet, nobody gets the new variation until it can be watched"
	case at.Sub(r.lastData) > r.plan.BlindAfter:
		d.Waiting = "the telemetry stopped"
	case at.Sub(r.created) < r.plan.Baseline:
		d.Waiting = "learning what is normal"
	case symptom != "":
		d.Waiting = "the service is unhealthy before the release: " + symptom
	default:
		r.change(d, at, StatusRamping, 0, "the telemetry is flowing")
	}
}

// concluded undoes the release when a metric proves the harm.
func (r *Release) concluded(at time.Time, d *Decision) bool {
	if r.state.Percentage == 0 {
		return false // nothing new can be learned
	}
	for i := range d.Evidence {
		if d.Evidence[i].conclude {
			d.Cause = &d.Evidence[i]
			r.change(d, at, StatusRolledBack, r.state.Step, d.Cause.String())
			return true
		}
	}
	return false
}

// blind holds the percentage while nobody can tell what the release does.
func (r *Release) blind(at time.Time, d *Decision) bool {
	silent := at.Sub(r.lastData)
	if silent <= r.plan.BlindAfter {
		return false
	}
	if r.plan.RollbackWhenBlind > 0 && silent > r.plan.RollbackWhenBlind {
		r.change(d, at, StatusRolledBack, r.state.Step,
			fmt.Sprintf("no telemetry for %s, the release cannot be watched", silent.Round(time.Second)))
		return true
	}
	d.Waiting = "the telemetry stopped, the percentage does not move"
	return true
}

func (r *Release) ramp(at time.Time, d *Decision) {
	if r.shared(at, d) || r.doubt(at, d) {
		return
	}
	for _, e := range d.Evidence {
		// It either becomes a proof or fades out. A small persistent difference must not block the release forever.
		if e.suspicion > suspicious && !e.tolerable && r.inState < r.plan.MaxStepDuration {
			d.Waiting = "checking " + e.String()
			return
		}
	}
	reason := fmt.Sprintf("no harm in %.0f outcomes at %g%%", r.samples, r.state.Percentage)
	if r.samples < r.plan.MinSamples {
		reason = fmt.Sprintf("only %.0f outcomes at %g%%, not enough to judge", r.samples, r.state.Percentage)
	}
	switch {
	case r.inState < r.plan.StepDuration:
		d.Waiting = "observing the step"
	case r.samples < r.plan.MinSamples &&
		(r.inState < r.plan.MaxStepDuration || (r.samples == 0 && r.state.Percentage > silentStep)):
		d.Waiting = fmt.Sprintf("%.0f outcomes of the new variation, %.0f are needed", r.samples, r.plan.MinSamples)
	case r.fairest() && r.inState < r.plan.MaxStepDuration && !r.powerful():
		d.Waiting = "not enough conversions yet to notice a drop"
	case r.state.Step < len(r.plan.Steps)-1:
		r.change(d, at, StatusRamping, r.state.Step+1, reason)
	default:
		r.change(d, at, StatusCompleted, r.state.Step, reason)
	}
}

// fairest is true on the step that splits the audience the most evenly: it is where the conversions teach the most.
func (r *Release) fairest() bool {
	split := func(step int) float64 { p := r.plan.Percentage(step); return min(p, 100-p) }
	for i := range r.plan.Steps {
		if split(i) > split(r.state.Step) {
			return false
		}
	}
	return true
}

func (r *Release) powerful() bool {
	return !slices.ContainsFunc(r.monitors, func(m *monitor) bool { return !m.powerful() })
}

// soon is true when the percentage changed so recently that what happens now may be a consequence.
func (r *Release) soon() bool { return r.inState <= r.plan.Settle+healthWindow }

// shared handles the incidents that hurt both variations: comparing them says nothing. If the new variation is the
// cause (it saturates a database, it fills a queue), withdrawing it cures the service.
func (r *Release) shared(at time.Time, d *Decision) bool {
	_, symptom := r.sick()
	in := r.incident
	if in != nil && !in.probed.IsZero() && !in.innocent && r.health[in.metric].excess() < returned*in.excess {
		symptom = "" // too small to be the same incident
	}
	if symptom == "" {
		return r.recovering(at, d)
	}
	if in == nil {
		in = r.newIncident(at)
	}
	r.goesOn(at)
	switch {
	case !in.innocent && r.probing[in.metric] >= probingLimit*r.plan.Probe:
		d.Waiting = "a service-wide incident, the new variation has been withdrawn for too long already: " + symptom
	case in.innocent:
		d.Waiting = "a service-wide incident that the release does not cause: " + symptom
	case at.Sub(in.start) < attributable && strongest(d.Evidence) > 2*suspicious:
		d.Waiting = "the new variation looks worse than the old one, confirming"
	case in.chance == 1 && at.Sub(in.start) < patience:
		d.Waiting = "a service-wide incident, waiting to see if it lasts: " + symptom
	default:
		r.withdraw(at, d, symptom)
	}
	return true
}

func (r *Release) withdraw(at time.Time, d *Decision, symptom string) {
	in := r.incident
	in.excess = r.health[in.metric].excess()
	if !in.probed.IsZero() && in.chance <= coincidence {
		r.change(d, at, StatusRolledBack, r.state.Step,
			"the whole service degrades each time the new variation is served: "+symptom)
		return
	}
	in.probed = at
	r.change(d, at, StatusProbing, r.state.Step,
		"the whole service degraded, withdrawing the new variation to find out if it is the cause: "+symptom)
}

// onset is the chance of an unrelated incident to start in the time spent since the last change.
func (r *Release) onset() float64 {
	spent, healthy := (r.inState + r.tick).Seconds(), r.healthy.Seconds()
	if r.onsets == 0 {
		return spent / (spent + healthy + rare.Seconds())
	}
	return math.Min(math.Max(r.onsets*spent/(spent+healthy), spent/(spent+again.Seconds())), 1)
}

// recovering waits a bit after an incident, in case it comes back.
func (r *Release) recovering(at time.Time, d *Decision) bool {
	if r.incident == nil {
		r.healthy += r.tick
		return false
	}
	if r.incident.over.IsZero() {
		r.incident.over = at
	}
	if at.Sub(r.incident.over) > r.plan.Settle+healthWindow+r.plan.Probe {
		r.incident = nil
		return false
	}
	d.Waiting = "the service just recovered from an incident"
	return true
}

// probe measures the service without the new variation.
func (r *Release) probe(at time.Time, d *Decision) {
	if r.trial != nil {
		r.judge(at, d)
		return
	}
	in := r.incident
	d.Waiting = "measuring the service without the new variation"
	if in == nil || in.excess == 0 {
		// This controller did not see what started the probe. If another one did, it will decide before that.
		if r.inState > r.longestProbe() {
			r.change(d, at, StatusRamping, r.state.Step, "the probe was interrupted, serving the new variation again")
		}
		return
	}
	h := r.health[in.metric]
	// The time is not the same for each probe, so an incident that comes and goes regularly does not stay in step.
	least := r.plan.Settle + healthWindow + time.Duration(in.probed.UnixNano()/int64(r.tick)*7%11)*time.Second
	switch {
	case r.inState < least || !h.covers(r.state.Since.Add(r.plan.Settle)):
	case h.measurable() && h.cured(in.excess):
		r.change(d, at, StatusRamping, r.state.Step, "the service recovered, serving the new variation again to confirm")
	case r.inState > r.plan.Probe+r.plan.Settle && h.measurable(), r.inState > r.plan.MaxStepDuration:
		in.innocent = true
		r.change(d, at, StatusRamping, r.state.Step, "still degraded without the new variation, the release is not the cause")
	}
}

// longestProbe is enough for any other controller to end its probe.
func (r *Release) longestProbe() time.Duration {
	longest := time.Duration(0)
	for _, m := range r.monitors {
		longest = max(longest, r.trialTime(m))
	}
	return longest + healthWindow
}

// adopt follows the incident or the trial through a new state. Whichever controller decided it, all of them see the
// same telemetry and draw the same conclusions.
func (r *Release) adopt(next State) {
	mine := r.trial != nil
	if next.Status != StatusProbing {
		r.trial = nil
	}
	in := r.incident
	switch {
	case next.Status == StatusProbing && r.trial == nil:
		if in == nil {
			in = r.newIncident(next.Since)
		}
		if in != nil {
			r.goesOn(next.Since)
			in.probed = next.Since
		}
	case next.Status != StatusRamping || r.state.Status != StatusProbing:
	case mine:
	case in == nil:
		if metric, symptom := r.sick(); symptom != "" {
			r.unrelated[metric] = true
		}
	case r.health[in.metric].cured(in.excess):
		// what has lasted for long is unlikely to stop just now
		withdrawn, lasted := r.inState.Seconds(), (in.probed.Sub(in.start) + healthWindow).Seconds()
		in.chance *= withdrawn / (withdrawn + lasted)
		in.over = next.Since
	default:
		in.innocent, r.unrelated[in.metric] = true, true
	}
}

// goesOn records that the current incident lasts, or that it came back.
func (r *Release) goesOn(at time.Time) {
	in := r.incident
	if !in.over.IsZero() && !in.innocent {
		in.start = at
		if r.soon() {
			in.chance *= r.onset()
		}
		r.onsets++
	}
	in.over = time.Time{}
}

// newIncident opens an incident if the whole service is degraded.
func (r *Release) newIncident(at time.Time) *incident {
	metric, symptom := r.sick()
	if symptom == "" {
		return nil
	}
	in := &incident{metric: metric, start: at, chance: 1, excess: r.health[metric].excess()}
	if r.rose && r.soon() {
		in.chance = r.onset()
	}
	in.innocent = r.unrelated[metric]
	r.onsets++
	r.incident = in
	return in
}

// sick returns the metric that shows a degradation of the whole service, and its description.
func (r *Release) sick() (int, string) {
	if r.incident != nil {
		return r.incident.metric, r.health[r.incident.metric].symptom()
	}
	for i, h := range r.health {
		if s := h.symptom(); s != "" {
			return i, s
		}
	}
	return 0, ""
}
