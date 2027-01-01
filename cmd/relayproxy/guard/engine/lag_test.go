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
		{"sooner than the delay", 10 * time.Second, 1000, 10 * time.Second, 0.1},
		{"later than the delay", 50 * time.Second, 1000, 50 * time.Second, 0.1},
		{"much later", 3 * time.Minute, 1000, 3 * time.Minute, 0.1},
		{"too few to know", 50 * time.Second, 0.5, 0, 0.8},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			l, v, pending, seen := lag{}, visits{}, Counts{}, 0.0
			start := time.Unix(0, 0)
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
				v.remember(start.Add(ph.sinceStep), counts(s), 30*time.Second)
				due := l.due(s, v.long, 30*time.Second, time.Second)
				if second > 760 {
					seen = math.Max(seen, counts(due).ControlRate())
				}
			}
			assert.InDelta(t, tt.want.Seconds(), l.mean.Seconds(), 1+tt.want.Seconds()/10)
			assert.InDelta(t, tt.seen, seen, 0.02+tt.seen/5)
		})
	}
}
