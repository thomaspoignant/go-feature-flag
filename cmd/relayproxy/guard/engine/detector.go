// Package engine decides, from the outcomes of two variations served at the same time, whether a release may
// continue. It is pure: no clock, no network, no goroutine. The same code runs in the relay proxy, in the
// simulator and in the browser playground.
package engine

import (
	"math"
	"time"
)

// Counts is what happened during one tick in each variation. Bad is always the harmful outcome.
type Counts struct {
	ControlTotal   float64 `json:"controlTotal"`
	ControlBad     float64 `json:"controlBad"`
	TreatmentTotal float64 `json:"treatmentTotal"`
	TreatmentBad   float64 `json:"treatmentBad"`
}

func (c Counts) add(o Counts) Counts {
	return Counts{
		ControlTotal:   c.ControlTotal + o.ControlTotal,
		ControlBad:     c.ControlBad + o.ControlBad,
		TreatmentTotal: c.TreatmentTotal + o.TreatmentTotal,
		TreatmentBad:   c.TreatmentBad + o.TreatmentBad,
	}
}

// ControlRate is the share of bad outcomes in the control variation.
func (c Counts) ControlRate() float64 { return rate(c.ControlBad, c.ControlTotal) }

// TreatmentRate is the share of bad outcomes in the variation being released.
func (c Counts) TreatmentRate() float64 { return rate(c.TreatmentBad, c.TreatmentTotal) }

func rate(x, n float64) float64 {
	if n <= 0 {
		return 0
	}
	return x / n
}

// detector accumulates evidence that the odds of a bad outcome are higher in the treatment than tolerated.
//
// Every tick is judged given the total number of bad outcomes in both variations, so anything that hits both of
// them (a traffic swing, an outage of a shared dependency, a deployment) carries no evidence. Under the null
// hypothesis each likelihood ratio has an expectation of at most 1. The change can start at any tick, so
// every tick opens a new test with a share of a budget that sums to 1. The sum is an e-process: whatever the
// duration of the release and however often we look, it exceeds 1/alpha with a probability of at most alpha.
type detector struct {
	alternatives []float64 // logarithms of the harmful odds ratios we look for
	horizon      float64
	temper       float64
	ticks        float64

	logE  []float64 // per alternative, log of the budgeted sum over all the possible starts
	cusum []run     // per alternative, the most likely start of the harm
}

// run is the evidence accumulated since the most likely start of the harm.
type run struct {
	log    float64
	since  time.Time
	counts Counts
}

// newDetector looks for the given harmful odds ratios. horizon is the number of ticks a release is expected to last.
// temper above 1 discounts the evidence, for outcomes that are not independent (several requests of one user).
func newDetector(alternatives []float64, horizon, temper float64) *detector {
	d := &detector{
		horizon: math.Max(horizon, 1),
		temper:  math.Max(temper, 1),
		logE:    make([]float64, len(alternatives)),
		cusum:   make([]run, len(alternatives)),
	}
	for i, a := range alternatives {
		d.alternatives = append(d.alternatives, math.Log(a))
		d.logE[i] = math.Inf(-1)
	}
	return d
}

// observe adds a tick. The bad outcomes are compared given their total number (Fisher's conditional test).
// tolerated is the odds ratio below which the release is considered harmless, it is at least 1.
func (d *detector) observe(at time.Time, c Counts, tolerated float64) {
	tolerated = math.Log(tolerated)
	n0, x0 := math.Round(c.ControlTotal), math.Round(c.ControlBad)
	n1, x1 := math.Round(c.TreatmentTotal), math.Round(c.TreatmentBad)
	x0, x1 = math.Min(x0, n0), math.Min(x1, n1)
	bad := x0 + x1
	if n0 <= 0 || n1 <= 0 || bad == 0 || bad == n0+n1 {
		d.cusumOnly(c)
		return // the tick cannot tell the variations apart
	}
	h := newHypergeometric(n0, n1, bad)
	base := x1*tolerated - h.logMoment(tolerated)
	d.update(at, c, func(alt float64) float64 { return x1*alt - h.logMoment(alt) - base })
}

