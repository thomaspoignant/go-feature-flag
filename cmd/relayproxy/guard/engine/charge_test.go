package engine

import (
	"fmt"
	"math"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// chargedRelease is at 25%, and its conversions come from known users.
func chargedRelease() *Release {
	p := Plan{Steps: []float64{5, 25, 50}, PerUser: true,
		Metrics: []MetricPlan{{Name: "conversion", Kind: KindConversion, Delay: time.Second}}}
	r := NewRelease(p, State{Status: StatusRamping, Step: 1, Percentage: 25}, time.Second)
	r.monitors[0].luck.known = true
	r.inState, r.samples = r.plan.MaxStepDuration, 1000
	return r
}

// A trial that does not tell leaves the charge open, and nobody else gets the new variation even if nothing looks wrong
// anymore.
func TestAnOpenChargeHolds(t *testing.T) {
	tests := []struct {
		name     string
		state    Status
		proposed proposal
		held     bool
	}{
		{"the trial does not tell", StatusRamping, proposal{}, true},
		{"it acquits", StatusRamping, proposal{acquitted: true}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := chargedRelease()
			probing := r.state
			probing.Status, probing.Percentage, probing.Resume = StatusProbing, 0, 25
			r.proposed.trial = &trial{evidence: Evidence{Metric: "conversion", Counts: Counts{100, 10, 100, 0}}}
			r.Commit(probing)
			ramping := r.state
			ramping.Status, ramping.Percentage, ramping.Resume = tt.state, 25, 0
			r.proposed = tt.proposed
			r.Commit(ramping)

			at := epoch.Add(time.Hour)
			r.inState, r.samples = r.plan.StepDuration, 1000
			r.monitors[0].power = math.Inf(1)
			r.monitors[0].crossovers = []crossover{{compared: 1}}
			d := Decision{Next: r.state, Evidence: []Evidence{{}}}
			r.ramp(at, &d)
			assert.Equal(t, tt.held, !d.Change, d.Next.Reason)
			if !tt.held {
				return
			}
			for _, text := range []string{"held at 25%", "too few users", "by hand", "0 of 100"} {
				assert.Contains(t, d.Waiting, text)
			}
			// The last trial compared nobody: it waits longer for the next one.
			r.inState = r.plan.MaxStepDuration
			r.ramp(at, &d)
			assert.Equal(t, StatusProbing, d.Next.Status)
		})
	}
}

// The ledger cannot tell anything about users who are compared with themselves: it does not prevent their trial.
func TestATrialOfTheUsersNeedsNoLedger(t *testing.T) {
	for _, tt := range []struct {
		name  string
		known bool
	}{{"the users are known", true}, {"nobody knows them", false}} {
		t.Run(tt.name, func(t *testing.T) {
			r := chargedRelease()
			r.monitors[0].luck.known = tt.known
			d := Decision{Next: r.state}
			assert.Equal(t, tt.known, r.try(epoch, &d, &trial{evidence: Evidence{Counts: Counts{100, 10, 100, 0}}}))
		})
	}
}

// The moment when the new variation is withdrawn is chosen by the engine: a single user who changes each time is enough.
func TestTheSameUserAgainAndAgain(t *testing.T) {
	tests := []struct {
		name          string
		with, without []float64 // conversions for 100 visits, each time
		proven        bool
		acquitted     bool
	}{
		{"it loses everything", []float64{0, 0, 0, 0}, []float64{30, 28, 31, 30}, true, false},
		{"once", []float64{0, 30, 29, 31}, []float64{30, 30, 30, 30}, false, true},
		{"not enough times", []float64{0, 0}, []float64{30, 30}, false, false},
		{"by chance", []float64{0, 10, 50, 20}, []float64{30, 40, 20, 30}, false, false},
		{"it changes nothing", []float64{30, 31, 29, 30}, []float64{30, 30, 30, 31}, false, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := newMonitor(Plan{}.WithDefaults(), MetricPlan{Kind: KindConversion}, time.Second, 1)
			x := crossover{}
			for i := range tt.with {
				x.observe(25, []Outcome{{User: 1, Treatment: true, Total: 100, Bad: tt.with[i]}, {User: 2, Total: 100, Bad: 30}}, bad)
				x.observe(0, []Outcome{{User: 1, Total: 100, Bad: tt.without[i]}, {User: 2, Total: 100, Bad: 30}}, bad)
			}
			m.crossovers = []crossover{x}
			support, acquitted := m.crossed(0, true)
			assert.Equal(t, tt.proven, support >= crossedProof, "%g", support)
			assert.Equal(t, tt.acquitted, acquitted)
		})
	}
}

