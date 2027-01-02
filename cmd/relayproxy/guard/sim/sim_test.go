package sim_test

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard/sim"
)

func TestWorld(t *testing.T) {
	run := func(effects ...sim.Effect) sim.Tick {
		w := sim.NewWorld(sim.Scenario{Service: shop(), Effects: effects, Harmful: true}, 1)
		all := sim.Tick{}
		for i := range 60 {
			tick := w.Step(time.Duration(i)*time.Second, time.Second, 50)
			all.Harmed += tick.Harmed
			all.Control += tick.Control
			all.Treatment += tick.Treatment
			all.Samples = merge(all.Samples, tick.Samples)
		}
		return all
	}
	without := run()
	tests := []struct {
		name   string
		effect sim.Effect
		check  func(t *testing.T, with sim.Tick)
	}{
		{"errors", sim.Effect{Errors: 0.5}, func(t *testing.T, with sim.Tick) {
			assert.InDelta(t, 0.5, failures(with.Samples["errors"].Treatment), 0.05)
			assert.Less(t, failures(with.Samples["errors"].Control), 0.05)
			assert.Greater(t, with.Harmed, 0.0)
		}},
		{"errors for both", sim.Effect{Errors: 0.5, Both: true}, func(t *testing.T, with sim.Tick) {
			assert.InDelta(t, 0.5, failures(with.Samples["errors"].Control), 0.05)
			assert.Zero(t, with.Harmed)
		}},
		{"some users", sim.Effect{Errors: 1, Share: 0.2}, func(t *testing.T, with sim.Tick) {
			assert.InDelta(t, 0.2, failures(with.Samples["errors"].Treatment), 0.08)
		}},
		{"slower", sim.Effect{Slower: 10}, func(t *testing.T, with sim.Tick) {
			assert.Less(t, below(with, 5), below(without, 5)/2)
		}},
		{"conversion", sim.Effect{Conversion: 1}, func(t *testing.T, with sim.Tick) {
			assert.Zero(t, with.Samples["conversion"].Treatment.Bad)
			assert.Greater(t, with.Samples["conversion"].Control.Bad, 0.0)
		}},
		{"silent", sim.Effect{Silent: 1}, func(t *testing.T, with sim.Tick) {
			assert.Zero(t, with.Samples["errors"].Treatment.Total)
			assert.Greater(t, with.Treatment, 0.0)
		}},
		{"fallback", sim.Effect{Fallback: 1}, func(t *testing.T, with sim.Tick) {
			assert.Zero(t, with.Treatment)
			assert.InDelta(t, without.Control, with.Control, 500, "nobody counts an evaluation that failed")
		}},
		{"traffic", sim.Effect{Traffic: 3, Both: true}, func(t *testing.T, with sim.Tick) {
			assert.InDelta(t, 3, (with.Control+with.Treatment)/(without.Control+without.Treatment), 0.3)
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) { tt.check(t, run(tt.effect)) })
	}
}

func TestDelayedConversions(t *testing.T) {
	s := shop()
	s.ConversionDelay = sim.Duration(10 * time.Second)
	w := sim.NewWorld(sim.Scenario{Service: s}, 1)
	total, converted := 0.0, 0.0
	for i := range 120 {
		c := w.Step(time.Duration(i)*time.Second, time.Second, 50).Samples["conversion"]
		if i == 0 {
			assert.Less(t, c.Control.Bad+c.Treatment.Bad, 5.0)
		}
		total += c.Control.Total + c.Treatment.Total
		converted += c.Control.Bad + c.Treatment.Bad
	}
	assert.InDelta(t, 0.09, converted/total, 0.02)
}

func TestTracesCountAFailingUserOnce(t *testing.T) {
	w := sim.NewWorld(sim.Scenario{Service: shop(), Effects: []sim.Effect{{Errors: 1}}}, 1)
	w.PerUser = true
	failed, requests := 0.0, 0.0
	for i := range 20 {
		tick := w.Step(time.Duration(i)*time.Second, time.Second, 100)
		failed, requests = failed+tick.Samples["errors"].Treatment.Bad, requests+tick.Treatment
	}
	assert.Less(t, failed, requests*0.7)
}

