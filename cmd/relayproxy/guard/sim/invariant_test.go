package sim_test

import (
	"math"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard/sim"
)

// auditor runs a policy and compares the variations by itself each time a step is left.
type auditor struct {
	sim.Policy
	window  time.Duration
	highest float64
	seen    []record
	climbs  int
	wrong   []engine.Counts
}

type record struct {
	at time.Time
	engine.Counts
}

func (a *auditor) Tick(at time.Time, t sim.Tick, ok bool) (done, rolledBack bool, reason, metric string) {
	before := a.Percentage()
	if e := t.Samples["errors"]; ok && before > 0 {
		a.seen = append(a.seen, record{at, engine.Counts{ControlTotal: e.Control.Total, ControlBad: e.Control.Bad,
			TreatmentTotal: e.Treatment.Total, TreatmentBad: e.Treatment.Bad}})
	}
	done, rolledBack, reason, metric = a.Policy.Tick(at, t, ok)
	if now := a.Percentage(); now > a.highest {
		if a.highest > 0 {
			a.climbs++
			sum := engine.Counts{}
			for _, r := range a.seen {
				if at.Sub(r.at) <= a.window {
					sum.ControlTotal += r.ControlTotal
					sum.ControlBad += r.ControlBad
					sum.TreatmentTotal += r.TreatmentTotal
					sum.TreatmentBad += r.TreatmentBad
				}
			}
			if significant(sum) {
				a.wrong = append(a.wrong, sum)
			}
		}
		a.highest, a.seen = now, nil
	}
	return done, rolledBack, reason, metric
}

// significant is Fisher's exact test at 0.001, against the tolerance of the errors: +50%, or half a point.
func significant(c engine.Counts) bool {
	if c.ControlTotal < 1 || c.TreatmentTotal < 1 {
		return false
	}
	old := math.Max(c.ControlRate(), 1/c.ControlTotal)
	limit := math.Min(math.Max(1.5*old, old+0.005), 0.999)
	odds := math.Log(limit / (1 - limit) * (1 - old) / old)
	bad := c.ControlBad + c.TreatmentBad
	choose := func(n, k float64) float64 {
		a, _ := math.Lgamma(n + 1)
		b, _ := math.Lgamma(k + 1)
		d, _ := math.Lgamma(n - k + 1)
		return a - b - d
	}
	tail, all, largest := 0.0, 0.0, math.Inf(-1)
	low, high := math.Max(0, bad-c.ControlTotal), math.Min(bad, c.TreatmentTotal)
	weight := func(x float64) float64 {
		return choose(c.TreatmentTotal, x) + choose(c.ControlTotal, bad-x) + odds*x
	}
	for x := low; x <= high; x++ {
		largest = math.Max(largest, weight(x))
	}
	for x := low; x <= high; x++ {
		w := math.Exp(weight(x) - largest)
		all += w
		if x >= c.TreatmentBad {
			tail += w
		}
	}
	return tail/all < 0.001
}

func TestNeverClimbsWhileWorse(t *testing.T) {
	incident := sim.Effect{Both: true, Slower: 5, At: sim.Duration(8 * time.Second), Duration: sim.Duration(70 * time.Second)}
	families := append([]string{""}, sim.HarshFaults...)
	setup := fast()
	setup.StepDuration = 40 * time.Second
	for f, family := range families {
		for _, with := range []bool{false, true} {
			for _, relays := range []int{1, 2} {
				name := family
				if name == "" {
					name = "healthy"
				}
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					climbs := 0
					for i := range uint64(4) {
						rng := rand.New(rand.NewPCG(i, uint64(f)))
						s := sim.HarshHealthy(rng)
						if family != "" {
							s = sim.HarshFaulty(rng, family)
						}
						s.Service.RPS = math.Min(s.Service.RPS, 80)
						if with {
							s.Effects = append(s.Effects, incident)
						}
						setup := setup
						setup.Relays = relays
						a := &auditor{Policy: sim.NewRelays(setup), window: setup.StepDuration}
						sim.Run(s, setup, a, i, 20*time.Minute, nil)
						climbs += a.climbs
						assert.Empty(t, a.wrong, "seed %d", i)
					}
					t.Log(climbs, "climbs")
				})
			}
		}
	}
}
