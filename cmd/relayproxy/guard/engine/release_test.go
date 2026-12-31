package engine_test

import (
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard/engine"
)

var (
	epoch  = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	bounds = []float64{0.05, 0.1, 0.25, 0.5, 1}
)

func testPlan() engine.Plan {
	return engine.Plan{Steps: []float64{5, 25, 50, 100}, StepDuration: 30 * time.Second, MinSamples: 20,
		Metrics: []engine.MetricPlan{{Name: "errors", Kind: engine.KindErrors}, {Name: "latency", Kind: engine.KindLatency},
			{Name: "conversion", Kind: engine.KindConversion, Delay: 5 * time.Second}}}
}

// service is a deterministic service: every tick has the average number of outcomes.
type service struct {
	rps                      float64
	errors, slow, conversion [2]float64 // old and new variation
	silent                   float64    // share of the outcomes of the new variation that are not reported
	blind                    bool
	missing                  string // a metric that cannot be read
	withoutExposures         bool
	unreachable              bool // the missing metric is read, with zeros
	bounds                   []float64
}

func healthyService() *service {
	return &service{rps: 200, errors: [2]float64{0.01, 0.01}, slow: [2]float64{0.4, 0.4},
		conversion: [2]float64{0.2, 0.2}, bounds: bounds}
}

func (s *service) arm(total float64, i int) (errs, latency, conversion engine.Arm) {
	if i == 1 {
		total *= 1 - s.silent
	}
	latency = engine.Arm{Total: total, Buckets: make([]float64, len(s.bounds))}
	for b := range s.bounds {
		// each bound halves the share of the slower requests
		latency.Buckets[b] = total * (1 - s.slow[i]*math.Pow(0.5, float64(b)))
	}
	return engine.Arm{Total: total, Bad: total * s.errors[i]}, latency, engine.Arm{Total: total, Bad: total * s.conversion[i]}
}

func (s *service) observe(at time.Time, percentage float64) engine.Observation {
	o := engine.Observation{At: at}
	if s.blind {
		return o
	}
	treatment := s.rps * percentage / 100
	var e, l, c engine.Sample
	e.Control, l.Control, c.Control = s.arm(s.rps-treatment, 0)
	e.Treatment, l.Treatment, c.Treatment = s.arm(treatment, 1)
	l.Bounds = s.bounds
	o.Samples = map[string]engine.Sample{"errors": e, "latency": l, "conversion": c}
	delete(o.Samples, s.missing)
	if s.missing != "" && s.unreachable {
		o.Samples[s.missing] = engine.Sample{}
	}
	if !s.withoutExposures {
		o.Exposures = &engine.Exposures{Control: s.rps - treatment, Treatment: treatment}
	}
	return o
}

// driver runs a release against a service, a second at a time.
type driver struct {
	release *engine.Release
	service *service
	at      time.Time
	last    engine.Decision
	states  []engine.State
	// before changes the service according to the percentage that is served.
	before func(percentage float64)
}

func newDriver(plan engine.Plan, state engine.State, s *service) *driver {
	return &driver{release: engine.NewRelease(plan, state, time.Second), service: s, at: epoch}
}

func (d *driver) tick() {
	d.at = d.at.Add(time.Second)
	percentage := d.release.State().Percentage
	if d.before != nil {
		d.before(percentage)
	}
	d.last = d.release.Tick(d.service.observe(d.at, percentage))
	if d.last.Change {
		d.release.Commit(d.last.Next)
		d.states = append(d.states, d.last.Next)
	}
}

// until ticks until the condition is true, or for too long.
func (d *driver) until(condition func(engine.State) bool, limit time.Duration) bool {
	for end := d.at.Add(limit); d.at.Before(end); {
		if d.tick(); condition(d.release.State()) {
			return true
		}
	}
	return false
}

func final(s engine.State) bool { return s.Status.Final() }

func at(percentage float64) func(engine.State) bool {
	return func(s engine.State) bool { return s.Percentage == percentage }
}

