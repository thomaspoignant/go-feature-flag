package engine

import (
	"math"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

var epoch = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

// exactLogSum adds the weights one by one, without any shortcut.
func exactLogSum(h hypergeometric, t float64) float64 {
	out := math.Inf(-1)
	for x := h.low; x <= h.high; x++ {
		out = logAdd(out, logChoose(h.n1, x)+logChoose(h.n0, h.bad-x)+t*x)
	}
	return out
}

func TestHypergeometricLogSum(t *testing.T) {
	tests := []struct {
		name        string
		n0, n1, bad float64
	}{
		{"one failure", 99, 1, 1},
		{"few requests", 20, 3, 4},
		{"nearly all fail", 20, 30, 48},
		{"more failures than the old variation has requests", 5, 100, 50},
		{"both sides are large", 5000, 5000, 3000},
		{"large enough for the normal density", 200000, 100000, 90000},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHypergeometric(tt.n0, tt.n1, tt.bad)
			for _, odds := range []float64{1, 1.5, 3, 50, 400} {
				o := math.Log(odds)
				assert.InDelta(t, exactLogSum(h, o), h.logSum(o), 1e-3, "odds ratio %g", odds)
			}
		})
	}
}

// expectation is the average likelihood ratio of a tick when the odds ratio is the true one.
func expectation(bad, truth, alternative float64) float64 {
	const n0, n1, tolerated = 40.0, 10.0, 1.5
	h := newHypergeometric(n0, n1, bad)
	sum := 0.0
	for x := h.low; x <= h.high; x++ {
		p := logChoose(n1, x) + logChoose(n0, bad-x) + math.Log(truth)*x - exactLogSum(h, math.Log(truth))
		ratio := x*(math.Log(alternative)-math.Log(tolerated)) - h.logSum(math.Log(alternative)) + h.logSum(math.Log(tolerated))
		sum += math.Exp(p + ratio)
	}
	return sum
}

func TestLikelihoodRatioIsFair(t *testing.T) {
	for _, bad := range []float64{1, 2, 7, 30} {
		for _, alternative := range []float64{3, 10, 400} {
			assert.InDelta(t, 1, expectation(bad, 1.5, alternative), 1e-6, "at the limit of the tolerance")
			assert.LessOrEqual(t, expectation(bad, 1, alternative), 1.0, "without harm")
			assert.LessOrEqual(t, expectation(bad, 0.3, alternative), 1.0, "with an improvement")
			assert.Greater(t, expectation(bad, 6, alternative), 1.0, "with harm")
		}
	}
}

func TestBudgetIsNeverOverspent(t *testing.T) {
	d := newDetector([]float64{3}, 100, 1)
	spent := 0.0
	for i := range 100000 {
		if i%50 == 0 {
			d.step()
		}
		d.logE[0] = math.Inf(-1)
		d.update(epoch, Counts{}, 1, func(float64) float64 { return 0 })
		spent += math.Exp(d.logE[0])
	}
	assert.InDelta(t, 1, spent, 0.01)
	assert.LessOrEqual(t, spent, 1.0)
}

func binomial(rng *rand.Rand, n int, p float64) float64 {
	x := 0
	for range n {
		if rng.Float64() < p {
			x++
		}
	}
	return float64(x)
}

func TestFalseAlarmRate(t *testing.T) {
	tests := []struct {
		name string
		rate func(tick int) (control, treatment float64)
	}{
		{"same rate", func(int) (float64, float64) { return 0.05, 0.05 }},
		{"the rate of both variations moves", func(i int) (float64, float64) {
			p := 0.05 + 0.3*math.Abs(math.Sin(float64(i)/40))
			return p, p
		}},
		{"at the limit of the tolerance", func(int) (float64, float64) { return 0.05, 0.0731707 }}, // odds ratio 1.5
	}
	const alpha, streams = 0.05, 1500
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rng := rand.New(rand.NewPCG(1, 2))
			alarms := 0
			for range streams {
				d := newDetector([]float64{3, 10, 50}, 200, 1)
				for i := range 200 {
					if i%50 == 0 {
						d.step()
					}
					p0, p1 := tt.rate(i)
					d.observe(epoch, Counts{ControlTotal: 12, ControlBad: binomial(rng, 12, p0),
						TreatmentTotal: 4, TreatmentBad: binomial(rng, 4, p1)}, 1.5)
					if d.evidence() >= math.Log(1/alpha) {
						alarms++
						break
					}
				}
			}
			// three standard errors above the promise
			assert.LessOrEqual(t, float64(alarms)/streams, alpha+3*math.Sqrt(alpha*(1-alpha)/streams))
		})
	}
}

