package engine_test

import (
	"math"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard/engine"
)

// propose ticks without writing the decisions, until there is one.
func (d *driver) propose(t *testing.T, limit time.Duration) engine.Decision {
	t.Helper()
	for end := d.at.Add(limit); d.at.Before(end); {
		d.at = d.at.Add(time.Second)
		percentage := d.release.State().Percentage
		if d.before != nil {
			d.before(percentage)
		}
		if d.last = d.release.Tick(d.service.observe(d.at, percentage)); d.last.Change {
			return d.last
		}
	}
	t.Fatal("no decision: " + d.last.Waiting)
	return engine.Decision{}
}

func TestBoundsChangeWhileARollbackIsNotWritten(t *testing.T) {
	s := healthyService()
	d := newDriver(testPlan(), engine.State{}, s)
	require.True(t, d.until(at(25), 2*time.Minute))
	s.slow[1] = 0.95
	first := d.propose(t, time.Minute)
	require.Equal(t, engine.StatusRolledBack, first.Next.Status)
	for i := range 30 {
		s.bounds = [][]float64{{0.03, 0.1, 0.3}, {0.04, 0.2, 0.3}}[i/10%2]
		again := d.propose(t, time.Second)
		require.Equal(t, first.Next, again.Next, "the pending rollback is not lost")
	}
}

func TestEditedSteps(t *testing.T) {
	tests := []struct {
		name   string
		steps  []float64
		state  engine.State
		limit  float64
		served []float64
	}{
		{"the first steps are removed", []float64{25, 50, 100}, engine.State{Status: engine.StatusRamping, Step: 1, Percentage: 5}, 0,
			[]float64{25, 50, 95, 100}},
		{"most steps are removed", []float64{5, 100}, engine.State{Status: engine.StatusRamping, Step: 2, Percentage: 25}, 0,
			[]float64{95, 100}},
		{"same index, higher percentage", []float64{2, 50, 100}, engine.State{Status: engine.StatusRamping, Step: 1, Percentage: 5}, 0,
			[]float64{50, 95, 100}},
		{"steps are added", []float64{1, 2, 5, 10, 100}, engine.State{Status: engine.StatusRamping, Step: 1, Percentage: 5}, 0,
			[]float64{10, 95, 100}},
		{"above every step but the last", []float64{5, 10, 100}, engine.State{Status: engine.StatusRamping, Step: 3, Percentage: 50}, 0,
			[]float64{95, 100}},
		{"during a probe, the step does not exist anymore", []float64{5, 100}, engine.State{Status: engine.StatusProbing, Step: 3}, 0,
			[]float64{5, 95, 100}},
		{"during a probe, same steps", []float64{1, 5, 25, 100}, engine.State{Status: engine.StatusProbing, Step: 1}, 0,
			[]float64{5, 25, 95, 100}},
		{"during a probe, the caller knows what was served", []float64{25, 50, 100}, engine.State{Status: engine.StatusProbing, Step: 1}, 5,
			[]float64{5, 25, 50, 95, 100}},
		{"a negative step", []float64{5, 100}, engine.State{Status: engine.StatusProbing, Step: -3}, 0, []float64{5, 95, 100}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := testPlan()
			p.Steps = tt.steps
			d := newDriver(p, tt.state, healthyService())
			d.release.LimitTo(tt.limit)
			require.True(t, d.until(final, 15*time.Minute), d.last.Waiting)
			served := make([]float64, 0, len(d.states))
			for _, s := range d.states {
				served = append(served, s.Percentage)
			}
			assert.Equal(t, tt.served, served)
			assert.Equal(t, engine.StatusCompleted, d.release.State().Status)
		})
	}
}

// The write of a probe can fail: a probe that did not happen teaches nothing.
func TestAProbeThatIsNotWrittenTeachesNothing(t *testing.T) {
	p := testPlan()
	p.StepDuration = 3 * time.Hour // so long without an incident that one just after a step is no coincidence
	d := newDriver(p, engine.State{}, healthyService())
	require.True(t, d.until(at(25), 5*time.Hour))
	d.service.errors = [2]float64{0.4, 0.4}
	for range 5 {
		assert.Equal(t, engine.StatusProbing, d.propose(t, 30*time.Second).Next.Status, d.last.Next.Reason)
	}
	require.True(t, d.until(at(0), time.Minute))
	require.True(t, d.until(at(25), 5*time.Minute), "it goes on without the new variation")
	assert.Contains(t, d.release.State().Reason, "the release is not the cause")
}

func TestATrialThatIsNotWrittenDoesNotCount(t *testing.T) {
	d := newDriver(testPlan(), engine.State{}, healthyService())
	d.before = func(percentage float64) {
		// a client that always fails gets the new variation at 50%
		old := d.service.rps * (100 - percentage) / 100
		d.service.errors = [2]float64{0.002, 0.002}
		if percentage >= 50 {
			d.service.errors[1] += 2 / (d.service.rps - old)
		} else {
			d.service.errors[0] += 2 / old
		}
	}
	require.True(t, d.until(at(50), 5*time.Minute))
	for range 5 {
		next := d.propose(t, time.Minute).Next
		require.Equal(t, engine.StatusProbing, next.Status, next.Reason)
		require.Contains(t, next.Reason, "a few users")
	}
}

