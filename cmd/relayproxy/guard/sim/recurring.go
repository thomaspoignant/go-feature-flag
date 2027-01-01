package sim

import (
	"math/rand/v2"
	"time"
)

// RecurringHarmless are the kinds of incidents of RecurringHealthy.
var RecurringHarmless = []string{"failures", "slowness", "both"}

// RecurringFaults are the families of harmful releases of RecurringFaulty.
var RecurringFaults = []string{
	recurringOwn, recurringOwnSlow, recurringShared, recurringItself, recurringMore, recurringDeeper,
}

const (
	recurringOwn     = "own errors"  // only the new variation fails, the incidents hide it
	recurringOwnSlow = "own slow"    // the same with its latency
	recurringShared  = "shared"      // the release hurts the whole service all the time
	recurringItself  = "itself"      // the harm of the release recurs, nothing else does
	recurringMore    = "more often"  // the release adds incidents to those of the service
	recurringDeeper  = "much deeper" // the release makes the incidents of the service worse
)

// recurringService has enough traffic to see an incident within seconds.
func recurringService(r *rand.Rand) Service {
	rps := between(r, 20, 300)
	return Service{RPS: rps, Users: int(rps * between(r, 3, 40)), HeavyTail: r.Float64() * 1.5,
		Churn: between(r, 0.0005, 0.02), ErrorRate: between(r, 0.0005, 0.02), LatencyMS: between(r, 10, 300),
		Spread: 0.3 + r.Float64()*0.5, Conversion: between(r, 0.02, 0.2), Buyers: r.Float64()}
}

// recurringIncident comes back every minute or few, at times that are more or less regular.
func recurringIncident(r *rand.Rand, kind string) Effect {
	period := between(r, 25, 300)
	e := Effect{Both: true, At: seconds(r.Float64() * period), Period: seconds(period),
		Duration: seconds(max(3, period*between(r, 0.05, 0.5))), Jitter: float64(r.IntN(2)) * r.Float64(),
		Recovery: seconds(float64(r.IntN(2)) * r.Float64() * 10)}
	if kind != "slowness" {
		e.Errors = between(r, 0.05, 0.8)
	}
	if kind != "failures" {
		e.Slower = between(r, 2, 10)
	}
	return e
}

// RecurringHealthy draws a harmless release of a service that has incidents all the time.
func RecurringHealthy(r *rand.Rand, kind string) Scenario {
	return Scenario{Name: "healthy " + kind, Service: recurringService(r), Swing: r.Float64() * 0.3,
		SwingPeriod: seconds(60), Effects: []Effect{recurringIncident(r, kind)}}
}

// RecurringFaulty draws a harmful release of such a service.
func RecurringFaulty(r *rand.Rand, family string) Scenario {
	kind := RecurringHarmless[r.IntN(len(RecurringHarmless))]
	s := RecurringHealthy(r, kind)
	s.Name, s.Harmful = family, true
	background := s.Effects[0]
	e := Effect{Shared: true, FromLoad: []float64{1, 5, 25, 50}[r.IntN(4)], Errors: background.Errors,
		Slower: background.Slower}
	switch family {
	case recurringOwn:
		e = Effect{Errors: between(r, 0.05, 0.5)}
	case recurringOwnSlow:
		e = Effect{Slower: between(r, 1.5, 5)}
	case recurringShared:
		e.Recovery = seconds(r.Float64() * 20)
	case recurringItself, recurringMore:
		own := recurringIncident(r, kind)
		own.Both, own.Shared, own.FromLoad = false, true, e.FromLoad
		e = own
		if family == recurringItself {
			s.Effects = nil
		}
	case recurringDeeper:
		s.Effects[0].Errors, s.Effects[0].Slower = background.Errors/8, 1+max(0, background.Slower-1)/8
		e.At, e.Period, e.Duration, e.Jitter = background.At, background.Period, background.Duration, background.Jitter
	}
	s.Effects = append(s.Effects, e)
	return s
}

// late is how long after the start of its period an effect happens, always the same for the same period.
func (e Effect) late(period int64) time.Duration {
	if e.Jitter <= 0 {
		return 0
	}
	r := rand.New(rand.NewPCG(uint64(e.Period), uint64(period))) //nolint:gosec // a simulation that can be repeated
	return time.Duration(e.Jitter * r.Float64() * float64(max(e.Period-e.Duration, 0)))
}