func TestRun(t *testing.T) {
	broken := sim.Scenario{Name: "broken", Service: shop(), Harmful: true,
		Effects: []sim.Effect{{At: sim.Duration(90 * time.Second), Errors: 0.8}}}
	healthy := sim.Scenario{Name: "healthy", Service: shop()}
	policies := map[string]func(sim.Setup) sim.Policy{
		"guard":  func(s sim.Setup) sim.Policy { return sim.NewGuarded(s) },
		"relays": func(s sim.Setup) sim.Policy { return sim.NewRelays(s) },
		"clock":  func(s sim.Setup) sim.Policy { return &sim.Clock{Setup: s.WithDefaults()} },
		"pager":  func(s sim.Setup) sim.Policy { return sim.NewPager(s) },
	}
	tests := []struct {
		name       string
		scenario   sim.Scenario
		change     func(*sim.Setup)
		policy     string
		rolledBack bool
		within     float64
	}{
		{"healthy", healthy, nil, "guard", false, 0},
		{"broken", broken, nil, "guard", true, 60},
		{"broken, traces", broken, func(s *sim.Setup) { s.PerUser = true }, "guard", true, 60},
		{"broken, scraped", broken, func(s *sim.Setup) { s.Scrape = 15 * time.Second }, "guard", true, 120},
		{"healthy, scraped", healthy, func(s *sim.Setup) { s.Scrape = 15 * time.Second }, "guard", false, 0},
		{"healthy, two relays", healthy, func(s *sim.Setup) { s.Relays = 2 }, "relays", false, 0},
		{"broken, two relays", broken, func(s *sim.Setup) { s.Relays = 2 }, "relays", true, 60},
		{"broken, clock", broken, nil, "clock", false, 0},
		{"broken, pager", broken, nil, "pager", true, 600},
		{"healthy, pager", healthy, nil, "pager", false, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			setup, watched := fast(), 0
			if tt.change != nil {
				tt.change(&setup)
			}
			r := sim.Run(tt.scenario, setup, policies[tt.policy](setup), 3, time.Hour,
				func(time.Time, sim.Tick, float64) { watched++ })
			assert.Equal(t, tt.rolledBack, r.RolledBack, r.Reason)
			assert.Equal(t, !tt.rolledBack, r.Completed, r.Reason)
			assert.Equal(t, tt.scenario.Harmful, r.Struck)
			assert.Greater(t, watched, 60)
			if tt.rolledBack {
				assert.LessOrEqual(t, r.Seconds, tt.within)
				assert.Equal(t, "errors", r.Metric)
				assert.Greater(t, r.Harmed, 0.0)
			}
		})
	}
}

func TestBlackout(t *testing.T) {
	s := sim.Scenario{Service: shop(),
		Blackouts: []sim.Window{{At: sim.Duration(20 * time.Second), Duration: sim.Duration(time.Hour)}}}
	highest := 0.0
	r := sim.Run(s, fast(), sim.NewGuarded(fast()), 1, 20*time.Minute,
		func(_ time.Time, _ sim.Tick, p float64) { highest = max(highest, p) })
	assert.False(t, r.Completed || r.RolledBack)
	assert.Contains(t, r.Reason, "the telemetry stopped")
	assert.Equal(t, 1.0, highest)
}

func TestRestartDuringAProbe(t *testing.T) {
	shared := sim.Scenario{Service: shop(), Harmful: true,
		Effects: []sim.Effect{{FromLoad: 25, Shared: true, Errors: 0.5}}}
	setup := fast()
	setup.Relays, setup.Restart = 2, 5*time.Second
	r := sim.Run(shared, setup, sim.NewRelays(setup), 1, time.Hour, nil)
	assert.True(t, r.RolledBack, r.Reason)
	assert.GreaterOrEqual(t, r.Probes, 1)
}

