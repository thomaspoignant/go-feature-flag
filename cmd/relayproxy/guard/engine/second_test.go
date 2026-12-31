package engine_test

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard/engine"
)

// peopleService has users with their own habits: some convert, some never do, and they keep the same variation.
type peopleService struct {
	users, visits int
	// converts is the share of the visits of a user that convert.
	converts func(user int, treated bool) float64
	carry    []float64
	pick     func(visit int) int // who comes, everybody in turn by default
}

func (s *peopleService) observe(at time.Time, percentage float64) engine.Observation {
	if s.carry == nil {
		s.carry = make([]float64, s.users)
	}
	c := engine.Sample{}
	second := int(at.Sub(epoch) / time.Second)
	for i := range s.visits {
		user := (second*s.visits + i) % s.users
		if s.pick != nil {
			user = s.pick(second*s.visits + i)
		}
		treated := float64(user)*100 < percentage*float64(s.users)
		s.carry[user] += s.converts(user, treated)
		bad := 0.0
		if s.carry[user] >= 1 {
			s.carry[user]--
			bad = 1
		}
		arm := &c.Control
		if treated {
			arm = &c.Treatment
		}
		arm.Total++
		arm.Bad += bad
		id := uint64(user) //nolint:gosec // positive
		c.Users = append(c.Users, engine.Outcome{User: id, Treatment: treated, Total: 1, Bad: bad})
	}
	return engine.Observation{At: at, Samples: map[string]engine.Sample{"conversion": c}}
}

func TestTheHabitsOfTheUsers(t *testing.T) {
	tests := []struct {
		name     string
		converts func(user int, treated bool) float64
		want     engine.Status
	}{
		// the few users of the first step never buy, only one user out of 6 buys a lot
		{"unlucky draw", func(user int, _ bool) float64 {
			if user >= 10 && user%6 == 0 {
				return 0.6
			}
			return 0
		}, engine.StatusCompleted},
		{"nobody converts anymore", func(user int, treated bool) float64 {
			if treated || user%2 == 0 {
				return 0
			}
			return 0.3
		}, engine.StatusRolledBack},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := &peopleService{users: 200, visits: 100, converts: tt.converts}
			p := engine.Plan{Steps: []float64{5, 25, 50, 100}, StepDuration: time.Minute, PerUser: true, IgnoreTraffic: true,
				Metrics: []engine.MetricPlan{{Name: "conversion", Kind: engine.KindConversion, Delay: 5 * time.Second}}}
			r := engine.NewRelease(p, engine.State{}, time.Second)
			var last engine.Decision
			for i := range 3600 {
				last = r.Tick(s.observe(epoch.Add(time.Duration(i)*time.Second), r.State().Percentage))
				if last.Change {
					r.Commit(last.Next)
				}
			}
			assert.Equal(t, tt.want, r.State().Status, r.State().Reason+last.Waiting)
		})
	}
}

// When a single user sends most of the visits, who got the new variation can explain everything, for ever: it is not a
// reason to go on.
func TestAFewUsersDoNotHideTheHarm(t *testing.T) {
	s := &peopleService{users: 20, visits: 100, converts: func(_ int, treated bool) float64 {
		if treated {
			return 0
		}
		return 0.3
	}}
	s.pick = func(i int) int { // the first user makes 90 visits out of 100
		if i%100 < 90 {
			return 0
		}
		return i / 100 % s.users
	}
	p := engine.Plan{Steps: []float64{5, 25, 50, 100}, StepDuration: time.Minute, PerUser: true, IgnoreTraffic: true,
		Metrics: []engine.MetricPlan{{Name: "conversion", Kind: engine.KindConversion, Delay: 5 * time.Second}}}
	r := engine.NewRelease(p, engine.State{}, time.Second)
	for i := range 3600 {
		if d := r.Tick(s.observe(epoch.Add(time.Duration(i)*time.Second), r.State().Percentage)); d.Change {
			r.Commit(d.Next)
			require.LessOrEqual(t, d.Next.Percentage, 10.0, d.Next.Reason)
		}
	}
	assert.Equal(t, engine.StatusRolledBack, r.State().Status, r.State().Reason)
}

func slowPlan() engine.Plan {
	p := testPlan()
	p.Steps, p.StepDuration = []float64{4, 25, 50, 100}, 2*time.Minute
	return p
}

