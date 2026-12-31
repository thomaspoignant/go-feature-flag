package engine

import (
	"fmt"
	"math"
	"slices"
	"time"
)

// Arm is what one variation did during a tick.
type Arm struct {
	// Total is the number of outcomes, Bad the ones that failed (errors) or converted (conversion).
	Total float64 `json:"total"`
	Bad   float64 `json:"bad"`
	// Buckets are the cumulative counts of the durations at or below each of the bounds of the sample.
	Buckets []float64 `json:"buckets,omitempty"`
}

// Sample is what a metric reports for a tick.
type Sample struct {
	Control   Arm       `json:"control"`
	Treatment Arm       `json:"treatment"`
	Bounds    []float64 `json:"bounds,omitempty"`
}

// Evidence explains a decision with the numbers it was made from.
type Evidence struct {
	Metric string `json:"metric"`
	Kind   Kind   `json:"kind"`
	// Detail says what is compared, like "requests slower than 0.25s".
	Detail string `json:"detail"`
	// Since is the most likely start of the harm.
	Since time.Time `json:"since"`
	// Counts are the outcomes since then.
	Counts Counts `json:"counts"`
	// OneIn is the inverse of the probability to see such evidence if the release was harmless.
	OneIn float64 `json:"oneIn"`

	log       float64 // evidence, budget included
	suspicion float64
	conclude  bool
}

func (e Evidence) String() string {
	return fmt.Sprintf("%s: %s %.2f%% (%.0f of %.0f) with the new variation, %.2f%% (%.0f of %.0f) with the old one",
		e.Metric, e.Detail,
		100*e.Counts.TreatmentRate(), e.Counts.TreatmentBad, e.Counts.TreatmentTotal,
		100*e.Counts.ControlRate(), e.Counts.ControlBad, e.Counts.ControlTotal)
}

// phase is the position of a tick in the release.
type phase struct {
	percentage float64
	sinceStep  time.Duration
	sinceStart time.Duration
}

type monitor struct {
	plan      Plan
	metric    MetricPlan
	detectors []*detector
	details   []string
	threshold float64

	// latency
	bounds  []float64
	history []float64
	cuts    []cut

	// conversion and traffic
	visits Counts
}

type cut struct{ control, treatment int }

var latencyQuantiles = []float64{0.5, 0.1, 0.01}

const (
	latencyMinHistory = 200
	// latencyOdds is tolerated when the buckets are too wide to express the tolerance in seconds.
	latencyOdds = 1.6
	trafficOdds = 2
	// trafficTemper discounts the requests, which are not independent: a user sends several of them.
	trafficTemper  = 5
	trafficMinimum = 20
	// exposureDecay forgets the exposures older than about 20 ticks.
	exposureDecay = 0.95
	// visitDecay forgets the visits older than about 100 ticks.
	visitDecay = 0.99
)

func newMonitor(plan Plan, m MetricPlan, ticks float64, nbMonitors int) *monitor {
	out := &monitor{plan: plan, metric: m}
	add := func(alternatives []float64, temper float64) {
		out.detectors = append(out.detectors, newDetector(alternatives, ticks, temper))
		out.details = append(out.details, "")
	}
	switch m.Kind {
	case KindErrors:
		add([]float64{3, 10, 50, 400}, plan.temper())
		out.details[0] = "failures"
	case KindLatency:
		for range latencyQuantiles {
			add([]float64{3, 10, 50}, plan.temper())
		}
	case KindConversion:
		add([]float64{1.5, 2.5, 10, 100}, clusterTemper)
		out.details[0] = "conversions"
	case kindTraffic:
		add([]float64{6, 30, 300}, trafficTemper)
		out.details[0] = "share of the traffic"
	}
	out.threshold = math.Log(float64(nbMonitors*len(out.detectors)) / plan.FalseRollback)
	return out
}

func (m *monitor) observe(at time.Time, s Sample, ph phase) {
	switch m.metric.Kind {
	case KindErrors:
		m.detectors[0].observe(at, counts(s), 1+m.metric.Tolerance)
	case KindLatency:
		m.observeLatency(at, s, ph)
	case KindConversion:
		m.observeConversion(at, s, ph)
	}
}

// observeTraffic notices a new variation that is served but does not report its outcomes: it crashed or it hangs.
func (m *monitor) observeTraffic(at time.Time, s Sample, e *Exposures, ph phase) {
	if ph.sinceStep < m.plan.Settle || ph.percentage <= 0 {
		m.visits = Counts{}
		return
	}
	c := Counts{ControlTotal: s.Control.Total + s.Treatment.Total, TreatmentTotal: s.Control.Total + s.Treatment.Total,
		ControlBad: s.Control.Total, TreatmentBad: s.Treatment.Total}
	past := m.visits
	if e != nil {
		// Served now, reported now or a bit later: compare with what was served since the step.
		m.visits = m.visits.add(Counts{ControlTotal: e.Control, TreatmentTotal: e.Treatment})
		m.visits.ControlTotal *= exposureDecay
		m.visits.TreatmentTotal *= exposureDecay
	} else {
		// Without exposures the only reference is what the new variation reported before.
		m.visits = m.visits.add(Counts{ControlTotal: s.Control.Total, TreatmentTotal: s.Treatment.Total})
	}
	if past.TreatmentTotal < trafficMinimum || past.ControlTotal < trafficMinimum {
		return
	}
	m.detectors[0].observeShare(at, c, share{harmful: s.Control.Total, harmless: s.Treatment.Total,
		expected: past.ControlTotal / (past.ControlTotal + past.TreatmentTotal)}, trafficOdds)
}

