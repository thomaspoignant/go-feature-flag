package engine

import (
	"math"
	"time"
)

// trial withdraws the new variation when it looks worse than the old one, but a few users could be the reason. If it is
// harmful, the whole service gets better by what it broke. If not, their outcomes come back with the old variation.
type trial struct {
	monitor  int
	evidence Evidence
	column   int
	claim    float64
	with     window
	// proven is true when it takes an acquittal not to undo the release.
	proven bool
}

const (
	// trialEvidence is the log-likelihood ratio that ends a trial against the new variation. It takes more to acquit it:
	// a harmful release passes for a few users less than once in 100 trials.
	trialEvidence = 8.0
	// trialErrors is the same for the errors: the users differ less by them.
	trialErrors  = 3
	trialAcquits = 4.6
	// trialDoubt is enough at the end of a trial, when it brought no better evidence.
	trialDoubt = 2.5
	// smallerClaim is the share of the harm that must be ruled out too: what is measured when the harm is detected is
	// often more than what it is.
	smallerClaim = 0.5
	// trialsPerStep is how many times a metric can withdraw the new variation on a step.
	trialsPerStep = 2
	// salesTrials is the same when the conversions can be late, if the last ones left an evidence that is promising.
	salesTrials, promising = 6, 2.0
	// trialPower is the evidence that a trial must be able to bring to be worth it.
	trialPower = 2.5
	// salesPower is the same for the conversions that can be late: what the trials bring adds up.
	salesPower = 2.0
	// trialProbes is how long a trial lasts at most, in number of Probe. The harm is over while it does.
	trialProbes = 4
	// muchSlower is the additional share of slow requests that needs no confirmation.
	muchSlower = 0.4
	// grown is how much a difference that was explained can grow before it counts again.
	grown = 1.5
)

// trialTime is how long a trial lasts at most.
func (r *Release) trialTime(m *monitor) time.Duration {
	if m.metric.Kind == KindErrors {
		return r.settled(m) + 2*r.plan.Probe
	}
	return r.settled(m) + trialProbes*r.plan.Probe
}

// settled is when the outcomes do not depend on the new variation anymore.
func (r *Release) settled(m *monitor) time.Duration { return r.plan.Settle + m.metric.Delay }

// doubt starts a trial for the first metric with an evidence that is worth it.
func (r *Release) doubt(at time.Time, d *Decision) bool {
	for i, m := range r.monitors {
		e := d.Evidence[i]
		if m.counted() && m.sales.value >= promising {
			e.Since, e.Counts, e.local = m.sales.since, m.sales.counts, true
		}
		if e.local && r.try(at, d, &trial{monitor: i, evidence: e, column: m.column(e.detector)}) {
			return true
		}
	}
	return false
}

// try starts a trial if it can tell something.
func (r *Release) try(at time.Time, d *Decision, t *trial) bool {
	if r.acquitted[t.monitor] || r.trials[t.monitor] >= r.monitors[t.monitor].mostTrials() {
		return false
	}
	return r.withdrawFor(at, d, t)
}

// mostTrials is more when each of them tells a bit more about the conversions that are lost or late.
func (m *monitor) mostTrials() int {
	if m.counted() && m.sales.value >= promising {
		return salesTrials
	}
	return trialsPerStep
}

// withdrawFor withdraws the new variation if it can tell if what was found is a harm.
func (r *Release) withdrawFor(at time.Time, d *Decision, t *trial) bool {
	m := r.monitors[t.monitor]
	t.claim, t.with = claim(t.evidence.Counts), window{t.evidence.Since.Add(-time.Nanosecond), at}
	outcomes := m.crowd.rate(m.tick.Seconds()) * 2 * r.plan.Probe.Seconds()
	power, least := math.Inf(1), trialPower
	switch {
	case m.counted() && len(m.sales.blocks) > 0:
		c := t.evidence.Counts
		kept := min(m.sales.lost.kept, c.TreatmentRate()/math.Max(c.ControlRate(), neverZero))
		power, least = m.sales.returning(kept), salesPower
	case !m.paired(t.evidence.detector):
		power = m.ledger.power(t.claim, t.with, outcomes, t.column)
	}
	if power < least {
		return false
	}
	r.proposed.trial = t
	r.change(d, at, StatusProbing, r.state.Step,
		"withdrawing the new variation to find out if it is the cause or a few users: "+t.evidence.String())
	return true
}

// innocent is true when a trial of the current step explained the difference, and it did not grow since.
func (r *Release) innocent(i int, c Counts) bool {
	return r.acquitted[i] && r.monitors[i].metric.Kind != KindErrors &&
		math.Abs(c.TreatmentRate()-c.ControlRate()) <= grown*r.gaps[i]
}

// questionable is true when a proof has to be confirmed by a trial: without the users, nobody knows how unlike they are
// for a latency or a conversion. The harm stops when the trial starts.
func (r *Release) questionable(i int, c Counts) bool {
	m := r.monitors[i]
	switch {
	case m.luck.known:
		return false
	case m.metric.Kind == KindLatency:
		return c.TreatmentRate()-c.ControlRate() < muchSlower
	default:
		return m.metric.Kind == KindConversion
	}
}

// enoughCrossed is the evidence that it takes when the users are compared with themselves: all the trials had their
// chance, and before the end of this one each tick has its own.
func enoughCrossed(trials int, over bool) float64 {
	enough := crossedProof + math.Log(math.Max(float64(trials), 1))
	if !over {
		enough += crossedEarly
	}
	return enough
}

// judge ends the trial when the service with and without the new variation is known well enough.
func (r *Release) judge(at time.Time, d *Decision) {
	t := r.trial
	m := r.monitors[t.monitor]
	d.Waiting = "measuring the service without the new variation"
	settled := r.settled(m) + m.delayed()
	if r.inState <= settled {
		return
	}
	without := window{r.entered.Add(settled), at}
	convinced, doubt := trialEvidence, trialDoubt
	if m.metric.Kind == KindErrors {
		convinced, doubt = trialErrors, 0
	}
	support := m.ledger.support(t.claim, t.with, without, t.column)
	if r.charges[t.monitor].known {
		doubt += math.Log(math.Max(float64(r.trials[t.monitor]), 1)) // they all had their chance
	}
	acquitted := max(support, m.ledger.support(t.claim*smallerClaim, t.with, without, t.column)) <= -trialAcquits
	over := r.inState >= r.trialTime(m)+m.delayed()
	if m.paired(t.evidence.detector) {
		// the visits of a user are not independent, only the users are
		support, acquitted = m.crossed(t.evidence.detector, over)
		convinced = enoughCrossed(r.trials[t.monitor], over)
		doubt = convinced
	}
	proven := t.proven
	if m.counted() {
		// The conversions of the new variation that still come tell how late they are.
		if proven = m.sales.value >= m.threshold; proven {
			support = convinced
		} else {
			support = 0
		}
	}
	switch {
	case support >= convinced || (over && support > doubt) || (over && proven && !acquitted):
		d.Cause = &t.evidence
		after := ", and the service is better without it"
		if support <= 0 {
			after = ", and the service without it does not show that a few users are the reason"
		}
		r.change(d, at, StatusRolledBack, r.state.Step, t.evidence.String()+after)
	case over && !acquitted:
		r.change(d, at, StatusRamping, r.state.Step,
			"the service is not known well enough to blame the release or a few users")
	case acquitted:
		r.proposed.acquitted = true
		r.change(d, at, StatusRamping, r.state.Step, "a few users explain the difference, the release is not the cause")
	}
}