func TestHealthyReleaseCompletes(t *testing.T) {
	d := newDriver(testPlan(), engine.State{}, healthyService())
	require.True(t, d.until(final, 10*time.Minute), d.last.Waiting)
	served := make([]float64, 0, len(d.states))
	for _, s := range d.states {
		served = append(served, s.Percentage)
		assert.NotEmpty(t, s.Reason)
	}
	assert.Equal(t, []float64{5, 25, 50, 95, 100}, served)
	assert.Equal(t, engine.StatusCompleted, d.release.State().Status)
	assert.Equal(t, d.states[0].Since, d.release.State().Started)
	d.tick()
	assert.False(t, d.last.Change, "a completed release does not move anymore")
}

func TestHarmIsUndone(t *testing.T) {
	tests := []struct {
		name   string
		harm   func(*service)
		metric string
		within time.Duration
	}{
		{"errors", func(s *service) { s.errors[1] = 0.3 }, "errors", 30 * time.Second},
		{"every request fails", func(s *service) { s.errors[1] = 1 }, "errors", 5 * time.Second},
		{"slower", func(s *service) { s.slow[1] = 0.95 }, "latency", 15 * time.Second},
		{"lost conversions", func(s *service) { s.conversion[1] = 0.02 }, "conversion", 90 * time.Second},
		{"silent", func(s *service) { s.silent = 1 }, "errors traffic", 20 * time.Second},
		{"partly silent", func(s *service) { s.silent = 0.5 }, "errors traffic", 40 * time.Second},
		{"silent, exposures are unknown", func(s *service) { s.silent, s.withoutExposures = 0.95, true }, "errors traffic", time.Minute},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := healthyService()
			if tt.name == "silent, exposures are unknown" {
				s.withoutExposures = true
			}
			d := newDriver(testPlan(), engine.State{}, s)
			require.True(t, d.until(at(25), 2*time.Minute))
			for range 15 {
				d.tick()
			}
			tt.harm(s)
			start := d.at
			require.True(t, d.until(at(0), 5*time.Minute), d.last.Waiting)
			assert.LessOrEqual(t, d.at.Sub(start), tt.within, "the harm is over, even if the release is on trial")
			withdrawn := d.at
			if d.release.State().Status == engine.StatusProbing {
				require.True(t, d.until(final, 5*time.Minute), d.last.Waiting)
			}
			assert.LessOrEqual(t, d.at.Sub(withdrawn), 150*time.Second)
			assert.Equal(t, engine.StatusRolledBack, d.release.State().Status, d.release.State().Reason)
			assert.Zero(t, d.release.State().Percentage)
			require.NotNil(t, d.last.Cause)
			assert.Equal(t, tt.metric, d.last.Cause.Metric)
			assert.Greater(t, d.last.Cause.Counts.TreatmentTotal, 0.0)
			assert.Greater(t, d.last.Cause.Counts.ControlTotal, 0.0)
		})
	}
}

