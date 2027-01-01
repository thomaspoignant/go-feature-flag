package engine

import (
	"math"
	"time"
)

// background is what the incidents of a service look like when nobody gets the new variation. Some services have one
// every minute: waiting for a quiet moment would hold every release for ever. An incident that is like them does not
// hold the release. One that lasts longer or hurts more does.
type background struct {
	seen    int // how many started and ended without the new variation
	longest time.Duration
	deepest float64

	now     *episode // the current incident
	healthy time.Duration
	gap     time.Duration // the longest time between two incidents
	// repeated is how many incidents there were, whatever was served.
	repeated int
	// worse is how many of them were worse than those of the service without the new variation.
	worse int
}

// episode is an incident, whoever causes it.
type episode struct {
	start, last time.Time // the first and the last time that it was seen
	peak        float64
	idle        bool // it started without the new variation
}

const (
	// usually is how much longer, or deeper, than the largest known incident the next one can be.
	usually = 1.5
	// episodeOver is how long the service is healthy before the next incident is another one.
	episodeOver = 5 * time.Second
)

// observe follows the incidents of a metric. idle is true when nobody has had the new variation for long enough.
func (b *background) observe(at time.Time, tick time.Duration, h *health, served, idle bool) {
	if !h.measurable() {
		return
	}
	sick := h.symptom() != ""
	switch e := b.now; {
	case sick && e == nil:
		b.now = &episode{start: at, last: at, peak: h.excess(), idle: idle}
		b.gap, b.healthy = max(b.gap, b.healthy), 0
		b.repeated++
	case sick:
		e.last, e.peak = at, math.Max(e.peak, h.excess())
		e.idle = e.idle && !served
	case e == nil:
		b.healthy += tick
	case at.Sub(e.last) >= episodeOver:
		b.healthy = at.Sub(e.last)
		if e.idle {
			b.seen++
			b.longest, b.deepest = max(b.longest, e.last.Sub(e.start)), math.Max(b.deepest, e.peak)
			b.worse = 0
		} else if b.seen > 0 && !b.usual() {
			b.worse++
		}
		b.now = nil
	}
}

// usual is true when the current incident is like those that the service has without the new variation.
func (b *background) usual() bool {
	return b.now != nil && b.like(b.now.peak, b.now.last.Sub(b.now.start))
}

// like is true when an incident is not worse than those that the service has without the new variation.
func (b *background) like(excess float64, lasted time.Duration) bool {
	return b.seen > 0 && excess <= usually*b.deepest && lasted <= time.Duration(usually*float64(b.longest))+healthWindow
}

// followBackground records the incidents of the service, with and without the new variation.
func (r *Release) followBackground(at time.Time) {
	for i, h := range r.health {
		served := r.state.Percentage > 0
		in := r.incident
		idle := !served && (r.state.Status == StatusWatching ||
			r.inState > r.plan.Settle+healthWindow+r.monitors[i].delayed() ||
			(in != nil && in.metric == i && !in.cured.IsZero()))
		r.backgrounds[i].observe(at, r.tick, h, served, idle)
	}
	if served := r.state.Percentage > 0; !served || r.inState <= r.plan.Settle+healthWindow {
		r.well = false
	} else if r.usualIncident() == "" {
		r.well = true
	}
}

// symptom is empty when the service is healthy, or when its incident is a usual one.
func (r *Release) symptom(metric int) string {
	if r.backgrounds[metric].usual() {
		return ""
	}
	return r.health[metric].symptom()
}

// usualIncident describes an incident that the service also has without the new variation.
func (r *Release) usualIncident() string {
	for i, h := range r.health {
		if r.backgrounds[i].usual() {
			if s := h.symptom(); s != "" {
				return s
			}
		}
	}
	return ""
}
