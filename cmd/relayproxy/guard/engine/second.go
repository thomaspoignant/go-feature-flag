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
	e.detector = d.detector(r.monitors[i])
	e.Counts, e.Since = d.counts, r.checks[i].blocks[0].from
	if e.Kind == KindLatency {
		e.Detail = fmt.Sprintf("requests slower than %gs", r.checks[i].bounds[d.bound])
	}
	return &trial{monitor: i, evidence: e, column: d.bound}
}

// moreUsers is the percentage that gives a second opinion, or 0. It is never one of the steps: this is how all the
// controllers know that the question was asked.
func (r *Release) moreUsers(kind Kind) float64 {
	percentage := math.Min(moreUsersTimes*r.served, moreUsersLimit)
	if next, more := r.next(); more && percentage >= r.plan.Percentage(next) {
		percentage = (r.served + r.plan.Percentage(next)) / 2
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
		if w := c.worse(r.plan.MinSamples); w.serious() && c.metric.Kind != KindErrors && !r.harmlessFor(i, w) {
			r.second = secondOpinion{asked: true, metric: i, first: w}
			return
		}
	}
	r.second = secondOpinion{asked: true, metric: -1}
}

// harmlessFor is true when a difference is known to come from who got the new variation. That the users are too few to
// prove a harm is not enough when the difference is serious: it can delay a rollback, not let the release go on.
func (r *Release) harmlessFor(i int, d difference) bool {
	if m := r.monitors[i]; !d.serious() && m.lucky(d.detector(m)) {
		return true
	}
	if r.innocent(i, d.counts) {
		return true
	}
	if m := r.monitors[i]; m.paired(d.detector(m)) {
		return false // more users do not dilute the few ones who make the difference, trials compare them with themselves
	}
	s := r.second
	switch {
	case !s.asked || s.metric != i:
		return false
	case s.answered: // the first users are still there, but diluted: a difference closer to the first one is a new one
		return d.gap() < (1+s.kept(d.counts))/2*s.first.gap()
	default:
		return !r.sameOpinion(d)
	}
}

// gap is the difference between the rates of the variations.
func (d difference) gap() float64 { return math.Abs(d.counts.TreatmentRate() - d.counts.ControlRate()) }

// confirmed is true when the new users show the same difference, and who they are does not explain it.
func (r *Release) confirmed(i int, d difference) bool {
	m := r.monitors[i]
	if m.counted() && m.sales.value < m.threshold {
		return false // they could only be late
	}
	if m.paired(d.detector(m)) && m.unlucky(d.detector(m)) < unluckyProof {
		return false
	}
	return r.second.asked && !r.second.answered && r.second.metric == i && r.sameOpinion(d) && !m.lucky(d.detector(m))
}

// sameOpinion compares the users who were added with the first ones, who keep the new variation.
func (r *Release) sameOpinion(d difference) bool {
	sums, first := r.checks[r.second.metric].sums(), r.second.first
	if first.bound >= len(sums) {
		return d.certain
	}
	now := sums[first.bound]
	gap := func(c Counts) float64 { return c.TreatmentRate() - c.ControlRate() }
	kept := r.second.kept(now)
	added := (gap(now) - kept*gap(first.counts)) / (1 - kept)
	return added/gap(first.counts) >= sameOpinion
}

// kept is the share of the first users among the ones who have the new variation now.
func (s secondOpinion) kept(now Counts) float64 {
	share := func(c Counts) float64 { return c.TreatmentTotal / (c.TreatmentTotal + c.ControlTotal) }
	return math.Min(share(s.first.counts)/share(now), 0.9)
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
