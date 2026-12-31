package engine

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestLastCheckWithAHandfulOfOutcomes(t *testing.T) {
	errors := lastCheck{metric: MetricPlan{Kind: KindErrors, Tolerance: 0.5, MinChange: 0.005}}
	conversion := lastCheck{metric: MetricPlan{Kind: KindConversion, Tolerance: 0.15}}
	tests := []struct {
		name     string
		check    lastCheck
		counts   Counts
		min, max float64
	}{
		{"2 failures of 2", errors, Counts{170, 0, 2, 2}, 1e-5, 0.001},
		{"1 failure of 1", errors, Counts{170, 0, 1, 1}, 0.001, 0.05},
		{"1 failure of 20", errors, Counts{170, 2, 20, 1}, 0.05, 1},
		{"15 failures of 68", errors, Counts{1200, 10, 68, 15}, 0, 1e-6},
		{"no conversion", conversion, Counts{1000, 200, 100, 0}, 0, 0.001},
		{"as many conversions", conversion, Counts{1000, 200, 100, 20}, 0.05, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			chance := tt.check.chance(tt.counts)
			assert.GreaterOrEqual(t, chance, tt.min)
			assert.LessOrEqual(t, chance, tt.max)
		})
	}
}

// fill adds 60 outcomes per second to a ledger, and a constant rate of failures.
func fill(l *ledger, from, seconds int, bad float64) {
	for i := from; i < from+seconds; i++ {
		l.add(epoch.Add(time.Duration(i)*time.Second), 60, bad)
	}
}

func TestTrialVerdict(t *testing.T) {
	second := func(i int) time.Time { return epoch.Add(time.Duration(i) * time.Second) }
	tests := []struct {
		name    string
		without float64 // failures per second of the whole service once the new variation is withdrawn
		seconds int
		want    Status
		reason  string
		acquits bool
	}{
		{"the service is better", 0.3, 65, StatusRolledBack, "better without it", false},
		{"the same users fail again", 2.7, 65, StatusRamping, "a few users explain", true},
		{"too close to tell", 1.8, 65, StatusRamping, "not known well enough", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := Plan{Metrics: []MetricPlan{{Name: "errors", Kind: KindErrors}}, IgnoreTraffic: true}
			r := NewRelease(p, State{Status: StatusProbing, Since: second(100)}, time.Second)
			m := r.monitors[0]
			fill(&m.ledger, 0, 60, 0.3)
			fill(&m.ledger, 60, 41, 2.7) // 4 points more than before, of the whole service
			fill(&m.ledger, 101, tt.seconds, tt.without)
			r.trial = &trial{claim: 0.04, with: window{second(60), second(100)}}
			r.inState = r.trialTime(m)
			d := Decision{Next: r.state}
			r.judge(second(100+tt.seconds), &d)
			assert.True(t, d.Change)
			assert.Equal(t, tt.want, d.Next.Status, d.Next.Reason)
			assert.Contains(t, d.Next.Reason, tt.reason)
			assert.Equal(t, tt.acquits, r.acquitted[0])
		})
	}
}

func TestHarmIsNotNoise(t *testing.T) {
	l := &ledger{}
	fill(l, 0, 120, 0.3)
	fill(l, 120, 60, 3)
	assert.InDelta(t, 1, l.steadiness(window{epoch.Add(120 * time.Second), epoch.Add(180 * time.Second)}, 0), 0.3)
}
