package engine

import (
	"fmt"
	"math"
	"slices"
	"time"
)

const (
	// healthWindow is what "now" means when a service is compared with its own past.
	healthWindow = 10 * time.Second
	healthMemory = 5 * time.Minute
	// healthEvidence is the log-likelihood ratio needed to say that the service degraded.
	healthEvidence = 9
	// An incident is over when less than curedShare of it remains, and when luck does not explain it: curedEvidence
	// is a log-likelihood ratio.
	curedShare    = 0.25
	curedEvidence = 4
	// healthMinPast and healthMinNow are how many outcomes are needed to know the past and the present.
	healthMinPast = 200
	healthMinNow  = 10
	// slowShare is the share of slow requests that the health watches in the latency.
	slowShare = 0.1
	// drift is how many times larger the share of bad outcomes can become and still be normal.
	drift = 1.5
)

// moment is a sample of both variations together, in the control fields.
type moment struct {
	at     time.Time
	counts Counts
	// reports is what was served, in the total, and what was reported, for the traffic only.
	reports Counts
	seconds float64
}

// health compares the outcomes of both variations together with their recent past. Unlike the detectors it can be
// fooled by any incident, so it never undoes a release by itself: it starts a probe.
type health struct {
	kind      Kind
	temper    float64
	minChange float64

	// waiting is what was served and reported since the last moment, and reports the same while the service was healthy:
	// how many outcomes an evaluation has is different for each service.
	waiting, reports Counts
	// seconds is how long it took, and reported when the last moment was.
	seconds  float64
	reported time.Time

	window []moment // the last seconds, the oldest first
	past   Counts
	pastAt time.Time
	// origin is the past before the new variation was served. What is normal may drift away from it, but not far: a
	// service that degrades slowly would take each degradation for the next normal.
	origin    Counts
	served    bool
	sickSince time.Time
	// sick is the last time that the service was degraded: what is left of it does not become normal.
	sick time.Time
	// suspected is true while the release may have degraded the service: what it does now is not normal.
	suspected bool

	// What is slow is decided once, or the past and the present would not measure the same thing.
	bounds  []float64
	learned []float64
	slow    int
}

func newHealth(p Plan, m MetricPlan) *health {
	h := &health{kind: m.Kind, temper: healthTemper, minChange: m.MinChange, slow: -1}
	switch {
	case m.Kind == kindTraffic:
		h.minChange = silentFloor / 4 // see degraded
	case p.PerUser:
		h.temper = 1
	}
	return h
}

func (h *health) observe(at time.Time, s Sample) {
	c := Counts{ControlTotal: s.Control.Total + s.Treatment.Total, ControlBad: s.Control.Bad + s.Treatment.Bad}
	switch h.kind {
	case KindErrors:
		if s.Users != nil {
			// The arms count a user who fails once in a while: a minority that always fails would hide.
			c, h.temper = Counts{}, healthTemper
			for _, o := range s.Users {
				c.ControlTotal, c.ControlBad = c.ControlTotal+o.Total, c.ControlBad+o.Bad
			}
		}
	case KindLatency:
		slow, ok := h.slower(s)
		if !ok {
			return
		}
		c.ControlBad = slow
	default:
		return
	}
	h.add(moment{at: at, counts: c})
}

// observeReports follows the share of the outcomes that are missing. What was served and what was reported may not be
// scraped together, so they are compared when something is reported.
func (h *health) observeReports(at time.Time, served, reported float64) {
	h.waiting = h.waiting.add(Counts{ControlTotal: served, ControlBad: reported})
	if h.waiting.ControlTotal == 0 || h.waiting.ControlBad == 0 {
		return
	}
	m := moment{at: at, reports: h.waiting}
	if !h.reported.IsZero() {
		m.seconds = at.Sub(h.reported).Seconds()
	}
	h.waiting, h.reported = Counts{}, at
	if ratio := h.reports.ControlRate(); h.reports.ControlTotal >= healthMinPast && h.seconds > 0 {
		expected := m.reports.ControlTotal * ratio
		if math.Abs(ratio-1) > silentFloor {
			// The clients keep the value of the flag for a while, and ask for it again when it changes: more evaluations
			// are no proof that outcomes are missing, there must be fewer outcomes than before too.
			expected = math.Min(expected, h.reports.ControlBad/h.seconds*m.seconds)
		}
		m.counts = Counts{ControlTotal: expected, ControlBad: math.Max(expected-m.reports.ControlBad, 0)}
	}
	h.add(m)
}

func (h *health) add(m moment) {
	at := m.at
	h.window = append(h.window, m)
	leaving := 0
	for leaving < len(h.window)-1 && at.Sub(h.window[leaving].at) >= healthWindow {
		leaving++
	}
	if h.symptom() == "" {
		h.sickSince = time.Time{}
	} else {
		h.sick = at
		if h.sickSince.IsZero() {
			h.sickSince = at
		}
	}
	if !h.suspected && !h.sickSince.IsZero() && at.Sub(h.sickSince) >= healthMemory {
		// it lasts for so long that it is the new normal
		h.past, h.origin, h.sickSince, h.sick = Counts{}, Counts{}, time.Time{}, time.Time{}
	}
	for _, m := range h.window[:leaving] {
		if h.sickSince.IsZero() && !h.suspected && m.at.After(h.sick) {
			h.remember(m)
		}
	}
	h.window = h.window[leaving:]
}