func TestSlowTelemetry(t *testing.T) {
	scraped := func(p engine.Plan, tick, scrape int, stops time.Duration) *driver {
		d := &driver{release: engine.NewRelease(p, engine.State{}, time.Duration(tick)*time.Second),
			service: healthyService(), at: epoch}
		d.service.rps = 200 * float64(scrape)
		second := 0
		d.before = func(float64) {
			d.at = d.at.Add(time.Duration(tick-1) * time.Second) // the driver adds the last second
			second += tick
			d.service.blind = second%scrape != 0 || (stops > 0 && time.Duration(second)*time.Second > stops)
		}
		return d
	}
	plan := func() engine.Plan {
		p := testPlan()
		p.StepDuration, p.RollbackWhenBlind = 2*time.Minute, 45*time.Second
		return p
	}
	for _, tt := range []struct {
		name         string
		tick, scrape int
	}{{"a scrape each minute", 1, 60}, {"a tick each minute", 60, 60}, {"a scrape each 40 s", 5, 40}} {
		t.Run(tt.name, func(t *testing.T) {
			d := scraped(plan(), tt.tick, tt.scrape, 0)
			require.True(t, d.until(final, time.Hour), d.last.Waiting)
			assert.Equal(t, engine.StatusCompleted, d.release.State().Status, d.release.State().Reason)
		})
	}
	t.Run("it still notices that the telemetry stopped", func(t *testing.T) {
		d := scraped(plan(), 1, 60, 6*time.Minute)
		require.True(t, d.until(final, 20*time.Minute), d.last.Waiting)
		assert.Contains(t, d.release.State().Reason, "no telemetry for 3m")
	})
	t.Run("an outage is not the usual interval", func(t *testing.T) {
		d := newDriver(plan(), engine.State{}, healthyService())
		require.True(t, d.until(at(5), 2*time.Minute))
		start := d.at
		d.before = func(float64) {
			since := d.at.Sub(start)
			d.service.blind = (since > 20*time.Second && since < 60*time.Second) || since > 80*time.Second
		}
		require.True(t, d.until(final, 10*time.Minute))
		assert.InDelta(t, 125, d.at.Sub(start).Seconds(), 3)
	})
}

// The dates of the file come from another clock.
func TestDatesOfTheFileAreNotTrusted(t *testing.T) {
	for _, skew := range []time.Duration{-time.Hour, 0, 10 * time.Minute} {
		t.Run(skew.String(), func(t *testing.T) {
			d := newDriver(testPlan(), engine.State{}, healthyService())
			d.before = func(percentage float64) {
				d.service.errors = [2]float64{0.01, 0.01}
				if percentage >= 25 {
					d.service.errors = [2]float64{0.4, 0.4}
				}
			}
			for end := d.at.Add(10 * time.Minute); d.at.Before(end) && !d.release.State().Status.Final(); {
				d.at = d.at.Add(time.Second)
				percentage := d.release.State().Percentage
				d.before(percentage)
				if d.last = d.release.Tick(d.service.observe(d.at, percentage)); d.last.Change {
					next := d.last.Next // as if a controller with another clock had written it
					next.Since, next.Started = next.Since.Add(skew), next.Started.Add(skew)
					d.release.Commit(next)
				}
			}
			assert.Equal(t, engine.StatusRolledBack, d.release.State().Status, d.last.Waiting)
			assert.Less(t, d.at.Sub(epoch), 5*time.Minute)
		})
	}
	t.Run("the latency is watched after a restart", func(t *testing.T) {
		later := epoch.Add(time.Hour)
		s := healthyService()
		d := newDriver(testPlan(), engine.State{Status: engine.StatusRamping, Step: 2, Percentage: 50,
			Started: later, Since: later}, s)
		for range 10 {
			d.tick()
		}
		s.slow[1] = 0.95
		require.True(t, d.until(final, 30*time.Second))
		assert.Equal(t, engine.StatusRolledBack, d.release.State().Status)
	})
}

// Several outages in a row are not how the telemetry usually comes.
func TestOutagesAreNotTheRhythm(t *testing.T) {
	const outage = 4 * time.Minute
	tests := []struct {
		name string
		plan func(p *engine.Plan)
		want engine.Status
	}{
		{"hold", func(*engine.Plan) {}, engine.StatusRamping},
		{"roll back", func(p *engine.Plan) { p.RollbackWhenBlind = 5 * time.Minute }, engine.StatusRolledBack},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := testPlan()
			tt.plan(&p)
			d := newDriver(p, engine.State{}, healthyService())
			require.True(t, d.until(at(5), 2*time.Minute))
			for range 2 {
				d.service.blind = true
				d.until(final, outage)
				d.service.blind = false
				for range 2 {
					d.tick()
				}
			}
			served := d.release.State().Percentage
			d.service.blind = true
			d.until(final, 6*time.Minute)
			assert.Equal(t, tt.want, d.release.State().Status)
			assert.LessOrEqual(t, d.release.State().Percentage, served, "nobody watches")
		})
	}
}