func TestHarmlessSituations(t *testing.T) {
	tests := []struct {
		name   string
		change func(s *service, second int, percentage float64)
	}{
		{"fewer errors, faster, more conversions", func(s *service, _ int, _ float64) {
			s.errors[1], s.slow[1], s.conversion[1] = 0.001, 0.2, 0.3
		}},
		{"tolerated differences", func(s *service, _ int, _ float64) {
			s.errors[1], s.conversion[1] = 0.012, 0.19
		}},
		{"the traffic moves", func(s *service, second int, _ float64) {
			s.rps = 200 * (1 + 0.9*math.Sin(float64(second)/20))
		}},
		{"the bounds of the histogram change", func(s *service, second int, _ float64) {
			s.bounds = bounds[:3+second/40%3]
		}},
		{"the new variation is not served for 2 seconds", func(s *service, second int, percentage float64) {
			s.silent = 0
			if percentage > 50 && second%40 < 2 {
				s.silent = 1
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := newDriver(testPlan(), engine.State{}, healthyService())
			second := 0
			d.before = func(percentage float64) { second++; tt.change(d.service, second, percentage) }
			require.True(t, d.until(final, 15*time.Minute), d.last.Waiting)
			assert.Equal(t, engine.StatusCompleted, d.release.State().Status, d.release.State().Reason)
		})
	}
}

func TestRollbackIsLatchedUntilCommit(t *testing.T) {
	s := healthyService()
	d := newDriver(testPlan(), engine.State{}, s)
	require.True(t, d.until(at(25), 2*time.Minute))
	s.errors[1] = 1
	tick := func() engine.Decision {
		d.at = d.at.Add(time.Second)
		return d.release.Tick(s.observe(d.at, d.release.State().Percentage))
	}
	first := tick()
	for !first.Change {
		first = tick()
	}
	require.Equal(t, engine.StatusRolledBack, first.Next.Status)
	s.errors[1] = 0
	for range 120 {
		again := tick()
		require.True(t, again.Change)
		require.Equal(t, first.Next, again.Next, "the decision does not change while it is not written")
	}

	moved := d.release.State()
	moved.Step, moved.Percentage, moved.Since = 2, 50, d.at
	d.release.Commit(moved)
	again := tick()
	assert.True(t, again.Change, "another controller does not cancel the proof")
	assert.Equal(t, engine.StatusRolledBack, again.Next.Status)
	assert.Equal(t, 2, again.Next.Step)

	d.release.Commit(again.Next)
	assert.False(t, tick().Change)
	assert.Equal(t, engine.StatusRolledBack, d.release.State().Status)
}

func TestResume(t *testing.T) {
	old := epoch.Add(-time.Hour)
	tests := []struct {
		name  string
		state engine.State
		first float64
		least time.Duration
	}{
		{"on a step", engine.State{Status: engine.StatusRamping, Step: 1, Percentage: 25, Started: old, Since: old}, 50, 29 * time.Second},
		{"during a probe", engine.State{Status: engine.StatusProbing, Step: 1, Started: old, Since: old}, 25, time.Minute},
		{"before the start", engine.State{Status: engine.StatusWatching, Started: old, Since: old}, 5, 29 * time.Second},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := newDriver(testPlan(), tt.state, healthyService())
			require.True(t, d.until(func(engine.State) bool { return len(d.states) > 0 }, 5*time.Minute))
			assert.Equal(t, tt.first, d.states[0].Percentage)
			assert.GreaterOrEqual(t, d.at.Sub(epoch), tt.least, "the time before the restart was not observed")
			require.True(t, d.until(final, 10*time.Minute), d.last.Waiting)
			assert.Equal(t, engine.StatusCompleted, d.release.State().Status, d.release.State().Reason)
		})
	}
	t.Run("harm is found after a restart", func(t *testing.T) {
		s := healthyService()
		s.errors[1] = 0.5
		d := newDriver(testPlan(), tests[0].state, s)
		require.True(t, d.until(final, 30*time.Second))
		assert.Equal(t, engine.StatusRolledBack, d.release.State().Status)
	})
	t.Run("a final state stays", func(t *testing.T) {
		d := newDriver(testPlan(), engine.State{Status: engine.StatusCompleted, Percentage: 100}, healthyService())
		d.tick()
		assert.False(t, d.last.Change)
	})
}

