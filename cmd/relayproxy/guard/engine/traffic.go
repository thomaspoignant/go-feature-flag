package engine

import (
	"math"
	"time"
)

// traffic compares what each variation reports with what it was served. A variation that crashes or hangs has no
// failure to report: it is silent.
type traffic struct {
	// always is what was served, in the Total fields, and reported, in the Bad ones, since the beginning.
	always   Counts
	recent   Counts // same since the step, the last visits count more
	reported Counts // what was reported since the step
	block    Counts // served (or expected) and reported since the last test
	blockAt  time.Time
	missing  int    // how many blocks in a row found that the new variation is silent
	control  Counts // the same as the block, with a short memory: only the old variation counts
}

const (
	// silentBlock is how long the outcomes are grouped: they are reported a bit after the exposure.
	silentBlock = 5 * time.Second
	// silentBlocks is how many blocks in a row must miss outcomes: when the flag cannot be evaluated for a moment, the
	// default is served and the new variation seems to vanish.
	silentBlocks = 2
	// silentFloor is the share of the exposures that can have no outcome without being suspicious.
	silentFloor = 0.1
	// silentMemory is the weight of the past at each block to know how silent the old variation is, and silentPrior how
	// much of it counts in the last block: it may be too short to tell, or the first one of an incident.
	silentMemory, silentPrior = 0.7, 5
	// silentTemper discounts the exposures without outcome, several can come from the same user.
	silentTemper = 1.5
	// exposedOdds is tolerated when an exposure can have any number of outcomes, trafficOdds when the exposures are
	// unknown: then a busy client that leaves looks like a variation that does not report anymore.
	exposedOdds     = 1.25
	trafficOdds     = 2
	exposedTemper   = 3
	unexposedTemper = 5
	// trafficMinimum is how many visits of each variation are needed to know the share expected.
	trafficMinimum = 20
)

func (m *monitor) observeTraffic(at time.Time, s Sample, e *Exposures, ph phase) {
	t := &m.traffic
	if e != nil {
		t.always = t.always.add(served(s, *e))
	}
	if ph.sinceStep < m.plan.Settle || ph.percentage <= 0 {
		*t = traffic{always: t.always}
		return
	}
	if t.blockAt.IsZero() {
		t.blockAt = at
	}
	if e == nil {
		past := t.reported
		t.reported = past.add(Counts{ControlTotal: s.Control.Total, TreatmentTotal: s.Treatment.Total})
		if past.TreatmentTotal < trafficMinimum || past.ControlTotal < trafficMinimum {
			return
		}
		expected := past.ControlTotal / (past.ControlTotal + past.TreatmentTotal)
		t.block = t.block.add(split(s, expected))
		m.endBlock(at)
		m.observeSplit(at, s, expected, trafficOdds, unexposedTemper)
		return
	}
	t.recent = t.recent.scale(visitDecay).add(served(s, *e))
	t.block = t.block.add(served(s, *e))
	outcomes := (t.always.ControlBad + t.always.TreatmentBad) / (t.always.ControlTotal + t.always.TreatmentTotal)
	if direct := math.Abs(outcomes-1) <= silentFloor; !direct {
		t.block.ControlTotal += e.Control * (outcomes - 1)
		t.block.TreatmentTotal += e.Treatment * (outcomes - 1)
		m.endBlock(at)
		if t.recent.TreatmentTotal >= trafficMinimum && t.recent.ControlTotal >= trafficMinimum {
			served := t.recent.ControlTotal / (t.recent.ControlTotal + t.recent.TreatmentTotal)
			m.observeSplit(at, s, served, exposedOdds, exposedTemper)
		}
		return
	}
	if b, over := m.endBlock(at); over && t.always.ControlTotal >= trafficMinimum {
		// An exposure has one outcome: count the ones of the new variation that have none.
		// When the old variation is silent too, the telemetry or the whole service is the reason.
		m.detectors[0].observeShare(at, b, share{harmful: b.TreatmentBad, harmless: b.TreatmentTotal - b.TreatmentBad,
			expected: t.excused(b), temper: silentTemper}, 1)
	}
}

// excused is the most that can be missing with the old variation at the same time.
func (t *traffic) excused(b Counts) float64 {
	t.control = t.control.scale(silentMemory).add(b)
	past := Counts{ControlBad: t.control.ControlBad + silentFloor, ControlTotal: t.control.ControlTotal + 1}
	now := Counts{ControlBad: b.ControlBad + silentPrior*past.ControlRate(), ControlTotal: b.ControlTotal + silentPrior}
	most := silentFloor
	for _, c := range []Counts{past, now} {
		rate := c.ControlRate()
		if rate > silentFloor {
			rate += 2 * math.Sqrt(rate*(1-rate)/c.ControlTotal)
		}
		most = math.Max(most, rate)
	}
	return math.Min(most, 1-neverZero)
}

func served(s Sample, e Exposures) Counts {
	return Counts{ControlTotal: e.Control, ControlBad: s.Control.Total, TreatmentTotal: e.Treatment,
		TreatmentBad: s.Treatment.Total}
}

// split is what each variation should report, in the Total fields, and what it does, in the Bad ones.
func split(s Sample, control float64) Counts {
	total := s.Control.Total + s.Treatment.Total
	return served(s, Exposures{Control: total * control, Treatment: total * (1 - control)})
}

// silent replaces what is reported by what is missing.
func (c Counts) silent() Counts {
	c.ControlBad = math.Max(c.ControlTotal-c.ControlBad, 0)
	c.TreatmentBad = math.Max(c.TreatmentTotal-c.TreatmentBad, 0)
	return c
}

// endBlock returns what is missing in a block that is over, and checks if the new variation is still silent.
func (m *monitor) endBlock(at time.Time) (Counts, bool) {
	t := &m.traffic
	if at.Sub(t.blockAt) < silentBlock {
		return Counts{}, false
	}
	b := t.block.silent()
	t.block, t.blockAt = Counts{}, at
	switch {
	case b.TreatmentTotal < 1:
	case b.TreatmentRate() > math.Max(2*silentFloor, b.ControlRate()+silentFloor):
		t.missing++
	default:
		t.missing = 0
	}
	return b, true
}

// observeSplit compares how the outcomes are split between the variations with the split that is expected.
func (m *monitor) observeSplit(at time.Time, s Sample, control, tolerated, temper float64) {
	m.detectors[1].observeShare(at, split(s, control).silent(), share{harmful: s.Control.Total,
		harmless: s.Treatment.Total, expected: control, temper: temper}, tolerated)
}