func TestCatalogues(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 1))
	for range 50 {
		for _, s := range []sim.Scenario{sim.Healthy(rng), sim.HarshHealthy(rng)} {
			assert.False(t, s.Harmful)
			assert.Positive(t, s.Service.RPS)
		}
	}
	for _, family := range sim.Faults {
		assert.True(t, sim.Faulty(rng, family).Harmful)
	}
	for _, family := range sim.HarshFaults {
		for range 5 {
			s := sim.HarshFaulty(rng, family)
			assert.True(t, s.Harmful)
			assert.NotEmpty(t, s.Effects)
		}
	}
	for _, family := range sim.ToughHarmless {
		assert.False(t, sim.ToughHealthy(rng, family).Harmful)
	}
	for _, family := range sim.ToughFaults {
		s := sim.ToughFaulty(rng, family)
		assert.True(t, s.Harmful)
		assert.Equal(t, family, s.Name)
	}
	for _, c := range []struct {
		harmless, faults []string
		healthy, faulty  func(*rand.Rand, string) sim.Scenario
	}{
		{sim.RecurringHarmless, sim.RecurringFaults, sim.RecurringHealthy, sim.RecurringFaulty},
		{sim.SlowHarmless, sim.SlowFaults, sim.SlowHealthy, sim.SlowFaulty},
		{sim.SpellsHarmless, sim.SpellsFaults, sim.SpellsHealthy, sim.SpellsFaulty},
	} {
		for range 10 {
			for _, family := range c.harmless {
				s := c.healthy(rng, family)
				assert.False(t, s.Harmful)
				assert.NotEmpty(t, s.Effects)
			}
			for _, family := range c.faults {
				s := c.faulty(rng, family)
				assert.True(t, s.Harmful)
				assert.Equal(t, family, s.Name)
				assert.NotEmpty(t, s.Effects)
			}
		}
	}
	assert.Panics(t, func() { sim.Faulty(rng, "unknown") })
}

func TestScenarioJSON(t *testing.T) {
	want := sim.HarshFaulty(rand.New(rand.NewPCG(4, 4)), "leak")
	raw, err := json.Marshal(want)
	require.NoError(t, err)
	var got sim.Scenario
	require.NoError(t, json.Unmarshal(raw, &got))
	assert.Equal(t, want, got)
	assert.Error(t, json.Unmarshal([]byte(`{"swingPeriod":"soon"}`), &got))
}

// The first controller has a clock 10 minutes ahead and dies in the middle of the first probe.
func TestSkewedWriterDies(t *testing.T) {
	for _, skew := range []time.Duration{-10 * time.Minute, 0, 10 * time.Minute} {
		t.Run(skew.String(), func(t *testing.T) {
			setup := fast()
			setup.Relays, setup.Skew, setup.Dies = 2, skew, 3*time.Second
			undone := 0
			for seed := range uint64(25) {
				shared := sim.Scenario{Service: shop(), Harmful: true,
					Effects: []sim.Effect{{FromLoad: 25, Shared: true, Errors: 0.5}}}
				if r := sim.Run(shared, setup, sim.NewRelays(setup), seed, 30*time.Minute, nil); r.RolledBack {
					undone++
				}
			}
			assert.GreaterOrEqual(t, undone, 24)
		})
	}
}

// An effect can build up, fade out, leave something behind and come back.
func TestEffectsOverTime(t *testing.T) {
	second := func(n float64) sim.Duration { return sim.Duration(n * float64(time.Second)) }
	tests := []struct {
		name   string
		effect sim.Effect
		// want is the share of failures after 5, 25, 45 and 95 seconds. It is served until the 40th second.
		want [4]float64
	}{
		{"at once", sim.Effect{Errors: 1}, [4]float64{1, 1, 0, 0}},
		{"builds up", sim.Effect{Errors: 1, Buildup: second(20)}, [4]float64{0.2, 0.7, 0, 0}},
		{"recovers", sim.Effect{Errors: 1, Recovery: second(20)}, [4]float64{1, 1, 0.8, 0.06}},
		{"partly", sim.Effect{Errors: 1, Recovery: second(5), Lasting: 0.5}, [4]float64{1, 1, 0.7, 0.5}},
		{"periodic", sim.Effect{Errors: 1, Period: second(20), Duration: second(8)}, [4]float64{1, 1, 0, 0}},
		{"periodic, in between", sim.Effect{Errors: 1, At: second(10), Period: second(20), Duration: second(8)}, [4]float64{0, 0, 0, 0}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := shop()
			s.RPS, s.ErrorRate = 2000, 0
			tt.effect.Shared = true
			w := sim.NewWorld(sim.Scenario{Service: s, Harmful: true, Effects: []sim.Effect{tt.effect}}, 1)
			got := [4]float64{}
			for second := range 96 {
				percentage := 50.0
				if second >= 40 {
					percentage = 0
				}
				errors := w.Step(time.Duration(second)*time.Second, time.Second, percentage).Samples["errors"]
				for i, at := range []int{5, 25, 45, 95} {
					if second == at {
						got[i] = (errors.Control.Bad + errors.Treatment.Bad) / (errors.Control.Total + errors.Treatment.Total)
					}
				}
			}
			assert.InDeltaSlice(t, tt.want[:], got[:], 0.1)
		})
	}
}