func TestStateOfAnotherController(t *testing.T) {
	foreign := func(status engine.Status, step int, percentage float64) func(time.Time) engine.State {
		return func(now time.Time) engine.State {
			return engine.State{Status: status, Step: step, Percentage: percentage, Started: epoch, Since: now}
		}
	}
	tests := []struct {
		name string
		next func(time.Time) engine.State
		want engine.Status
	}{
		{"moved forward", foreign(engine.StatusRamping, 2, 50), engine.StatusCompleted},
		{"moved backward", foreign(engine.StatusRamping, 0, 5), engine.StatusCompleted},
		{"probing", foreign(engine.StatusProbing, 1, 0), engine.StatusCompleted},
		{"a step that does not exist", foreign(engine.StatusRamping, 9, 95), engine.StatusCompleted},
		{"rolled back", foreign(engine.StatusRolledBack, 1, 0), engine.StatusRolledBack},
		{"completed", foreign(engine.StatusCompleted, 3, 100), engine.StatusCompleted},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := newDriver(testPlan(), engine.State{}, healthyService())
			require.True(t, d.until(at(25), 2*time.Minute))
			d.tick()
			d.release.Commit(tt.next(d.at))
			assert.Equal(t, tt.next(d.at), d.release.State())
			if !d.release.State().Status.Final() {
				require.True(t, d.until(final, 15*time.Minute), d.last.Waiting)
			}
			assert.Equal(t, tt.want, d.release.State().Status, d.release.State().Reason)
		})
	}
}

func TestBlindTelemetryHolds(t *testing.T) {
	t.Run("nobody gets the new variation without telemetry", func(t *testing.T) {
		s := healthyService()
		s.blind = true
		d := newDriver(testPlan(), engine.State{}, s)
		assert.False(t, d.until(at(5), 10*time.Minute))
		assert.Contains(t, d.last.Waiting, "no telemetry")
	})
	for _, name := range []string{"errors", "latency", "conversion"} {
		for _, unreachable := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s is never read, zeros: %t", name, unreachable), func(t *testing.T) {
				s := healthyService()
				s.missing, s.unreachable = name, unreachable
				d := newDriver(testPlan(), engine.State{}, s)
				assert.False(t, d.until(at(5), 10*time.Minute))
				assert.Contains(t, d.last.Waiting, name)
			})
		}
	}
	t.Run("a release does not complete blind", func(t *testing.T) {
		d := newDriver(testPlan(), engine.State{}, healthyService())
		require.True(t, d.until(at(95), 5*time.Minute))
		d.service.missing, d.service.unreachable = "latency", true
		assert.False(t, d.until(final, 10*time.Minute))
		assert.Contains(t, d.last.Waiting, "latency")
	})
	t.Run("a metric that stops", func(t *testing.T) {
		d := newDriver(testPlan(), engine.State{}, healthyService())
		require.True(t, d.until(at(25), 2*time.Minute))
		d.service.missing = "conversion"
		assert.False(t, d.until(at(50), 10*time.Minute))
		assert.Contains(t, d.last.Waiting, "conversion")
		d.service.missing = ""
		assert.True(t, d.until(at(50), 5*time.Second))
	})
	t.Run("the percentage does not rise just after the telemetry stopped", func(t *testing.T) {
		d := newDriver(testPlan(), engine.State{}, healthyService())
		require.True(t, d.until(at(25), 2*time.Minute))
		for range 27 {
			d.tick()
		}
		d.service.blind = true
		assert.False(t, d.until(at(50), 10*time.Minute))
		assert.Contains(t, d.last.Waiting, "the telemetry stopped")
		assert.Equal(t, 25.0, d.release.State().Percentage)
		d.service.blind = false
		assert.True(t, d.until(at(50), time.Minute))
	})
	t.Run("a release that stays blind can be undone", func(t *testing.T) {
		p := testPlan()
		p.RollbackWhenBlind = time.Minute
		d := newDriver(p, engine.State{}, healthyService())
		require.True(t, d.until(at(25), 2*time.Minute))
		d.service.blind = true
		start := d.at
		require.True(t, d.until(final, 5*time.Minute))
		assert.Equal(t, engine.StatusRolledBack, d.release.State().Status)
		assert.InDelta(t, 60, d.at.Sub(start).Seconds(), 2)
	})
}

func TestScrapedTelemetry(t *testing.T) {
	d := newDriver(testPlan(), engine.State{}, healthyService())
	second, scrape := 0, 15
	d.before = func(float64) {
		second++
		d.service.blind, d.service.rps = second%scrape != 0, 200*float64(scrape)
	}
	require.True(t, d.until(final, 15*time.Minute), d.last.Waiting)
	assert.Equal(t, engine.StatusCompleted, d.release.State().Status, d.release.State().Reason)
}

