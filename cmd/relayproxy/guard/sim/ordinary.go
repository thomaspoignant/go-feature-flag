package sim

import (
	"container/heap"
	"math"
	"math/rand/v2"
	"slices"
	"time"
)

const (
	lagAtOnce = "at once"
	lagSoon   = "soon"
	// lagBatches are sales that a job reports, many together.
	lagBatches = "batches"
	// ownIncidents is a service that has short incidents again and again, whoever is served.
	ownIncidents = "own incidents"
)

// OrdinaryHarmless are the families of OrdinaryHealthy: when the purchases are reported is what differs the most.
var OrdinaryHarmless = []string{
	lagAtOnce, lagSoon, "late", "very late", "two times", "next day", "changing", lagBatches,
	ownIncidents,
}

// OrdinaryFaults are the families of harmful releases of OrdinaryFaulty.
var OrdinaryFaults = []string{
	faultErrors, faultCrash, faultSlow, faultConversion, "lost sales, late", faultSilent, faultLeak, faultLoad,
	faultShared,
}

// The ways the time between a visit and its conversion is spread around its average.
const (
	// ShapeExponential is the default: most of them come early.
	ShapeExponential = ""
	// ShapeLogNormal has a middle and a long tail, its sigma is ConversionSpread.
	ShapeLogNormal = "log-normal"
	// ShapeTwoTimes is a part that converts at once, and another one around the average.
	ShapeTwoTimes = "two times"
	// ShapeNextDay is like it, but the other ones come back hours later: their visit was before the release.
	ShapeNextDay = "next day"
)

// OrdinaryService draws an everyday service, where nothing goes wrong most of the time.
func OrdinaryService(r *rand.Rand, lag string) Service {
	rps := between(r, 8, 300)
	s := Service{
		RPS: math.Round(rps), Users: max(100, int(rps*between(r, 5, 60))), HeavyTail: 0.2 + r.Float64()*0.9,
		Churn: between(r, 0.001, 0.02), ErrorRate: between(r, 0.0005, 0.015), BrokenUsers: r.Float64() * 0.001,
		ConversionBefore: true,
		LatencyMS:        between(r, 20, 400), Spread: 0.3 + r.Float64()*0.5, Conversion: between(r, 0.01, 0.15),
		Buyers: r.Float64() * 0.9, UserSpeed: 0.1 + r.Float64()*0.2, Flaky: r.Float64() * 0.4,
	}
	if r.Float64() < 0.3 {
		s.Anonymous = between(r, 0.02, 0.4)
	}
	if r.Float64() < 0.3 {
		s.Sated = seconds(between(r, 30, 600))
	}
	s.ConversionShape = []string{ShapeExponential, ShapeLogNormal}[r.IntN(2)]
	s.ConversionSpread = 0.4 + r.Float64()
	switch lag {
	case lagAtOnce:
		s.ConversionShape = ShapeExponential
	case lagSoon:
		s.ConversionDelay = seconds(between(r, 2, 30))
	case "late":
		s.ConversionDelay = seconds(between(r, 30, 180))
	case "very late":
		s.ConversionDelay = seconds(between(r, 180, 1200))
	case "two times":
		s.ConversionShape, s.ConversionDelay = ShapeTwoTimes, seconds(between(r, 60, 900))
		s.ConversionLater = 0.2 + 0.7*r.Float64()
	case "next day":
		s.ConversionShape, s.ConversionDelay = ShapeNextDay, seconds(between(r, 5, 60))
		s.ConversionLater = 0.1 + 0.4*r.Float64()
	case lagBatches:
		s.ConversionDelay = seconds(float64(r.IntN(2)) * between(r, 2, 120))
		s.ConversionJob, s.ConversionJitter = seconds(between(r, 20, 900)), float64(r.IntN(2))*r.Float64()
		s.ConversionJobTime = seconds(float64(r.IntN(2)) * between(r, 1, 20))
		s.ConversionDirect = float64(r.IntN(2)) * between(r, 0.1, 0.9)
	case ownIncidents:
		s.ConversionDelay = seconds(float64(r.IntN(2)) * between(r, 2, 60))
	case "changing":
		s.ConversionDelay = seconds(between(r, 30, 600))
		s.ConversionSwing, s.ConversionPeriod = 0.3+0.6*r.Float64(), seconds(between(r, 300, 7200))
	}
	return s
}