// The delay of a repetition does not change from one run to the next, and the effect never lasts beyond its period.
func TestJitter(t *testing.T) {
	second := func(n float64) sim.Duration { return sim.Duration(n * float64(time.Second)) }
	s := shop()
	s.RPS, s.ErrorRate = 500, 0
	runs := [2][]bool{}
	for i := range runs {
		w := sim.NewWorld(sim.Scenario{Service: s, Effects: []sim.Effect{
			{Both: true, Errors: 1, Period: second(60), Duration: second(10), Jitter: 1}}}, 1)
		for at := range 600 {
			errors := w.Step(time.Duration(at)*time.Second, time.Second, 50).Samples["errors"]
			runs[i] = append(runs[i], errors.Control.Bad > 0)
		}
	}
	assert.Equal(t, runs[0], runs[1])
	starts := map[int]bool{}
	for period := range 10 {
		sick := 0
		for at, bad := range runs[0][period*60 : (period+1)*60] {
			if bad {
				if sick == 0 {
					starts[at] = true
				}
				sick++
			}
		}
		assert.InDelta(t, 10, sick, 1)
	}
	assert.Greater(t, len(starts), 5)
}

// The incidents of a service neither hold its releases for ever, nor hide what they do.
func TestRecurring(t *testing.T) {
	short := sim.Setup{Steps: []float64{5, 25, 50, 100}, StepDuration: 20 * time.Second, Baseline: 10 * time.Second}
	for _, tt := range []struct {
		name   string
		of     func(*rand.Rand, string) sim.Scenario
		family string
		setup  sim.Setup
		limit  time.Duration
		// out of 12
		undone, done [2]int
	}{
		{"healthy", sim.RecurringHealthy, "both", short, 15 * time.Minute, [2]int{0, 0}, [2]int{11, 12}},
		{"healthy, scraped", sim.RecurringHealthy, "failures", scraped(short), 15 * time.Minute, [2]int{0, 0}, [2]int{11, 12}},
		{"harm that recurs", sim.RecurringFaulty, "itself", sim.Setup{}, time.Hour, [2]int{9, 12}, [2]int{0, 2}},
		{"shared harm", sim.RecurringFaulty, "shared", sim.Setup{}, time.Hour, [2]int{7, 12}, [2]int{0, 3}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			undone, done := 0, 0
			for i := range uint64(12) {
				s := tt.of(rand.New(rand.NewPCG(i, 9)), tt.family)
				s.Service.RPS = min(s.Service.RPS, 100)
				switch r := sim.Run(s, tt.setup, sim.NewGuarded(tt.setup), i, tt.limit, nil); {
				case r.RolledBack:
					undone++
				case r.Completed:
					done++
				}
			}
			assert.GreaterOrEqual(t, undone, tt.undone[0])
			assert.LessOrEqual(t, undone, tt.undone[1])
			assert.GreaterOrEqual(t, done, tt.done[0])
			assert.LessOrEqual(t, done, tt.done[1])
		})
	}
}

