package engine

import (
	"fmt"
	"time"
)

// charge is a harm that nobody could prove or rule out yet, because the users who show it are too few or too unlike
// each other. Nobody else gets the new variation until the release is undone or the users show that it is not the
// cause: that the difference fades out is not enough. The new variation is withdrawn again and again meanwhile, at
// times that do not depend on what the users do, so each of them is a new comparison.
type charge struct {
	known    bool
	evidence Evidence
	column   int
}

const (
	// oftenTrials is how many trials follow each other closely for a charge. If they do not tell, the next ones are rarer.
	oftenTrials = 12
	// toldEnough is how many outcomes a trial has to compare for another one to follow soon. Otherwise the users do not
	// come back often enough, and more is learned from the new ones while the new variation is served.
	toldEnough = 5
)

// accuse keeps what a trial or a check left open.
func (r *Release) accuse(i int, e Evidence, column int) {
	if !r.charges[i].known {
		r.charges[i] = charge{known: true, evidence: e, column: column}
	}
}

// charged holds the release while a charge is open, and starts the next trial.
func (r *Release) charged(at time.Time, d *Decision) bool {
	for i, m := range r.monitors {
		c := r.charges[i]
		if !c.known {
			continue
		}
		wait := max(r.trialTime(m)+m.delayed(), r.plan.StepDuration)
		if r.trials[i] >= oftenTrials || (len(m.crossovers) > 0 && m.crossovers[0].compared < toldEnough) {
			wait = max(wait, r.plan.MaxStepDuration)
		}
		if r.inState >= wait && r.withdrawFor(at, d, &trial{monitor: i, evidence: c.evidence, column: c.column}) {
			return true
		}
		d.Waiting = fmt.Sprintf("held at %g%%: the new variation looked worse, and too few users can tell if it is the "+
			"cause. Waiting to compare them with and without it again (%d times so far). You can also decide, and finish "+
			"or undo the release by hand. %s", r.state.Percentage, r.trials[i], c.evidence.String())
		return true
	}
	return false
}
