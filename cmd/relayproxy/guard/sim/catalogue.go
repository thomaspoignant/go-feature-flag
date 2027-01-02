package sim

import (
	"fmt"
	"math"
	"math/rand/v2"
	"time"
)

func between(r *rand.Rand, lo, hi float64) float64 {
	return math.Exp(math.Log(lo) + r.Float64()*(math.Log(hi)-math.Log(lo)))
}

func seconds(s float64) Duration { return Duration(time.Duration(s * float64(time.Second))) }

// RandomService draws a service, from a quiet back office to a busy shop.
func RandomService(r *rand.Rand) Service {
	rps := between(r, 20, 400)
	return Service{
		RPS: math.Round(rps), Users: int(rps * between(r, 4, 20)), HeavyTail: r.Float64() * 1.2,
		Churn:     between(r, 0.001, 0.02),
		ErrorRate: between(r, 0.0005, 0.02), BrokenUsers: r.Float64() * 0.002,
		LatencyMS: between(r, 20, 300), Spread: 0.3 + r.Float64()*0.5, Conversion: between(r, 0.01, 0.15),
		Buyers: r.Float64(),
	}
}

// Healthy draws a harmless release: traffic swings, incidents of the whole service, noisy users, small differences.
func Healthy(r *rand.Rand) Scenario {
	s := Scenario{Name: "healthy", Service: RandomService(r)}
	if r.Float64() < 0.7 {
		s.Swing, s.SwingPeriod = r.Float64()*0.8, seconds(between(r, 60, 1200))
	}
	if r.Float64() < 0.3 {
		s.Name += "+flash crowd"
		s.Effects = append(s.Effects, Effect{At: seconds(r.Float64() * 500), Duration: seconds(between(r, 20, 300)),
			Ramp: seconds(5), Both: true, Traffic: between(r, 1.5, 8)})
	}
	if r.Float64() < 0.2 {
		s.Name += "+incident"
		s.Effects = append(s.Effects, Effect{At: seconds(r.Float64() * 500), Duration: seconds(between(r, 20, 400)),
			Both: true, Errors: between(r, 0.02, 0.6), Slower: between(r, 1, 6)})
	}
	if r.Float64() < 0.4 {
		s.Name += "+slightly slower"
		s.Effects = append(s.Effects, Effect{Slower: 1 + r.Float64()*0.08})
	}
	return s
}

// The families that both catalogues have.
const (
	faultErrors     = "errors"
	faultSlow       = "slow"
	faultConversion = "conversion"
	faultCrash      = "crash"
	faultSilent     = "silent"
	faultLeak       = "leak"
	faultLoad       = "load"
	faultShared     = "shared"
)

// Faults are the families of harmful releases of Faulty.
var Faults = []string{
	faultErrors, faultCrash, faultSlow, faultConversion, faultSilent,
	"partial", faultLeak, faultLoad, faultShared,
}

// Faulty draws a harmful release of a family.
func Faulty(r *rand.Rand, family string) Scenario {
	s := Scenario{Name: family, Service: RandomService(r), Harmful: true}
	if r.Float64() < 0.7 {
		s.Swing, s.SwingPeriod = r.Float64()*0.5, seconds(between(r, 60, 1200))
	}
	e := Effect{}
	if r.Float64() < 0.6 {
		e.At = seconds(r.Float64() * 500)
	}
	switch family {
	case faultErrors:
		e.Errors = between(r, 0.05, 0.5)
	case faultCrash:
		e.Errors = 0.5 + 0.5*r.Float64()
	case faultSlow:
		e.Slower = between(r, 2, 10)
	case faultConversion:
		e.Conversion = 0.5 + 0.5*r.Float64()
	case faultSilent:
		e.Silent = 0.8 + 0.2*r.Float64()
	case "partial":
		e.Errors, e.Share = 0.5+0.5*r.Float64(), between(r, 0.05, 0.4)
	case faultLeak:
		e.Slower, e.Errors, e.Ramp = between(r, 4, 10), 0.3, seconds(between(r, 60, 240))
	case faultLoad:
		e.At, e.FromLoad, e.Errors = 0, 25+25*float64(r.IntN(2)), between(r, 0.05, 0.6)
	case faultShared:
		e.At, e.FromLoad, e.Shared = 0, 5+20*float64(r.IntN(2)), true
		e.Errors, e.Slower = between(r, 0.1, 0.6), between(r, 2, 6)
	default:
		panic(fmt.Sprintf("unknown family %s", family))
	}
	s.Effects = append(s.Effects, e)
	return s
}