func TestDetectorFindsHarm(t *testing.T) {
	d := newDetector([]float64{3, 10, 50}, 600, 1)
	healthy := Counts{ControlTotal: 100, ControlBad: 1, TreatmentTotal: 5}
	for i := range 60 {
		d.observe(epoch.Add(time.Duration(i)*time.Second), healthy, 1.5)
	}
	assert.Less(t, d.evidence(), 0.0)
	broken := Counts{ControlTotal: 100, ControlBad: 1, TreatmentTotal: 5, TreatmentBad: 3}
	for i := range 6 {
		d.observe(epoch.Add(time.Duration(60+i)*time.Second), broken, 1.5)
	}
	assert.Greater(t, d.evidence(), math.Log(1000))
	s := d.suspicion()
	assert.Equal(t, epoch.Add(time.Minute), s.since)
	assert.Equal(t, Counts{ControlTotal: 600, ControlBad: 6, TreatmentTotal: 30, TreatmentBad: 18}, s.counts)

	d.observe(epoch.Add(66*time.Second), Counts{ControlTotal: 20, TreatmentTotal: 2}, 1.5)
	assert.Equal(t, 32.0, d.suspicion().counts.TreatmentTotal, "ticks without failure are part of the run")

	d.forget()
	assert.True(t, math.IsInf(d.evidence(), -1))
	assert.Zero(t, d.suspicion())
}

// With one outcome per tick there is nothing to compare it with, so the ticks of a small service are put together.
func TestDetectorWithFewOutcomes(t *testing.T) {
	d := newDetector([]float64{3, 10, 50, 400}, 600, 1)
	for i := range 90 {
		c := Counts{ControlTotal: 1}
		if i%9 == 8 {
			c = Counts{TreatmentTotal: 1, TreatmentBad: 1}
		}
		d.observe(epoch.Add(time.Duration(i)*time.Second), c, 1.5)
	}
	assert.Greater(t, d.evidence(), math.Log(4000), "10 failures of 10, and none with the old variation")

	d.step()
	assert.Zero(t, d.block, "what comes after a step is not compared with what was before")
	assert.True(t, d.opened.IsZero())
}

func TestDetectorHugeTicks(t *testing.T) {
	d := newDetector([]float64{3, 10, 50}, 600, 1)
	d.observe(epoch, Counts{ControlTotal: 4e9, ControlBad: 4e7, TreatmentTotal: 1e9, TreatmentBad: 1.1e7}, 1.5)
	assert.False(t, math.IsNaN(d.evidence()))
	assert.Less(t, d.evidence(), 0.0, "10% more failures is tolerated")
	d.observe(epoch, Counts{ControlTotal: 4e9, ControlBad: 4e7, TreatmentTotal: 1e9, TreatmentBad: 3e7}, 1.5)
	assert.Greater(t, d.evidence(), 1e5)
	assert.False(t, math.IsInf(d.evidence(), 1))
}

func TestDetectorKeepsFractions(t *testing.T) {
	d := newDetector([]float64{3, 10, 50}, 600, 1)
	total := Counts{}
	for range 100 {
		total = total.add(d.whole(Counts{ControlTotal: 10.3, ControlBad: 0.1, TreatmentTotal: 1.2, TreatmentBad: 0.4}))
	}
	assert.InDelta(t, 1030, total.ControlTotal, 1)
	assert.InDelta(t, 10, total.ControlBad, 1)
	assert.InDelta(t, 120, total.TreatmentTotal, 1)
	assert.InDelta(t, 40, total.TreatmentBad, 1)
}

func TestDetectorShare(t *testing.T) {
	d := newDetector([]float64{3, 10, 50}, 600, 1)
	d.observeShare(epoch, Counts{}, share{expected: 0.5}, 1.2)
	d.observeShare(epoch, Counts{}, share{harmful: 3, expected: 1}, 1.2)
	assert.True(t, math.IsInf(d.evidence(), -1), "nothing to learn from")
	d.observeShare(epoch, Counts{}, share{harmful: 50, harmless: 50, expected: 0.5}, 1.2)
	assert.Less(t, d.evidence(), 0.0)
	d.observeShare(epoch, Counts{}, share{harmful: 95, harmless: 5, expected: 0.5}, 1.2)
	assert.Greater(t, d.evidence(), 10.0)
}
