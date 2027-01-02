package engine

import (
	"fmt"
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
	// Resume is the percentage to serve again after a probe, 0 when it is not known. It is only set while probing: the
	// steps may be edited in the meantime, their index is not enough.
	Resume float64 `json:"resume,omitempty" yaml:"resume,omitempty"`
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

	// The dates of the state come from the clock of whoever wrote it, which can be wrong: they only identify it. Every
	// duration is measured with the times of the observations of this process.
	created  time.Time
	last     time.Time
	before   float64   // the percentage before the current one, 0 when this process does not know it
	entered  time.Time // when this process learned about the current state
	exposed  time.Time // when the new variation was first served, zero before
	arrivals arrivals
	inState  time.Duration // how long the current state has been observed by this process, telemetry included
	watched  time.Duration // the same for all the states
	lastData time.Time
	seen     bool
	samples  float64 // outcomes of the new variation in the current step
	latched  *Decision
	rose     bool    // the last change served the new variation to more users
	served   float64 // percentage of the current step, also while a probe withdraws it
	incident *incident
	trial    *trial
	proposed proposal
	// acquitted are the monitors whose evidence was caused by a few users, until more users get the new variation.
	acquitted []bool
	gaps      []float64 // the differences that were explained
	trials    []int     // on the current step, for each monitor
	checks    []*lastCheck
	charges   []charge // on the current step, for each monitor
	second    secondOpinion
	// unrelated are the metrics of the incidents that went on without the new variation, on the current step.
	unrelated []bool
	// suspects are what the previous incidents of each metric say about the release, for all the steps.
	suspects    []suspect
	backgrounds []background // for each metric
	well        bool         // the service was healthy for a moment since the new variation is served like now
	lingers     bool         // the new variation was withdrawn and is still served
	// largest is how large the incidents that went on without the new variation became, for each metric.
	largest []float64
	healthy time.Duration // how long the service has been observed without an incident
	onsets  float64       // how many incidents started
}

// proposal is what a decision changes besides the state. It only happens once the decision is written.
type proposal struct {
	trial     *trial
	accused   *trial  // the check of the step opens a charge
	excess    float64 // the incident that a probe starts from
	innocent  bool    // the incident goes on without the new variation
	acquitted bool    // the trial acquits its metric
}

const (
	// stillServed is the share of its audience that gets the new variation after it was withdrawn when it is not really: a
	// few clients may never hear about it.
	stillServed = 0.1
	// suspicious delays a step: about 1 harmless step out of 20 waits a bit more.
	suspicious = 3.0
	// silentStep is the highest percentage that can be left without a single outcome of the new variation: in a small
	// audience, nobody may be in the first percents.
	silentStep = 10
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
	r.acquitted, r.trials, r.gaps = make([]bool, len(metrics)), make([]int, len(metrics)), make([]float64, len(metrics))
	for _, m := range metrics {
		r.monitors = append(r.monitors, newMonitor(plan, m, tick, len(metrics)))
		r.health = append(r.health, newHealth(plan, m))
		if m.Kind != kindTraffic {
			r.checks = append(r.checks, &lastCheck{metric: m})
		}
	}
	r.largest = make([]float64, len(metrics))
	r.backgrounds = make([]background, len(metrics))
	r.charges = make([]charge, len(metrics))
	r.unrelated, r.suspects = make([]bool, len(metrics)), make([]suspect, len(metrics))
	r.resume(r.state)
	r.served = r.servedBy(r.state)
	if r.served > plan.Percentage(0) {
		// Nobody knows if new users were already asked, and what the first ones showed.
		r.second = secondOpinion{asked: true, metric: -1}
	}
	return r
}

// Served is the percentage of the current step, also while a probe withdraws the new variation.
func (r *Release) Served() float64 { return r.served }

// LimitTo tells a release resumed during a probe what was served before it, when the caller knows it: an older state
// only has the index of the step, which means something else if the steps were edited.
func (r *Release) LimitTo(served float64) {
	if r.state.Status == StatusProbing && served > 0 {
		r.served = min(r.served, served)
	}
}

