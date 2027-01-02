package sim

import (
	"math/rand/v2"
	"time"
)

// The kinds of silences of SilencesHealthy: both variations stop reporting for a while.
const (
	silenceWhole   = "everything is silent"
	silencePart    = "a part is silent"
	silenceOften   = "silent again and again"
	silenceSlow    = "it comes back slowly"
	silenceFailing = "silent and failing"
)

// SilencesHarmless are the kinds of releases of SilencesHealthy.
var SilencesHarmless = []string{silenceWhole, silencePart, silenceOften, silenceSlow, silenceFailing}

const (
	faultSilentBoth  = "both silent"
	faultSilentOften = "both silent at times"
)

// SilencesFaults are the families of harmful releases of SilencesFaulty.
var SilencesFaults = []string{faultErrors, faultCrash, faultSlow, faultSilent, faultShared,
	faultSilentBoth, faultSilentOften}

func silence(r *rand.Rand, kind string) Effect {
	e := Effect{Both: true, At: seconds(r.Float64() * 600), Duration: seconds(between(r, 8, 240)), Silent: 1}
	switch kind {
	case silencePart:
		e.Silent = between(r, 0.2, 0.95)
	case silenceOften:
		e.Silent, e.Duration = between(r, 0.5, 1), seconds(between(r, 5, 60))
		e.Period, e.Jitter = e.Duration+seconds(between(r, 30, 300)), r.Float64()
	case silenceSlow:
		e.Ramp, e.Recovery = seconds(between(r, 1, 30)), seconds(between(r, 20, 180))
	case silenceFailing:
		e.Silent, e.Errors, e.Slower = between(r, 0.3, 0.98), between(r, 0.05, 0.6), between(r, 1, 6)
	}
	return e
}

func quietService(r *rand.Rand) Scenario {
	return Scenario{Service: RandomService(r), Swing: r.Float64() * 0.4, SwingPeriod: seconds(between(r, 60, 3600)),
		Scrape: []Duration{0, seconds(5), seconds(15), seconds(30)}[r.IntN(4)]}
}

// SilencesHealthy draws a harmless release while both variations stop reporting for a while.
func SilencesHealthy(r *rand.Rand, kind string) Scenario {
	s := quietService(r)
	s.Name, s.Effects = "healthy "+kind, []Effect{silence(r, kind)}
	return s
}

// SilencesFaulty draws a harmful release that meets such a silence too, or causes it.
func SilencesFaulty(r *rand.Rand, family string) Scenario {
	if family == faultSilentBoth || family == faultSilentOften {
		// what the release does to the service makes a part of all the requests hang
		s := quietService(r)
		e := Effect{Shared: true, FromLoad: []float64{1, 5, 25, 50}[r.IntN(4)], Silent: between(r, 0.25, 0.95),
			At: seconds(r.Float64() * 120), Buildup: seconds(between(r, 0, 60)), Recovery: seconds(between(r, 0, 30))}
		if family == faultSilentOften {
			e.Duration = seconds(between(r, 45, 180))
			e.Period = e.Duration + seconds(between(r, 30, 240))
		}
		s.Name, s.Harmful, s.Effects = family, true, []Effect{e}
		return s
	}
	s := Faulty(r, family)
	e := silence(r, SilencesHarmless[r.IntN(len(SilencesHarmless))])
	e.Duration = min(e.Duration, Duration(time.Minute))
	s.Effects = append(s.Effects, e)
	return s
}