// A controller that has just started can learn about the probe of another one before anything else.
func TestAProbeLearnedWhileWatching(t *testing.T) {
	d := newDriver(testPlan(), engine.State{Status: engine.StatusWatching}, healthyService())
	d.tick()
	d.release.Commit(engine.State{Status: engine.StatusProbing, Started: d.at, Since: d.at})
	require.True(t, d.until(func(s engine.State) bool { return s.Status == engine.StatusRamping }, 10*time.Minute))
	assert.Equal(t, 5.0, d.release.State().Percentage)
}

// The steps can be edited during a probe, and the controller restarted: the file says what to resume.
func TestAProbeSaysWhatToResume(t *testing.T) {
	d := newDriver(testPlan(), engine.State{}, healthyService())
	require.True(t, d.until(at(25), 3*time.Minute))
	d.service.errors = [2]float64{0.4, 0.4}
	require.True(t, d.until(at(0), 3*time.Minute))
	probe := d.release.State()
	require.Equal(t, engine.StatusProbing, probe.Status)
	assert.Equal(t, 25.0, probe.Resume)

	edited := testPlan()
	edited.Steps = []float64{40, 60, 100}
	restarted := newDriver(edited, probe, healthyService())
	require.True(t, restarted.until(func(s engine.State) bool { return s.Status == engine.StatusRamping }, 10*time.Minute))
	assert.Equal(t, 25.0, restarted.release.State().Percentage)
	assert.Zero(t, restarted.release.State().Resume, "it only makes sense during a probe")

	other := newDriver(edited, engine.State{}, healthyService())
	other.tick()
	other.release.Commit(probe)
	assert.Equal(t, 25.0, other.release.Served(), "so does a controller that was only watching")

	for _, wrong := range []float64{-5, 400, math.NaN()} {
		probe.Resume = wrong
		assert.Equal(t, 60.0, engine.NewRelease(edited, probe, time.Second).Served(), "as before this field")
	}
}

// One failure out of one every 7 seconds, and none with the old variation, does not need minutes.
func TestOverwhelmingEvidenceAtLowTraffic(t *testing.T) {
	p := testPlan()
	p.StepDuration, p.PerUser = 2*time.Minute, true
	r := engine.NewRelease(p, engine.State{}, time.Second)
	started, second := 0, 0
	for ; second < 1200 && !r.State().Status.Final(); second++ {
		served := r.State().Percentage > 0
		if served && started == 0 {
			started = second
		}
		arm := func(total, failed float64) engine.Arm {
			return engine.Arm{Total: total, Bad: failed, Buckets: []float64{0, total, total, total, total}}
		}
		control, treatment := arm(4, 0), arm(0, 0)
		if served && second%7 == 0 {
			treatment = arm(1, 1)
		}
		o := engine.Observation{At: epoch.Add(time.Duration(second) * time.Second), Samples: map[string]engine.Sample{
			"errors":     {Control: control, Treatment: treatment},
			"latency":    {Control: control, Treatment: treatment, Bounds: bounds},
			"conversion": {Control: control, Treatment: treatment}}}
		if d := r.Tick(o); d.Change {
			r.Commit(d.Next)
		}
	}
	assert.Equal(t, engine.StatusRolledBack, r.State().Status)
	assert.Contains(t, r.State().Reason, "errors: failures 100.00%")
	assert.Less(t, second-started, 45)
}

// The reason of a wait does not say that an incident is over while it goes on.
func TestTheReasonOfAnIncident(t *testing.T) {
	tests := []struct {
		name  string
		after func(s *service) // what the service becomes once the new variation was withdrawn
		want  string
	}{
		{"it is over", func(s *service) { s.errors = [2]float64{0.01, 0.01} }, "looks healthy again"},
		{"a part of it goes on", func(s *service) { s.errors = [2]float64{0.12, 0.12} }, "goes on, smaller than before"},
		{"nobody comes anymore", func(s *service) { s.rps, s.errors = 0.5, [2]float64{0.4, 0.4} }, "too little traffic"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := healthyService()
			d := newDriver(testPlan(), engine.State{}, s)
			second, withdrawn, resumed := 0, false, 0
			d.before = func(float64) {
				second++
				withdrawn = withdrawn || d.release.State().Status == engine.StatusProbing
				switch {
				case resumed > 0:
					tt.after(s)
				case second >= 80 && d.release.State().Percentage > 0:
					s.errors = [2]float64{0.4, 0.4}
				default:
					s.errors = [2]float64{0.01, 0.01}
				}
			}
			found := false
			for range 400 {
				d.tick()
				if withdrawn && d.release.State().Status == engine.StatusRamping {
					resumed++
				}
				found = found || strings.Contains(d.last.Waiting, tt.want)
				if resumed > 15 && tt.name != "it is over" { // the last seconds show it
					assert.NotContains(t, d.last.Waiting, "looks healthy again")
				}
			}
			assert.True(t, found)
		})
	}
}
