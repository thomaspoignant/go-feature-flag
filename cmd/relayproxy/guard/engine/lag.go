package engine

import (
	"math"
	"time"
)

// lag is how long after the visits the conversions really come, which can be more than Metric.Delay says. Once most of
// the users go from one variation to the other, the conversions of before count for the few who are left: they seem to
// convert many times more. It shows when nobody has the new variation anymore and it still gets conversions.
type lag struct {
	// mean is 0 until it is known.
	mean time.Duration
	// last is when the last visit with the new variation was seen, since it was withdrawn.
	last time.Duration
	// late are the conversions since then, and waited is the sum of their times in seconds. told is how many of them the
	// average came from.
	late, waited, told float64
	// measured is true once this withdrawal told the average: what comes much later is something else.
	measured bool
	// pending are the visits that can still convert, for each of pendingLags.
	pending []Counts
}

const (
	// lagConversions is how many late conversions tell the average.
	lagConversions = 20
	// leastWatched is how long they must be watched.
	leastWatched = 20 * time.Second
	// fades is how much sooner than the middle of the time watched they come on average, in standard errors: the ones of
	// a client that goes on for ever do not.
	fades = 3
	// watchedEnough is how many times the average the conversions are watched, then it does not change anymore.
	watchedEnough = 4
	// longestLag is the most that is believed.
	longestLag = 10 * time.Minute
)

// pendingLags are the lags for which the visits are remembered, in seconds: the real one is only known later.
var pendingLags = func() (out []float64) {
	for l := 1.0; l < longestLag.Seconds()*pendingRatio; l *= pendingRatio {
		out = append(out, l)
	}
	return out
}()

const pendingRatio = 1.5

func (l *lag) observe(ph phase, treatment Arm) {
	if ph.percentage > 0 || ph.sinceStep <= 0 {
		if l.late > 0 || l.measured {
			l.told /= 2 // the lag may change, the last time counts more
		}
		l.late, l.waited, l.last, l.measured = 0, 0, 0, false
		return
	}
	if treatment.Total > 0 { // it is still served somewhere
		l.late, l.waited, l.last = 0, 0, ph.sinceStep
		return
	}
	if l.measured || !(treatment.Bad > 0) || math.IsInf(treatment.Bad, 0) {
		return
	}
	since := (ph.sinceStep - l.last).Seconds()
	l.late += treatment.Bad
	l.waited += treatment.Bad * since
	average := l.waited / l.late
	if since < leastWatched.Seconds() || l.late < max(lagConversions, l.told) ||
		average > since*(0.5-fades/math.Sqrt(12*l.late)) {
		return
	}
	l.mean, l.told = untruncated(average, since), l.late
	l.measured = since >= watchedEnough*l.mean.Seconds()
}

// due replaces the visits of a tick by the ones, now or before, that the conversions of the tick come from. It changes
// nothing until the lag is known.
func (l *lag) due(s Sample, tick time.Duration) Sample {
	visits := Counts{ControlTotal: finite(s.Control.Total), TreatmentTotal: finite(s.Treatment.Total)}
	if l.pending == nil {
		l.pending = make([]Counts, len(pendingLags))
	}
	before, lag, mean := visits, 0.0, l.mean.Seconds()
	for i, longer := range pendingLags {
		all := l.pending[i].add(visits)
		over := all.scale(-math.Expm1(-tick.Seconds() / longer))
		l.pending[i] = all.add(over.scale(-1))
		if mean > lag && mean <= longer {
			part := (mean - lag) / (longer - lag)
			now := before.scale(1 - part).add(over.scale(part))
			s.Control.Total, s.Treatment.Total = now.ControlTotal, now.TreatmentTotal
		}
		before, lag = over, longer
	}
	return s
}

func finite(x float64) float64 {
	if math.IsNaN(x) || math.IsInf(x, 0) {
		return 0
	}
	return x
}

// untruncated is the average of an exponential time when the ones below a limit have this average.
func untruncated(average, limit float64) time.Duration {
	low, high := 0.0, longestLag.Seconds()
	for range 30 {
		mean := (low + high) / 2
		if mean-limit/math.Expm1(limit/mean) < average {
			low = mean
		} else {
			high = mean
		}
	}
	return time.Duration(low * float64(time.Second))
}