// Nothing was compared: this is not a reason to acquit.
func TestAnEmptyCrossoverDoesNotAcquit(t *testing.T) {
	m := newMonitor(Plan{}.WithDefaults(), MetricPlan{Kind: KindLatency}, time.Second, 1)
	for _, crossovers := range [][]crossover{nil, {{}, {}}} {
		m.crossovers = crossovers
		for _, over := range []bool{false, true} {
			support, acquitted := m.crossed(0, over)
			assert.Zero(t, support)
			assert.False(t, acquitted)
		}
	}
}

// Above maxUsers, nobody knows who the others are, but their failures still count.
func TestVictimsAreTooMany(t *testing.T) {
	v := victims{}
	users := make([]Outcome, maxUsers)
	for i := range users {
		users[i] = Outcome{User: uint64(i + 1), Total: 1}
	}
	v.observe(users, true)
	v.observe([]Outcome{{User: maxUsers + 1, Treatment: true, Total: 1, Bad: 1}}, true)
	assert.Len(t, v.known, maxUsers)
	assert.Equal(t, 1.0, v.strangers.TreatmentBad)
	assert.False(t, v.few())
}

// A large incident is noticed at once, which says when it started.
func TestHowWellAnIncidentIsDated(t *testing.T) {
	h := newHealth(Plan{}.WithDefaults(), MetricPlan{Kind: KindErrors})
	for i := range 60 {
		h.observe(epoch.Add(time.Duration(i)*time.Second), Sample{Control: Arm{Total: 100, Bad: 1}})
	}
	require.True(t, h.measurable())
	assert.Equal(t, time.Second, h.blur(0.9))
	assert.Equal(t, healthWindow, h.blur(0.03))
	assert.Greater(t, h.blur(0.1), h.blur(0.3))
}

// doubtful is a release with a latency that has an odd name, and a conversion.
func doubtful(state State) *Release {
	return NewRelease(Plan{Steps: []float64{5, 25, 50}, PerUser: true, Metrics: []MetricPlan{
		{Name: "errors", Kind: KindErrors},
		{Name: "latency\tof [in doubt: the\u00a0cart]", Kind: KindLatency},
		{Name: "conversion", Kind: KindConversion},
		{Name: "rebuy conversion", Kind: KindConversion},
	}}, state, time.Second)
}

// A controller that starts again, or another one, finds the open charges in the reason of the state.
func TestAChargeSurvivesARestart(t *testing.T) {
	ramping := State{Status: StatusRamping, Step: 1, Percentage: 25}
	for i, detectors := range []int{0, 3, 1, 1} {
		for detector := range detectors {
			for _, status := range []Status{StatusRamping, StatusProbing} {
				t.Run(fmt.Sprintf("%d %d %s", i, detector, status), func(t *testing.T) {
					r := doubtful(ramping)
					r.accuse(i, Evidence{detector: detector}, 0)
					r.accuse(2, Evidence{}, 0)
					d := Decision{}
					r.change(&d, epoch, status, 1, "a reason")
					// as the flag file gives it back
					d.Next.Reason = strings.TrimSpace(strings.Map(func(r rune) rune {
						if !unicode.IsPrint(r) {
							return ' '
						}
						return r
					}, d.Next.Reason))
					other := doubtful(ramping)
					other.Commit(d.Next)
					for _, got := range []*Release{doubtful(d.Next), other} {
						for j := range r.monitors {
							assert.Equal(t, r.charges[j].known, got.charges[j].known, "%d: %s", j, d.Next.Reason)
							assert.Equal(t, r.charges[j].evidence.detector, got.charges[j].evidence.detector)
						}
						held := Decision{Next: d.Next}
						assert.True(t, got.charged(epoch, &held))
						assert.Contains(t, held.Waiting, "was in doubt before this controller started")
					}
					r.change(&d, epoch, StatusRamping, 2, "the next step")
					assert.Equal(t, "the next step", d.Next.Reason)
				})
			}
		}
	}
}

