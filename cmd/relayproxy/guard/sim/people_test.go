package sim_test

import (
	"math"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard/sim"
)

// Users who are unlike each other do not undo a harmless release when the telemetry says who they are.
func TestPeople(t *testing.T) {
	setup := fast()
	setup.PerUser = true
	run := func(s sim.Scenario, seed uint64) sim.Result {
		s.Service.RPS = math.Min(s.Service.RPS, 60)
		return sim.Run(s, setup, sim.NewGuarded(setup), seed, time.Hour, nil)
	}
	undone := 0
	for i := range uint64(60) {
		s := sim.PeopleHealthy(rand.New(rand.NewPCG(i, 5)))
		assert.False(t, s.Harmful)
		if run(s, i).RolledBack {
			undone++
		}
	}
	assert.LessOrEqual(t, undone, 1)
	undone = 0
	for i := range uint64(20) {
		if run(sim.PeopleFaulty(rand.New(rand.NewPCG(i, 6)), "slow"), i).RolledBack {
			undone++
		}
	}
	assert.GreaterOrEqual(t, undone, 18)
}

func TestTheUsersAreTheSameOutcomes(t *testing.T) {
	s := sim.Scenario{Service: sim.PeopleService(rand.New(rand.NewPCG(1, 1)), "mixed")}
	s.Service.ConversionDelay = sim.Duration(5 * time.Second)
	for _, perUser := range []bool{true, false} {
		w := sim.NewWorld(s, 1)
		w.PerUser = perUser
		for range 20 {
			for name, sample := range w.Step(0, time.Second, 50).Samples {
				if !perUser || name == "errors" {
					assert.Empty(t, sample.Users, name)
					continue
				}
				total, bad := 0.0, 0.0
				for _, o := range sample.Users {
					total, bad = total+o.Total, bad+o.Bad
				}
				assert.Equal(t, sample.Control.Total+sample.Treatment.Total, total, name)
				assert.Equal(t, sample.Control.Bad+sample.Treatment.Bad, bad, name)
			}
		}
	}
}
