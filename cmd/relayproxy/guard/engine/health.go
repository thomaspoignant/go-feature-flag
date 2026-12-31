package engine

import (
	"fmt"
	"math"
	"time"
)

// healthWindow is what "now" means when a service is compared with its own past.
const healthWindow = 10 * time.Second

// health compares the outcomes of both variations together with their recent past. Unlike the detectors it can be
// fooled by any incident, so it never undoes a release by itself: it starts a probe.
type health struct {
	window     []Counts // Total and Bad of both variations in the control fields
	next       int
	past       Counts
	decay      float64
	sickTicks  int
	adaptAfter int
}

const (
	healthMemory   = 5 * time.Minute
	healthEvidence = 9
)

func newHealth(tick time.Duration) *health {
	size := max(1, int(healthWindow/tick))
	return &health{window: make([]Counts, size), decay: math.Exp(-float64(tick) / float64(healthMemory)),
		adaptAfter: int(healthMemory / tick)}
}

func (h *health) observe(m *monitor, s Sample) {
	c := Counts{ControlTotal: s.Control.Total + s.Treatment.Total}
	switch m.metric.Kind {
	case KindErrors:
		c.ControlBad = s.Control.Bad + s.Treatment.Bad
	case KindLatency:
		if m.cuts == nil || m.cuts[1].control < 0 || len(s.Control.Buckets) == 0 || len(s.Treatment.Buckets) == 0 {
			return
		}
		b := m.cuts[1].control
		c.ControlBad = c.ControlTotal - s.Control.Buckets[b] - s.Treatment.Buckets[b]
	default:
		return
	}
	leaving := h.window[h.next]
	h.window[h.next] = c
	h.next = (h.next + 1) % len(h.window)
	if h.symptom(m) != "" {
		h.sickTicks++
		if h.sickTicks < h.adaptAfter {
			return
		}
		h.past = Counts{} // it lasts for so long that it is the new normal
	}
	h.sickTicks = 0
	h.past.ControlTotal = h.past.ControlTotal*h.decay + leaving.ControlTotal
	h.past.ControlBad = h.past.ControlBad*h.decay + leaving.ControlBad
}

// excess is how much the share of bad outcomes is above the past.
func (h *health) excess() float64 {
	now := h.now()
	return now.ControlRate() - (h.past.ControlBad+0.5)/(h.past.ControlTotal+1)
}

func (h *health) now() Counts {
	now := Counts{}
	for _, c := range h.window {
		now = now.add(c)
	}
	return now
}

// symptom describes the degradation, it is empty when the service is as healthy as before.
func (h *health) symptom(m *monitor) string {
	now := h.now()
	if h.past.ControlTotal < 100 || now.ControlTotal < 10 {
		return ""
	}
	before := (h.past.ControlBad + 0.5) / (h.past.ControlTotal + 1)
	rate := now.ControlRate()
	if rate < 2.5*before || rate-before < math.Max(0.03, 4*m.metric.MinChange) {
		return ""
	}
	// log-likelihood ratio of a Poisson count: is the excess more than noise?
	if now.ControlBad*math.Log(rate/before)-now.ControlTotal*(rate-before) < healthEvidence*m.plan.temper() {
		return ""
	}
	what := "failures"
	if m.metric.Kind == KindLatency {
		what = "slow requests"
	}
	return fmt.Sprintf("%.1f%% of %s instead of %.1f%% with both variations", 100*rate, what, 100*before)
}
