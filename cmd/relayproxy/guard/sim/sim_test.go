package sim_test

import (
	"encoding/json"
	"math/rand/v2"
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