// servedBy is what a state serves, or what it served before the probe.
func (r *Release) servedBy(s State) float64 {
	switch {
	case s.Status != StatusProbing:
		return s.Percentage
	case s.Resume > 0 && s.Resume <= 100:
		return s.Resume
	case s.Step < 0 || s.Step >= len(r.plan.Steps):
		return r.plan.Percentage(0) // the steps were edited
	default:
		return r.plan.Percentage(s.Step)
	}
}

// next is the first step above what is served. There is none when the last one has been served.
func (r *Release) next() (step int, ok bool) {
	for i := range r.plan.Steps {
		if r.plan.Percentage(i) > r.served {
			return i, true
		}
	}
	return len(r.plan.Steps) - 1, false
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
	r.proposed = proposal{}
	if next.Step != r.state.Step || next.Status != r.state.Status || next.Percentage != r.state.Percentage ||
		!next.Since.Equal(r.state.Since) {
		r.inState, r.entered = 0, r.last
	}
	r.enter(next)
	r.resume(next)
	if next.Percentage != r.state.Percentage {
		r.rose = next.Percentage > r.state.Percentage
		r.before = r.state.Percentage
		for _, m := range r.monitors {
			m.step()
		}
	}
	if next.Percentage > 0 && r.exposed.IsZero() {
		r.exposed = r.last
	}
	r.state = next
	if r.latched != nil && !next.Status.Final() {
		// Another controller moved on without the proof of this one: undo what it did.
		r.latched.Next.Step, r.latched.Next.Started = next.Step, next.Started
		return
	}
	r.latched = nil
}

// enter forgets what is only true for a step when a state serves another one.
func (r *Release) enter(next State) {
	served := r.served
	if next.Status != StatusProbing || next.Step != r.state.Step || next.Resume > 0 || r.state.Status == StatusWatching {
		served = r.servedBy(next)
	}
	if next.Step == r.state.Step && served == r.served {
		return
	}
	r.askNewUsers(next, served)
	r.served, r.samples = served, 0
	clear(r.acquitted)
	clear(r.trials)
	clear(r.charges)
	clear(r.unrelated)
	for _, c := range r.checks {
		c.forget()
		c.doubted, c.refused = watchedSince{}, watchedSince{}
	}
}

// Tick adds the telemetry of a tick and decides what to do.
func (r *Release) Tick(o Observation) Decision {
	if r.created.IsZero() {
		r.created, r.last, r.lastData, r.entered = o.At, o.At, o.At, o.At
		if r.state.Percentage > 0 || r.state.Status == StatusProbing {
			r.exposed = o.At
			if r.served > r.plan.Percentage(0) {
				r.exposed = o.At.Add(-r.plan.WarmUp) // it was served on another step before the restart
			}
		}
	}
	r.proposed = proposal{}
	if r.state.Status.Final() {
		return Decision{Next: r.state}
	}
	if o.At.Sub(r.lastData) <= r.blindAfter() {
		r.inState += o.At.Sub(r.last) // nobody watched the rest of the time
		r.watched += o.At.Sub(r.last)
	}
	r.last = o.At
	r.followWithdrawal(o)
	if r.observe(o) {
		if r.seen {
			r.arrivals.add(o.At.Sub(r.lastData))
		}
		r.lastData, r.seen = o.At, true
	}
	r.followBackground(o.At)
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
		if r.probe(o.At, &d); r.lingers && !d.Change {
			d.Waiting = "the new variation is withdrawn, but some users still get it: nothing can be measured without it yet"
		}
	default:
		r.ramp(o.At, &d)
	}
	rises := d.Next.Percentage > r.state.Percentage || d.Next.Status == StatusCompleted
	if stale := r.stale(o.At); d.Change && rises && stale != "" {
		d.Change, d.Next = false, r.state
		d.Waiting = "waiting for fresh telemetry: " + stale
	}
	if d.Change && (d.Next.Percentage > r.served || d.Next.Status == StatusCompleted) {
		r.checkLast(o.At, &d)
	}
	if d.Change && d.Next.Status == StatusRolledBack {
		latched := d
		r.latched = &latched
	}
	return d
}

