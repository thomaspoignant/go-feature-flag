package engine

import (
	"slices"
	"time"
)

// arrivals knows how often the telemetry comes. It can be much slower than the ticks: it changes at each scrape.
type arrivals struct{ gaps []time.Duration }

const (
	// recentArrivals is how many intervals are remembered.
	recentArrivals = 8
	// knownArrivals is how many of them are needed to know the usual one.
	knownArrivals = 2
)

func (a *arrivals) add(gap time.Duration) {
	a.gaps = append(a.gaps, gap)
	if len(a.gaps) > recentArrivals {
		a.gaps = slices.Delete(a.gaps, 0, 1)
	}
}

func (a *arrivals) known() bool { return len(a.gaps) >= knownArrivals }

// interval is the longest recent one but one: a single outage is not how the telemetry usually comes.
func (a *arrivals) interval() time.Duration {
	if len(a.gaps) == 0 {
		return 0
	}
	sorted := slices.Sorted(slices.Values(a.gaps))
	return sorted[max(len(sorted)-knownArrivals, 0)]
}

// delayed is how much of the past a sample can contain, besides the tick it comes with.
func (m *monitor) delayed() time.Duration {
	if every := m.arrivals.interval(); every > m.tick*3/2 {
		return every
	}
	return 0
}
