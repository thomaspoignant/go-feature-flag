package engine

import (
	"math"
	"slices"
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
	sick         time.Time // the last time that it was not cured without the new variation
	served       time.Duration
	known        int  // how many incidents the service had without the new variation before
	met          bool // the service had a usual incident since it was withdrawn
	returned     bool // it showed that the service has incidents too, which nobody knew
	innocent     bool // it goes on without the new variation
	persists     bool // it did not stop at all without it
}

// suspect adds up what the incidents of a metric say about the release. An incident that has nothing to do with it does
// not know when the new variation is served: it would not keep starting with it, and stopping without it.
type suspect struct {
	// cycles is how many times an incident stopped without the new variation.
	cycles int
	starts []start
	// ended is the logarithm of the chance that they stopped so soon after it by themselves.
	ended float64
	// calm is how long the service was healthy before the first incident.
	calm time.Duration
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
	// twice is the same when it also stopped twice, and twiceSharply when it did at once both times: sharply is the
	// chance to stop that soon. An unrelated incident does not know that the new variation was withdrawn.
	// An incident that comes back regularly would have been seen before or after, if the service was healthy for calmer
	// times longer than the time between the two.
	twice, twiceSharply, sharply = 0.0008, 0.0045, 0.62
	calmer                       = 1.75
	// alike is how much longer one of the two can take to show up than the other one: an effect of the release takes
	// about the same time, two incidents of a service that has several in a row do not. Otherwise it takes unalike.
	alike, unalike = 1.3, 0.0015
	// After mostCycles the new variation is not served again if a coincidence is unlikely.
	mostCycles, unlikely = 4, 0.03
	// tooOften is the highest chance that undoes the release when incidents start more often each time that the new
	// variation is served, and sooner than without it: the service has its own, and the release adds some.
	tooOften = 0.002
	// hadBefore multiplies all of them when the service had such an incident without the new variation.
	hadBefore = 0.2
	// longer is how much longer than it took the incidents to show up a step has to be healthy after them.
	longer = 1.5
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
	// slower is how much longer than the pace of the incidents the service has to stay healthy before the next trial.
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

// proven is true when serving the new variation once more would teach nothing: the incident started each time that it
// was served, and stopped each time that it was withdrawn. healthy is for how long it did not come back since, strict
// multiplies the highest chance.
func (s *suspect) proven(healthy time.Duration, strict float64) bool {
	if s.cycles < 2 || len(s.starts) < 2 {
		return false
	}
	if s.cycles == 2 && s.ended <= math.Log(sharply) && max(s.calm, healthy).Seconds() >= calmer*s.pace().Seconds() {
		first, second := s.starts[0].served, s.starts[1].served
		if max(first, second) > alike*min(first, second) {
			return s.chance() <= unalike*strict
		}
		return s.chance() <= twiceSharply*strict
	}
	return s.chance() <= twice*strict
}

// uncleared is how long a step has to go without an incident after some that nothing explained but the new variation:
// longer than it took them to show up.
func (r *Release) uncleared() time.Duration {
	longest := 0.0
	for _, s := range r.suspects {
		for _, a := range s.starts {
			longest = max(longest, a.served)
		}
	}
	return min(time.Duration(longer*longest*float64(time.Second)), r.plan.MaxStepDuration)
}

// pace is the time between the last two incidents: a job comes back after it, served or not.
func (s *suspect) pace() time.Duration {
	if n := len(s.starts); n > 1 {
		return s.starts[n-1].at.Sub(s.starts[n-2].at)
	}
	return 0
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
	if in.innocent && (r.health[in.metric].excess() >= worsened*in.peak ||
		(!in.persists && at.Sub(in.start) >= healthMemory)) {
		r.unrelated[in.metric] = false // it was much smaller, or shorter, without the new variation
		r.incident = nil
		in = r.newIncident(at)
	}
	switch {
	case in.innocent:
		d.Waiting = "a service-wide incident that the release does not cause: " + symptom
	case at.Sub(in.start) < attributable && strongest(d.Evidence) > 2*suspicious:
		d.Waiting = "the new variation looks worse than the old one, confirming"
	case len(r.suspects[in.metric].starts) == 0 && at.Sub(in.start) < patience && !r.repeats(in.metric):
		d.Waiting = "a service-wide incident, waiting to see if it lasts: " + symptom
	default:
		r.withdraw(at, d, symptom)
	}
	return true
}

// repeats is true when incidents come back while the new variation is served, and nobody knows if they would without
// it.
func (r *Release) repeats(metric int) bool {
	b := &r.backgrounds[metric]
	return b.worse > 0 || (len(b.known) == 0 && b.repeated > 1)
}

func (r *Release) withdraw(at time.Time, d *Decision, symptom string) {
	in := r.incident
	s := &r.suspects[in.metric]
	chance := s.chance() / r.stricter()
	switch {
	case s.cycles == 1 && chance <= atOnce, s.cycles > 1 && chance <= coincidence,
		s.cycles >= mostCycles && chance <= unlikely,
		r.backgrounds[in.metric].chance() <= tooOften:
		r.change(d, at, StatusRolledBack, r.state.Step,
			"the whole service degrades each time the new variation is served: "+symptom)
	default:
		r.proposed.excess = r.health[in.metric].excess()
		r.change(d, at, StatusProbing, r.state.Step,
			"the whole service degraded, withdrawing the new variation to find out if it is the cause: "+symptom)
	}
}

// lastWord is how long the service stays healthy without the new variation before the release is undone for its
// incidents. Nobody suffers meanwhile, and a service that has its own shows one.
func (r *Release) lastWord(s suspect) time.Duration {
	return min(max(time.Duration(calmer*float64(s.pace())), leastQuiet), longestQuiet)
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
	default:
		in.sick = at
	}
}

