package engine

import (
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// shopWeek feeds a service that converts 10% of its visits, each after the same time, while the percentage changes.
type shopWeek struct {
	visits float64         // per second
	lag    int             // seconds
	kept   float64         // share of the conversions of the new variation
	steps  map[int]float64 // second -> percentage
}

func (w shopWeek) run(s *sales, seconds int) {
	percentage, shares := 0.0, make([]float64, 0, seconds)
	for second := range seconds {
		if p, ok := w.steps[second]; ok {
			percentage = p
			s.step(epoch.Add(time.Duration(second) * time.Second))
		}
		shares = append(shares, percentage/100)
		from := 0.0
		if second >= w.lag {
			from = shares[second-w.lag]
		}
		now := percentage / 100
		s.observe(epoch.Add(time.Duration(second)*time.Second), Counts{
			ControlTotal: w.visits * (1 - now), ControlBad: 0.1 * w.visits * (1 - from),
			TreatmentTotal: w.visits * now, TreatmentBad: 0.1 * w.visits * from * w.kept,
		}, 0.05, conversionTemper, 9)
	}
}

// A lag must never look like a loss, and a loss at once must be proven.
func TestSalesLostOrLate(t *testing.T) {
	steps := map[int]float64{60: 5, 180: 25, 300: 50, 480: 0, 600: 50}
	tests := []struct {
		name string
		lag  int
		kept float64
		lost bool
	}{
		{"at once", 0, 1, false},
		{"after 20 seconds", 20, 1, false},
		{"after 3 minutes", 180, 1, false},
		{"longer than the release", 10_000, 1, false},
		{"better", 0, 1.3, false},
		{"lost", 0, 0.2, true},
		{"lost and a bit late", 15, 0.1, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := &sales{}
			shopWeek{visits: 100, lag: tt.lag, kept: tt.kept, steps: steps}.run(s, 780)
			if tt.lost {
				assert.GreaterOrEqual(t, s.value, 9.0)
				assert.Greater(t, 0.8*s.counts.ControlRate(), s.counts.TreatmentRate())
				return
			}
			assert.Less(t, s.value, 9.0)
			assert.Less(t, s.moved(0.05, conversionTemper), 1.0)
		})
	}
}

// Whatever the split says, it takes the sales of the whole service to conclude.
func TestTheSplitAloneProvesNothing(t *testing.T) {
	s := &sales{}
	shopWeek{visits: 1000, kept: 0, steps: map[int]float64{5: 50}}.run(s, 600)
	assert.LessOrEqual(t, s.value, 9-leastMoved+mostMoved)
	s.steps = nil
	assert.Zero(t, s.moved(0.05, conversionTemper))
}

func TestReturning(t *testing.T) {
	s := &sales{}
	assert.Zero(t, s.returning(0), "nothing is known")
	shopWeek{visits: 100, kept: 1, steps: map[int]float64{60: 50}}.run(s, 200)
	assert.Greater(t, s.returning(0), 10.0)
	assert.Less(t, s.returning(0.95), 0.1, "too small to be seen")
	few := &sales{}
	shopWeek{visits: 1, kept: 1, steps: map[int]float64{60: 50}}.run(few, 200)
	assert.Zero(t, few.returning(0))
}

func TestOldBlocksAreMerged(t *testing.T) {
	s := &sales{}
	shopWeek{visits: 100, kept: 1, steps: map[int]float64{60: 50}}.run(s, 3000)
	assert.LessOrEqual(t, len(s.blocks), mostSaleBlocks)
	sold := 0.0
	for _, b := range s.blocks {
		sold += b.old + b.recent
	}
	assert.InDelta(t, 30_000, sold, 100, "no conversion is forgotten")
	assert.Less(t, s.value, promising)
}

// The visits that go into a lag all come out of it, after its average time.
func TestLagFilters(t *testing.T) {
	for _, f := range []lagFilter{
		{}, {20, make([]Counts, 1)}, {20.0 / peakedStages, make([]Counts, peakedStages)},
	} {
		in, total, moment := Counts{ControlTotal: 100}, 0.0, 0.0
		for second := range 1000 {
			out := f.spread(in, 1)
			total += out.ControlTotal
			moment += out.ControlTotal * float64(second)
			in = Counts{}
		}
		assert.InDelta(t, 100, total, 0.01)
		assert.InDelta(t, f.mean*float64(len(f.stages)), moment/total, 1)
	}
}