func TestServiceWideIncidents(t *testing.T) {
	degrade := func(s *service, sick bool) {
		s.errors = [2]float64{0.01, 0.01}
		if sick {
			s.errors = [2]float64{0.4, 0.4}
		}
	}
	t.Run("caused by the release", func(t *testing.T) {
		d := newDriver(testPlan(), engine.State{}, healthyService())
		d.before = func(percentage float64) { degrade(d.service, percentage >= 25) }
		require.True(t, d.until(final, 10*time.Minute), d.last.Waiting)
		assert.Equal(t, engine.StatusRolledBack, d.release.State().Status)
		assert.Contains(t, d.release.State().Reason, "each time the new variation is served")
		probes := 0
		for _, s := range d.states {
			if s.Status == engine.StatusProbing {
				probes++
			}
		}
		assert.GreaterOrEqual(t, probes, 1)
	})
	t.Run("caused by the release, seen with the latency", func(t *testing.T) {
		d := newDriver(testPlan(), engine.State{}, healthyService())
		d.before = func(percentage float64) {
			d.service.slow = [2]float64{0.2, 0.2}
			if percentage >= 25 {
				d.service.slow = [2]float64{0.95, 0.95}
			}
		}
		require.True(t, d.until(final, 10*time.Minute), d.last.Waiting)
		assert.Equal(t, engine.StatusRolledBack, d.release.State().Status)
	})
	for _, tt := range []struct {
		name          string
		begin, length int
		withdrawn     bool
	}{
		{"short", 80, 20, false},
		{"long", 80, 150, true},
		{"it never ends", 80, 100000, true},
	} {
		t.Run("not caused by the release: "+tt.name, func(t *testing.T) {
			d := newDriver(testPlan(), engine.State{}, healthyService())
			second := 0
			d.before = func(float64) {
				second++
				degrade(d.service, second >= tt.begin && second < tt.begin+tt.length)
			}
			require.True(t, d.until(final, 30*time.Minute), d.last.Waiting)
			assert.Equal(t, engine.StatusCompleted, d.release.State().Status, d.release.State().Reason)
			withdrawn := false
			for _, s := range d.states {
				withdrawn = withdrawn || s.Status == engine.StatusProbing
			}
			assert.Equal(t, tt.withdrawn, withdrawn)
		})
	}
	t.Run("the release resumes when a lasting incident is the new normal", func(t *testing.T) {
		d := newDriver(testPlan(), engine.State{}, healthyService())
		second := 0
		d.before = func(float64) { second++; degrade(d.service, second >= 80) }
		require.True(t, d.until(at(25), 2*time.Minute))
		assert.True(t, d.until(at(50), 8*time.Minute), d.last.Waiting)
	})
	t.Run("before the release", func(t *testing.T) {
		d := newDriver(testPlan(), engine.State{}, healthyService())
		second := 0
		d.before = func(float64) { second++; degrade(d.service, second > 20 && second < 100) }
		require.True(t, d.until(at(5), 5*time.Minute))
		assert.Greater(t, second, 100)
	})
}

// A client that always fails is not the release, but a step is never left while the new variation looks worse: the
// release is undone in the end, instead of climbing or waiting forever.
func TestSingleClientNeverClimbs(t *testing.T) {
	d := newDriver(testPlan(), engine.State{}, healthyService())
	d.before = func(percentage float64) {
		// 2 of the 200 requests per second come from a client that gets the new variation at 50%
		old := d.service.rps * (100 - percentage) / 100
		d.service.errors = [2]float64{0.002, 0.002}
		if percentage >= 50 {
			d.service.errors[1] += 2 / (d.service.rps - old)
		} else {
			d.service.errors[0] += 2 / old
		}
	}
	require.True(t, d.until(final, 20*time.Minute), d.last.Waiting)
	assert.Equal(t, engine.StatusRolledBack, d.release.State().Status)
	assert.Contains(t, d.release.State().Reason, "still looks worse")
	for _, s := range d.states {
		assert.LessOrEqual(t, s.Percentage, 50.0)
	}
}

