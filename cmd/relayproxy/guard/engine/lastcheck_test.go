package engine

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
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

// A difference that is only certain from time to time does not start the wait again.
func TestARefusalEnds(t *testing.T) {
	const longest = 10 * time.Minute
	tests := []struct {
		name    string
		certain func(minute int) bool
		want    int
	}{
		{"always certain", func(int) bool { return true }, 10},
		{"from time to time", func(i int) bool { return i%3 == 1 }, 13},
		{"never", func(int) bool { return false }, 20},
		{"late", func(i int) bool { return i >= 5 }, 15},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			l, minute := lastCheck{}, 0
			for !l.expired(epoch.Add(time.Duration(minute)*time.Minute), tt.certain(minute), longest) {
				minute++
				require.Less(t, minute, 60)
			}
			assert.Equal(t, tt.want, minute)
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
			r.inState, r.entered, r.last = r.trialTime(m), second(100), second(100+tt.seconds)
			d := Decision{Next: r.state}
			r.judge(second(100+tt.seconds), &d)
			assert.True(t, d.Change)
			assert.Equal(t, tt.want, d.Next.Status, d.Next.Reason)
			assert.Contains(t, d.Next.Reason, tt.reason)
			assert.False(t, r.acquitted[0], "nothing changes before the decision is written")
			r.Commit(d.Next)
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

func TestHistoriesAreBounded(t *testing.T) {
	p := Plan{StepDuration: 24 * time.Hour, Metrics: []MetricPlan{{Name: "latency", Kind: KindLatency}}}.WithDefaults()
	bounds := []float64{0.1, 1}
	r := NewRelease(p, State{Status: StatusRamping, Percentage: 1}, time.Second)
	arm := Arm{Total: 100, Buckets: []float64{50, 99}}
	for i := range 40000 {
		r.Tick(Observation{At: epoch.Add(time.Duration(i) * time.Second),
			Samples: map[string]Sample{"latency": {Bounds: bounds, Control: arm, Treatment: arm}}})
	}
	c, m, h := r.checks[0], r.monitors[0], r.health[0]
	assert.Equal(t, 4000000.0, c.outcomes, "nothing is lost")
	assert.LessOrEqual(t, len(c.blocks), 101)
	assert.LessOrEqual(t, len(m.ledger.rows), 2000)
	assert.LessOrEqual(t, len(h.window), 11)
}

// Without a single outcome to compare, a trial has no reason to undo the release.
func TestTrialWithoutData(t *testing.T) {
	p := Plan{Metrics: []MetricPlan{{Name: "errors", Kind: KindErrors}}, IgnoreTraffic: true}
	r := NewRelease(p, State{Status: StatusProbing}, time.Second)
	r.trial = &trial{claim: 0.04, with: window{epoch, epoch.Add(time.Minute)}}
	r.inState = r.trialTime(r.monitors[0])
	d := Decision{Next: r.state}
	r.judge(epoch.Add(3*time.Minute), &d)
	assert.Equal(t, StatusRamping, d.Next.Status)
}

// The number of bounds can stay the same: what was counted with the previous ones does not add up.
func TestBoundsChange(t *testing.T) {
	p := testLatencyPlan()
	r := NewRelease(p, State{Status: StatusRamping, Percentage: 25}, time.Second)
	m, second := r.monitors[0], 0
	tick := func(bounds []float64, slower float64) {
		second++
		r.Tick(Observation{At: epoch.Add(time.Duration(second) * time.Second), Samples: map[string]Sample{"latency": {
			Bounds:    bounds,
			Control:   Arm{Total: 300, Buckets: []float64{150, 290}},
			Treatment: Arm{Total: 100, Buckets: []float64{100 - slower, 97}}}}})
	}
	for range 60 {
		tick([]float64{0.1, 1}, 50)
	}
	tick([]float64{0.1, 1}, 80)
	require.Positive(t, m.evidence().suspicion)
	require.GreaterOrEqual(t, m.column(0), 0)
	tick([]float64{0.2, 2}, 50)
	assert.Zero(t, m.evidence().suspicion)
	assert.Equal(t, -1, m.column(0))
	assert.Len(t, m.ledger.rows, 1)
	assert.Len(t, r.checks[0].blocks, 1)
}

func testLatencyPlan() Plan {
	return Plan{Metrics: []MetricPlan{{Name: "latency", Kind: KindLatency}}, IgnoreTraffic: true}
}
