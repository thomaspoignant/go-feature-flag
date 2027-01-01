package engine

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestStrangers(t *testing.T) {
	conversion := MetricPlan{Name: "c", Kind: KindConversion}
	sample := func(anonymousBad float64) Sample { // the users are the same in both variations
		s := Sample{Control: Arm{Total: 1200, Bad: 240}, Treatment: Arm{Total: 1200, Bad: 200 + anonymousBad}}
		for id := range uint64(100) {
			s.Users = append(s.Users, Outcome{User: id, Treatment: id%2 == 0, Total: 20, Bad: 4})
		}
		return s
	}
	tests := []struct {
		name  string
		bad   float64 // conversions of 200 visits without a user, there are 40 with the old variation
		worse bool
	}{
		{"as the others", 40, false},
		{"a bit less", 34, false},
		{"none of them converts", 0, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := Plan{Metrics: []MetricPlan{conversion}}.WithDefaults()
			m := newMonitor(p, p.Metrics[0], time.Second, 1)
			s := sample(tt.bad)
			m.luck.check(epoch, s, time.Minute)
			m.luck.observe(s.Users, []Counts{counts(s)}, func(o Outcome, _ int) float64 { return o.Bad }, false)
			assert.Equal(t, Counts{200, 40, 200, tt.bad}, m.luck.strangers[0])
			assert.Equal(t, tt.worse, m.strangers(0) != nil)
			assert.Equal(t, !tt.worse, m.lucky(0), "the users only explain what they do themselves")
			m.step()
			assert.Zero(t, m.luck.strangers[0])
			assert.Nil(t, m.strangers(0))
		})
	}
}

func TestIdentified(t *testing.T) {
	i := &Identified{}
	assert.True(t, i.Enough())
	i.Add(false)
	assert.False(t, i.Enough())
	for n := range 200 {
		i.Add(n%10 != 0)
	}
	assert.True(t, i.Enough())
	for range 60 {
		i.Add(false)
	}
	assert.False(t, i.Enough(), "a new version does not say who the users are anymore")
}

// A few failures that could be chance make the release wait, then undo it. Nothing is learned while the telemetry is out.
func TestAnOutageIsNotPatience(t *testing.T) {
	p := Plan{Steps: []float64{5, 100}, StepDuration: time.Minute, IgnoreTraffic: true,
		Metrics: []MetricPlan{{Name: "errors", Kind: KindErrors}}}
	tests := []struct {
		name   string
		watch  bool
		undone bool
	}{
		{"the telemetry is out", false, false},
		{"the doubt lasts", true, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r, second := NewRelease(p, State{Status: StatusRamping, Percentage: 5}, time.Second), 0
			tick := func(seconds int, samples map[string]Sample) {
				for range seconds {
					r.Tick(Observation{At: epoch.Add(time.Duration(second) * time.Second), Samples: samples})
					second++
				}
			}
			next := func() Decision {
				at := epoch.Add(time.Duration(second) * time.Second)
				r.checks[0].forget()
				r.checks[0].observe(at, Sample{Control: Arm{Total: 900}, Treatment: Arm{Total: 41, Bad: 2}}, r.plan)
				d := Decision{Evidence: []Evidence{{Metric: "errors"}}}
				r.change(&d, at, StatusRamping, 1, "")
				r.checkLast(at, &d)
				return d
			}
			fine := map[string]Sample{"errors": {Control: Arm{Total: 1}}}
			tick(60, fine)
			assert.Contains(t, next().Waiting, "2 of 41")
			if !tt.watch {
				fine = nil
			}
			tick(600, fine)
			d := next()
			assert.Equal(t, tt.undone, d.Next.Status == StatusRolledBack, d.Next.Reason+d.Waiting)
		})
	}
}
