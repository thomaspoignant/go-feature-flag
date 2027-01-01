package engine

import (
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// crowdOf gives each user of the old variation, then of the new one, some visits and a share of them that count.
func crowdOf(before, after []seen) *users {
	u, id := newUsers(), uint64(0)
	for i, all := range [][]seen{before, after} {
		for _, s := range all {
			id++
			u.add(id, i == 1, s.total, s.value)
		}
	}
	return u
}

func times(n int, s ...seen) []seen {
	out := make([]seen, 0, n*len(s))
	for range n {
		out = append(out, s...)
	}
	return out
}

func TestUsersAreTheUnit(t *testing.T) {
	buyer, visitor := seen{100, 40}, seen{100, 0}
	tests := []struct {
		name          string
		before, after []seen
		sign          float64
		proof         bool
	}{
		{"nobody", nil, nil, 1, false},
		{"nobody with the old variation", nil, times(9, buyer), 1, false},
		{"the same users", times(50, buyer, visitor), times(50, buyer, visitor), -1, false},
		{"the only buyers kept the old variation", append(times(4, buyer), times(96, visitor)...), times(20, visitor), -1, false},
		{"nobody buys anymore", times(50, buyer, visitor), times(20, visitor), -1, true},
		{"better is not worse", times(50, buyer, visitor), times(20, buyer), -1, false},
		{"one slow user", append(times(3, buyer), times(97, visitor)...), times(1, buyer), 1, false},
		{"three users unlike all the others", times(100, seen{10, 1}, seen{10, 2}), times(3, seen{10, 9}), 1, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			u := crowdOf(tt.before, tt.after)
			got := u.evidence(tt.sign)
			assert.Equal(t, tt.proof, got >= unluckyProof, got)
			assert.False(t, math.IsNaN(got))
		})
	}
}

// What a user did on the previous steps still counts, and the same user is not a new proof.
func TestUsersOverTheSteps(t *testing.T) {
	step := func(u *users, first, last uint64, treated uint64, value float64) {
		for id := first; id <= last; id++ {
			v := 5.0
			if id <= treated {
				v = value
			}
			u.add(id, id <= treated, 10, v+float64(id%3))
		}
	}
	same, fresh := newUsers(), newUsers()
	step(same, 1, 200, 4, 1)
	step(fresh, 1, 200, 4, 1)
	once := same.evidence(-1)
	same.step()
	fresh.step()
	assert.InDelta(t, 0, same.evidence(-1)-same.past.unlikely(-1), 1e-9, "only the past is known")
	step(same, 1, 200, 4, 1)
	step(fresh, 1, 200, 40, 1)
	assert.Less(t, same.evidence(-1), 1.5*once)
	assert.Greater(t, fresh.evidence(-1), 3*once)
}

func TestUsersAreBounded(t *testing.T) {
	u := newUsers()
	for id := range uint64(20 * maxUsers) {
		treated, value := id%4 == 0, float64(id%2)
		if treated {
			value = float64(id / 4 % 4 / 3) // a quarter instead of a half
		}
		u.add(id, treated, 1, value)
	}
	assert.LessOrEqual(t, len(u.known), maxUsers)
	assert.Greater(t, len(u.known), maxUsers/4)
	before, after, share := u.drawn()
	assert.InDelta(t, 0.667, before.rate(), 0.03)
	assert.InDelta(t, 0.25, after.rate(), 0.03)
	assert.InDelta(t, 0.25, share, 0.03)
	assert.Greater(t, u.evidence(-1), 100.0)
}

func TestLuckIsForgotten(t *testing.T) {
	l := &luck{}
	bad := func(o Outcome, _ int) float64 { return o.Bad }
	some := Sample{Control: Arm{Total: 1}, Users: []Outcome{{User: 1, Total: 1, Bad: 1}}}
	l.observe(some.Users, []Counts{counts(some)}, bad, false)
	assert.Empty(t, l.whole, "the source does not know the users")
	l.check(epoch, some, 0)
	l.observe(some.Users, []Counts{counts(some)}, bad, false)
	assert.Len(t, l.recent[0].known, 1)
	l.observe(nil, []Counts{{}}, bad, true)
	assert.Empty(t, l.recent[0].known, "nothing is suspicious anymore")
	assert.Len(t, l.whole[0].known, 1)
	l.check(epoch, Sample{}, 0)
	assert.True(t, l.known, "an empty tick says nothing")
	l.forget(0)
	assert.Empty(t, l.whole[0].known)
	assert.Zero(t, l.evidence(3, 1))
	l.check(epoch.Add(time.Minute), Sample{Control: Arm{Total: 1}}, time.Minute)
	assert.True(t, l.known, "a tick without them says nothing either")
	l.check(epoch.Add(61*time.Second), Sample{Control: Arm{Total: 1}}, time.Minute)
	assert.False(t, l.known)
	assert.Empty(t, l.whole)
}