func TestCohort(t *testing.T) {
	visit := func(user uint64, treatment bool) Outcome { return Outcome{User: user, Treatment: treatment, Total: 1} }
	late := func(user uint64, treatment bool) Outcome { return Outcome{User: user, Treatment: treatment, Bad: 1} }
	tests := []struct {
		name        string
		now         []Outcome
		old, recent float64 // conversions
	}{
		{"of a user who did not come back", []Outcome{late(1, false)}, 0, 0},
		{"of a user who was moved", []Outcome{visit(1, true), late(1, false)}, 0, 1},
		{"of a user who stayed", []Outcome{visit(2, false), late(2, false)}, 1, 0},
		{"before the visit in the same tick", []Outcome{late(1, false), visit(1, true)}, 0, 1},
		{"at once", []Outcome{{User: 1, Treatment: true, Total: 1, Bad: 1}}, 0, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := cohort{}
			c.credit(Sample{Users: []Outcome{visit(1, false), visit(2, false)}}, 5)
			out := c.credit(Sample{Users: tt.now}, 25)
			assert.Equal(t, tt.old, out.Control.Bad)
			assert.Equal(t, tt.recent, out.Treatment.Bad)
		})
	}
}

// When the old variation is as silent as the new one, the release is not the reason.
func TestBothVariationsAreSilent(t *testing.T) {
	tests := []struct {
		name         string
		old, recent  float64 // share that reports during the silence
		rate         float64 // requests per second with the new variation
		wantConclude bool
	}{
		{"everything", 0, 0, 50, false},
		{"half of it", 0.5, 0.5, 50, false},
		{"half of it, few requests", 0.5, 0.5, 2, false},
		{"only the new one", 1, 0, 50, true},
		{"the new one much more", 0.9, 0.1, 50, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := Plan{Metrics: []MetricPlan{{Name: "errors", Kind: KindErrors}}}
			r := NewRelease(p, State{}, time.Second)
			m := r.monitors[len(r.monitors)-1]
			worst := false
			for second := range 200 {
				old, recent := 1.0, 1.0
				if second >= 60 && second < 120 {
					old, recent = tt.old, tt.recent
				}
				s := Sample{Control: Arm{Total: math.Round(50 * old)}, Treatment: Arm{Total: tt.rate * recent}}
				at := epoch.Add(time.Duration(second) * time.Second)
				m.last = at
				m.observeTraffic(at, s, &Exposures{Control: 50, Treatment: tt.rate},
					phase{percentage: 50, sinceStep: time.Hour})
				for i := range m.detectors {
					worst = worst || m.judge(i).conclude
				}
			}
			assert.Equal(t, tt.wantConclude, worst)
		})
	}
}

// A scrape that covers a raise tells something: what came after it, with all the failures of the old variation.
func TestScrapeThatCoversARaise(t *testing.T) {
	m := newMonitor(Plan{Settle: 5 * time.Second}, MetricPlan{Name: "errors", Kind: KindErrors}, time.Second, 1)
	for range 10 {
		m.arrivals.add(15 * time.Second)
	}
	tests := []struct {
		name        string
		before, now float64
		sinceStep   time.Duration
		want        float64
	}{
		{"long after", 0, 50, time.Minute, 1},
		{"too soon", 0, 50, 6 * time.Second, 0},
		{"the first step", 0, 50, 12500 * time.Millisecond, 1.0 / 3},
		{"half of it", 50, 50, 12500 * time.Millisecond, 0.5},
		{"a withdrawal", 50, 0, 12500 * time.Millisecond, 0},
		{"everybody", 50, 100, 12500 * time.Millisecond, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ph := phase{before: tt.before, percentage: tt.now, sinceStep: tt.sinceStep}
			assert.InDelta(t, tt.want, m.sinceChange(ph), 1e-9)
		})
	}
	s := Sample{Control: Arm{Total: 100, Bad: 10, Buckets: []float64{60, 90}}}
	got := lately(s, 0.3)
	assert.Equal(t, Arm{Total: 30, Bad: 10, Buckets: []float64{0, 20}}, got.Control)
	assert.Equal(t, 90.0, s.Control.Buckets[1], "the sample is not changed")
	assert.Equal(t, s, lately(s, 1))
}