func counts(s Sample) Counts {
	return Counts{ControlTotal: s.Control.Total, ControlBad: s.Control.Bad,
		TreatmentTotal: s.Treatment.Total, TreatmentBad: s.Treatment.Bad}
}

func (m *monitor) observeConversion(at time.Time, s Sample, ph phase) {
	if ph.sinceStep < m.plan.Settle {
		m.visits = Counts{}
		return
	}
	m.visits.ControlTotal *= visitDecay
	m.visits.TreatmentTotal *= visitDecay
	m.visits = m.visits.add(counts(s))
	if ph.sinceStep < m.metric.Delay {
		return // the users who just got the new variation did not have the time to convert
	}
	total := m.visits.ControlTotal + m.visits.TreatmentTotal
	if m.visits.ControlTotal < trafficMinimum || m.visits.TreatmentTotal < trafficMinimum {
		return
	}
	m.detectors[0].observeShare(at, counts(s), share{
		harmful: s.Control.Bad, harmless: s.Treatment.Bad, expected: m.visits.ControlTotal / total},
		1/(1-math.Min(m.metric.Tolerance, 0.95)))
}

// observeLatency compares how many outcomes are slower than the median, the 90th and the 99th percentile of the
// old variation. The cuts are chosen from the past ticks only, which keeps the test valid.
func (m *monitor) observeLatency(at time.Time, s Sample, ph phase) {
	if !slices.Equal(m.bounds, s.Bounds) {
		m.bounds, m.history, m.cuts = slices.Clone(s.Bounds), make([]float64, len(s.Bounds)+1), nil
	}
	if len(s.Bounds) == 0 {
		return
	}
	if m.history[len(m.bounds)] >= latencyMinHistory && (m.cuts == nil || ph.sinceStep < m.plan.Settle) {
		m.chooseCuts()
	}
	if s.Control.Total > 0 && len(s.Control.Buckets) == len(m.bounds) {
		for i, b := range s.Control.Buckets {
			m.history[i] += b
		}
		m.history[len(m.bounds)] += s.Control.Total
	}
	if m.cuts == nil || ph.sinceStart < m.plan.WarmUp ||
		len(s.Control.Buckets) != len(m.bounds) || len(s.Treatment.Buckets) != len(m.bounds) {
		return
	}
	for i, c := range m.cuts {
		if c.control < 0 {
			continue
		}
		tolerated := 1.1
		if c.control == c.treatment {
			tolerated = latencyOdds
		}
		m.detectors[i].observe(at, Counts{
			ControlTotal: s.Control.Total, ControlBad: s.Control.Total - s.Control.Buckets[c.control],
			TreatmentTotal: s.Treatment.Total, TreatmentBad: s.Treatment.Total - s.Treatment.Buckets[c.treatment],
		}, tolerated)
	}
}

func (m *monitor) chooseCuts() {
	total := m.history[len(m.bounds)]
	m.cuts = make([]cut, len(latencyQuantiles))
	used := map[int]bool{}
	for i, q := range latencyQuantiles {
		best, distance := -1, math.Inf(1)
		for b := range m.bounds {
			slower := 1 - m.history[b]/total
			if slower <= 0 || slower >= 0.9 {
				continue
			}
			if d := math.Abs(math.Log(slower / q)); d < distance {
				best, distance = b, d
			}
		}
		if best < 0 || used[best] {
			m.cuts[i] = cut{-1, -1}
			continue
		}
		used[best] = true
		// when the buckets allow it, the new variation gets the tolerance in seconds
		treatment, wanted := best, m.bounds[best]*(1+m.metric.Tolerance)
		for b := best + 1; b < len(m.bounds) && m.bounds[b] <= wanted*1.25; b++ {
			treatment = b
			if m.bounds[b] >= wanted*0.999 {
				break
			}
		}
		if m.bounds[treatment] < wanted*0.95 {
			treatment = best
		}
		m.cuts[i] = cut{best, treatment}
		m.details[i] = fmt.Sprintf("requests slower than %.3gs", m.bounds[treatment])
	}
}

// evidence is the strongest evidence of harm of the metric.
func (m *monitor) evidence() Evidence {
	var best Evidence
	for i, d := range m.detectors {
		s := d.suspicion()
		e := Evidence{Metric: m.metric.Name, Kind: m.metric.Kind, Detail: m.details[i], Since: s.since, Counts: s.counts,
			log: d.evidence(), suspicion: s.log}
		e.OneIn = math.Exp(math.Min(e.log, 600)) / float64(len(m.detectors))
		if m.metric.Kind == KindConversion {
			e.conclude = e.log >= m.threshold
		} else {
			change := s.counts.TreatmentRate() - s.counts.ControlRate()
			e.conclude = e.log >= m.threshold && (m.metric.Kind == kindTraffic || change >= m.metric.MinChange)
		}
		if i == 0 || (e.conclude && !best.conclude) || (e.conclude == best.conclude && e.suspicion > best.suspicion) {
			best = e
		}
	}
	return best
}