// What was missed or blamed by mistake: see tough.go.
func TestTough(t *testing.T) {
	tests := []struct {
		family string
		undone [2]int // out of 8
	}{
		{"unlike", [2]int{0, 0}}, {"flapping", [2]int{0, 0}},
		{"spiral", [2]int{5, 8}}, {"minority", [2]int{4, 8}},
	}
	for _, tt := range tests {
		t.Run(tt.family, func(t *testing.T) {
			t.Parallel()
			setup, undone := fast(), 0
			setup.PerUser = true
			for i := range uint64(8) {
				rng := rand.New(rand.NewPCG(i, 7))
				var s sim.Scenario
				if slices.Contains(sim.ToughHarmless, tt.family) {
					s = sim.ToughHealthy(rng, tt.family)
				} else {
					s = sim.ToughFaulty(rng, tt.family)
				}
				s.Service.RPS = min(s.Service.RPS, 60)
				if sim.Run(s, setup, sim.NewGuarded(setup), i, time.Hour, nil).RolledBack {
					undone++
				}
			}
			assert.GreaterOrEqual(t, undone, tt.undone[0])
			assert.LessOrEqual(t, undone, tt.undone[1])
		})
	}
}

// Conversions that come later than the delay of the metric count for the few users who are left with the old variation,
// when the new one is served to most of them again: it is not a harm.
func TestLateConversionsAfterAnIncident(t *testing.T) {
	setup, done := fast(), 0
	setup.PerUser = true
	s := sim.ToughHealthy(rand.New(rand.NewPCG(6, 7)), "flapping")
	s.Service.RPS = 60
	assert.Greater(t, time.Duration(s.Service.ConversionDelay), 45*time.Second)
	for i := range uint64(10) {
		if sim.Run(s, setup, sim.NewGuarded(setup), i, time.Hour, nil).Completed {
			done++
		}
	}
	assert.GreaterOrEqual(t, done, 7)
}

// The conversions come after a second, and an unrelated incident withdraws the new variation once: that must not hide
// what it does to the conversions later.
func TestLostConversionsAfterAnIncident(t *testing.T) {
	for _, perUser := range []bool{false, true} {
		t.Run(fmt.Sprintf("per user: %t", perUser), func(t *testing.T) {
			setup, undone := fast(), 0
			setup.PerUser = perUser
			s := sim.Scenario{Harmful: true, Service: shop(), Effects: []sim.Effect{
				{Both: true, At: sim.Duration(170 * time.Second), Duration: sim.Duration(75 * time.Second), Errors: 0.4},
				{FromLoad: 50, Conversion: 0.5},
			}}
			s.Service.RPS, s.Service.ConversionDelay = 1500, sim.Duration(time.Second)
			for i := range uint64(3) {
				if r := sim.Run(s, setup, sim.NewGuarded(setup), i, time.Hour, nil); r.RolledBack && r.Probes > 0 {
					undone++
				}
			}
			assert.Equal(t, 3, undone)
		})
	}
}

// What is known of a doubtful release is not lost when the traces do not say who the users are for a second, nor when
// the controller starts again.
func TestDoubtsAreNotForgotten(t *testing.T) {
	tests := []struct {
		name         string
		setup        sim.Setup
		loss         float64
		undone, done int // out of 12: at least, at most
	}{
		{"no name for a second", sim.Setup{Unnamed: time.Second, UnnamedEvery: 3 * time.Minute}, 0.7, 8, 2},
		{"a restart", sim.Setup{RestartEvery: 7 * time.Minute}, 0.7, 5, 2},
		{"a restart of a healthy release", sim.Setup{RestartEvery: 7 * time.Minute}, 0, 0, 12},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			setup, undone, done := tt.setup, 0, 0
			setup.StepDuration, setup.PerUser = time.Minute, true
			s := sim.Scenario{Service: shop(), Harmful: tt.loss > 0, Effects: []sim.Effect{{Conversion: tt.loss}}}
			s.Service.Users, s.Service.Buyers, s.Service.Churn, s.Service.RPS = 300, 2.5, 0.002, 40
			for i := range uint64(12) {
				switch r := sim.Run(s, setup, sim.NewRelays(setup), i, time.Hour, nil); {
				case r.RolledBack:
					undone++
				case r.Completed:
					done++
				}
			}
			assert.LessOrEqual(t, done, tt.done)
			if tt.loss == 0 {
				assert.Zero(t, undone)
				return
			}
			assert.GreaterOrEqual(t, undone, tt.undone)
		})
	}
}
