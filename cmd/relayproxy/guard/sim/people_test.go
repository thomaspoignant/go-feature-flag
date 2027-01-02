package sim_test

import (
	"fmt"
	"math"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard/sim"
)

// Users who are unlike each other do not undo a harmless release when the telemetry says who they are.
func TestPeople(t *testing.T) {
	slow(t)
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
			tick := w.Step(0, time.Second, 50)
			for name, sample := range tick.Samples {
				if !perUser {
					assert.Empty(t, sample.Users, name)
					continue
				}
				total, bad := 0.0, 0.0
				for _, o := range sample.Users {
					total, bad = total+o.Total, bad+o.Bad
				}
				if name == "errors" { // a failing user is not counted again for a while, but all the requests are there
					assert.Equal(t, tick.Control+tick.Treatment, total, name)
					continue
				}
				assert.Equal(t, sample.Control.Total+sample.Treatment.Total, total, name)
				assert.Equal(t, sample.Control.Bad+sample.Treatment.Bad, bad, name)
			}
		}
	}
}

// The users who are known do not hide a harm that only the others suffer.
func TestAHarmForAFewKindsOfUsers(t *testing.T) {
	setup := sim.Setup{StepDuration: 2 * time.Minute, PerUser: true}.WithDefaults()
	tests := []struct {
		only      string
		anonymous float64
	}{{sim.OnlyAnonymous, 0.05}, {sim.OnlyAnonymous, 0.1}, {sim.OnlyAnonymous, 0.2}, {sim.OnlyAnonymous, 0.4}, {sim.OnlyNew, 0}}
	for _, tt := range tests {
		t.Run(fmt.Sprintf("%s %g", tt.only, tt.anonymous), func(t *testing.T) {
			harmed := 0.0
			for seed := range uint64(5) {
				s := sim.Scenario{Harmful: true, Effects: []sim.Effect{{Slower: 4, Only: tt.only}}, Service: sim.Service{
					RPS: 60, Users: 1500, Churn: 0.002, HeavyTail: 0.5, ErrorRate: 0.002, LatencyMS: 80, Spread: 0.4,
					Anonymous: tt.anonymous}}
				r := sim.Run(s, setup, sim.NewGuarded(setup), seed, time.Hour, nil)
				assert.True(t, r.RolledBack, r.Reason)
				harmed += r.Harmed / 5
			}
			assert.Less(t, harmed, 40.0)
		})
	}
}

func TestUsersChange(t *testing.T) {
	// conversions of the same users, during the first minute and after the tenth
	run := func(s sim.Service) (first, last map[uint64]float64) {
		s.RPS, s.Users, s.Buyers, s.Conversion, s.HeavyTail = 200, 100, 1.5, 0.1, 0.1
		w := sim.NewWorld(sim.Scenario{Service: s}, 1)
		w.PerUser = true
		first, last = map[uint64]float64{}, map[uint64]float64{}
		for second := range 1200 {
			for _, o := range w.Step(0, time.Second, 0).Samples["conversion"].Users {
				if second < 600 {
					first[o.User] += o.Bad
				} else {
					last[o.User] += o.Bad
				}
			}
		}
		return first, last
	}
	alike := func(a, b map[uint64]float64) float64 { // correlation
		var n, x, y, xx, yy, xy float64
		for id := range a {
			n, x, y = n+1, x+a[id], y+b[id]
			xx, yy, xy = xx+a[id]*a[id], yy+b[id]*b[id], xy+a[id]*b[id]
		}
		return (n*xy - x*y) / math.Sqrt((n*xx-x*x)*(n*yy-y*y))
	}
	sum := func(m map[uint64]float64) (out float64) {
		for _, v := range m {
			out += v
		}
		return out
	}
	stable, later := run(sim.Service{})
	assert.Greater(t, alike(stable, later), 0.95)
	assert.Less(t, alike(run(sim.Service{Drift: sim.Duration(2 * time.Minute)})), 0.7)
	sated, _ := run(sim.Service{Sated: sim.Duration(time.Minute)})
	assert.Less(t, sum(sated), 0.8*sum(stable))
	visitors, _ := run(sim.Service{Churn: 0.05})
	discovering, _ := run(sim.Service{Churn: 0.05, Discovery: sim.Duration(time.Minute)})
	assert.Less(t, sum(discovering), 0.7*sum(visitors))
	assert.Greater(t, len(discovering), 1000)
}
