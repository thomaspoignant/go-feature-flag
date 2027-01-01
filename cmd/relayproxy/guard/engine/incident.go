package engine

import (
	"math"
	"time"
)

// incident is a degradation of the whole service.
type incident struct {
	metric int
	// excess is its size when the new variation was withdrawn, and peak the largest one: a queue goes on filling.
	excess, peak float64
	halfway      float64 // its size in the middle of the longest probe
	start        time.Time
	over         time.Time // when it stopped, zero while it lasts
	probed       time.Time // when the new variation was withdrawn, zero before
	cured        time.Time // when it stopped without the new variation, zero before
	lastBad      time.Time // without the new variation
	served       time.Duration
	innocent     bool // it goes on without the new variation
}

// suspect adds up what the incidents of a metric say about the release. An incident that has nothing to do with it does
// not know when the new variation is served: it would not keep starting with it, and stopping without it.
type suspect struct {
	// cycles is how many times an incident stopped without the new variation.
	cycles int
	starts []start
	// ended is the logarithm of the chance that they stopped so soon after it by themselves.
	ended float64
	// quiet is how long the service stayed healthy the last time that the new variation was withdrawn.
	quiet time.Duration
}

// start is when an incident started, in seconds.
type start struct {
	served float64 // since the new variation was served
	quiet  float64 // how long the service was healthy just before that, without the new variation
	every  float64 // how often there is an incident while the service is healthy
	at     time.Time
}

const (
	// returned is the share of an incident that has to come back to be the same one.
	returned = 0.6
	// coincidence is the highest chance of an unrelated incident to be taken for an effect of the release. It is higher
	// than the accepted probability of a false rollback because few releases meet an incident.
	coincidence = 0.0015
	// atOnce is the same when it happened only twice: some services have short incidents all the time.
	atOnce = 0.0004
	// After mostCycles the new variation is not served again if a coincidence is unlikely.
	mostCycles, unlikely = 4, 0.03
	// patience is how long an incident that did not start with a step may last before the new variation is withdrawn.
	// Most of them have nothing to do with the release and many are over by then.
	patience = 45 * time.Second
	// rare is how often a service has an incident, when it has not been observed for long.
	rare = 10 * time.Minute
	// again is how often an incident that came once is assumed to come back at least: some come and go by themselves.
	again = time.Minute
	// attributable is how long a service-wide incident is left to the comparison of the variations when one looks worse.
	attributable = 10 * time.Second
	// A service can take long to recover. The incident is not caused by the release when more than persistent of it is
	// left after persistentProbes, in number of Probe. What is left in the end is the new normal if it is less than
	// partly, or if it was still falling: less than falling times what it was halfway.
	persistent, persistentProbes = 0.9, 8
	partly, falling              = 0.5, 0.85
	// longestProbes is how long the service gets to recover at most, in number of Probe too.
	longestProbes = 16
	// slower is how much longer than the pace of the incidents the service has to stay healthy before the last trial.
	slower = 1.25
	// worsened is how many times larger an incident becomes to be another one.
	worsened = 2
	// The service has to stay healthy without the new variation for longer than it did with it, within limits: this is
	// how an incident that comes and goes by itself shows up.
	quietTimes               = 2
	firstQuiet, longestQuiet = 30 * time.Second, 3 * time.Minute
	leastQuiet               = time.Minute // more each time
)

// chance is how likely unrelated incidents are to start and stop like that. An effect of the release takes about the
// same time to show up each time: the longest one counts for all of them, incidents that come regularly do not pass for
// one.
func (s *suspect) chance() float64 {
	longest, out := 0.0, s.ended
	for _, a := range s.starts {
		longest = max(longest, a.served)
	}
	for _, a := range s.starts {
		out += math.Log(math.Min(longest/(longest+a.quiet)+longest/(longest+a.every), 1))
	}
	return math.Exp(out)
}