// observeShare adds a tick where events are split between the variations: each belongs to the treatment with
// probability share when there is no harm. An odds ratio multiplies the odds of the harmful side.
func (d *detector) observeShare(at time.Time, c Counts, s share, tolerated float64) {
	harmful, harmless := math.Round(s.harmful), math.Round(s.harmless)
	if harmful+harmless == 0 || s.expected <= 0 || s.expected >= 1 {
		d.cusumOnly(c)
		return
	}
	logOdds := math.Log(s.expected) - math.Log1p(-s.expected)
	ll := func(o float64) float64 {
		// log p = -log(1+exp(-o)), log(1-p) = -log(1+exp(o))
		return -harmful*math.Log1p(math.Exp(-o)) - harmless*math.Log1p(math.Exp(o))
	}
	base := ll(logOdds + math.Log(tolerated))
	d.update(at, c, func(alt float64) float64 { return ll(logOdds+alt) - base })
}

// share is how events were split between a harmful and a harmless side, and the share expected on the harmful one.
type share struct{ harmful, harmless, expected float64 }

// cusumOnly keeps the counts of the running evidence complete when a tick is not informative.
func (d *detector) cusumOnly(c Counts) {
	for i := range d.cusum {
		if d.cusum[i].log > 0 {
			d.cusum[i].counts = d.cusum[i].counts.add(c)
		}
	}
}

func (d *detector) update(at time.Time, c Counts, logRatio func(alternative float64) float64) {
	// the shares of the budget telescope to 1: h/((s+h)(s+h+1)) for s = 0, 1, 2...
	budget := math.Log(d.horizon) - math.Log(d.ticks+d.horizon) - math.Log(d.ticks+d.horizon+1)
	d.ticks++
	for i, alt := range d.alternatives {
		l := logRatio(alt) / d.temper
		d.logE[i] = logAdd(d.logE[i], budget) + l
		r := &d.cusum[i]
		if r.log <= 0 {
			*r = run{since: at}
		}
		r.log += l
		r.counts = r.counts.add(c)
		if r.log <= 0 {
			*r = run{}
		}
	}
}

// evidence is the log of the e-value, mixed over the alternatives with the same weight.
func (d *detector) evidence() float64 {
	sum := math.Inf(-1)
	for _, l := range d.logE {
		sum = logAdd(sum, l)
	}
	return sum - math.Log(float64(len(d.logE)))
}

// suspicion is the strongest running evidence, without the budget. It is not proof of anything: it only delays a step.
func (d *detector) suspicion() run {
	best := run{}
	for _, r := range d.cusum {
		if r.log > best.log {
			best = r
		}
	}
	return best
}

func logAdd(a, b float64) float64 {
	if a < b {
		a, b = b, a
	}
	if math.IsInf(b, -1) {
		return a
	}
	return a + math.Log1p(math.Exp(b-a))
}

// hypergeometric is the distribution of the number of bad outcomes in the treatment, given their total number.
type hypergeometric struct {
	low     float64
	logProb []float64

	// for the ticks with thousands of bad outcomes, a normal with the same mean and variance
	normal               bool
	mean, variance, high float64
}

const maxTerms = 4096

func newHypergeometric(n0, n1, bad float64) hypergeometric {
	low, high := math.Max(0, bad-n0), math.Min(bad, n1)
	if high-low >= maxTerms {
		n := n0 + n1
		mean := bad * n1 / n
		return hypergeometric{normal: true, mean: mean, variance: mean * (n0 / n) * (n - bad) / (n - 1), high: high}
	}
	h := hypergeometric{low: low, logProb: make([]float64, int(high-low)+1)}
	l, sum := 0.0, math.Inf(-1)
	for i := range h.logProb {
		j := low + float64(i)
		h.logProb[i] = l
		sum = logAdd(sum, l)
		l += math.Log((n1-j)*(bad-j)) - math.Log((j+1)*(n0-bad+j+1))
	}
	for i := range h.logProb {
		h.logProb[i] -= sum
	}
	return h
}

// logMoment is log E[exp(t*X)].
func (h hypergeometric) logMoment(t float64) float64 {
	if t == 0 {
		return 0
	}
	if h.normal {
		return math.Min(h.mean*t+h.variance*t*t/2, h.high*t)
	}
	peak := math.Inf(-1)
	for i, l := range h.logProb {
		peak = math.Max(peak, l+t*(h.low+float64(i)))
	}
	sum := 0.0
	for i, l := range h.logProb {
		sum += math.Exp(l + t*(h.low+float64(i)) - peak)
	}
	return peak + math.Log(sum)
}