// Seen live: an unrelated latency incident caused probes, then 20% of failures were served and the release went on.
func TestIncidentDoesNotHideErrors(t *testing.T) {
	for _, foreign := range []bool{false, true} {
		t.Run(fmt.Sprintf("probe of another controller: %t", foreign), func(t *testing.T) {
			s := healthyService()
			s.rps, s.errors = 60, [2]float64{0.008, 0.2}
			d := newDriver(testPlan(), engine.State{}, s)
			second, incident := 0, 0
			d.before = func(percentage float64) {
				second++
				if percentage > 0 && incident == 0 {
					incident = second
				}
				s.slow = [2]float64{0.3, 0.3}
				if incident > 0 && second < incident+80 {
					s.slow = [2]float64{0.95, 0.95}
				}
				if foreign && percentage > 0 && second == incident+3 {
					d.release.Commit(engine.State{Status: engine.StatusProbing, Since: d.at, Started: d.at})
				}
				if foreign && second == incident+38 {
					d.release.Commit(engine.State{Status: engine.StatusRamping, Percentage: 5, Since: d.at, Started: d.at})
				}
			}
			require.True(t, d.until(final, 15*time.Minute), d.last.Waiting)
			assert.Equal(t, engine.StatusRolledBack, d.release.State().Status)
			for _, state := range d.states {
				assert.LessOrEqual(t, state.Percentage, 5.0, "it never climbs")
			}
		})
	}
}

func TestProbingIsLimited(t *testing.T) {
	d := newDriver(testPlan(), engine.State{}, healthyService())
	second := 0
	d.before = func(percentage float64) {
		second++
		d.service.errors = [2]float64{0.01, 0.01}
		// it comes and goes, never in step with the probes
		if second > 60 && second%50 < 32 {
			d.service.errors = [2]float64{0.3, 0.3}
		}
	}
	probing := map[int]int{}
	for range 900 {
		d.tick()
		if s := d.release.State(); s.Status == engine.StatusProbing {
			probing[s.Step]++
		}
	}
	for step, seconds := range probing {
		assert.LessOrEqual(t, seconds, 190, "step %d", step)
	}
}

func TestLatencyFollowsTheService(t *testing.T) {
	// the service starts cold: a cut chosen then is useless once it is warm
	s := healthyService()
	d := newDriver(testPlan(), engine.State{}, s)
	second := 0
	d.before = func(float64) {
		second++
		warm := math.Min(float64(second)/40, 1)
		s.slow = [2]float64{1 - 0.6*warm, 1 - 0.6*warm}
		if second > 90 {
			s.slow[1] = 0.9
		}
	}
	require.True(t, d.until(final, 15*time.Minute))
	assert.Equal(t, engine.StatusRolledBack, d.release.State().Status)
	assert.Equal(t, "latency", d.last.Cause.Metric)
}

func TestWaitsForSamples(t *testing.T) {
	p := testPlan()
	p.MinSamples = 1000
	p.Steps = []float64{5, 100}
	s := healthyService()
	s.rps = 40
	d := newDriver(p, engine.State{}, s)
	require.True(t, d.until(at(5), time.Minute))
	start := d.at
	for range 40 {
		d.tick()
	}
	assert.Contains(t, d.last.Waiting, "1000 are needed")
	require.True(t, d.until(at(95), 10*time.Minute))
	assert.InDelta(t, 120, d.at.Sub(start).Seconds(), 5, "MaxStepDuration")
}