func ordinary(r *rand.Rand, lag string) Scenario {
	s := Scenario{Service: OrdinaryService(r, lag), Swing: r.Float64() * 0.6, SwingPeriod: seconds(between(r, 600, 43200)),
		SwingStart: r.Float64(), Scrape: []Duration{0, seconds(5), seconds(10), seconds(15), seconds(30)}[r.IntN(5)]}
	if r.Float64() < 0.2 { // a campaign, or the end of one
		s.Effects = append(s.Effects, Effect{Both: true, At: seconds(r.Float64() * 600),
			Duration: seconds(between(r, 60, 1200)),
			Ramp:     seconds(between(r, 5, 120)), Traffic: between(r, 0.4, 3)})
	}
	if lag == ownIncidents {
		s.Effects = append(s.Effects, incidents(r)...)
	}
	return s
}

// incidents are short, and come back: by the clock, at any time, or several in a row.
func incidents(r *rand.Rand) []Effect {
	e := Effect{Both: true, Duration: seconds(between(r, 4, 60)),
		Recovery: seconds(float64(r.IntN(2)) * r.Float64() * 15)}
	kind := r.IntN(3)
	if kind != 0 {
		e.Errors = between(r, 0.05, 0.8)
	}
	if kind != 1 {
		e.Slower = between(r, 2, 10)
	}
	apart := between(r, 60, 600)
	if r.Float64() < 0.4 {
		e.At, e.Period, e.Jitter = seconds(r.Float64()*apart), seconds(apart), float64(r.IntN(2))*r.Float64()*0.5
		e.Duration = min(e.Duration, e.Period/2)
		return []Effect{e}
	}
	inARow := 1 + r.IntN(2)*r.IntN(5)
	var out []Effect
	for at := r.ExpFloat64() * apart; at < longestRelease.Seconds(); at += r.ExpFloat64() * apart * float64(inARow) {
		for range inARow {
			next := e
			next.At = seconds(at)
			next.Duration = seconds(time.Duration(e.Duration).Seconds() * between(r, 0.6, 1.4))
			out = append(out, next)
			at += time.Duration(next.Duration).Seconds() + between(r, 15, 90)
		}
	}
	return out
}

// OrdinaryHealthy draws a harmless release of a service whose conversions come like a family says.
func OrdinaryHealthy(r *rand.Rand, family string) Scenario {
	s := ordinary(r, family)
	s.Name = "healthy " + family
	if r.Float64() < 0.3 {
		s.Effects = append(s.Effects, Effect{Slower: 0.95 + r.Float64()*0.1})
	}
	return s
}

// OrdinaryFaulty draws a harmful release of a family for the same services.
func OrdinaryFaulty(r *rand.Rand, family string) Scenario {
	lag, like := OrdinaryHarmless[r.IntN(len(OrdinaryHarmless))], family
	switch family {
	case faultConversion:
		lag = []string{lagAtOnce, lagSoon}[r.IntN(2)]
	case "lost sales, late":
		lag, like = OrdinaryHarmless[2+r.IntN(len(OrdinaryHarmless)-2)], faultConversion
	}
	s, fault := ordinary(r, lag), Faulty(r, like)
	s.Name, s.Harmful, s.Effects = family, true, append(s.Effects, fault.Effects...)
	return s
}

