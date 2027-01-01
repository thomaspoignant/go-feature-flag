package engine

import (
	"math"
	"testing"
	"time"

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
