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
	slow(t)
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
	slow(t)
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

// shopPlan has short steps: the incidents of a service can come back before each of them ends.
func shopPlan() engine.Plan {
	p := testPlan()
	p.Steps, p.StepDuration, p.Baseline = []float64{5, 25, 50, 100}, 20*time.Second, 10*time.Second
	return p
}

// Some services have an incident every minute. Waiting for a quiet moment would hold all their releases for ever: what
// also happens without the new variation is not a reason to wait.
func TestRecurringIncidentsDoNotHoldTheRelease(t *testing.T) {
	for _, period := range []int{30, 45, 60, 75, 90, 150} {
		for _, lasts := range []int{8, period / 3} {
			done := 0
			for phase := range 6 {
				second := phase * period / 6
				d := newDriver(shopPlan(), engine.State{}, healthyService())
				d.before = func(float64) {
					second++
					d.service.errors = [2]float64{0.01, 0.01}
					if second%period < lasts {
						d.service.errors = [2]float64{0.3, 0.3}
					}
				}
				d.until(final, 15*time.Minute)
				if s := d.release.State(); assert.NotEqual(t, engine.StatusRolledBack, s.Status, s.Reason) &&
					s.Status == engine.StatusCompleted {
					done++
				}
			}
			assert.GreaterOrEqual(t, done, 5, "%ds every %ds", lasts, period)
		}
	}
}

// A long incident without the new variation does not hide one that starts with the next step and never stops.
func TestALongIncidentDoesNotHideTheNextOne(t *testing.T) {
	p := testPlan()
	p.StepDuration = 2 * time.Minute
	second, after := 0, 0
	d := newDriver(p, engine.State{}, healthyService())
	d.before = func(percentage float64) {
		second++
		d.service.errors = [2]float64{0.01, 0.01}
		// two incidents that have nothing to do with the release, then the harm
		if (second > 60 && second < 75) || (second > 120 && second < 130) || (second > 180 && second < 450) || percentage >= 25 {
			d.service.errors = [2]float64{0.3, 0.3}
			if percentage >= 50 {
				after++
			}
		}
	}
	d.until(final, time.Hour)
	assert.NotEqual(t, engine.StatusCompleted, d.release.State().Status, d.release.State().Reason)
	assert.Zero(t, after, "it does not climb")
}

// The incidents of the service do not excuse what the release adds to them.
func TestHarmOnTopOfRecurringIncidents(t *testing.T) {
	slow(t)
	tests := []struct {
		name       string
		background float64 // share of failures during the incidents of the service, 15 seconds each minute
		harm       func(second int, percentage float64) (shared, own float64)
	}{
		{"all the time", 0.3, func(_ int, percentage float64) (float64, float64) {
			return at25(percentage, 0.3), 0
		}},
		{"deeper", 0.06, func(second int, percentage float64) (float64, float64) {
			if second%60 >= 15 {
				return 0, 0
			}
			return at25(percentage, 0.5), 0
		}},
		{"only the new variation", 0.3, func(_ int, percentage float64) (float64, float64) {
			return 0, at25(percentage, 0.2)
		}},
		{"comes back, and nothing else does", 0, func(second int, percentage float64) (float64, float64) {
			if second%50 >= 15 {
				return 0, 0
			}
			return at25(percentage, 0.3), 0
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			undone := 0
			for phase := range 6 {
				second := phase * 10
				p := testPlan()
				p.Steps, p.StepDuration = []float64{5, 25, 50, 100}, 2*time.Minute
				d := newDriver(p, engine.State{}, healthyService())
				d.before = func(percentage float64) {
					second++
					shared, own := tt.harm(second, percentage)
					if second%60 < 15 {
						shared += tt.background
					}
					d.service.errors = [2]float64{0.01 + shared, 0.01 + shared + own}
				}
				d.until(final, time.Hour)
				assert.NotEqual(t, engine.StatusCompleted, d.release.State().Status, "+%ds", 10*phase)
				if d.release.State().Status == engine.StatusRolledBack {
					undone++
				}
			}
			assert.GreaterOrEqual(t, undone, 5)
		})
	}
}

func at25(percentage, harm float64) float64 {
	if percentage < 25 {
		return 0
	}
	return harm
}

// What hurts the whole service is served twice, for a few seconds: it started and stopped with the new variation. It is
// enough when a regular incident would have been seen before, or comes too late after the second time.
func TestSharedHarmIsServedTwice(t *testing.T) {
	for _, step := range []time.Duration{20 * time.Second, time.Minute, 2 * time.Minute} {
		for _, from := range []float64{5, 25, 50} {
			t.Run(fmt.Sprintf("%s, from %g%%", step, from), func(t *testing.T) {
				p := shopPlan()
				p.StepDuration = step
				d := newDriver(p, engine.State{}, healthyService())
				d.service.rps = 60
				harmed, last := 0, 0.0
				times := 0
				d.before = func(percentage float64) {
					d.service.errors = [2]float64{0.01, 0.01}
					if percentage >= from {
						harmed++
						d.service.errors = [2]float64{0.3, 0.3}
						if last < from {
							times++
						}
					}
					last = percentage
				}
				assert.True(t, d.until(final, time.Hour))
				assert.Equal(t, engine.StatusRolledBack, d.release.State().Status)
				assert.Equal(t, 2, times)
				assert.LessOrEqual(t, harmed, 25, "seconds")
			})
		}
	}
}