// reportedAfter draws the time between a request and its conversion.
func (w *World) reportedAfter(at time.Duration) time.Duration {
	sv := w.scenario.Service
	mean := time.Duration(sv.ConversionDelay).Seconds()
	if sv.ConversionSwing > 0 && sv.ConversionPeriod > 0 {
		mean *= 1 + sv.ConversionSwing*math.Sin(2*math.Pi*at.Seconds()/time.Duration(sv.ConversionPeriod).Seconds())
	}
	logNormal := func(mean, sigma float64) float64 {
		return mean * math.Exp(w.rng.NormFloat64()*sigma-sigma*sigma/2)
	}
	var out float64
	switch sv.ConversionShape {
	case ShapeLogNormal:
		out = logNormal(mean, sv.ConversionSpread)
	case ShapeTwoTimes:
		out = w.rng.ExpFloat64() * 2
		if w.rng.Float64() < sv.ConversionLater {
			out = logNormal(mean, 0.3)
		}
	case ShapeNextDay:
		out = w.rng.ExpFloat64() * mean
		if w.rng.Float64() < sv.ConversionLater {
			out = logNormal(43200, 0.3)
		}
	default:
		out = w.rng.ExpFloat64() * mean
	}
	return time.Duration(out * float64(time.Second))
}

// reportedAt is when a conversion is reported: by the next run of the job, if there is one.
func (w *World) reportedAt(at time.Duration) time.Duration {
	every := time.Duration(w.scenario.Service.ConversionJob)
	if every == 0 || w.rng.Float64() < w.scenario.Service.ConversionDirect {
		return at
	}
	run := func(n int64) time.Duration {
		r := rand.New(rand.NewPCG(uint64(every), uint64(n))) //nolint:gosec // a simulation that can be repeated
		return time.Duration((float64(n) + w.scenario.Service.ConversionJitter*r.Float64()) * float64(every))
	}
	n := int64(at/every) - 1
	for run(n) < at {
		n++
	}
	return run(n) + time.Duration(w.rng.Float64()*float64(w.scenario.Service.ConversionJobTime))
}

// MostReportedAfter is the time in which 9 conversions out of 10 are reported: the delay that the plan should have.
func (sv Service) MostReportedAfter() time.Duration {
	const draws = 4000
	rng := rand.New(rand.NewPCG(1, 1)) //nolint:gosec // a simulation that can be repeated
	w := World{scenario: Scenario{Service: sv}, rng: rng}
	all := make([]time.Duration, draws)
	for i := range all {
		at := max(time.Duration(sv.ConversionPeriod), 10*time.Duration(sv.ConversionJob)) * time.Duration(i) / draws
		all[i] = w.reportedAt(at+w.reportedAfter(at)) - at
	}
	slices.Sort(all)
	return max(all[draws*9/10], 5*time.Second)
}

// before draws the conversions to come of the visits of before the release was watched.
func (w *World) before() {
	sv := w.scenario.Service
	perSecond := sv.RPS * sv.Conversion * (1 - sv.ErrorRate)
	add := func(after time.Duration) {
		u := w.pick()
		for range 10 {
			if u.buyer > 0 {
				break
			}
			u = w.pick()
		}
		heap.Push(&w.later, conversion{after, false, u.id, u.habits.anonymous})
	}
	if sv.ConversionShape == ShapeNextDay { // as many each second during the whole release
		for range poisson(w.rng, perSecond*sv.ConversionLater*longestRelease.Seconds()) {
			add(w.reportedAt(time.Duration(w.rng.Float64() * float64(longestRelease))))
		}
	}
	past := 8*time.Duration(sv.ConversionDelay) + 2*time.Duration(sv.ConversionJob)
	for range poisson(w.rng, perSecond*past.Seconds()) {
		ago := time.Duration(w.rng.Float64() * float64(past))
		if after := w.reportedAt(w.reportedAfter(-ago) - ago); after > 0 && after < longestRelease {
			add(after)
		}
	}
}

// longestRelease is how long the conversions of before are drawn for.
const longestRelease = 2 * time.Hour

// pending are the conversions to come, the next one first.
type pending []conversion

func (p *pending) Len() int           { return len(*p) }
func (p *pending) Less(i, j int) bool { return (*p)[i].at < (*p)[j].at }
func (p *pending) Swap(i, j int)      { (*p)[i], (*p)[j] = (*p)[j], (*p)[i] }
func (p *pending) Push(x any)         { *p = append(*p, x.(conversion)) } //nolint:forcetypeassert // see heap.Interface
func (p *pending) Pop() any {
	last := (*p)[len(*p)-1]
	*p = (*p)[:len(*p)-1]
	return last
}