func TestPlanValidate(t *testing.T) {
	tests := []struct {
		name    string
		change  func(*engine.Plan)
		wantErr string
	}{
		{"valid", func(*engine.Plan) {}, ""},
		{"steps that go down", func(p *engine.Plan) { p.Steps = []float64{50, 20, 100} }, "invalid steps"},
		{"steps that do not reach 100", func(p *engine.Plan) { p.Steps = []float64{50} }, "the last one must be 100"},
		{"stepDuration", func(p *engine.Plan) { p.StepDuration = time.Millisecond }, "stepDuration"},
		{"maxStepDuration", func(p *engine.Plan) { p.MaxStepDuration = time.Second }, "maxStepDuration"},
		{"falseRollback", func(p *engine.Plan) { p.FalseRollback = 0.6 }, "falseRollback"},
		{"holdback", func(p *engine.Plan) { p.Holdback = 60 }, "holdback"},
		{"minSamples", func(p *engine.Plan) { p.MinSamples = -1 }, "minSamples"},
		{"settle", func(p *engine.Plan) { p.Settle = -1 }, "settle"},
		{"baseline", func(p *engine.Plan) { p.Baseline = -1 }, "baseline"},
		{"warmUp", func(p *engine.Plan) { p.WarmUp = -1 }, "warmUp"},
		{"blindAfter", func(p *engine.Plan) { p.BlindAfter = -1 }, "blindAfter"},
		{"rollbackWhenBlind", func(p *engine.Plan) { p.RollbackWhenBlind = -1 }, "rollbackWhenBlind"},
		{"probe", func(p *engine.Plan) { p.Probe = -1 }, "probe"},
		{"no metric", func(p *engine.Plan) { p.Metrics = nil }, "at least one metric"},
		{"no name", func(p *engine.Plan) { p.Metrics[0].Name = "" }, "unique name"},
		{"same name", func(p *engine.Plan) { p.Metrics[0].Name = "latency" }, "unique name"},
		{"kind", func(p *engine.Plan) { p.Metrics[0].Kind = "cpu" }, "unknown type"},
		{"tolerance", func(p *engine.Plan) { p.Metrics[0].Tolerance = -1 }, "tolerance"},
		{"delay", func(p *engine.Plan) { p.Metrics[0].Delay = -1 }, "delay"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := testPlan()
			tt.change(&p)
			if err := p.Validate(); tt.wantErr == "" {
				assert.NoError(t, err)
			} else {
				assert.ErrorContains(t, err, tt.wantErr)
			}
		})
	}
}

// Seen on the OpenTelemetry Demo: 2 failures out of 2 at 5%, and the release went on because the step was over.
func TestAHandfulOfFailuresHolds(t *testing.T) {
	d := newDriver(testPlan(), engine.State{}, healthyService())
	second := 0
	sample := func(percentage float64) engine.Observation {
		s := engine.Sample{Control: engine.Arm{Total: 1}}
		if percentage > 0 {
			second++
		}
		if second == 20 || second == 60 {
			s.Treatment = engine.Arm{Total: 1, Bad: 1}
		}
		latency := engine.Sample{Bounds: []float64{1}, Control: engine.Arm{Total: 1, Buckets: []float64{1}}}
		return engine.Observation{Samples: map[string]engine.Sample{"errors": s, "latency": latency, "conversion": s}}
	}
	waited := false
	for range 200 {
		d.at = d.at.Add(time.Second)
		o := sample(d.release.State().Percentage)
		o.At = d.at
		if d.last = d.release.Tick(o); d.last.Change {
			d.release.Commit(d.last.Next)
		}
		waited = waited || strings.Contains(d.last.Waiting, "looks worse")
		require.LessOrEqual(t, d.release.State().Percentage, 5.0)
	}
	assert.True(t, waited)
}

func TestReasonWithFewOutcomes(t *testing.T) {
	p := testPlan()
	p.MinSamples = 100000
	d := newDriver(p, engine.State{}, healthyService())
	require.True(t, d.until(at(25), 10*time.Minute))
	assert.Contains(t, d.release.State().Reason, "not enough to judge")
	assert.NotContains(t, d.release.State().Reason, "no harm")
}