// pace is the shortest time between two incidents: a job comes back after it, served or not.
func (s *suspect) pace() time.Duration {
	out := time.Duration(0)
	for i := 1; i < len(s.starts); i++ {
		if gap := s.starts[i].at.Sub(s.starts[i-1].at); out == 0 || gap < out {
			out = gap
		}
	}
	return out
}

// contradicted takes back what the last incident added, and what the one before did: this one did not stop.
func (s *suspect) contradicted() {
	s.starts = s.starts[:max(len(s.starts)-2, 0)]
	s.cycles = max(s.cycles-1, 0)
	if len(s.starts) == 0 || s.cycles == 0 {
		*s = suspect{}
	}
}

// soon is true when the percentage changed so recently that what happens now may be a consequence.
func (r *Release) soon() bool {
	late := time.Duration(0)
	for _, m := range r.monitors {
		late = max(late, m.delayed())
	}
	return r.inState <= r.plan.Settle+healthWindow+late
}

// shared handles the incidents that hurt both variations: comparing them says nothing. If the new variation is the
// cause (it saturates a database, it fills a queue), withdrawing it cures the service.
func (r *Release) shared(at time.Time, d *Decision) bool {
	_, symptom := r.sick()
	in, smaller := r.incident, ""
	if in != nil && !in.probed.IsZero() && !in.innocent && r.health[in.metric].excess() < returned*in.excess {
		symptom, smaller = "", symptom // too small to be the same incident
	}
	if symptom == "" {
		return r.recovering(at, d, smaller)
	}
	if in == nil {
		in = r.newIncident(at)
	}
	r.goesOn(at)
	if in.innocent && r.health[in.metric].excess() >= worsened*in.peak {
		r.unrelated[in.metric] = false // it was much smaller without the new variation
		r.newIncident(at)
		in = r.incident
	}
	switch {
	case in.innocent:
		d.Waiting = "a service-wide incident that the release does not cause: " + symptom
	case at.Sub(in.start) < attributable && strongest(d.Evidence) > 2*suspicious:
		d.Waiting = "the new variation looks worse than the old one, confirming"
	case len(r.suspects[in.metric].starts) == 0 && at.Sub(in.start) < patience:
		d.Waiting = "a service-wide incident, waiting to see if it lasts: " + symptom
	default:
		r.withdraw(at, d, symptom)
	}
	return true
}

func (r *Release) withdraw(at time.Time, d *Decision, symptom string) {
	in := r.incident
	s := &r.suspects[in.metric]
	switch {
	case s.cycles == 1 && s.chance() <= atOnce, s.cycles > 1 && s.chance() <= coincidence,
		s.cycles >= mostCycles && s.chance() <= unlikely:
		r.change(d, at, StatusRolledBack, r.state.Step,
			"the whole service degrades each time the new variation is served: "+symptom)
	case s.cycles >= mostCycles:
		in.innocent, r.unrelated[in.metric] = true, true
		d.Waiting = "a service-wide incident that comes and goes by itself: " + symptom
	default:
		r.proposed.excess = r.health[in.metric].excess()
		r.change(d, at, StatusProbing, r.state.Step,
			"the whole service degraded, withdrawing the new variation to find out if it is the cause: "+symptom)
	}
}

