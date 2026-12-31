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

func (c Counts) scale(f float64) Counts {
	return Counts{ControlTotal: c.ControlTotal * f, ControlBad: c.ControlBad * f,
		TreatmentTotal: c.TreatmentTotal * f, TreatmentBad: c.TreatmentBad * f}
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
//
// Half of the budget is for the first tick after each step, because it is when most of the bad releases break.
type detector struct {
	alternatives []float64 // logarithms of the harmful odds ratios we look for
	horizon      float64
	temper       float64
	ticks        float64
	steps        float64
	stepped      bool   // the next informative tick is the first one of a step
	carry        Counts // what the rounding left out: some sources interpolate their counters

	// block is what was not judged yet since opened. Its outcomes are compared with each other.
	block     Counts
	opened    time.Time
	tolerated float64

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

const (
	// A failure proves little next to a handful of successes of the old variation, so a tick of a small service waits
	// for the next ones: until there are blockEnough outcomes to compare a new one with, or for blockLongest. When it
	// ends does not depend on what is bad, which keeps the test valid.
	blockEnough  = 20
	blockLongest = 15 * time.Second
)

// observe adds a tick. The bad outcomes are compared given their total number (Fisher's conditional test).
// tolerated is the odds ratio below which the release is considered harmless, it is at least 1.
func (d *detector) observe(at time.Time, c Counts, tolerated float64) {
	if d.opened.IsZero() {
		d.opened = at
	}
	d.block, d.tolerated = d.block.add(c), math.Log(tolerated)
	if (d.block.ControlTotal >= blockEnough && d.block.TreatmentTotal >= 1) || at.Sub(d.opened) >= blockLongest {
		d.close()
	}
}

// close judges the current block.
func (d *detector) close() {
	at, c, tolerated := d.opened, d.block, d.tolerated
	if d.opened, d.block = (time.Time{}), (Counts{}); at.IsZero() {
		return
	}
	whole := d.whole(c)
	n0, x0 := whole.ControlTotal, math.Min(whole.ControlBad, whole.ControlTotal)
	n1, x1 := whole.TreatmentTotal, math.Min(whole.TreatmentBad, whole.TreatmentTotal)
	bad := x0 + x1
	if n0 <= 0 || n1 <= 0 || bad == 0 || bad == n0+n1 {
		d.cusumOnly(c)
		return // the tick cannot tell the variations apart
	}
	h := newHypergeometric(n0, n1, bad)
	base := x1*tolerated - h.logSum(tolerated)
	d.update(at, c, d.temper, func(alt float64) float64 { return x1*alt - h.logSum(alt) - base })
}

// whole rounds the counts and keeps the rest for the next tick.
func (d *detector) whole(c Counts) Counts {
	d.carry = d.carry.add(c)
	out := Counts{ControlTotal: nearest(d.carry.ControlTotal), ControlBad: nearest(d.carry.ControlBad),
		TreatmentTotal: nearest(d.carry.TreatmentTotal), TreatmentBad: nearest(d.carry.TreatmentBad)}
	d.carry = d.carry.add(Counts{ControlTotal: -out.ControlTotal, ControlBad: -out.ControlBad,
		TreatmentTotal: -out.TreatmentTotal, TreatmentBad: -out.TreatmentBad})
	return out
}

func nearest(x float64) float64 { return math.Floor(x + 0.5) }

// step announces that the percentage changed.
func (d *detector) step() {
	d.close()
	d.stepped = true
}

// forget drops the evidence. It can only make the test more careful.
func (d *detector) forget() {
	d.opened, d.block = time.Time{}, Counts{}
	for i := range d.logE {
		d.logE[i], d.cusum[i] = math.Inf(-1), run{}
	}
}

// observeShare adds a tick where events are split between the variations: each belongs to the treatment with
// probability share when there is no harm. An odds ratio multiplies the odds of the harmful side.
func (d *detector) observeShare(at time.Time, c Counts, s share, tolerated float64) {
	harmful, harmless := s.harmful, s.harmless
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
	d.update(at, c, math.Max(s.temper, d.temper), func(alt float64) float64 { return ll(logOdds+alt) - base })
}

// share is how events were split between a harmful and a harmless side, and the share expected on the harmful one.
type share struct {
	harmful, harmless, expected float64
	temper                      float64 // when it has to be higher than the one of the detector
}

// cusumOnly keeps the counts of the running evidence complete when a tick is not informative.
func (d *detector) cusumOnly(c Counts) {
	for i := range d.cusum {
		if d.cusum[i].log > 0 {
			d.cusum[i].counts = d.cusum[i].counts.add(c)
		}
	}
}

func (d *detector) update(at time.Time, c Counts, temper float64, logRatio func(alternative float64) float64) {
	// the shares of the budget telescope to 1: h/((s+h)(s+h+1)) for s = 0, 1, 2...
	budget := d.horizon / (d.ticks + d.horizon) / (d.ticks + d.horizon + 1) / 2
	d.ticks++
	if d.stepped {
		d.steps++
		d.stepped = false
		budget += 1 / (d.steps * (d.steps + 1)) / 2
	}
	budget = math.Log(budget)
	for i, alt := range d.alternatives {
		l := logRatio(alt) / temper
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

// hypergeometric is the distribution of the number x of bad outcomes in the treatment, given their total number. With
// an odds ratio exp(t), the weight of x is C(n1,x) C(n0,bad-x) exp(t*x).
type hypergeometric struct{ n0, n1, bad, low, high float64 }

func newHypergeometric(n0, n1, bad float64) hypergeometric {
	return hypergeometric{n0: n0, n1: n1, bad: bad, low: math.Max(0, bad-n0), high: math.Min(bad, n1)}
}

const (
	// negligible is the share of the largest weight under which the others are ignored.
	negligible = 1e-12
	// largeVariance is when the weights are summed as a normal density instead of one by one.
	largeVariance = 1e4
)

// logSum is the logarithm of the sum of the weights. It walks from the largest one in both directions.
func (h hypergeometric) logSum(t float64) float64 {
	odds := math.Exp(t)
	mode := h.mode(odds)
	peak := logChoose(h.n1, mode) + logChoose(h.n0, h.bad-mode) + t*mode
	if v := h.variance(mode); v > largeVariance {
		return peak + math.Log(2*math.Pi*v)/2
	}
	sum := 1.0
	for w, x := 1.0, mode; x < h.high && w > negligible; x++ {
		w *= odds * (h.n1 - x) * (h.bad - x) / ((x + 1) * (h.n0 - h.bad + x + 1))
		sum += w
	}
	for w, x := 1.0, mode; x > h.low && w > negligible; x-- {
		w *= x * (h.n0 - h.bad + x) / (odds * (h.n1 - x + 1) * (h.bad - x + 1))
		sum += w
	}
	return peak + math.Log(sum)
}

// mode is where the weights of x-1 and x are the same: odds*(n1-x+1)*(bad-x+1) = x*(n0-bad+x).
func (h hypergeometric) mode(odds float64) float64 {
	a := odds - 1
	b := odds*(h.n1+h.bad+2) + h.n0 - h.bad
	c := odds * (h.n1 + 1) * (h.bad + 1)
	// this form of the root of the quadratic stays finite when odds is 1
	x := 2 * c / (b + math.Sqrt(math.Max(b*b-4*a*c, 0)))
	return math.Min(math.Max(math.Floor(x), h.low), h.high)
}

// variance around the mode, from the curvature of the logarithm of the weights.
func (h hypergeometric) variance(x float64) float64 {
	return 1 / (1/(x+1) + 1/(h.n1-x+1) + 1/(h.bad-x+1) + 1/(h.n0-h.bad+x+1))
}

func logChoose(n, k float64) float64 {
	if k <= 0 || k >= n {
		return 0
	}
	a, _ := math.Lgamma(n + 1)
	b, _ := math.Lgamma(k + 1)
	c, _ := math.Lgamma(n - k + 1)
	return a - b - c
}