// followWithdrawal restarts a probe as long as the new variation is still served: some relays read the flag file late,
// and the service cannot be judged without it before that.
func (r *Release) followWithdrawal(o Observation) {
	r.lingers = false
	late := r.arrivals.interval() + r.plan.Settle
	if r.state.Status != StatusProbing || r.inState <= late {
		return
	}
	still := false
	check := func(control, treatment float64) {
		still = still || (treatment > 0 && treatment >= stillServed*r.served/100*(control+treatment))
	}
	if o.Exposures != nil {
		check(o.Exposures.Control, o.Exposures.Treatment)
	}
	for _, m := range r.plan.Metrics {
		if s, ok := o.Samples[m.Name]; ok && m.Kind != KindConversion {
			check(s.Control.Total, s.Treatment.Total)
		}
	}
	if !still {
		return
	}
	r.lingers = true
	r.inState, r.entered = late, o.At.Add(-late)
	if in := r.incident; in != nil {
		in.probed = r.entered
	}
}

func (r *Release) observe(o Observation) bool {
	ph := phase{percentage: r.state.Percentage, before: r.before, sinceStep: r.inState}
	if !r.exposed.IsZero() {
		ph.sinceStart = o.At.Sub(r.exposed)
	}
	fresh, counted := false, false
	r.suspected()
	var traffic Sample
	for i, m := range r.monitors {
		if m.metric.Kind == kindTraffic {
			if o.Reports != nil {
				traffic.Control.Total, traffic.Treatment.Total = o.Reports.Control, o.Reports.Treatment
			}
			if fresh {
				m.follow(o.At)
				m.observeTraffic(o.At, traffic, o.Exposures, ph)
			}
			if e := o.Exposures; e != nil {
				r.health[i].served = !r.exposed.IsZero()
				r.health[i].observeReports(o.At, e.Control+e.Treatment, traffic.Control.Total+traffic.Treatment.Total)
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
		s = r.compared(i, o.At, s, ph)
		m.observe(o.At, s, ph)
		r.health[i].served = !r.exposed.IsZero()
		if r.health[i].observe(o.At, s); r.health[i].sickSince.IsZero() {
			m.remember(o.At, s)
		}
	}
	if !counted {
		for _, s := range o.Samples {
			r.samples += s.Treatment.Total
		}
	}
	return fresh
}

// compared gives the sample of a metric to its last check, and returns what the detectors can compare of it.
func (r *Release) compared(i int, at time.Time, s Sample, ph phase) Sample {
	m, served := r.monitors[i], r.state.Percentage > 0
	if m.metric.Kind != KindConversion {
		if served && m.arrived(s, ph) && !m.mixed(ph) {
			r.checks[i].observe(at, s, r.plan)
		}
		return s
	}
	m.lag.observe(ph, s.Treatment)
	due := m.lag.due(s, r.tick)
	if s.Users != nil {
		s = m.cohort.credit(s, r.state.Percentage)
		due = s
	} else {
		m.sales.observe(at, counts(s), m.metric.Tolerance, conversionTemper, m.threshold)
	}
	switch {
	case !served || r.inState <= r.settled(m):
	case m.counted():
		r.checks[i].take(m.sales.compared(r.entered.Add(r.settled(m))), r.plan)
	default:
		r.checks[i].observe(at, due, r.plan)
	}
	return s
}

// stale returns a metric whose last sample is older than usual: nobody gets the new variation without a fresh look.
func (r *Release) stale(at time.Time) string {
	for _, m := range r.monitors {
		if m.metric.Kind != kindTraffic && (m.fresh.IsZero() || at.Sub(m.fresh) > m.arrivals.interval()+r.tick*3/2) {
			return m.metric.Name
		}
	}
	return ""
}

// checkLast refuses to leave a step while the new variation looks worse. If it goes on, the release is undone: the
// detectors blame a few users, but nobody can tell, and it can neither go on nor wait forever.
func (r *Release) checkLast(at time.Time, d *Decision) {
	for i, c := range r.checks {
		worse := r.worse(i)
		if worse.text == "" || r.harmlessFor(i, worse) {
			continue
		}
		if worse.certain && r.confirmed(i, worse) {
			d.Cause = &d.Evidence[i]
			r.change(d, at, StatusRolledBack, r.state.Step, "the users who just got the new variation confirm it: "+worse.text)
			return
		}
		if worse.serious() && r.try(at, d, r.trialOf(i, worse, d.Evidence[i])) {
			return
		}
		if t := r.trialOf(i, worse, d.Evidence[i]); r.undecided(t) {
			r.proposed.accused = t
			if r.inState >= r.trialTime(r.monitors[i])+r.monitors[i].delayed() && r.withdrawFor(at, d, t) {
				return
			}
			percentage := r.state.Percentage
			r.change(d, at, StatusRamping, r.state.Step,
				"held, too few users can tell if the new variation is the cause: "+t.evidence.String())
			d.Next.Percentage = percentage
			return
		}
		if percentage := r.moreUsers(c.metric.Kind); worse.serious() && percentage > 0 && !r.otherErrors(i) {
			r.change(d, at, StatusRamping, r.state.Step,
				"asking new users, the first ones could explain that the new variation looks worse: "+worse.text)
			d.Next.Percentage = percentage
			return
		}
		d.Change, d.Next = false, r.state
		d.Waiting = "the new variation looks worse than the old one: " + worse.text
		if worse.before {
			return // it may only hold the release: what is left of other steps never fades out otherwise
		}
		if c.expired(r.watched, worse.certain, r.longestRefusal(c.metric.Kind)) {
			for i := range d.Evidence {
				if d.Evidence[i].Metric == c.metric.Name {
					d.Cause = &d.Evidence[i]
				}
			}
			r.change(d, at, StatusRolledBack, r.state.Step, "the new variation still looks worse than the old one: "+worse.text)
		}
		return
	}
}

// worse is the difference that the check of a metric finds, or that its users show.
func (r *Release) worse(i int) difference {
	c, m := r.checks[i], r.monitors[i]
	worse := c.worse(r.plan.MinSamples)
	switch {
	case worse.text != "" || !m.luck.known:
	case c.metric.Kind == KindErrors:
		if users, proof := m.harmed(); proof > victimsDoubt {
			return difference{text: c.describe(0, users), counts: users, certain: proof > m.threshold,
				before: !m.harmedNow()}
		}
	case c.metric.Kind == KindConversion && c.doubted.known && m.paired(0) && !r.acquitted[i]:
		return c.difference(m.luck.sums(0)) // it does not go on just because the last minutes were lucky
	}
	return worse
}

// undecided is true when the users are too few to blame the release, and trials compare them with themselves.
func (r *Release) undecided(t *trial) bool {
	m := r.monitors[t.monitor]
	return m.paired(t.evidence.detector) && m.unlucky(t.evidence.detector) < unluckyProof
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
		if r.state.Status == StatusProbing {
			d.Next.Percentage = r.served // never more than before the probe
		}
		if d.Next.Started.IsZero() || r.state.Status == StatusWatching {
			d.Next.Started = at
		}
	case StatusProbing:
		d.Next.Resume = r.served
	case StatusCompleted:
		d.Next.Percentage = 100
	}
	d.Next.Reason += r.doubts(d.Next)
}

func (r *Release) watch(at time.Time, d *Decision) {
	_, symptom := r.sick()
	if r.seen && symptom == "" {
		r.healthy += r.tick
	}
	switch {
	case !r.seen:
		d.Waiting = "no telemetry yet, nobody gets the new variation until it can be watched"
	case at.Sub(r.lastData) > r.blindAfter():
		d.Waiting = "the telemetry stopped"
	case at.Sub(r.created) < r.plan.Baseline:
		d.Waiting = "learning what is normal"
	case symptom != "":
		d.Waiting = "the service is unhealthy before the release: " + symptom
	default:
		step, _ := r.next()
		r.change(d, at, StatusRamping, step, "the telemetry is flowing")
	}
}

// concluded undoes the release when a metric proves the harm.
func (r *Release) concluded(at time.Time, d *Decision) bool {
	if r.state.Percentage == 0 {
		return false // nothing new can be learned
	}
	for i := range d.Evidence {
		if e := d.Evidence[i]; e.conclude && !r.innocent(i, e.Counts) {
			if r.questionable(i, e.Counts) && r.state.Status == StatusRamping &&
				r.try(at, d, &trial{monitor: i, evidence: e, column: r.monitors[i].column(e.detector), proven: true}) {
				return true
			}
			if e.late {
				continue
			}
			d.Cause = &d.Evidence[i]
			r.change(d, at, StatusRolledBack, r.state.Step, d.Cause.String())
			return true
		}
	}
	return false
}

const (
	// missedArrivals is how many arrivals in a row must be missing before the telemetry is said to have stopped.
	missedArrivals = 3
	// slowestExpected is the interval assumed until it is known: it is the default of the scrapes of Prometheus.
	slowestExpected = time.Minute
)

// blindAfter is the one of the plan, unless the telemetry is slower than that when it works.
func (r *Release) blindAfter() time.Duration {
	return max(r.plan.BlindAfter, missedArrivals*max(r.arrivals.interval(), r.tick))
}

// rollbackWhenBlind is never shorter than blindAfter.
func (r *Release) rollbackWhenBlind() time.Duration {
	after := max(r.plan.RollbackWhenBlind, r.blindAfter())
	if !r.arrivals.known() {
		return max(after, missedArrivals*slowestExpected)
	}
	return after
}

// blind holds the percentage while nobody can tell what the release does.
func (r *Release) blind(at time.Time, d *Decision) bool {
	silent := at.Sub(r.lastData)
	if silent <= r.blindAfter() {
		return false
	}
	if r.plan.RollbackWhenBlind > 0 && silent > r.rollbackWhenBlind() {
		r.change(d, at, StatusRolledBack, r.state.Step,
			fmt.Sprintf("no telemetry for %s, the release cannot be watched", silent.Round(time.Second)))
		return true
	}
	d.Waiting = "the telemetry stopped, the percentage does not move"
	return true
}

func (r *Release) ramp(at time.Time, d *Decision) {
	if r.shared(at, d) || r.charged(at, d) || r.doubt(at, d) {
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
	next, more := r.next()
	usual := r.usualIncident()
	switch {
	case r.inState < r.plan.StepDuration:
		d.Waiting = "observing the step"
	case usual != "" && (!r.well || r.inState < r.plan.MaxStepDuration):
		d.Waiting = "a service-wide incident, like those that the service has without the new variation: " + usual
	case r.inState < r.uncleared():
		d.Waiting = "the service degraded with the new variation and recovered without it, making sure that it does not again"
	case r.samples < r.plan.MinSamples &&
		(r.inState < r.plan.MaxStepDuration || (r.samples == 0 && r.state.Percentage > silentStep)):
		d.Waiting = fmt.Sprintf("%.0f outcomes of the new variation, %.0f are needed", r.samples, r.plan.MinSamples)
	case r.fairest() && r.inState < r.plan.MaxStepDuration && !r.powerful():
		d.Waiting = "not enough conversions yet to notice a drop"
	case more:
		r.change(d, at, StatusRamping, next, reason)
	default:
		r.change(d, at, StatusCompleted, next, reason)
	}
}

// fairest is true on the step that splits the audience the most evenly: it is where the conversions teach the most.
func (r *Release) fairest() bool {
	split := func(p float64) float64 { return min(p, 100-p) }
	for i := range r.plan.Steps {
		if split(r.plan.Percentage(i)) > split(r.state.Percentage) {
			return false
		}
	}
	return true
}

func (r *Release) powerful() bool {
	return !slices.ContainsFunc(r.monitors, func(m *monitor) bool { return !m.powerful() })
}
