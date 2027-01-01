package sim

import "math/rand/v2"

// SlowHarmless are the kinds of releases of SlowHealthy.
var SlowHarmless = []string{"drifting", "slowly sick", "quiet"}

// SlowFaults are the families of harmful releases of SlowFaulty.
var SlowFaults = []string{slowCreeping, slowSteps, slowBrief}

const (
	slowCreeping = "creeping"   // the whole service degrades little by little while the new variation is served
	slowSteps    = "with steps" // the same, each step adds to it
	slowBrief    = "brief"      // the whole service degrades for a minute or so and recovers by itself
)

// SlowHealthy draws a harmless release of a service whose health changes slowly, or not at all.
func SlowHealthy(r *rand.Rand, kind string) Scenario {
	s := Scenario{Name: "healthy " + kind, Service: recurringService(r), Swing: r.Float64() * 0.5,
		SwingPeriod: seconds(between(r, 300, 3600))}
	e := Effect{Both: true, At: seconds(r.Float64() * 600)}
	switch kind {
	case "drifting": // what is normal at the end is not what was normal at the start
		e.Ramp = seconds(between(r, 600, 3600))
		e.Errors, e.Slower = s.Service.ErrorRate*between(r, 0.5, 3), between(r, 1, 1.6)
	case "slowly sick": // an incident that builds up like the harm, and ends
		e.Ramp, e.Duration = seconds(between(r, 60, 600)), seconds(between(r, 300, 1200))
		e.Errors, e.Slower = between(r, 0.05, 0.5), between(r, 1, 6)
	}
	s.Effects = []Effect{e}
	return s
}

// SlowFaulty draws a release whose harm to the whole service does not show up at once.
func SlowFaulty(r *rand.Rand, family string) Scenario {
	s := Scenario{Name: family, Harmful: true, Service: recurringService(r), Swing: r.Float64() * 0.5,
		SwingPeriod: seconds(between(r, 300, 3600))}
	e := Effect{Shared: true, FromLoad: []float64{1, 5, 25, 50}[r.IntN(4)]}
	if r.Float64() < 0.7 {
		e.Errors = between(r, 0.05, 0.6)
	}
	if e.Errors == 0 || r.Float64() < 0.5 {
		e.Slower = between(r, 2, 8)
	}
	switch family {
	case slowBrief:
		e.At, e.Duration = seconds(r.Float64()*480), seconds(between(r, 20, 180))
	case slowCreeping:
		e.Buildup, e.Recovery = seconds(between(r, 60, 600)), seconds(between(r, 1, 60))
	case slowSteps:
		e.Buildup, e.Recovery = seconds(between(r, 60, 300)), seconds(between(r, 1, 60))
		for _, load := range []float64{5, 25, 50} {
			more := e
			more.FromLoad, more.Errors = load, e.Errors/4
			if e.Slower > 1 {
				more.Slower = 1 + (e.Slower-1)/4
			}
			s.Effects = append(s.Effects, more)
		}
		return s
	}
	s.Effects = []Effect{e}
	return s
}