// recovering waits a bit after an incident, in case it comes back. symptom is what is left of it.
func (r *Release) recovering(at time.Time, d *Decision, symptom string) bool {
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
	h := r.health[r.incident.metric]
	switch {
	case symptom != "":
		d.Waiting = "a service-wide incident goes on, smaller than before: " + symptom
	case !h.measurable():
		d.Waiting = "a service-wide incident, there is too little traffic to know if it is over"
	case h.excess() >= curedShare*r.incident.excess:
		d.Waiting = "a service-wide incident is less visible, but nothing says that it is over"
	default:
		d.Waiting = "the service looks healthy again, waiting to see if the incident comes back"
	}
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
	h, late := r.health[in.metric], r.monitors[in.metric].delayed()
	if !in.cured.IsZero() {
		r.quiet(at, d)
		return
	}
	in.peak = max(in.peak, h.excess())
	if len(h.window) > 0 && h.bad(in.peak) {
		in.lastBad = at
	}
	// The time is not the same for each probe, so an incident that comes and goes regularly does not stay in step.
	extra := uint64(r.state.Since.Unix()) * 7 % 11 //nolint:gosec // any number, the same for all the controllers
	longest := min(r.plan.MaxStepDuration, longestProbes*r.plan.Probe)
	if in.halfway == 0 && r.inState >= longest/2 {
		in.halfway = h.excess()
	}
	least := r.plan.Settle + healthWindow + time.Duration(extra)*time.Second
	most := min(max(persistentProbes*r.plan.Probe, quietTimes*in.probed.Sub(in.start)), longest)
	left := h.excess() / in.peak
	switch {
	case r.inState < least || !h.covers(r.entered.Add(r.plan.Settle+late)):
	case h.measurable() && h.cured(in.peak):
		in.cured = at
		r.quiet(at, d)
	case r.inState > most+r.plan.Settle+2*late && h.measurable() && left >= persistent,
		r.inState > longest && (!h.measurable() || (left >= partly && h.excess() >= falling*in.halfway)):
		r.proposed.innocent = true
		r.change(d, at, StatusRamping, r.state.Step, "still degraded without the new variation, the release is not the cause")
	case r.inState > longest:
		// it has the rest of the way to go up again
		left := h.excess()
		in.excess, in.peak = math.Max(in.excess-left, 0), math.Max(in.peak-left, 0)
		h.accept()
		in.cured = at
		r.quiet(at, d)
	}
}

