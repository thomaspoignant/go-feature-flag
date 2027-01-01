package sim

import (
	"math/rand/v2"
)

// The families of the tough catalogue. The first ones are harmless.
const (
	toughUnlike   = "unlike"
	toughFlapping = "flapping"
	toughPeople   = "people"

	toughSpiral   = "spiral"
	toughMinority = "minority"
	toughExposure = "exposure"
	toughShort    = "short"
	toughPeriodic = "periodic"
	toughSmall    = "small errors"
	toughBuyers   = "unlike buyers"
)

// ToughHarmless are the families of ToughHealthy.
var ToughHarmless = []string{toughUnlike, toughFlapping, toughPeople}

// ToughFaults are the families of ToughFaulty.
var ToughFaults = []string{
	toughSpiral, toughMinority, toughExposure, toughShort, toughPeriodic, toughSmall, toughBuyers,
}

// unlikeService has users who have almost nothing in common: a few of them make most of the visits and conversions.
func unlikeService(r *rand.Rand) Service {
	s := PeopleService(r, "mixed")
	s.Users, s.Churn = int(between(r, 100, 6000)), between(r, 0.0001, 0.02)
	s.HeavyTail, s.Buyers, s.Visitors = between(r, 1, 2.8), between(r, 1.2, 3), r.Float64()*0.97
	s.Conversion, s.Anonymous = between(r, 0.01, 0.25), 0
	return s
}

// ToughHealthy draws a harmless release that is easy to blame.
func ToughHealthy(r *rand.Rand, family string) Scenario {
	switch family {
	case toughUnlike:
		return Scenario{Name: family, Service: unlikeService(r), Swing: r.Float64() * 0.5,
			SwingPeriod: seconds(between(r, 60, 3600))}
	case toughFlapping: // an incident that has nothing to do with the release comes back at the pace of the probes
		s := Scenario{Name: family, Service: HarshService(r)}
		period := between(r, 20, 400)
		s.Effects = []Effect{{Both: true, At: seconds(r.Float64() * 600), Errors: between(r, 0.05, 0.6),
			Slower: between(r, 1, 6), Period: seconds(period), Duration: seconds(period * (0.1 + 0.7*r.Float64())),
			Recovery: seconds(r.Float64() * period / 4)}}
		return s
	}
	s := PeopleHealthy(r)
	s.Service.Anonymous = 0
	return s
}

// ToughFaulty draws a harmful release of a family that is easy to miss.
func ToughFaulty(r *rand.Rand, family string) Scenario {
	s := Scenario{Name: family, Service: PeopleService(r, Crowds[r.IntN(len(Crowds))]), Harmful: true}
	s.Service.Anonymous = 0
	s.Swing, s.SwingPeriod = r.Float64()*0.7, seconds(between(r, 30, 3600))
	surround(r, &s, 0.2)
	s.Name = family
	small := max(0.01, 2*s.Service.ErrorRate)
	e := Effect{}
	switch family {
	case toughSpiral: // a shared resource that fills up, and recovers slowly or partly
		e.Shared, e.FromLoad = true, []float64{1, 5, 25, 50}[r.IntN(4)]
		e.Errors, e.Slower = between(r, 0.08, 0.7), between(r, 1.5, 6)
		e.Buildup, e.Recovery = seconds(between(r, 1, 90)), seconds(between(r, 1, 120))
		e.Lasting = max(0, r.Float64()-0.5)
	case toughMinority:
		e.Errors, e.Share = 0.3+0.7*r.Float64(), between(r, 0.02, 0.3)
	case toughExposure:
		e.FromLoad, e.Shared = between(r, 5, 95), r.Float64() < 0.4
		e.Errors = min(1, small*between(r, 2, 30))
		if r.Float64() < 0.5 {
			e.Slower = between(r, 1.5, 6)
		}
	case toughShort:
		e.At, e.Duration = seconds(r.Float64()*400), seconds(between(r, 15, 120))
		e.Errors = min(1, small*between(r, 3, 60))
	case toughPeriodic:
		e.At, e.Period = seconds(r.Float64()*100), seconds(between(r, 30, 300))
		e.Duration = Duration(float64(e.Period) * between(r, 0.05, 0.5))
		e.Errors = min(1, small*between(r, 3, 60))
	case toughSmall:
		e.Errors = small * between(r, 1, 3)
	case toughBuyers:
		s.Service = unlikeService(r)
		e.Conversion = 0.5 + 0.5*r.Float64()
	}
	s.Effects = append(s.Effects, e)
	return s
}
