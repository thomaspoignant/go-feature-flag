package engine

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// An incident of the whole service that starts or stops while a new percentage reaches the services hurts both
// variations alike. The seconds where only one of them was served must not be compared with the ones of the other one.
func TestAnIncidentWhileThePercentageChanges(t *testing.T) {
	const visits = 60.0
	type second struct {
		share float64 // of the new variation
		sick  bool
	}
	tests := []struct {
		name          string
		before, after float64
		seconds       []second // since the change
		worse         float64  // how much more often the new variation fails
		harmful       bool
	}{
		{"it starts with the new variation", 0, 95,
			[]second{{0, false}, {0, false}, {0, false}, {0.95, true}, {0.95, true}, {0.95, false}}, 0, false},
		{"it stops when it is withdrawn", 95, 0,
			[]second{{0.95, true}, {0.95, true}, {0.95, true}, {0, false}, {0, false}, {0, false}}, 0, false},
		{"it starts with a raise", 5, 50,
			[]second{{0.05, false}, {0.05, false}, {0.05, false}, {0.5, true}, {0.5, true}, {0.5, true}}, 0, false},
		{"the new variation fails", 0, 50,
			[]second{{0, false}, {0, false}, {0, false}, {0.5, false}, {0.5, false}, {0.5, false}}, 0.9, true},
	}
	for _, kind := range []Kind{KindErrors, KindLatency} {
		for _, tt := range tests {
			t.Run(string(kind)+", "+tt.name, func(t *testing.T) {
				p := Plan{Steps: []float64{5, 50, 95}, PerUser: true, Metrics: []MetricPlan{{Name: "m", Kind: kind}}}.WithDefaults()
				m, at, user := newMonitor(p, p.Metrics[0], time.Second, 1), epoch, uint64(0)
				tick := func(ph phase, s second) {
					sample := Sample{Bounds: []float64{0.1, 1}}
					arm := func(total, rate float64) Arm {
						return Arm{Total: total, Bad: total * rate, Buckets: []float64{total * (1 - rate) * 0.5, total * (1 - rate)}}
					}
					rate := 0.01
					if s.sick {
						rate = 0.9
					}
					sample.Control, sample.Treatment = arm(visits*(1-s.share), rate), arm(visits*s.share, rate+tt.worse)
					for i := range int(visits) {
						user++
						o := Outcome{User: user, Treatment: float64(i) < visits*s.share, Total: 1, Seconds: 0.05}
						if sick := (float64((i*37+at.Second()*13)%60)+0.5)/visits < rate; sick || (o.Treatment && tt.worse > 0) {
							o.Bad, o.Seconds = 1, 5
						}
						sample.Users = append(sample.Users, o)
					}
					at = at.Add(time.Second)
					m.observe(at, sample, ph)
				}
				for i := range 120 {
					tick(phase{percentage: tt.before, before: tt.before, sinceStep: time.Duration(i+10) * time.Second,
						sinceStart: time.Hour}, second{share: tt.before / 100})
				}
				m.step()
				for i, s := range tt.seconds {
					tick(phase{percentage: tt.after, before: tt.before, sinceStep: time.Duration(i+1) * time.Second,
						sinceStart: time.Hour}, s)
				}
				m.step()
				assert.Equal(t, tt.harmful, m.evidence().conclude, m.evidence().String())
			})
		}
	}
}

func outcomes(first, n uint64, treatment bool, bad float64) (out []Outcome) {
	for id := first; id < first+n; id++ {
		out = append(out, Outcome{User: id, Treatment: treatment, Total: 1, Bad: bad})
	}
	return out
}

// What the users show adds up from step to step, whatever they say: the evidence for a harm and the one against it.
func TestTheUsersOfTheNextStepsCanAcquit(t *testing.T) {
	p := Plan{Metrics: []MetricPlan{{Name: "errors", Kind: KindErrors}}}.WithDefaults()
	m := newMonitor(p, p.Metrics[0], time.Second, 1)
	m.luck.known = true
	serve := func(first uint64, bad float64) {
		m.step()
		m.victims.observe(outcomes(first, 300, false, 0), true)
		m.victims.observe(outcomes(first+1000, 60, true, bad), true)
	}
	serve(1, 0.1)
	assert.True(t, m.harmedNow())
	serve(10_000, 0)
	assert.Positive(t, m.victims.proven)
	assert.False(t, m.harmedNow(), "only the step before shows it")
	_, before := m.harmed()
	for i := range uint64(5) {
		serve(20_000+i*10_000, 0)
	}
	_, after := m.harmed()
	assert.Less(t, after, before)
}

// When a percentage is served again, only who arrived since then is new to it. An incident that came late hurt most of
// these users, and a few of the ones who were already there.
func TestArrivalsAreComparedWithArrivals(t *testing.T) {
	p := Plan{Metrics: []MetricPlan{{Name: "errors", Kind: KindErrors}}}.WithDefaults()
	m := newMonitor(p, p.Metrics[0], time.Second, 1)
	m.luck.known = true
	m.victims.observe(outcomes(1, 2000, false, 0), false)
	m.step()
	m.victims.observe(outcomes(1, 2000, false, 0), true)       // all of them were there before
	m.victims.observe(outcomes(10_000, 300, false, 0.3), true) // they came during the incident
	m.victims.observe(outcomes(20_000, 100, true, 0.3), true)  // and got the new variation
	assert.Less(t, m.balance(m.victims.tally()), victimsDoubt)
	m.victims.observe(outcomes(30_000, 300, true, 0.95), true) // really worse
	assert.Greater(t, m.balance(m.victims.tally()), victimsDoubt)
}

// The users of a service come and go: the ones who left make room, or the next ones would never be known.
func TestTheUsersWhoLeftAreForgotten(t *testing.T) {
	v := victims{}
	v.observe(outcomes(1, maxUsers, false, 0), true)
	v.step(0)
	v.observe(outcomes(1, 10, false, 0), true)
	v.observe(outcomes(20, 10, false, 0), false) // nobody gets the new variation
	v.step(0)
	assert.Len(t, v.known, 20)
	v.observe(outcomes(maxUsers+1, 5, true, 0), true)
	assert.InDelta(t, 5, v.tally().all.TreatmentTotal, 0)
}