// The first users showed 70% of slow requests instead of 40%, twice as many users have the new variation now.
func TestTheNewUsersConfirm(t *testing.T) {
	first := Counts{ControlTotal: 12000, ControlBad: 4800, TreatmentTotal: 500, TreatmentBad: 350}
	tests := []struct {
		name string
		now  float64 // slow requests of the new variation, of 1000
		want Status
	}{
		{"all of them", 700, StatusRolledBack},
		{"none of the new ones, the check still sees the first ones", 555, StatusRamping},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := testLatencyPlan()
			p.Steps = []float64{4, 25, 100}
			r := NewRelease(p, State{Status: StatusRamping, Percentage: 4}, time.Second)
			sample := func(c Counts) Sample {
				return Sample{Bounds: []float64{1},
					Control:   Arm{Total: c.ControlTotal, Buckets: []float64{c.ControlTotal - c.ControlBad}},
					Treatment: Arm{Total: c.TreatmentTotal, Buckets: []float64{c.TreatmentTotal - c.TreatmentBad}}}
			}
			next := func() Decision {
				d := Decision{Change: true, Next: State{Status: StatusRamping, Step: 1, Percentage: 25}, Evidence: make([]Evidence, 1)}
				r.checkLast(epoch, &d)
				return d
			}
			r.checks[0].observe(epoch, sample(first), r.plan)
			d := next()
			assert.Equal(t, 8.0, d.Next.Percentage)
			assert.Equal(t, 0, d.Next.Step)
			r.Commit(d.Next)
			assert.True(t, r.second.asked)

			now := Counts{ControlTotal: 11500, ControlBad: 4600, TreatmentTotal: 1000, TreatmentBad: tt.now}
			r.checks[0].observe(epoch, sample(now), r.plan)
			assert.True(t, r.checks[0].worse(100).certain)
			d = next()
			assert.Equal(t, tt.want, d.Next.Status, d.Next.Reason)
			if tt.want == StatusRamping {
				assert.Equal(t, 25.0, d.Next.Percentage)
				r.Commit(d.Next)
				assert.True(t, r.second.answered)
				assert.Zero(t, r.moreUsers(KindLatency), "once per release")
			}
		})
	}
	restarted := NewRelease(testLatencyPlan(), State{Status: StatusRamping, Percentage: 2}, time.Second)
	assert.Zero(t, restarted.moreUsers(KindLatency), "a controller that restarts does not ask again")
}

// When the percentage rises, the last conversions of the users who changed belong to visits that are over.
func TestLateConversionsOfOtherVisits(t *testing.T) {
	u := newUsers()
	for id := range uint64(100) {
		u.add(id, id < 50, 1, 0)
		u.add(id, id < 50, 0, 1) // it comes later, for the same variation
	}
	require.Equal(t, 1.0, u.known[1].after.value)
	for id := range uint64(50) {
		u.add(id, false, 0, 1)
	}
	assert.Zero(t, u.known[1].before.value)
	assert.Zero(t, u.evidence(-1))
}

// The cause of a small difference is not worth looking for: it would be found, and undo a harmless release.
func TestSeriousDifferences(t *testing.T) {
	tests := []struct {
		name    string
		latency bool
		counts  Counts
		want    bool
	}{
		{"8% slower, with wide buckets", true, Counts{25918, 1856, 7952, 819}, false},
		{"more than twice as many slow requests", true, Counts{25918, 1856, 7952, 1300}, true},
		{"already slow", true, Counts{1000, 600, 1000, 800}, true},
		{"errors", false, Counts{25918, 1856, 7952, 819}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := difference{certain: true, latency: tt.latency, counts: tt.counts}
			assert.Equal(t, tt.want, d.serious())
			d.certain = false
			assert.False(t, d.serious())
		})
	}
}
