package engine

import (
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func bad(o Outcome) float64 { return o.Bad }

// What a user does is compared with what the same user does without the new variation.
func TestCrossover(t *testing.T) {
	type habits struct{ with, without float64 } // conversions for 10 visits
	same := func(n int, h habits) []habits {
		out := make([]habits, n)
		for i := range out {
			out[i] = h
		}
		return out
	}
	tests := []struct {
		name              string
		treated, old      []habits
		convinced, doubts bool // of the harm, of a loss of half of the conversions
	}{
		{"the new variation has the ones who never buy", same(30, habits{0, 0}), same(30, habits{5, 5}), false, false},
		{"it loses their conversions", same(30, habits{1, 4}), same(30, habits{4, 4}), true, false},
		{"a single buyer stops", append(same(30, habits{0, 0}), habits{0, 9}), same(30, habits{4, 4}), false, false},
		{"everybody buys more at the same time", same(30, habits{1, 4}), same(30, habits{1, 4}), false, false},
		{"it changes nothing", same(30, habits{4, 4}), same(30, habits{4, 4}), false, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			x := crossover{}
			for _, percentage := range []float64{50, 0} {
				outcomes := []Outcome{}
				for arm, users := range [][]habits{tt.old, tt.treated} {
					for i, h := range users {
						o := Outcome{User: uint64(1000*arm + i), Treatment: arm == 1 && percentage > 0, Total: 10, Bad: h.with}
						if percentage == 0 {
							o.Bad = h.without
						}
						outcomes = append(outcomes, o)
					}
				}
				x.observe(percentage, outcomes, bad)
			}
			assert.Equal(t, tt.convinced, x.evidence(1, 0, -1) >= crossedProof)
			assert.Equal(t, tt.doubts, x.evidence(0.5, 0, 1) >= crossedAcquits)
		})
	}
}

// A few users who all get slower by about as much are a proof, one who does is not.
func TestCrossoverDurations(t *testing.T) {
	for _, tt := range []struct {
		slower []float64 // logarithm of how many times slower each user of the new variation is with it
		want   bool
	}{{[]float64{0.4, 0.42, 0.38, 0.41}, true}, {[]float64{1.2, 0, 0.01, -0.02}, false}, {[]float64{0.4}, false}} {
		x := crossover{}
		for _, percentage := range []float64{50, 0} {
			for i, s := range tt.slower {
				user := uint64(i)
				x.observe(percentage, []Outcome{
					{User: user, Treatment: percentage > 0, Total: 10, Bad: 10 * float64(i) * 0.3},
					{User: 100 + user, Total: 10, Bad: 10 * float64(i) * 0.2},
				}, func(o Outcome) float64 {
					if o.Treatment {
						return o.Bad + 10*s
					}
					return o.Bad
				})
			}
		}
		assert.Equal(t, tt.want, x.slowness(0, 1) >= crossedProof, "%v", tt.slower)
	}
}

// The more often the evidence is looked at, the more it takes.
func TestEnoughCrossed(t *testing.T) {
	assert.InDelta(t, crossedProof, enoughCrossed(1, true), 1e-9)
	assert.Greater(t, enoughCrossed(10, true), enoughCrossed(1, true)+2)
	assert.Greater(t, enoughCrossed(1, false), enoughCrossed(1, true)+1)
}

// What the metric tolerates is not a harm, however sure it is.
func TestCrossedTolerates(t *testing.T) {
	tests := []struct {
		name   string
		metric MetricPlan
		// with and without are the values of each user with and without the new variation, for 100 visits
		with, without float64
		want          bool
	}{
		{"5% slower", MetricPlan{Kind: KindLatency, Tolerance: 0.2}, 100 * math.Log(1.05), 0, false},
		{"50% slower", MetricPlan{Kind: KindLatency, Tolerance: 0.2}, 100 * math.Log(1.5), 0, true},
		{"5% less conversions", MetricPlan{Kind: KindConversion, Tolerance: 0.15}, 38, 40, false},
		{"half of the conversions", MetricPlan{Kind: KindConversion, Tolerance: 0.15}, 20, 40, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			x := crossover{}
			for _, percentage := range []float64{50, 0} {
				for user := range uint64(40) {
					with := Outcome{User: user, Treatment: percentage > 0, Total: 100, Bad: tt.without + float64(user%3)/10}
					old := Outcome{User: 100 + user, Total: 100, Bad: tt.without}
					if percentage > 0 {
						with.Bad = tt.with
					}
					x.observe(percentage, []Outcome{with, old}, bad)
				}
			}
			m := &monitor{metric: tt.metric, crossovers: []crossover{x}}
			support, _ := m.crossed(0, true)
			assert.Equal(t, tt.want, support >= crossedProof, "%v", support)
		})
	}
}

// What the users did before the first trial is why it started: only the next ones tell.
func TestTheReasonOfATrialIsNotAProof(t *testing.T) {
	x := crossover{}
	serve := func(percentage, value float64) {
		for user := range uint64(40) {
			x.observe(percentage, []Outcome{{User: user, Treatment: percentage > 0, Total: 10, Bad: value}}, bad)
		}
	}
	serve(50, 1)
	serve(0, 4)
	assert.Greater(t, x.evidence(1, 0, -1), crossedProof)
	serve(50, 4)
	assert.Zero(t, x.evidence(1, 0, -1))
	serve(0, 4)
	assert.Zero(t, x.evidence(1, 0, -1))
}

