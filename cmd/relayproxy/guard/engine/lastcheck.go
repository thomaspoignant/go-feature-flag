package engine

import (
	"fmt"
	"math"
	"slices"
	"time"
)

// lastCheck compares the variations before the percentage rises. It shares nothing with the detectors, the incidents
// and the trials on purpose: whatever they concluded, a step is not left while the variation it serves looks worse.
type lastCheck struct {
	metric MetricPlan
	bounds []float64
	blocks []compared
	// outcomes of the new variation in blocks
	outcomes float64
	// doubted and refused are when the check first refused to leave the step, whatever the difference and with a certain
	// one. It can come and go with a few outcomes, that does not start the wait again.
	doubted, refused watchedSince
}

// watchedSince is a moment, measured with the time during which the release was watched: nothing is learned while the
// telemetry is out.
type watchedSince struct {
	known bool
	at    time.Duration
}

// since starts at the first call.
func (m *watchedSince) since(watched time.Duration) time.Duration {
	if !m.known {
		*m = watchedSince{true, watched}
	}
	return watched - m.at
}

// expired is true when the check has refused to leave the step for too long. An uncertain difference gets twice the
// time, but not forever.
func (l *lastCheck) expired(watched time.Duration, certain bool, longest time.Duration) bool {
	return l.doubted.since(watched) >= 2*longest || (certain && l.refused.since(watched) >= longest)
}

// difference is what a check found. It is certain when it is a reason to undo the release if it lasts,
// not only to wait.
type difference struct {
	text    string // empty when there is none
	certain bool
	latency bool
	bound   int // for a latency
	counts  Counts
	before  bool // only the steps before this one show it
}

type compared struct {
	from, at time.Time // the first and the last tick
	counts   []Counts  // one per bound for a latency, a single one otherwise
}

const (
	// lastCheckChance is the probability under which a difference is not chance, and lastCheckScore the same as a number
	// of standard errors. With less than MinSamples outcomes a mistake is likely, doubtfulChance is enough to wait.
	lastCheckChance = 0.001
	lastCheckScore  = 3.09
	doubtfulChance  = 0.05
	// exactOutcomes is how many bad outcomes the exact test can handle, the score is as good above.
	exactOutcomes = 5000
	// checkBlocks is in how many blocks the outcomes of a step are grouped.
	checkBlocks = 100
)

// observe adds the outcomes of a tick where the new variation was served. It forgets what is older than a step, as long
// as there is enough left to judge.
func (l *lastCheck) observe(at time.Time, s Sample, p Plan) {
	c := []Counts{counts(s)}
	if l.metric.Kind == KindLatency {
		s.Control, s.Treatment = withBuckets(s.Control, s.Bounds), withBuckets(s.Treatment, s.Bounds)
		if len(s.Bounds) == 0 || len(s.Control.Buckets) != len(s.Bounds) || len(s.Treatment.Buckets) != len(s.Bounds) {
			return
		}
		if !slices.Equal(l.bounds, s.Bounds) {
			l.forget()
			l.bounds = slices.Clone(s.Bounds)
		}
		c = make([]Counts, len(s.Bounds))
		for i := range c {
			c[i] = Counts{ControlTotal: s.Control.Total, ControlBad: s.Control.Total - s.Control.Buckets[i],
				TreatmentTotal: s.Treatment.Total, TreatmentBad: s.Treatment.Total - s.Treatment.Buckets[i]}
		}
	}
	if n := len(l.blocks); n > 0 && at.Sub(l.blocks[n-1].from) < p.StepDuration/checkBlocks {
		last := &l.blocks[n-1]
		last.at = at
		for i := range c {
			last.counts[i] = last.counts[i].add(c[i])
		}
	} else {
		l.blocks = append(l.blocks, compared{at, at, c})
	}
	l.outcomes += s.Treatment.Total
	for {
		age, leaving := at.Sub(l.blocks[0].at), l.blocks[0].counts[0].TreatmentTotal
		if age <= p.StepDuration || (age <= p.MaxStepDuration && l.outcomes-leaving < p.MinSamples) {
			return
		}
		l.outcomes -= leaving
		l.blocks = l.blocks[1:]
	}
}

// take replaces all the outcomes.
func (l *lastCheck) take(blocks []compared, p Plan) {
	l.blocks, l.outcomes = blocks, 0
	for _, b := range blocks {
		l.outcomes += b.counts[0].TreatmentTotal
	}
	for len(l.blocks) > 0 {
		age, leaving := blocks[len(blocks)-1].at.Sub(l.blocks[0].at), l.blocks[0].counts[0].TreatmentTotal
		if age <= p.StepDuration || (age <= p.MaxStepDuration && l.outcomes-leaving < p.MinSamples) {
			return
		}
		l.outcomes, l.blocks = l.outcomes-leaving, l.blocks[1:]
	}
}

func (l *lastCheck) forget() { l.blocks, l.outcomes = nil, 0 }

// seriousOdds is much more than the difference that a harmless latency makes. A trial and the new users tell if the new
// variation is the cause, not if it matters: with wide buckets, 8% slower can look like 50% more slow requests.
const seriousOdds = 2

