package engine

import (
	"fmt"
	"math"
	"strings"
	"time"
	"unicode"
)

// charge is a harm that nobody could prove or rule out yet, because the users who show it are too few or too unlike
// each other. Nobody else gets the new variation until the release is undone or the users show that it is not the
// cause: that the difference fades out is not enough. The new variation is withdrawn again and again meanwhile, at
// times that do not depend on what the users do, so each of them is a new comparison.
type charge struct {
	known    bool
	evidence Evidence
	column   int
	// unnamed is when the source stopped to know the users, zero while it does.
	unnamed time.Time
}

const (
	// oftenTrials is how many trials follow each other closely for a charge. If they do not tell, the next ones are rarer.
	oftenTrials = 12
	// toldEnough is how many outcomes a trial has to compare for another one to follow soon. Otherwise the users do not
	// come back often enough, and more is learned from the new ones while the new variation is served.
	toldEnough = 5
)

// doubtMark ends the reason of a state for each open charge: a controller that starts again, and the other ones, find
// it in the flag file. It is written and read with doubtOf only.
const doubtMark = " [in doubt: %s]"

// doubtOf is the mark of the charge of a metric, for one of its detectors.
func doubtOf(m MetricPlan, detector int) string {
	name := strings.Map(func(r rune) rune { // the flag file only has printable characters
		if !unicode.IsPrint(r) {
			return ' '
		}
		return r
	}, strings.ToValidUTF8(m.Name, "?"))
	if m.Kind == KindLatency {
		name = fmt.Sprintf("%s, slowest %g%%", name, 100*latencyQuantiles[detector])
	}
	return fmt.Sprintf(doubtMark, name)
}

// doubts are the marks of the charges that are open once the decision is written.
func (r *Release) doubts(next State) string {
	if next.Step != r.state.Step || (next.Status != StatusRamping && next.Status != StatusProbing) {
		return ""
	}
	out := ""
	for i, m := range r.monitors {
		detector, open := r.charges[i].evidence.detector, r.charges[i].known
		for _, t := range []*trial{r.trial, r.proposed.trial, r.proposed.accused} {
			if t == nil || t.monitor != i {
				continue
			}
			if !open && m.paired(t.evidence.detector) {
				detector, open = t.evidence.detector, true
			}
			if t == r.trial && r.proposed.acquitted {
				open = false
			}
		}
		if open {
			out += doubtOf(m.metric, detector)
		}
	}
	return out
}

// resume opens the charges that the reason of a state says. A person can write anything there: what is not exactly a
// mark is nothing.
func (r *Release) resume(s State) {
	if s.Status != StatusRamping && s.Status != StatusProbing {
		return
	}
	reason := s.Reason
	for found := true; found; {
		found = false
		for i, m := range r.monitors {
			detectors := 0
			switch m.metric.Kind {
			case KindConversion:
				detectors = 1
			case KindLatency:
				detectors = len(latencyQuantiles)
			default:
			}
			for detector := range detectors {
				if rest, ok := strings.CutSuffix(reason, doubtOf(m.metric, detector)); ok {
					reason, found = rest, true
					r.accuse(i, Evidence{Metric: m.metric.Name, Kind: m.metric.Kind, detector: detector}, -1)
				}
			}
		}
	}
}

// accuse keeps what a trial or a check left open.
func (r *Release) accuse(i int, e Evidence, column int) {
	if !r.charges[i].known {
		r.charges[i] = charge{known: true, evidence: e, column: column}
	}
}

// compare takes the outcomes of the step for the evidence of a charge. What was seen first stays the claim if the new
// variation does not look worse now.
func (r *Release) compare(i int) {
	c, column := &r.charges[i], r.monitors[i].column(r.charges[i].evidence.detector)
	sums := r.checks[i].sums()
	if column < 0 || column >= len(sums) || sums[column].TreatmentTotal == 0 {
		return
	}
	c.column, c.evidence.Since = column, r.checks[i].blocks[0].from
	if c.compared() && !r.checks[i].beyondTolerance(sums[column]) {
		return
	}
	c.evidence.Counts = sums[column]
	c.evidence.Detail = r.monitors[i].details[0]
	if c.evidence.Kind == KindLatency {
		c.evidence.Detail = fmt.Sprintf("requests slower than %gs", r.checks[i].bounds[column])
	}
}

// compared is true when the evidence of a charge has numbers: they are lost when a controller starts again.
func (c *charge) compared() bool { return c.evidence.Counts.TreatmentTotal > 0 }

func (c *charge) String() string {
	if !c.compared() {
		return c.evidence.Metric + " was in doubt before this controller started"
	}
	return c.evidence.String()
}

// charged holds the release while a charge is open, and starts the next trial.
func (r *Release) charged(at time.Time, d *Decision) bool {
	for i := range r.monitors {
		if r.charges[i].known {
			return r.hold(i, at, d)
		}
	}
	return false
}

func (r *Release) hold(i int, at time.Time, d *Decision) bool {
	c, m := &r.charges[i], r.monitors[i]
	wait := max(r.trialTime(m)+m.delayed(), r.plan.StepDuration)
	if r.trials[i] >= oftenTrials || (len(m.crossovers) > 0 && m.crossovers[0].compared < toldEnough) {
		wait = max(wait, r.plan.MaxStepDuration)
	}
	if !c.compared() && r.inState >= wait {
		r.compare(i)
	}
	waiting := fmt.Sprintf("Waiting to compare them with and without it again (%d times so far). You can also decide, "+
		"and finish or undo the release by hand.", r.trials[i])
	if m.paired(c.evidence.detector) {
		c.unnamed = time.Time{}
	} else {
		if c.unnamed.IsZero() {
			c.unnamed = at
		}
		waiting = "The telemetry does not say who enough of the users are, waiting for it. You can also decide, and " +
			"finish or undo the release by hand."
		if at.Sub(c.unnamed) <= r.plan.MaxStepDuration {
			wait = math.MaxInt64
		} else {
			// only the whole service can tell, with and without the new variation
			wait = max(wait, r.plan.MaxStepDuration)
			waiting = "The telemetry does not say who enough of the users are, so this cannot be decided here: a person " +
				"must finish or undo the release by hand."
			if r.inState >= wait {
				r.compare(i)
			}
		}
	}
	if c.compared() && r.inState >= wait && (c.unnamed.IsZero() || r.checks[i].beyondTolerance(c.evidence.Counts)) &&
		r.withdrawFor(at, d, &trial{monitor: i, evidence: c.evidence, column: c.column}) {
		return true
	}
	d.Waiting = fmt.Sprintf("held at %g%%: the new variation looked worse, and too few users can tell if it is the "+
		"cause. %s %s", r.state.Percentage, waiting, c)
	return true
}