// Anybody can edit the reason: it only opens a charge when it ends with exactly a mark.
func TestReasonsThatAreNoCharge(t *testing.T) {
	mark := doubtOf(MetricPlan{Name: "conversion", Kind: KindConversion}, 0)
	tests := []struct {
		name, reason string
		status       Status
		open         int
	}{
		{"none", "", StatusRamping, 0},
		{"an older version", "the service is not known well enough to blame the release or a few users", StatusRamping, 0},
		{"a mark", "x" + mark, StatusRamping, 1},
		{"only a mark", mark, StatusRamping, 1},
		{"many times", strings.Repeat(mark, 10_000), StatusRamping, 1},
		{"in the middle", "x" + mark + " but I checked", StatusRamping, 0},
		{"cut", "x" + mark[:len(mark)-1], StatusRamping, 0},
		{"another metric", strings.Replace(mark, "conversion", "version", 1), StatusRamping, 0},
		{"no name", strings.Replace(mark, "conversion", "", 1), StatusRamping, 0},
		{"the errors", strings.Replace(mark, "conversion", "errors", 1), StatusRamping, 0},
		{"a format", "%s %d %!" + doubtMark, StatusRamping, 0},
		{"bytes", "\xff\x00\n" + strings.Repeat("[in doubt: ", 1000), StatusRamping, 0},
		{"the release is over", "x" + mark, StatusRolledBack, 0},
		{"it did not begin", "x" + mark, StatusWatching, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			open := 0
			for _, c := range doubtful(State{Status: tt.status, Step: 1, Percentage: 25, Reason: tt.reason}).charges {
				if c.known {
					open++
				}
			}
			assert.Equal(t, tt.open, open)
		})
	}
}

// The check of the step opens a charge: it is written at once, without serving the new variation to anybody else.
func TestTheCheckWritesItsCharge(t *testing.T) {
	r := chargedRelease()
	r.checks[0].observe(epoch, Sample{Control: Arm{Total: 1000, Bad: 300}, Treatment: Arm{Total: 300, Bad: 30}}, r.plan)
	r.inState, r.trials[0] = time.Second, trialsPerStep
	d := Decision{Evidence: []Evidence{{Metric: "conversion", Kind: KindConversion}}}
	r.change(&d, epoch, StatusRamping, 2, "no harm")
	r.checkLast(epoch, &d)
	assert.True(t, d.Change)
	assert.Equal(t, 25.0, d.Next.Percentage)
	assert.Equal(t, 1, d.Next.Step)
	assert.Contains(t, d.Next.Reason, doubtOf(r.monitors[0].metric, 0))
	assert.False(t, r.charges[0].known, "not before it is written")
	r.Commit(d.Next)
	assert.True(t, r.charges[0].known)
}

// Without the users, only the whole service can tell, after a while. If it cannot, a person has to.
func TestAChargeWithoutTheUsers(t *testing.T) {
	tests := []struct {
		name    string
		unnamed float64 // in number of MaxStepDuration
		traffic float64 // outcomes of each variation per second
		waiting string  // or a trial
	}{
		{"for a tick", 0, 200, "to compare them with and without it again"},
		{"for a while", 0.5, 200, "waiting for it"},
		{"for good", 2.5, 200, ""},
		{"for good, and there is little traffic", 2.5, 0.5, "a person must finish or undo"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := chargedRelease()
			m := r.monitors[0]
			r.accuse(0, Evidence{Metric: "conversion", Kind: KindConversion, Counts: Counts{1000, 300, 1000, 100}}, 0)
			s := Sample{Control: Arm{Total: tt.traffic, Bad: tt.traffic * 0.3},
				Treatment: Arm{Total: tt.traffic, Bad: tt.traffic * 0.1}}
			d, at := Decision{}, epoch
			named := s
			named.Users = []Outcome{}
			m.luck.check(at, named, r.plan.MaxStepDuration)
			for second := range int(tt.unnamed*r.plan.MaxStepDuration.Seconds()) + 1 {
				at = epoch.Add(time.Duration(second+1) * time.Second)
				m.observe(at, s, phase{percentage: 25, sinceStep: time.Hour})
				m.remember(at, s)
				m.crowd.observe(s, phase{percentage: 25}, false)
				r.checks[0].observe(at, s, r.plan)
				r.inState = time.Duration(second) * time.Second
				d = Decision{Next: r.state}
				if assert.True(t, r.charged(at, &d)); d.Change {
					break
				}
			}
			if tt.waiting == "" {
				assert.Equal(t, StatusProbing, d.Next.Status, d.Waiting)
				return
			}
			assert.False(t, d.Change)
			assert.Contains(t, d.Waiting, tt.waiting)
		})
	}
}

// An unsettled trial of the whole service does not close a charge.
func TestATrialWithoutTheUsersKeepsTheCharge(t *testing.T) {
	r := chargedRelease()
	r.monitors[0].luck.known = false
	r.accuse(0, Evidence{}, 0)
	probing, ramping := r.state, r.state
	probing.Status, probing.Percentage, probing.Resume = StatusProbing, 0, 25
	r.proposed.trial = &trial{}
	r.Commit(probing)
	r.Commit(ramping)
	assert.True(t, r.charges[0].known)
}
