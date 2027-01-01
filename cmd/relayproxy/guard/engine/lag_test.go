package engine

import (
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// The visits of 1000 users per second convert 10% of the time, some time later. Everybody has the new variation for
// 10 minutes, then nobody, then almost everybody again.
func TestConversionsThatComeLate(t *testing.T) {
	tests := []struct {
		name string
		lag  time.Duration
		rps  float64
		want time.Duration
		// seen is the highest conversion rate of the old variation, once it has 5% of the traffic again
		seen float64
	}{
		{"at once", 0, 1000, 0, 0.1},
		{"after a second", time.Second, 1000, time.Second, 0.1},
		{"after a second, on a busy service", time.Second, 20_000, time.Second, 0.1},
		{"sooner than the delay", 10 * time.Second, 1000, 10 * time.Second, 0.1},
		{"later than the delay", 50 * time.Second, 1000, 50 * time.Second, 0.1},
		{"much later", 3 * time.Minute, 1000, 3 * time.Minute, 0.1},
		{"too few to know", 50 * time.Second, 0.5, 0, 0.8},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			l, pending, seen := lag{}, Counts{}, 0.0
			for second := 1; second <= 900; second++ {
				ph := phase{percentage: 100, sinceStep: time.Duration(second) * time.Second}
				switch {
				case second > 720:
					ph.percentage = 95
				case second > 600:
					ph = phase{sinceStep: time.Duration(second-600) * time.Second}
				}
				s := Sample{Control: Arm{Total: tt.rps * (1 - ph.percentage/100)}, Treatment: Arm{Total: tt.rps * ph.percentage / 100}}
				pending = pending.add(counts(s))
				over := pending.scale(-math.Expm1(-1 / math.Max(tt.lag.Seconds(), 1e-3)))
				pending = pending.add(over.scale(-1))
				s.Control.Bad, s.Treatment.Bad = over.ControlTotal*0.1, over.TreatmentTotal*0.1
				l.observe(ph, s.Treatment)
				due := l.due(s, time.Second)
				if second > 760 {
					seen = math.Max(seen, counts(due).ControlRate())
				}
			}
			assert.InDelta(t, tt.want.Seconds(), l.mean.Seconds(), 1+tt.want.Seconds()/10)
			assert.InDelta(t, tt.seen, seen, 0.02+tt.seen/5)
		})
	}
}

// late gives the conversions of each second after the new variation was withdrawn.
func (l *lag) watch(seconds int, late func(second int) float64) {
	for second := 1; second <= seconds; second++ {
		l.observe(phase{sinceStep: time.Duration(second) * time.Second}, Arm{Bad: late(second)})
	}
	l.observe(phase{percentage: 50, sinceStep: time.Second}, Arm{})
}

func fading(number, mean float64) func(int) float64 {
	return func(second int) float64 {
		return number * (math.Exp(-float64(second-1)/mean) - math.Exp(-float64(second)/mean))
	}
}

// What does not fade out like conversions do is not a lag: 10 minutes would hide the next harm.
func TestWhatIsNotALag(t *testing.T) {
	tests := []struct {
		name string
		late func(second int) float64
		most float64
	}{
		{"a batch", func(second int) float64 {
			if second == 12 {
				return 50
			}
			return 0
		}, 15},
		{"a client that reports for ever", func(int) float64 { return 1 }, 0},
		{"the same, on top of conversions that come fast", func(second int) float64 { return 1 + fading(200, 2)(second) }, 15},
		{"an infinite number", func(second int) float64 {
			if second == 3 {
				return math.Inf(1)
			}
			return fading(500, 5)(second)
		}, 7},
		{"no conversion", func(int) float64 { return 0 }, 0},
		{"not a number", func(int) float64 { return math.NaN() }, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			l := lag{}
			l.watch(120, tt.late)
			assert.LessOrEqual(t, l.mean.Seconds(), tt.most)
			l.watch(120, fading(5000, 20))
			assert.InDelta(t, 20, l.mean.Seconds(), 3, "it is measured the next time")
		})
	}
}

// The lag may change during a release.
func TestTheLagIsMeasuredAgain(t *testing.T) {
	l := lag{}
	for _, want := range []float64{240, 10, 60} {
		for range 3 {
			l.watch(150, fading(2000, want))
		}
		assert.InDelta(t, want, l.mean.Seconds(), want/5)
	}
}

// A number of visits that makes no sense is not remembered.
func TestInfiniteVisits(t *testing.T) {
	l := lag{mean: 30 * time.Second}
	l.due(Sample{Control: Arm{Total: math.Inf(1)}, Treatment: Arm{Total: math.NaN()}}, time.Second)
	for range 600 {
		l.due(Sample{Control: Arm{Total: 10}, Treatment: Arm{Total: 20}}, time.Second)
	}
	s := l.due(Sample{Control: Arm{Total: 10}, Treatment: Arm{Total: 20}}, time.Second)
	assert.InDelta(t, 10, s.Control.Total, 0.01)
	assert.InDelta(t, 20, s.Treatment.Total, 0.01)
}
