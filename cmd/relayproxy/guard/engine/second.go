package engine

import (
	"fmt"
	"math"
)

// secondOpinion serves the new variation to a few more users when it looks worse with a latency or a conversion, but
// nobody can tell if it is because of who got it. If it is harmful, the users who are added show the same difference.
// If not, they dilute it. It happens once per release at most.
type secondOpinion struct {
	asked, answered bool
	metric          int
	first           difference // what the first users showed
}

const (
	// moreUsersTimes is how many times more users give the second opinion, and moreUsersLimit the highest percentage.
	moreUsersTimes = 2
	moreUsersLimit = 50
	// sameOpinion is the share of the first difference that the new users must show to confirm it.
	sameOpinion = 0.8
)

// trialOf puts what a check found on trial.
func (r *Release) trialOf(i int, d difference, e Evidence) *trial {
	e.Counts, e.Since = d.counts, r.checks[i].blocks[0].from
	if e.Kind == KindLatency {
		e.Detail = fmt.Sprintf("requests slower than %gs", r.checks[i].bounds[d.bound])
	}
	return &trial{monitor: i, evidence: e, column: d.bound}
}

// moreUsers is the percentage that gives a second opinion, or 0.
func (r *Release) moreUsers(kind Kind) float64 {
	next, more := r.next()
	percentage := math.Min(moreUsersTimes*r.served, moreUsersLimit)
	if more {
		percentage = math.Min(percentage, r.plan.Percentage(next))
	}
	if kind == KindErrors || r.second.asked || percentage <= r.served {
		return 0
	}
	return percentage
}

// otherErrors is true when the errors look worse too: nobody else gets the new variation then.
func (r *Release) otherErrors(but int) bool {
	for i, c := range r.checks {
		if i != but && c.metric.Kind == KindErrors && c.worse(r.plan.MinSamples).text != "" {
			return true
		}
	}
	return false
}

// planned is true when a percentage is one of the steps.
func (r *Release) planned(percentage float64) bool {
	for i := range r.plan.Steps {
		if r.plan.Percentage(i) == percentage {
			return true
		}
	}
	return false
}

// askNewUsers remembers what the first users showed, before the new ones come. All the controllers see the same.
func (r *Release) askNewUsers(next State, served float64) {
	if r.second.asked {
		r.second.answered = true
		return
	}
	if next.Status != StatusRamping || served <= r.served || r.planned(served) {
		return
	}
	for i, c := range r.checks {
		w, m := c.worse(r.plan.MinSamples), r.monitors[i]
		if w.certain && c.metric.Kind != KindErrors && !m.lucky(w.detector(m)) {
			r.second = secondOpinion{asked: true, metric: i, first: w}
			return
		}
	}
	r.second = secondOpinion{asked: true, metric: -1}
}

// harmlessFor is true when a difference is known to come from who got the new variation.
func (r *Release) harmlessFor(i int, d difference) bool {
	if m := r.monitors[i]; m.lucky(d.detector(m)) {
		return true
	}
	if r.innocent(i, d.counts) {
		return true
	}
	s := r.second
	return s.asked && s.metric == i && (s.answered || !r.confirmed(d))
}

// confirmed compares the users who were added with the first ones, who keep the new variation.
func (r *Release) confirmed(d difference) bool {
	sums := r.checks[r.second.metric].sums()
	first := r.second.first
	if first.bound >= len(sums) {
		return d.certain
	}
	now := sums[first.bound]
	share := func(c Counts) float64 { return c.TreatmentTotal / (c.TreatmentTotal + c.ControlTotal) }
	gap := func(c Counts) float64 { return c.TreatmentRate() - c.ControlRate() }
	kept := math.Min(share(first.counts)/share(now), 0.9)
	added := (gap(now) - kept*gap(first.counts)) / (1 - kept)
	return added/gap(first.counts) >= sameOpinion
}

// detector is the one that looks at the same outcomes.
func (d difference) detector(m *monitor) int {
	best, distance := 0, math.MaxInt
	for i, c := range m.cuts {
		if gap := max(c.control-d.bound, d.bound-c.control); c.control >= 0 && gap < distance {
			best, distance = i, gap
		}
	}
	return best
}
