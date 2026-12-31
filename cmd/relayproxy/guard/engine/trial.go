package engine

import (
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
}

const (
	// trialEvidence is the log-likelihood ratio that ends a trial against the new variation. It takes more to acquit it:
	// a harmful release passes for a few users less than once in 100 trials.
	trialEvidence = 3
	trialAcquits  = 4.6
	// smallerClaim is the share of the harm that must be ruled out too: what is measured when the harm is detected is
	// often more than what it is.
	smallerClaim = 0.5
	// trialsPerStep is how many times a metric can withdraw the new variation on a step.
	trialsPerStep = 2
	// trialPower is the evidence that a trial must be able to bring to be worth it.
	trialPower = 2.5
)

// trialTime is how long a trial lasts at most.
func (r *Release) trialTime(m *monitor) time.Duration { return r.settled(m) + 2*r.plan.Probe }

// settled is when the outcomes do not depend on the new variation anymore.
func (r *Release) settled(m *monitor) time.Duration { return r.plan.Settle + m.metric.Delay }

// doubt starts a trial for the first metric with an evidence that is worth it.
func (r *Release) doubt(at time.Time, d *Decision) bool {
	for i, m := range r.monitors {
		e := d.Evidence[i]
		if !e.local || r.acquitted[i] || r.trials[i] >= trialsPerStep {
			continue
		}
		t := &trial{monitor: i, evidence: e, column: m.column(e.detector), claim: claim(e.Counts),
			with: window{e.Since.Add(-time.Nanosecond), at}}
		outcomes := m.crowd.rate(m.tick.Seconds()) * 2 * r.plan.Probe.Seconds()
		if m.ledger.power(t.claim, t.with, outcomes, t.column) < trialPower {
			continue
		}
		r.proposed.trial = t
		r.change(d, at, StatusProbing, r.state.Step,
			"withdrawing the new variation to find out if it is the cause or a few users: "+e.String())
		return true
	}
	return false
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
	support := m.ledger.support(t.claim, t.with, without, t.column)
	acquitted := max(support, m.ledger.support(t.claim*smallerClaim, t.with, without, t.column)) <= -trialAcquits
	over := r.inState >= r.trialTime(m)+m.delayed()
	switch {
	case support >= trialEvidence || (over && support > 0):
		d.Cause = &t.evidence
		r.change(d, at, StatusRolledBack, r.state.Step, t.evidence.String()+", and the service is better without it")
	case over && !acquitted:
		r.change(d, at, StatusRamping, r.state.Step,
			"the service is not known well enough to blame the release or a few users")
	case acquitted:
		r.proposed.acquitted = true
		r.change(d, at, StatusRamping, r.state.Step, "a few users explain the difference, the release is not the cause")
	}
}
