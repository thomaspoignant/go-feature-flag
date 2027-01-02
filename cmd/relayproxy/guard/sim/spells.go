package sim

import (
	"math/rand/v2"
	"time"
)

// SpellsHarmless are the kinds of releases of SpellsHealthy.
var SpellsHarmless = []string{spellsRegular, spellsSteady, spellsOutage}

// SpellsFaults are the families of harmful releases of SpellsFaulty.
var SpellsFaults = []string{
	spellsOutage, spellsOutages, spellsAdded60, spellsAdded120, spellsAdded200, spellsFading, spellsEchoes,
	spellsLate,
}

const (
	spellsRegular = "regular"        // an incident as regular as the trials of the release
	spellsSteady  = "near the cycle" // the same, about once for each trial
	spellsOutage  = "early outage"   // one outage before the release, then its harm comes and goes
	spellsOutages = "two outages"    // a long one that hurts a bit, and a short one that hurts a lot
	// the release adds the same incidents as those that the service has every 5 minutes
	spellsAdded60  = "adds each 60s"
	spellsAdded120 = "adds each 120s"
	spellsAdded200 = "adds each 200s"
	spellsFading   = "fading" // the harm comes and goes, and takes long to fade out once withdrawn
	spellsEchoes   = "echoes" // the harm is felt again after the withdrawal, when what failed is retried
	// a few users fail with the new variation, soon after everybody got it: the baseline does not matter
	spellsLate = "late minority"
)

// outage happens once, while nobody has the new variation: a release with this catalogue watches for 8 minutes first.
func outage(r *rand.Rand, lasts, errors float64) Effect {
	return Effect{Both: true, FromStart: true, At: seconds(between(r, 45, 120)), Duration: seconds(lasts), Errors: errors}
}

// spell is the harm of a release to the whole service that comes and goes.
func spell(r *rand.Rand) Effect {
	period := between(r, 120, 600)
	return Effect{Shared: true, FromLoad: []float64{1, 5, 25, 50}[r.IntN(4)], At: seconds(r.Float64() * 120),
		Period: seconds(period), Duration: seconds(min(between(r, 60, 240), 0.7*period)), Errors: between(r, 0.25, 0.6)}
}

// SpellsHealthy draws a harmless release of a service whose incidents come and go.
func SpellsHealthy(r *rand.Rand, kind string) Scenario {
	s := Scenario{Name: "healthy " + kind, Service: recurringService(r), Swing: r.Float64() * 0.3,
		SwingPeriod: seconds(60)}
	e := Effect{Both: true, FromStart: true, Errors: between(r, 0.1, 0.6)}
	switch kind {
	case spellsRegular:
		period := between(r, 20, 400)
		e.At, e.Period, e.Duration = seconds(r.Float64()*period), seconds(period), seconds(period*between(r, 0.1, 0.6))
	case spellsSteady:
		period := between(r, 60, 240)
		e.At, e.Period, e.Duration = seconds(r.Float64()*period), seconds(period), seconds(between(r, 5, 30))
		e.Jitter = r.Float64() * 0.2
	default:
		s.Effects = []Effect{outage(r, 180, 0.5)}
		e = Effect{Both: true, At: seconds(r.Float64() * 900), Duration: seconds(between(r, 20, 240)), Errors: e.Errors}
	}
	s.Effects = append(s.Effects, e)
	return s
}

// SpellsFaulty draws a release whose harm to the whole service comes and goes.
func SpellsFaulty(r *rand.Rand, family string) Scenario {
	s := Scenario{Name: family, Harmful: true, Service: recurringService(r), Swing: r.Float64() * 0.3,
		SwingPeriod: seconds(60)}
	e := spell(r)
	switch family {
	case spellsOutage:
		s.Effects = []Effect{outage(r, 180, 0.5)}
	case spellsOutages:
		short := outage(r, 15, 0.6)
		short.At = seconds(between(r, 430, 450))
		s.Effects = []Effect{outage(r, 300, 0.06+s.Service.ErrorRate*1.5), short}
	case spellsLate:
		s.Service, s.Swing = RandomService(r), 0
		e = Effect{FromLoad: 95, At: seconds(480 + between(r, 20, 110)), Share: 0.05, Errors: between(r, 0.3, 1)}
	case spellsFading:
		e.Recovery = seconds(between(r, 30, 180))
	case spellsEchoes:
		e.Duration, e.Echo = seconds(between(r, 20, 120)), seconds(between(r, 45, 240))
	default:
		every := map[string]float64{spellsAdded60: 60, spellsAdded120: 120, spellsAdded200: 200}[family]
		own := Effect{Both: true, FromStart: true, At: seconds(r.Float64() * 300), Period: Duration(5 * time.Minute),
			Duration: seconds(20), Errors: e.Errors}
		s.Effects = []Effect{own}
		e = Effect{Shared: true, FromLoad: e.FromLoad, At: seconds(r.Float64() * every), Period: seconds(every),
			Duration: own.Duration, Errors: own.Errors}
	}
	s.Effects = append(s.Effects, e)
	return s
}