func (h *health) remember(m moment) {
	decay := math.Exp(-m.at.Sub(h.pastAt).Seconds() / healthMemory.Seconds())
	h.pastAt = m.at
	if !h.served || h.origin.ControlTotal < healthMinPast {
		h.origin = h.origin.add(m.counts)
	}
	h.reports = h.reports.scale(decay).add(m.reports)
	h.seconds = h.seconds*decay + m.seconds
	h.past = Counts{ControlTotal: h.past.ControlTotal*decay + m.counts.ControlTotal,
		ControlBad: h.past.ControlBad*decay + m.counts.ControlBad}
}

// slower counts the slow requests, once it knows what is slow for this service.
func (h *health) slower(s Sample) (float64, bool) {
	total := s.Control.Total + s.Treatment.Total
	if total == 0 {
		return 0, h.slow >= 0 // an empty sample may come without its bounds
	}
	if !slices.Equal(h.bounds, s.Bounds) {
		h.bounds, h.learned, h.slow = slices.Clone(s.Bounds), make([]float64, len(s.Bounds)+1), -1
		h.window, h.past, h.origin, h.sickSince = nil, Counts{}, Counts{}, time.Time{}
	}
	var both []float64
	for _, arm := range []Arm{s.Control, s.Treatment} {
		if arm.Total == 0 {
			continue
		}
		if len(arm.Buckets) != len(h.bounds) {
			return 0, false
		}
		if both == nil {
			both = make([]float64, len(h.bounds))
		}
		for i, b := range arm.Buckets {
			both[i] += b
		}
	}
	if h.slow < 0 {
		for i, b := range both {
			h.learned[i] += b
		}
		h.learned[len(h.bounds)] += total
		if h.learned[len(h.bounds)] < latencyMinHistory {
			return 0, false
		}
		h.slow = closestBound(h.learned, slowShare)
		return 0, false
	}
	return total - both[h.slow], true
}

// accept makes what happens now the new normal.
func (h *health) accept() {
	now := h.now()
	more := math.Max(1, healthMinPast/math.Max(now.ControlTotal, 1))
	h.past, h.sickSince = Counts{ControlTotal: now.ControlTotal * more, ControlBad: now.ControlBad * more}, time.Time{}
	h.origin = h.past
}

// excess is how much the share of bad outcomes is above the past.
func (h *health) excess() float64 { return h.now().ControlRate() - h.before() }

func (h *health) before() float64 {
	rate := func(c Counts) float64 { return (c.ControlBad + 0.5) / (c.ControlTotal + 1) }
	if h.origin.ControlTotal < healthMinPast {
		return rate(h.past)
	}
	return math.Min(rate(h.past), drift*rate(h.origin))
}

func (h *health) now() Counts {
	now := Counts{}
	for _, m := range h.window {
		now = now.add(m.counts)
	}
	return now
}

// blur is how long an incident of this size can last before it is noticed: a large one is, almost at once. It is how
// well its start and its end are known.
func (h *health) blur(excess float64) time.Duration {
	before, total := h.before(), h.now().ControlTotal
	for d := time.Second; d < healthWindow; d += time.Second {
		more := excess * float64(d) / float64(healthWindow)
		if h.degraded(before, Counts{ControlTotal: total, ControlBad: total * (before + more)}) {
			return d
		}
	}
	return healthWindow
}

// cured is true when an incident, that added excess to the share of bad outcomes, is over.
func (h *health) cured(excess float64) bool {
	if !h.measurable() || excess <= 0 {
		return false
	}
	now := h.now()
	sick := now.ControlTotal * (h.before() + excess)
	evidence := sick - now.ControlBad
	if now.ControlBad > 0 {
		evidence += now.ControlBad * math.Log(now.ControlBad/sick)
	}
	return h.excess() < curedShare*excess && evidence >= curedEvidence*h.temper
}

// covers is true when "now" only contains what happened after a time.
func (h *health) covers(after time.Time) bool {
	return len(h.window) > 0 && !h.window[0].at.Before(after)
}

// measurable is false when there is too little traffic to say anything.
func (h *health) measurable() bool {
	return h.past.ControlTotal >= healthMinPast && h.now().ControlTotal >= healthMinNow
}

// symptom describes the degradation, it is empty when the service is as healthy as before.
func (h *health) symptom() string {
	if !h.measurable() {
		return ""
	}
	now, before := h.now(), h.before()
	if !h.degraded(before, now) {
		return ""
	}
	return h.describe(now.ControlRate())
}

func (h *health) describe(rate float64) string {
	what := "failures"
	switch h.kind {
	case KindLatency:
		what = "slow requests"
	case kindTraffic:
		what = "missing outcomes"
	default:
	}
	return fmt.Sprintf("%.1f%% of %s instead of %.1f%% with both variations", 100*rate, what, 100*h.before())
}

func (h *health) degraded(before float64, now Counts) bool {
	rate := now.ControlRate()
	if rate < 2.5*before || rate-before < math.Max(0.03, 4*h.minChange) {
		return false
	}
	// log-likelihood ratio of a Poisson count: is the excess more than noise?
	return now.ControlBad*math.Log(rate/before)-now.ControlTotal*(rate-before) >= healthEvidence*h.temper
}

// bad is true when the last tick was closer to an incident than to the past.
func (h *health) bad(excess float64) bool {
	last := h.window[len(h.window)-1].counts
	return last.ControlRate()-h.before() > excess/2
}
