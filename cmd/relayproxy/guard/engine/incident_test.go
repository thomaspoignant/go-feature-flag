package engine_test

import (
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard/engine"
)

// A shared resource saturates with the new variation, and takes its time to recover or never does completely. What it
// does to everybody has to undo the release, in a bounded number of trials.
func TestASharedResourceThatRecoversSlowly(t *testing.T) {
	tests := []struct {
		name              string
		buildup, recovery float64 // seconds
		lasting           float64 // the share that never fades
		step              time.Duration
	}{
		{"at once", 1, 1, 0, 30 * time.Second},
		{"slowly", 5, 60, 0, 30 * time.Second},
		{"fills slowly", 60, 30, 0, 30 * time.Second},
		{"very slowly", 20, 120, 0, 30 * time.Second},
		{"for minutes", 5, 300, 0, 2 * time.Minute},
		{"partly", 5, 20, 0.2, 30 * time.Second},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			level, highest, harmed := 0.0, 0.0, 0
			p := testPlan()
			p.StepDuration = tt.step
			d := newDriver(p, engine.State{}, healthyService())
			d.before = func(percentage float64) {
				toward, slowness := 1.0, tt.buildup
				if percentage < 25 {
					toward, slowness = highest*tt.lasting, tt.recovery
				}
				if toward < level || percentage >= 25 {
					level += (toward - level) * (1 - math.Exp(-1/slowness))
				}
				highest = max(highest, level)
				d.service.errors = [2]float64{0.01 + 0.4*level, 0.01 + 0.4*level}
				if percentage >= 25 {
					harmed++
				}
			}
			assert.True(t, d.until(final, time.Hour), d.last.Waiting)
			assert.Equal(t, engine.StatusRolledBack, d.release.State().Status, d.release.State().Reason)
			assert.Less(t, harmed, 300, "seconds")
			probes := 0
			for _, s := range d.states {
				assert.LessOrEqual(t, s.Percentage, 25.0, s.Reason)
				if s.Status == engine.StatusProbing {
					probes++
				}
			}
			assert.LessOrEqual(t, probes, 5)
		})
	}
}

// An incident that has nothing to do with the release comes back regularly, sometimes at the pace of the trials.
func TestAPeriodicIncidentIsNotTheRelease(t *testing.T) {
	undone, runs := 0, 0
	for period := 20; period <= 400; period += 20 {
		for _, share := range []float64{0.2, 0.4, 0.6} {
			for phase := range 4 {
				name := fmt.Sprintf("%ds %g +%d", period, share, phase)
				second := phase * period / 4
				d := newDriver(testPlan(), engine.State{}, healthyService())
				d.before = func(float64) {
					second++
					d.service.errors = [2]float64{0.01, 0.01}
					if float64(second%period) < share*float64(period) {
						d.service.errors = [2]float64{0.3, 0.3}
					}
				}
				d.until(final, time.Hour)
				runs++
				if d.release.State().Status == engine.StatusRolledBack {
					undone++
					t.Log(name, d.at.Sub(epoch), d.release.State().Reason)
				}
			}
		}
	}
	assert.LessOrEqual(t, undone, runs/100, "of %d", runs)
}

// A job that runs every few minutes does not stay in step with the trials until the release is undone, and the release
// goes on once the incident is known.
func TestAJobEveryFewMinutes(t *testing.T) {
	for _, tt := range []struct {
		name          string
		period, lasts []int // seconds
	}{
		{"every few minutes", []int{240, 300, 360, 420, 480}, []int{20, 48, 90}},
		{"rarely", []int{600, 900}, []int{48, 90}},
		{"half of the time", []int{120}, []int{50, 60}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			p := testPlan()
			p.StepDuration = 2 * time.Minute
			for _, period := range tt.period {
				for _, lasts := range tt.lasts {
					for phase := range 6 {
						second := phase * period / 6
						d := newDriver(p, engine.State{}, healthyService())
						d.service.rps = 60
						d.before = func(float64) {
							second++
							d.service.errors = [2]float64{0.01, 0.01}
							if second%period < lasts {
								d.service.errors = [2]float64{0.21, 0.21}
							}
						}
						name := fmt.Sprintf("%ds every %ds +%d", lasts, period, phase)
						assert.True(t, d.until(final, 3*time.Hour), name)
						assert.Equal(t, engine.StatusCompleted, d.release.State().Status, name)
					}
				}
			}
		})
	}
}
