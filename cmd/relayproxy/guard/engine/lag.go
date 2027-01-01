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
	// late are the conversions since the withdrawal, and waited is the sum of their times in seconds. told is the most
	// conversions that an average came from.
	late, waited, told float64
	// pending are the visits that can still convert.
	pending Counts
}

const (
	// lagConversions is how many late conversions tell the average.
	lagConversions = 20
	// longestLag is the most that is believed.
	longestLag = 10 * time.Minute
)

func (l *lag) observe(ph phase, treatment Arm) {
	if ph.percentage > 0 || ph.sinceStep <= 0 {
		l.late, l.waited = 0, 0
		return
	}
	if treatment.Total > 0 { // it is still served somewhere
		return
	}
	l.late += treatment.Bad
	l.waited += treatment.Bad * ph.sinceStep.Seconds()
	if treatment.Bad > 0 && l.late >= max(lagConversions, l.told) {
		l.mean, l.told = untruncated(l.waited/l.late, ph.sinceStep.Seconds()), l.late
	}
}

// due replaces the visits of a tick by the ones, now or before, that the conversions of the tick come from. It changes
// nothing until the lag is known. recent are the visits with a memory of delay.
func (l *lag) due(s Sample, recent Counts, delay, tick time.Duration) Sample {
	if l.mean <= 0 {
		return s
	}
	if l.pending == (Counts{}) {
		l.pending = recent.scale(float64(l.mean) / float64(delay))
	}
	l.pending = l.pending.add(counts(s))
	over := l.pending.scale(-math.Expm1(-float64(tick) / float64(l.mean)))
	l.pending = l.pending.add(over.scale(-1))
	s.Control.Total, s.Treatment.Total = over.ControlTotal, over.TreatmentTotal
	return s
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
