package sim

import (
	"math"
	"math/rand/v2"
	"time"
)

// HarshFaults are the families of harmful releases of HarshFaulty.
var HarshFaults = []string{
	"small errors", faultErrors, faultSlow, "slightly slow", faultConversion, "partly silent",
	faultSilent, "some users", faultLeak, faultLoad, faultShared, "transient",
}

// HarshService draws a service whose traffic comes from anything between a crowd and a few heavy users.
func HarshService(r *rand.Rand) Service {
	rps := between(r, 10, 500)
	return Service{
		RPS: math.Round(rps), Users: max(20, int(rps*between(r, 1, 40))), HeavyTail: r.Float64() * 2.2,
		Churn: between(r, 0.0003, 0.04), ErrorRate: between(r, 0.0001, 0.04), BrokenUsers: r.Float64() * 0.004,
		LatencyMS: between(r, 8, 1200), Spread: 0.25 + r.Float64()*0.9, Conversion: between(r, 0.004, 0.25),
		Buyers: r.Float64() * 1.2, UserSpeed: 0.05 + r.Float64()*0.4,
		ConversionDelay: seconds(float64(r.IntN(2)) * between(r, 1, 60)),
	}
}

// HarshHealthy draws a harmless release in the middle of everything that can go wrong around it.
func HarshHealthy(r *rand.Rand) Scenario {
	s := Scenario{Name: "healthy", Service: HarshService(r)}
	s.Swing, s.SwingPeriod = r.Float64()*0.95, seconds(between(r, 30, 3600))
	surround(r, &s, 0.6)
	if r.Float64() < 0.4 { // harmless differences, or improvements
		s.Effects = append(s.Effects, Effect{Slower: 0.6 + r.Float64()*0.48, Conversion: -0.5 * r.Float64(),
			Silent: r.Float64() * 0.02})
	}
	if r.Float64() < 0.1 {
		s.Blackouts = append(s.Blackouts, Window{At: seconds(r.Float64() * 600), Duration: seconds(between(r, 2, 120))})
	}
	return s
}

// surround adds what has nothing to do with the release: flash crowds, incidents of all shapes, seasons.
func surround(r *rand.Rand, s *Scenario, often float64) {
	for r.Float64() < often {
		often /= 2
		e := Effect{Both: true, At: seconds(r.Float64() * 900), Duration: seconds(between(r, 5, 900)),
			Ramp: seconds(float64(r.IntN(2)) * between(r, 1, 120))}
		repeat, period := 1, time.Duration(0)
		switch r.IntN(7) {
		case 6:
			s.Name, e.Fallback, e.Duration, e.Ramp = s.Name+"+fallback", r.Float64(), seconds(between(r, 1, 8)), 0
		case 0:
			s.Name, e.Traffic = s.Name+"+crowd", between(r, 1.5, 10)
		case 1:
			s.Name, e.Traffic = s.Name+"+drop", between(r, 0.05, 0.7)
		case 2:
			s.Name, e.Errors = s.Name+"+errors", between(r, 0.01, 0.8)
		case 3:
			s.Name, e.Slower = s.Name+"+slow", between(r, 1.3, 10)
		case 4:
			s.Name, e.Conversion = s.Name+"+season", r.Float64()*1.2-0.5
		case 5: // comes and goes
			s.Name, e.Errors, e.Slower = s.Name+"+flapping", between(r, 0.02, 0.6), between(r, 1, 6)
			e.Duration, e.Ramp = seconds(between(r, 5, 90)), 0
			repeat, period = 2+r.IntN(8), time.Duration(e.Duration)+time.Duration(seconds(between(r, 5, 120)))
		}
		for i := range repeat {
			e.At += Duration(time.Duration(min(i, 1)) * period)
			s.Effects = append(s.Effects, e)
		}
	}
}

// HarshFaulty draws a harmful release of a family.
func HarshFaulty(r *rand.Rand, family string) Scenario {
	s := Scenario{Name: family, Service: HarshService(r), Harmful: true}
	s.Swing, s.SwingPeriod = r.Float64()*0.7, seconds(between(r, 30, 3600))
	surround(r, &s, 0.2)
	s.Name = family
	e := Effect{}
	if r.Float64() < 0.5 {
		e.At = seconds(r.Float64() * 480)
	}
	// what is worth a rollback depends on what the service did before
	small := max(0.01, 2*s.Service.ErrorRate)
	switch family {
	case "small errors":
		e.Errors = small * between(r, 1, 3)
	case faultErrors:
		e.Errors = min(1, small*between(r, 3, 60))
	case faultSlow:
		e.Slower = between(r, 2, 20)
	case "slightly slow":
		e.Slower = between(r, 1.4, 2)
	case faultConversion:
		e.Conversion = 0.3 + 0.7*r.Float64()
	case "partly silent":
		e.Silent = 0.25 + 0.55*r.Float64()
	case faultSilent:
		e.Silent = 0.8 + 0.2*r.Float64()
	case "some users":
		e.Errors, e.Share = 0.5+0.5*r.Float64(), between(r, 0.03, 0.5)
	case faultLeak:
		e.Errors, e.Slower, e.Ramp = 0.3*r.Float64(), between(r, 2, 10), seconds(between(r, 60, 300))
	case faultLoad:
		e.At, e.FromLoad, e.Errors = 0, []float64{5, 25, 50}[r.IntN(3)], between(r, 0.05, 0.8)
	case faultShared:
		e.At, e.FromLoad, e.Shared = 0, []float64{1, 5, 25}[r.IntN(3)], true
		e.Errors, e.Slower, e.Ramp = between(r, 0.08, 0.7), between(r, 1.5, 6), seconds(r.Float64()*20)
	case "transient":
		e.Errors, e.Duration = between(r, 0.2, 1), seconds(between(r, 60, 300))
	}
	s.Effects = append(s.Effects, e)
	return s
}