// serious is true when it is worth finding out the cause.
func (d difference) serious() bool {
	old, seen := d.counts.ControlRate(), d.counts.TreatmentRate()
	return d.certain && (!d.latency || seen*(1-old) >= seriousOdds*old*(1-seen))
}

func (l *lastCheck) sums() []Counts {
	if len(l.blocks) == 0 {
		return nil
	}
	sums := make([]Counts, len(l.blocks[0].counts))
	for _, t := range l.blocks {
		for i, c := range t.counts {
			sums[i] = sums[i].add(c)
		}
	}
	return sums
}

// worse finds a difference that chance does not explain.
func (l *lastCheck) worse(minSamples float64) difference {
	for i, c := range l.sums() {
		if !l.beyondTolerance(c) {
			continue
		}
		chance := l.chance(c)
		certain := chance < lastCheckChance || l.score(c) > lastCheckScore
		if certain || (c.TreatmentTotal < minSamples && chance < doubtfulChance) {
			return difference{text: l.describe(i, c), certain: certain, latency: l.bounds != nil, bound: i, counts: c}
		}
	}
	return difference{}
}

func (l *lastCheck) describe(bound int, c Counts) string {
	detail := ""
	if l.bounds != nil {
		detail = fmt.Sprintf(" slower than %gs", l.bounds[bound])
	}
	return fmt.Sprintf("%s%s: %.2f%% (%.0f of %.0f) with the new variation, %.2f%% (%.0f of %.0f) with the old one",
		l.metric.Name, detail, 100*c.TreatmentRate(), c.TreatmentBad, c.TreatmentTotal,
		100*c.ControlRate(), c.ControlBad, c.ControlTotal)
}

// difference is the one of other counts than the last ones, beyond the tolerance or empty.
func (l *lastCheck) difference(c Counts) difference {
	if !l.beyondTolerance(c) {
		return difference{}
	}
	return difference{text: l.describe(0, c), certain: true, counts: c}
}

// limit is the worst rate that is tolerated for the new variation.
func (l *lastCheck) limit(old float64) float64 {
	if l.metric.Kind == KindConversion {
		return old * (1 - l.metric.Tolerance)
	}
	return math.Min(math.Max(old*(1+l.metric.Tolerance), old+l.metric.MinChange), 1)
}

func (l *lastCheck) beyondTolerance(c Counts) bool {
	if c.ControlTotal < 1 || c.TreatmentTotal < 1 {
		return false
	}
	if l.metric.Kind == KindConversion {
		return c.TreatmentRate() < l.limit(c.ControlRate())
	}
	return c.TreatmentRate() > l.limit(c.ControlRate())
}

// chance is Fisher's exact test: the probability to see at least such a difference when the odds ratio is the tolerated
// one, given the number of bad outcomes of both variations. It is right with a handful of outcomes.
func (l *lastCheck) chance(c Counts) float64 {
	bad := c.ControlBad + c.TreatmentBad
	if bad > exactOutcomes || c.ControlBad > c.ControlTotal || c.TreatmentBad > c.TreatmentTotal {
		return 1
	}
	odds := math.Log(1 + l.metric.Tolerance)
	if l.metric.Kind == KindConversion {
		odds = math.Log(1 - math.Min(l.metric.Tolerance, 0.99))
	}
	low, high := math.Max(0, math.Ceil(bad-c.ControlTotal)), math.Min(bad, c.TreatmentTotal)
	tail, all := math.Inf(-1), math.Inf(-1)
	for x := low; x <= high; x++ {
		w := logChoose(c.TreatmentTotal, x) + logChoose(c.ControlTotal, bad-x) + odds*x
		all = logAdd(all, w)
		if (l.metric.Kind == KindConversion) == (x < c.TreatmentBad) || x == c.TreatmentBad {
			tail = logAdd(tail, w)
		}
	}
	return math.Exp(tail - all)
}

// score is how far the variations are beyond the tolerance, in standard errors.
func (l *lastCheck) score(c Counts) float64 {
	old, seen := math.Min(c.ControlRate(), 1), math.Min(c.TreatmentRate(), 1)
	// the likelihood of the rates that were seen, over the one of the most likely rates within the tolerance
	loss := func(rate float64) float64 {
		return c.ControlTotal*relativeEntropy(old, rate) + c.TreatmentTotal*relativeEntropy(seen, l.limit(rate))
	}
	lo, hi := 0.0, 1.0
	for range 60 {
		a, b := lo+(hi-lo)/3, hi-(hi-lo)/3
		if loss(a) < loss(b) {
			hi = b
		} else {
			lo = a
		}
	}
	return math.Sqrt(2 * loss((lo+hi)/2))
}

func relativeEntropy(p, q float64) float64 {
	q = math.Min(math.Max(q, 1e-12), 1-1e-12)
	out := 0.0
	if p > 0 {
		out += p * math.Log(p/q)
	}
	if p < 1 {
		out += (1 - p) * math.Log((1-p)/(1-q))
	}
	return math.Max(out, 0)
}

// withBuckets completes a variation without any outcome.
func withBuckets(a Arm, bounds []float64) Arm {
	if a.Total == 0 {
		a.Buckets = make([]float64, len(bounds))
	}
	return a
}