// A conversion that comes late belongs to the percentage of its visit.
func TestCrossoverLateConversions(t *testing.T) {
	x := crossover{}
	x.observe(50, []Outcome{
		{User: 1, Bad: 1},                      // from the previous step, when the user had the old variation
		{User: 1, Treatment: true, Total: 1},   // now they have the new one
		{User: 1, Bad: 1},                      // again
		{User: 1, Treatment: true, Bad: 1},     // from the visit of this step
		{User: 2, Total: 1}, {User: 2, Bad: 1}, // a user of the old variation
		{User: 3, Total: 1, Bad: 1},                  // a visit that began before the step
		{User: 3, Treatment: true, Total: 1, Bad: 0}, // and one that did not
	}, bad)
	x.observe(0, []Outcome{{User: 1, Treatment: true, Bad: 1}, {User: 1, Total: 2, Bad: 1}, {User: 4, Total: 1}}, bad)
	assert.Equal(t, map[uint64]crossed{
		1: {treated: true, period: period{with: seen{1, 1}, without: seen{2, 1}}},
		2: {period: period{with: seen{1, 1}}},
		3: {treated: true, period: period{with: seen{1, 0}}},
	}, x.known)
	x.observe(95, []Outcome{{User: 5, Total: 1}}, bad)
	assert.Len(t, x.known, 1, "other users have the new variation")
}

// What the users do while nobody has the new variation says nothing about the ones who keep the old one.
func TestUsersForgetTheProbes(t *testing.T) {
	u := newUsers()
	for id := range uint64(50) {
		u.add(id, false, 10, 5) // everybody, during a probe
	}
	u.step()
	u.add(1, true, 1, 0)
	u.add(2, false, 1, 1)
	before, after, _ := u.drawn()
	assert.Equal(t, [2]seen{{1, 1}, {1, 0}}, [2]seen{before, after})
}

// A few users of the old variation do not tell how unlike each other the users are.
func TestCompareNeedsEnoughUsers(t *testing.T) {
	for _, tt := range []struct {
		old  int
		want bool
	}{{5, false}, {200, true}} {
		u := newUsers()
		for i := range tt.old {
			u.add(uint64(i), false, 10, 4+float64(i%3))
		}
		for i := range 5 {
			u.add(uint64(1000+i), true, 10, 0)
		}
		before, after, _ := u.drawn()
		assert.Equal(t, tt.want, u.compare(before, after).unlikely(-1) >= unluckyProof, "%d users", tt.old)
	}
}

// Each user weighs the same: a minority who only sees failures does not hide among the requests of the others.
func TestVictims(t *testing.T) {
	tests := []struct {
		name string
		// fails is the share of the requests of a user that fail
		fails func(user uint64, treated bool, second int) float64
		want  bool
	}{
		{"nobody", func(uint64, bool, int) float64 { return 0 }, false},
		{"a tenth of the users of the new variation", func(u uint64, treated bool, _ int) float64 {
			if treated && u%10 < 2 {
				return 1
			}
			return 0
		}, true},
		{"the same share of all the users", func(u uint64, _ bool, _ int) float64 {
			if u%10 < 2 {
				return 1
			}
			return 0
		}, false},
		{"one user", func(u uint64, _ bool, _ int) float64 {
			if u == 1 {
				return 1
			}
			return 0
		}, false},
		{"everybody for a while", func(_ uint64, _ bool, second int) float64 {
			if second%20 < 8 {
				return 0.5
			}
			return 0
		}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := Plan{Steps: []float64{50}, PerUser: true, Settle: 5 * time.Second,
				Metrics: []MetricPlan{{Name: "errors", Kind: KindErrors}}}.WithDefaults()
			m := newMonitor(p, p.Metrics[0], time.Second, 1)
			at, proven := time.Unix(1_700_000_000, 0), false
			for second := range 120 {
				s := Sample{Users: []Outcome{}}
				ph := phase{}
				if second >= 30 {
					ph = phase{percentage: 50, sinceStep: time.Duration(second-30) * time.Second,
						sinceStart: time.Duration(second-30) * time.Second}
				}
				if second == 30 {
					m.step()
				}
				for u := range uint64(400) {
					if (int(u)+second)%8 != 0 {
						continue
					}
					treated := second >= 31 && u%2 == 1 // the telemetry is a bit late
					s.Users = append(s.Users, Outcome{User: u + 1, Treatment: treated, Total: 1,
						Bad: tt.fails(u, treated, second)})
					arm := &s.Control
					if treated {
						arm = &s.Treatment
					}
					arm.Total++ // a failing user is counted once per minute, so the arms do not show them
				}
				m.observe(at.Add(time.Duration(second)*time.Second), s, ph)
				e := m.evidence()
				proven = proven || e.conclude
				if e.conclude {
					assert.Equal(t, "users who see failures", e.Detail)
				}
			}
			assert.Equal(t, tt.want, proven)
		})
	}
}

// The outcomes without a user are nobody's.
func TestVictimsWithoutAUser(t *testing.T) {
	v := victims{}
	v.observe([]Outcome{{User: 1, Treatment: true, Total: 1, Bad: 1}, {Treatment: true, Total: 1, Bad: 1}, {Total: 1, Bad: 1}}, true)
	assert.Equal(t, Counts{TreatmentTotal: 1, TreatmentBad: 1}, v.tally().all)
	assert.False(t, v.few(), "nobody knows how many they are")
	v.strangers = Counts{}
	assert.True(t, v.few())
}