// quiet watches the service once the incident stopped without the new variation, before serving it again.
func (r *Release) quiet(at time.Time, d *Decision) {
	in := r.incident
	h, s := r.health[in.metric], r.suspects[in.metric]
	needed := min(in.served, firstQuiet)
	if s.cycles > 0 {
		needed = min(max(quietTimes*in.served, time.Duration(s.cycles)*leastQuiet), longestQuiet)
	}
	if s.cycles >= mostCycles-1 {
		needed = max(needed, min(time.Duration(slower*float64(s.pace())), r.plan.MaxStepDuration))
	}
	switch {
	case h.symptom() != "" && h.excess() >= returned*in.peak:
		r.proposed.innocent = true
		r.change(d, at, StatusRamping, r.state.Step,
			"the incident came back without the new variation, the release is not the cause")
	case at.Sub(in.cured) >= needed:
		r.change(d, at, StatusRamping, r.state.Step, "the service recovered, serving the new variation again to confirm")
	default:
		r.healthy += r.tick
		d.Waiting = "the service recovered, checking that the incident does not come back without the new variation"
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
	in, p := r.incident, r.proposed
	if a := p.accused; a != nil && next.Step == r.state.Step {
		r.accuse(a.monitor, a.evidence, a.column)
	}
	if next.Status == StatusProbing {
		r.adoptProbe(next)
		return
	}
	t := r.trial
	r.trial = nil
	if next.Status != StatusRamping || r.state.Status != StatusProbing {
		return
	}
	switch {
	case t != nil:
		if !p.acquitted && r.monitors[t.monitor].paired(t.evidence.detector) {
			r.accuse(t.monitor, t.evidence, t.column)
		}
		if p.acquitted {
			r.charges[t.monitor] = charge{}
			c := t.evidence.Counts
			r.acquitted[t.monitor], r.gaps[t.monitor] = true, math.Abs(c.TreatmentRate()-c.ControlRate())
		}
	case in == nil:
		if metric, symptom := r.sick(); symptom != "" {
			r.unrelated[metric] = true
		}
	case !p.innocent && (!in.cured.IsZero() || r.health[in.metric].cured(in.peak)):
		if in.cured.IsZero() {
			in.cured = r.last
		}
		// what has lasted for long is unlikely to stop just now
		blur := r.health[in.metric].blur(in.peak)
		withdrawn := (max(in.lastBad.Sub(in.probed), r.plan.Settle) + blur).Seconds()
		lasted := (max(in.probed.Sub(in.start), 0) + blur).Seconds()
		s := &r.suspects[in.metric]
		if n := len(s.starts); n > 0 && s.starts[n-1].at.Equal(in.start) {
			s.starts[n-1].served = r.startedWithin(in.served+r.tick, blur) // its size is known now
		}
		s.cycles, s.quiet = s.cycles+1, r.last.Sub(in.cured)
		s.ended += math.Log(withdrawn / (withdrawn + lasted))
		in.over = r.last
	default:
		in.innocent, r.unrelated[in.metric] = true, true
		r.largest[in.metric] = max(r.largest[in.metric], in.peak)
		r.suspects[in.metric].contradicted()
	}
}

// adoptProbe starts a trial if this is what was proposed, or else blames a service-wide incident.
func (r *Release) adoptProbe(next State) {
	if r.state.Status == StatusProbing && next.Step == r.state.Step && r.trial != nil {
		return
	}
	if t := r.proposed.trial; t != nil && next.Step == r.state.Step {
		r.trial = t
		r.trials[t.monitor]++
		return
	}
	r.trial = nil
	in := r.incident
	if in == nil {
		in = r.newIncident(r.last)
	}
	if in == nil {
		return
	}
	r.goesOn(r.last)
	in.probed, in.cured, in.lastBad, in.halfway = r.last, time.Time{}, time.Time{}, 0
	if r.proposed.excess > 0 {
		in.excess = r.proposed.excess
	}
	in.peak = in.excess
}

// goesOn records that the current incident lasts, or that it came back.
func (r *Release) goesOn(at time.Time) {
	in := r.incident
	if !in.over.IsZero() && !in.innocent {
		r.starts(at)
	}
	in.over = time.Time{}
}

// startedWithin is the time, in seconds, during which an incident that was noticed now would have looked like this one.
func (r *Release) startedWithin(served, blur time.Duration) float64 {
	return max(served, r.plan.Settle+blur).Seconds()
}

// starts records when the incident starts, since the new variation is served.
func (r *Release) starts(at time.Time) {
	in := r.incident
	s := &r.suspects[in.metric]
	if s.cycles > 0 || (r.rose && r.soon()) {
		// what starts at once is not known better than that
		h := r.health[in.metric]
		a := start{at: at, served: r.startedWithin(r.inState+r.tick, h.blur(math.Max(h.excess(), in.peak))),
			quiet: max(again, s.quiet).Seconds(), every: math.Inf(1)}
		if r.onsets > 0 {
			a.every = r.healthy.Seconds() / r.onsets
		}
		if s.cycles == 0 {
			a.quiet = (r.healthy + rare).Seconds()
		}
		s.starts = append(s.starts, a)
	}
	in.start, in.served = at, r.inState
	r.onsets++
}

// newIncident opens an incident if the whole service is degraded.
func (r *Release) newIncident(at time.Time) *incident {
	metric, symptom := r.sick()
	if symptom == "" {
		return nil
	}
	excess := r.health[metric].excess()
	r.incident = &incident{metric: metric, excess: excess, peak: excess, innocent: r.unrelated[metric]}
	if r.incident.innocent {
		r.incident.peak = max(excess, r.largest[metric]) // what is seen first is only its beginning
	}
	r.starts(at)
	return r.incident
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

// suspected keeps what is normal for the service while the release may be the cause of what is not.
func (r *Release) suspected() {
	in := r.incident
	for i, h := range r.health {
		h.suspected = in != nil && in.metric == i && !in.innocent && !in.probed.IsZero()
	}
}