// An unrelated incident that happens to come back with the new variation does not when it is withdrawn: it also comes
// back without it.
func TestAnIncidentInStepWithTheRelease(t *testing.T) {
	for _, period := range []int{25, 30, 35, 40, 50, 60} {
		second := 0
		d := newDriver(shopPlan(), engine.State{}, healthyService())
		d.before = func(percentage float64) {
			if second++; d.release.State().Step == 0 {
				second = -5 // the first incident comes right after the second step
			}
			d.service.errors = [2]float64{0.01, 0.01}
			if second >= 0 && second%period < 8 {
				d.service.errors = [2]float64{0.3, 0.3}
			}
		}
		d.until(final, 15*time.Minute)
		assert.Equal(t, engine.StatusCompleted, d.release.State().Status, "%ds: %s", period, d.release.State().Reason)
	}
}

// A service that degrades little by little must not take each degradation for what is normal.
func TestAServiceThatDegradesSlowly(t *testing.T) {
	tests := []struct {
		name    string
		shared  func(level float64) float64
		drift   float64 // failures added by an hour, whatever is served
		undoing bool
	}{
		{"because of the release", func(level float64) float64 { return 0.3 * level }, 0, true},
		{"a bit, without it", func(float64) float64 { return 0 }, 0.02, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := testPlan()
			p.StepDuration = 2 * time.Minute
			level, second := 0.0, 0.0
			d := newDriver(p, engine.State{}, healthyService())
			d.before = func(percentage float64) {
				if second++; percentage > 0 {
					level += (1 - level) / 400
				} else {
					level *= 0.9
				}
				errors := 0.01 + tt.shared(level) + tt.drift*second/3600
				d.service.errors = [2]float64{errors, errors}
			}
			assert.True(t, d.until(final, 2*time.Hour), d.last.Waiting)
			assert.Equal(t, tt.undoing, d.release.State().Status == engine.StatusRolledBack, d.release.State().Reason)
		})
	}
}

// The harm of a release can come and go like an incident does. An outage before the release, or other incidents, do not
// excuse it.
func TestHarmInSpells(t *testing.T) {
	slow(t)
	during := func(second, from, lasts int, errors float64) float64 {
		if second >= from && second < from+lasts {
			return errors
		}
		return 0
	}
	tests := []struct {
		name string
		// what happens without the release, and what it adds from 25% on
		service, harm func(second int) float64
	}{
		{"after an outage", func(second int) float64 {
			return during(second, 60, 180, 0.5)
		}, func(second int) float64 {
			return during(second%200, 0, 90, 0.4)
		}},
		{"after a long outage and a deep one", func(second int) float64 {
			return during(second, 30, 250, 0.06) + during(second, 400, 15, 0.6)
		}, func(second int) float64 {
			return during(second%200, 0, 90, 0.4)
		}},
		{"more often than the service does", func(second int) float64 {
			return during(second%300, 200, 20, 0.4)
		}, func(second int) float64 {
			return during(second%60, 0, 20, 0.4)
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			undone := 0
			for phase := range 6 {
				p := testPlan()
				p.StepDuration, p.Baseline = 2*time.Minute, 8*time.Minute
				d := newDriver(p, engine.State{}, healthyService())
				second := 0
				d.before = func(percentage float64) {
					second++
					shared := tt.service(second)
					if percentage >= 25 {
						shared = math.Max(shared, tt.harm(second+phase*30))
					}
					d.service.errors = [2]float64{0.01 + shared, 0.01 + shared}
				}
				d.until(final, 90*time.Minute)
				assert.NotEqual(t, engine.StatusCompleted, d.release.State().Status, "+%ds", 30*phase)
				if d.release.State().Status == engine.StatusRolledBack {
					undone++
				}
			}
			assert.GreaterOrEqual(t, undone, 4)
		})
	}
}

// A probe says nothing as long as some relays still serve the new variation.
func TestTheWithdrawalIsLate(t *testing.T) {
	for _, tt := range []struct {
		name  string
		late  int // seconds
		ends  engine.Status
		waits string
	}{
		{"at once", 1, engine.StatusRolledBack, ""},
		{"minutes", 300, engine.StatusRolledBack, "some users still get it"},
		{"never", 1e6, engine.StatusProbing, "some users still get it"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := healthyService()
			r := engine.NewRelease(testPlan(), engine.State{}, time.Second)
			served, pending, waited := 0.0, 0, ""
			for second := range 3600 {
				wanted := r.State().Percentage
				if pending++; wanted >= served || pending >= tt.late {
					served, pending = wanted, 0
				}
				s.errors = [2]float64{0.01 + at25(served, 0.3), 0.01 + at25(served, 0.3)}
				d := r.Tick(s.observe(epoch.Add(time.Duration(second)*time.Second), served))
				if d.Change {
					r.Commit(d.Next)
				}
				if r.State().Status == engine.StatusProbing && served > 0 && pending > 30 {
					waited = d.Waiting
				}
			}
			assert.Equal(t, tt.ends, r.State().Status, r.State().Reason)
			assert.Contains(t, waited, tt.waits)
		})
	}
}