// quiet watches the service once the incident stopped without the new variation, before serving it again.
func (r *Release) quiet(at time.Time, d *Decision) {
	in := r.incident
	h, s := r.health[in.metric], r.suspects[in.metric]
	needed := min(in.served, firstQuiet)
	if s.cycles > 0 {
		needed = min(max(quietTimes*in.served, time.Duration(s.cycles)*leastQuiet), longestQuiet)
		if !in.met {
			needed = max(needed, min(time.Duration(slower*float64(s.pace())), max(r.plan.MaxStepDuration, longestQuiet)))
		}
	}
	if s.cycles > 0 { // an incident that comes regularly must not stay in step with the trials
		needed += time.Duration(r.dice() * float64(needed))
	}
	b := &r.backgrounds[in.metric]
	after, alone := r.stopped(), b.now == nil && len(b.known) <= in.known && !in.returned
	guilty := alone && after.proven(at.Sub(in.start), r.stricter())
	if s.cycles == 0 && r.repeats(in.metric) {
		needed = max(needed, min(time.Duration(usually*float64(b.gap)), longestQuiet))
	}
	switch back, waiting := r.cameBack(at); {
	case waiting != "":
		d.Waiting = waiting
	case back:
		r.proposed.innocent = true
		r.change(d, at, StatusRamping, r.state.Step,
			"the incident came back without the new variation, the release is not the cause")
	case guilty && at.Sub(in.cured) >= r.lastWord(after):
		r.change(d, at, StatusRolledBack, r.state.Step,
			"the whole service degrades each time the new variation is served, and recovers without it: "+
				h.describe(h.before()+in.peak))
	case guilty:
		r.healthy += r.tick
		d.Waiting = "the service recovered without the new variation, making sure that it has no such incident by itself"
	case at.Sub(in.cured) >= needed && (h.symptom() == "" || at.Sub(in.cured) >= needed+leastQuiet):
		r.change(d, at, StatusRamping, r.state.Step, "the service recovered, serving the new variation again to confirm")
	default:
		r.healthy += r.tick
		d.Waiting = "the service recovered, checking that the incident does not come back without the new variation"
	}
}

// stricter multiplies the chances that undo the release: the proof has to be stronger when the service had such an
// incident without the new variation.
func (r *Release) stricter() float64 {
	in := r.incident
	if r.backgrounds[in.metric].had(in.peak, max(in.probed.Sub(in.start), 0)) {
		return hadBefore
	}
	return 1
}

