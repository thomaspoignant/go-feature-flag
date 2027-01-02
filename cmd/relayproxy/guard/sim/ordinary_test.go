package sim_test

import (
	"math/rand/v2"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard/sim"
)

// The conversions of a healthy service are the same share of its visits whatever the time they take.
func TestOrdinaryLags(t *testing.T) {
	slow(t)
	for _, kind := range sim.OrdinaryHarmless {
		t.Run(kind, func(t *testing.T) {
			r := rand.New(rand.NewPCG(1, 1))
			visits, sold, expected := 0.0, 0.0, 0.0
			for seed := range uint64(40) {
				s := sim.OrdinaryHealthy(r, kind)
				s.Effects = nil
				w := sim.NewWorld(s, seed)
				for range 300 {
					c := w.Step(0, time.Second, 0).Samples["conversion"].Control
					visits += c.Total
					sold += c.Bad
					expected += c.Total * s.Service.Conversion
				}
			}
			assert.Positive(t, visits)
			assert.InEpsilon(t, expected, sold, 0.35)
		})
	}
}

// A few healthy releases of each kind and harmful ones of each family, with counters and with traces.
func TestOrdinaryAndSilentReleases(t *testing.T) {
	slow(t)
	catalogues := []struct {
		name             string
		harmless, faults []string
		healthy, faulty  func(*rand.Rand, string) sim.Scenario
	}{
		{"ordinary", sim.OrdinaryHarmless, sim.OrdinaryFaults, sim.OrdinaryHealthy, sim.OrdinaryFaulty},
		{"silences", sim.SilencesHarmless, sim.SilencesFaults, sim.SilencesHealthy, sim.SilencesFaulty},
	}
	for _, c := range catalogues {
		for _, traces := range []bool{false, true} {
			r, undone, harmful, blamed := rand.New(rand.NewPCG(3, 3)), 0, 0, 0
			run := func(s sim.Scenario, seed int) bool {
				setup := sim.Setup{PerUser: traces}
				return sim.Run(s, setup, sim.NewGuarded(setup), uint64(seed), time.Hour, nil).RolledBack
			}
			for i, kind := range append(c.harmless, c.harmless...) {
				if run(c.healthy(r, kind), i) {
					blamed++
				}
			}
			assert.LessOrEqual(t, blamed, 1, c.name) // 3 or 4 of the 14 ordinary ones when the lag was a guess
			for i, family := range append(c.faults, c.faults...) {
				harmful++
				if run(c.faulty(r, family), i) {
					undone++
				}
			}
			assert.GreaterOrEqual(t, undone, harmful*3/4, c.name)
		}
	}
}
