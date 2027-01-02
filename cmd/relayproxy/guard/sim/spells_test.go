package sim_test

import (
	"math/rand/v2"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard/sim"
)

func TestWhenEffectsAreFelt(t *testing.T) {
	tests := []struct {
		name   string
		effect sim.Effect
		// first and last second, out of 200, where most of the requests fail. The release starts at 50 and ends at 100.
		first, last int
	}{
		{"since the release", sim.Effect{Both: true, At: sim.Duration(10 * time.Second),
			Duration: sim.Duration(20 * time.Second)}, 60, 79},
		{"since the start", sim.Effect{Both: true, FromStart: true, At: sim.Duration(10 * time.Second),
			Duration: sim.Duration(20 * time.Second)}, 10, 29},
		{"with an echo", sim.Effect{Shared: true, Echo: sim.Duration(70 * time.Second)}, 50, 169},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := shop()
			s.RPS, tt.effect.Errors = 500, 1
			w := sim.NewWorld(sim.Scenario{Service: s, Effects: []sim.Effect{tt.effect}}, 1)
			first, last := -1, -1
			for second := range 200 {
				since, percentage := time.Duration(-1), 0.0
				if second >= 50 {
					since = time.Duration(second-50) * time.Second
				}
				if second >= 50 && second < 100 {
					percentage = 50
				}
				if failures(w.Step(since, time.Second, percentage).Samples["errors"].Control) > 0.3 {
					if first < 0 {
						first = second
					}
					last = second
				}
			}
			assert.Equal(t, tt.first, first)
			assert.Equal(t, tt.last, last)
		})
	}
}

func TestLateWithdrawal(t *testing.T) {
	setup := fast()
	setup.Withdrawal = time.Minute
	s := sim.Scenario{Service: shop(), Harmful: true, Effects: []sim.Effect{{Errors: 1}}}
	r := sim.Run(s, setup, sim.NewGuarded(setup), 1, time.Hour, nil)
	assert.True(t, r.RolledBack)
	assert.Greater(t, r.Seconds, 60.0, "the harm lasts until the last relay reads the file")
}

// The harm that comes and goes, and the incidents that look like it.
func TestSpells(t *testing.T) {
	slow(t)
	watched := sim.Setup{Baseline: 8 * time.Minute}
	traces := sim.Setup{PerUser: true}
	late := sim.Setup{Withdrawal: 5 * time.Minute}
	short := sim.Setup{Steps: []float64{5, 25, 50, 100}, StepDuration: 20 * time.Second, Baseline: 10 * time.Second,
		Scrape: 15 * time.Second}
	for _, tt := range []struct {
		name   string
		of     func(*rand.Rand, string) sim.Scenario
		family string
		setup  sim.Setup
		// out of 12, or of the largest number
		undone, done [2]int
	}{
		{"an outage before the release", sim.SpellsFaulty, "early outage", watched, [2]int{6, 12}, [2]int{0, 2}},
		{"two outages before it", sim.SpellsFaulty, "two outages", watched, [2]int{6, 12}, [2]int{0, 3}},
		{"more incidents", sim.SpellsFaulty, "adds each 60s", watched, [2]int{16, 24}, [2]int{0, 6}},
		{"echoes", sim.SpellsFaulty, "echoes", watched, [2]int{4, 12}, [2]int{0, 4}},
		{"healthy", sim.SpellsHealthy, "near the cycle", watched, [2]int{0, 0}, [2]int{11, 12}},
		{"relays that withdraw late", sim.Faulty, "shared", late, [2]int{11, 12}, [2]int{0, 0}},
		{"a minority, with traces", sim.SpellsFaulty, "late minority", traces, [2]int{3, 12}, [2]int{0, 9}},
		{"healthy, scraped", sim.RecurringHealthy, "both", short, [2]int{0, 0}, [2]int{10, 12}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			undone, done := 0, 0
			for i := range uint64(max(tt.undone[1], tt.done[1], 12)) {
				s := tt.of(rand.New(rand.NewPCG(i, 11)), tt.family)
				if !tt.setup.PerUser {
					s.Service.RPS = min(s.Service.RPS, 100)
				}
				switch r := sim.Run(s, tt.setup, sim.NewGuarded(tt.setup), i, time.Hour, nil); {
				case r.RolledBack:
					undone++
				case r.Completed:
					done++
				}
			}
			t.Log("undone", undone, "done", done)
			assert.GreaterOrEqual(t, undone, tt.undone[0])
			assert.LessOrEqual(t, undone, tt.undone[1])
			assert.GreaterOrEqual(t, done, tt.done[0])
			assert.LessOrEqual(t, done, tt.done[1])
		})
	}
}

// Incidents that come back after about the time of a trial do not stay in step with it until the release is undone.
func TestIncidentsInStepWithTheTrials(t *testing.T) {
	slow(t)
	setup := sim.Setup{StepDuration: 45 * time.Second}
	undone := 0
	for i := range uint64(200) { // one release out of 25 when the trials are regular
		s := sim.SpellsHealthy(rand.New(rand.NewPCG(i, 12)), "near the cycle")
		s.Service.RPS = min(s.Service.RPS, 60)
		if r := sim.Run(s, setup, sim.NewGuarded(setup), i, 40*time.Minute, nil); r.RolledBack {
			undone++
			t.Log(i, r.Length, r.Reason)
		}
	}
	assert.LessOrEqual(t, undone, 1)
}

// Long incidents that come back regularly start more often when the new variation is served, because it is withdrawn
// when they start and served again when they are over. They are not more frequent, and do not hold the release.
func TestLongRegularIncidentsDoNotHoldTheRelease(t *testing.T) {
	slow(t)
	setup := sim.Setup{}
	done, undone := 0, 0
	for i := range uint64(40) {
		s := sim.ToughHealthy(rand.New(rand.NewPCG(i, 13)), "flapping")
		s.Service.RPS = min(s.Service.RPS, 60)
		if r := sim.Run(s, setup, sim.NewGuarded(setup), i, time.Hour, nil); r.Completed {
			done++
		} else if r.RolledBack {
			undone++
		}
	}
	t.Log(done, "completed,", undone, "undone of 40")
	assert.GreaterOrEqual(t, done, 30)
	assert.LessOrEqual(t, undone, 3)
}