// The first users look slower. The ones who are added tell if it is the new variation.
func TestASecondOpinion(t *testing.T) {
	tests := []struct {
		name   string
		rps    float64
		errors float64
		// slow is the share of slow requests of the new variation, for a percentage
		slow   func(percentage float64) float64
		status engine.Status
		asked  bool
	}{
		{"the new users are not slower", 20, 0.01, func(p float64) float64 { return 0.4 + 0.3*min(4/max(p, 1), 1) },
			engine.StatusCompleted, true},
		{"the new users are slower too", 20, 0.01, func(float64) float64 { return 0.7 }, engine.StatusRolledBack, true},
		{"nobody else gets more errors", 20, 0.09, func(float64) float64 { return 0.7 }, engine.StatusRolledBack, false},
		{"much slower", 200, 0.01, func(float64) float64 { return 0.99 }, engine.StatusRolledBack, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := healthyService()
			s.rps, s.errors[1] = tt.rps, tt.errors
			d := newDriver(slowPlan(), engine.State{}, s)
			d.before = func(percentage float64) {
				s.slow[1] = tt.slow(percentage)
				if percentage == 0 {
					s.slow[0] = 0.4
				}
			}
			require.True(t, d.until(final, time.Hour), d.last.Waiting)
			assert.Equal(t, tt.status, d.release.State().Status, d.release.State().Reason)
			unplanned := 0
			for _, state := range d.states {
				if state.Percentage == 8 {
					unplanned++
					assert.Contains(t, state.Reason, "asking new users")
				}
			}
			assert.Equal(t, tt.asked, unplanned == 1, "%d", unplanned)
		})
	}
}

// The question is asked once, also when twice the percentage is the next step.
func TestNewUsersAreAskedOnce(t *testing.T) {
	tests := []struct {
		name    string
		steps   []float64
		rps     float64
		slow    float64
		restart float64 // the controller loses its memory when it serves this
		highest float64
	}{
		{"each step doubles", []float64{1, 2, 4, 8, 16, 32, 64, 100}, 100, 0.62, 0, 1.5},
		{"at the limit", []float64{25, 50, 100}, 5, 0.62, 0, 37.5},
		{"restarted while asking", []float64{1, 2, 4, 8, 16, 32, 64, 100}, 100, 0.62, 1.5, 1.5},
		{"restarted on a step", []float64{1, 2, 4, 8, 16, 32, 64, 100}, 50, 0.62, 2, 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := healthyService()
			s.rps = tt.rps
			p := slowPlan()
			p.Steps = tt.steps
			p.Metrics = p.Metrics[1:2]
			d := newDriver(p, engine.State{}, s)
			restarted := false
			d.before = func(percentage float64) {
				s.slow = [2]float64{0.4, tt.slow}
				if tt.restart == 2 && percentage < tt.restart {
					s.slow[1] = 0.4 // harmless until then
				}
				if percentage == tt.restart && !restarted && tt.restart > 0 {
					restarted = true
					d.release = engine.NewRelease(p, d.release.State(), time.Second)
				}
			}
			d.until(final, 3*time.Hour)
			asked, highest := 0, 0.0
			for _, state := range d.states {
				highest = max(highest, state.Percentage)
				if strings.Contains(state.Reason, "asking new users") {
					asked++
				}
			}
			t.Log(d.release.State().Reason)
			assert.LessOrEqual(t, asked, 1)
			assert.Equal(t, engine.StatusRolledBack, d.release.State().Status, d.last.Waiting)
			assert.LessOrEqual(t, highest, tt.highest)
		})
	}
}

// The answer is about the difference of the first users, not about a harm that starts later.
func TestTheAnswerIsNotForLater(t *testing.T) {
	s := healthyService()
	s.rps = 20
	p := slowPlan()
	p.Metrics = p.Metrics[1:2]
	d := newDriver(p, engine.State{}, s)
	d.before = func(percentage float64) {
		s.slow = [2]float64{0.4, 0.4 + 0.22*min(4/max(percentage, 1), 1)}
		if percentage >= 25 {
			s.slow[1] = 0.62
		}
	}
	require.True(t, d.until(final, 3*time.Hour), d.last.Waiting)
	assert.Equal(t, engine.StatusRolledBack, d.release.State().Status, d.release.State().Reason)
	asked := false
	for _, state := range d.states {
		asked = asked || state.Percentage == 8
		assert.LessOrEqual(t, state.Percentage, 25.0, state.Reason)
	}
	assert.True(t, asked)
}