// dice is a number from 0 to 1, the same for all the controllers, that no incident can be in step with.
func (r *Release) dice() float64 {
	x := uint64(r.state.Since.Unix()) * 0x9e3779b97f4a7c15 //nolint:gosec // any number
	return float64((x^x>>32)*0xbf58476d1ce4e5b9>>40) / (1 << 24)
}

// cameBack is true when the incident of the probe also happens without the new variation. waiting says why it is not
// known yet.
func (r *Release) cameBack(at time.Time) (back bool, waiting string) {
	in := r.incident
	b, h := &r.backgrounds[in.metric], r.health[in.metric]
	switch {
	case b.usual():
		in.met = true
		in.known = len(b.known) + 1
		return false, "the service has such incidents without the new variation too"
	case b.now != nil && b.now.idle:
		if at.Sub(b.now.start) < min(r.plan.MaxStepDuration, longestProbes*r.plan.Probe) {
			return false, "the incident came back without the new variation, measuring how long it lasts"
		}
		return true, ""
	case b.now == nil && len(b.known) > in.known:
		if b.had(in.peak, in.probed.Sub(in.start)) {
			return true, ""
		}
		in.returned = in.returned || in.known == 0
		in.known = len(b.known) // the service has incidents, but this one was worse
		return false, "the service has incidents without the new variation too, but smaller ones"
	}
	return h.symptom() != "" && h.excess() >= returned*in.peak, ""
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
		r.suspects[in.metric] = r.stopped()
		in.over = r.last
	case len(r.backgrounds[in.metric].known) > in.known:
		// This is what the service does without the new variation. It does not clear what is worse than that.
		r.suspects[in.metric].contradicted()
		r.incident = nil
	default:
		in.innocent, r.unrelated[in.metric], in.persists = true, true, in.cured.IsZero()
		r.largest[in.metric] = max(r.largest[in.metric], in.peak)
		r.suspects[in.metric].contradicted()
	}
}

// stopped is what is known once the incident stopped without the new variation.
func (r *Release) stopped() suspect {
	in, s := r.incident, r.suspects[r.incident.metric]
	s.starts = slices.Clone(s.starts)
	// what has lasted for long is unlikely to stop just now
	blur := r.health[in.metric].blur(in.peak)
	withdrawn := max(in.lastBad.Sub(in.probed), in.sick.Add(-healthWindow).Sub(in.probed), r.plan.Settle) + blur
	lasted := max(in.probed.Sub(in.start), 0) + blur
	if n := len(s.starts); n > 0 && s.starts[n-1].at.Equal(in.start) {
		s.starts[n-1].served = r.startedWithin(in.served+r.tick, blur) // its size is known now
	}
	s.cycles, s.quiet = s.cycles+1, r.last.Sub(in.cured)
	s.ended += math.Log(withdrawn.Seconds() / (withdrawn + lasted).Seconds())
	return s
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
	in.probed, in.cured, in.lastBad, in.sick, in.halfway = r.last, time.Time{}, time.Time{}, time.Time{}, 0
	in.known, in.returned = len(r.backgrounds[in.metric].known), false
	in.met = false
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
			a.every = max(again.Seconds(), r.healthy.Seconds()/r.onsets)
		}
		if s.cycles == 0 {
			a.quiet, s.calm = (r.healthy + rare).Seconds(), r.healthy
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
		return r.incident.metric, r.symptom(r.incident.metric)
	}
	for i := range r.health {
		if s := r.symptom(i); s != "" {
			return i, s
		}
	}
	return 0, ""
}

// suspected keeps what is normal for the service while the release may be the cause of what is not.
func (r *Release) suspected() {
	in := r.incident
	for i, h := range r.health {
		h.suspected = r.backgrounds[i].usual() ||
			(in != nil && in.metric == i && !in.innocent && !in.probed.IsZero()) ||
			(in != nil && in.metric == i && !in.persists && in.over.IsZero())
	}
}
