package engine

import (
	"math"
	"math/bits"
)

// Outcome is what a user did with one variation during a tick.
type Outcome struct {
	// User is a hash of the identifier of the user. It must be the same during the whole release.
	User      uint64
	Treatment bool
	// Total and Bad are what the user adds to the arm of the sample. A conversion that comes later has no Total.
	Total, Bad float64
	// Seconds is the duration of the outcome, for a latency.
	Seconds float64
}

// users tells the harm from the luck of the draw. The users keep their variation, so a few of them who buy a lot or are
// slow make the variations differ for as long as the release lasts, however many requests they send. What is random is
// who got the new variation: here a user is a single observation.
type users struct {
	known map[uint64]userTally
	// halvings is how many times the share of the users that are remembered was divided by 2.
	halvings int
	past     excess // of the previous steps
}

// representative is how many users with as many visits as each other have to show how much users differ.
const representative = 30

// maxUsers is how many users are remembered, about 60 bytes each. Above it, half of them are forgotten: which ones only
// depends on their identifier, so the others are a fair sample.
const maxUsers = 20_000

// userTally is what a user did with each variation at the current percentage. The value is what is measured: the
// number of bad outcomes, or the sum of the logarithms of the durations.
type userTally struct {
	before, after seen
	// carried is the excess of the user in the previous steps, times the probability to get the new variation.
	carried float64
}

type seen struct{ total, value float64 }

func (s seen) add(o seen) seen { return seen{s.total + o.total, s.value + o.value} }

// excess is what the new variation got above its part, the variance it has if the release does nothing, and what a
// single user can add to it.
type excess struct{ sum, variance, jump float64 }

func newUsers() *users { return &users{known: map[uint64]userTally{}} }

func (u *users) add(user uint64, treatment bool, total, value float64) {
	if !u.kept(user) {
		return
	}
	t, ok := u.known[user]
	if total == 0 && ((treatment && t.after.total == 0) || (!treatment && t.before.total == 0)) {
		return // a conversion of a visit from before the percentage changed
	}
	for !ok && len(u.known) >= maxUsers {
		u.halvings++
		for id := range u.known {
			if !u.kept(id) {
				delete(u.known, id)
			}
		}
		if !u.kept(user) {
			return
		}
	}
	if treatment {
		t.after = t.after.add(seen{total, value})
	} else {
		t.before = t.before.add(seen{total, value})
	}
	u.known[user] = t
}

// kept mixes the bits of the hash, because the caller may use a weak one.
func (u *users) kept(user uint64) bool {
	return u.halvings == 0 || bits.LeadingZeros64(user*0x9e3779b97f4a7c15) >= u.halvings
}

// drawn is the outcomes of all the users with the old and the new variation, and the probability to get the new one. It
// is measured, because the rule of the release may not apply to everybody.
func (u *users) drawn() (before, after seen, share float64) {
	treated, all := 1.0, 2.0
	for _, t := range u.known {
		if t.before.total+t.after.total == 0 {
			continue
		}
		all++
		if t.after.total > 0 {
			treated++
		}
		before, after = before.add(t.before), after.add(t.after)
	}
	return before, after, treated / all
}

// step closes the outcomes of a percentage.
func (u *users) step() {
	before, after, share := u.drawn()
	if after.total == 0 {
		// Nobody had the new variation. The users who get it next are not to be found in the old one too.
		for id, t := range u.known {
			t.before = seen{}
			u.known[id] = t
		}
		return
	}
	now, average := u.draw(before, after, share), before.add(after).rate()
	u.past = u.past.add(now)
	for id, t := range u.known {
		both := t.before.add(t.after)
		t.carried += share * (both.value - average*both.total)
		t.before, t.after = seen{}, seen{}
		u.known[id] = t
	}
}

func (s seen) rate() float64 { return rate(s.value, s.total) }

func (e excess) add(o excess) excess {
	return excess{e.sum + o.sum, e.variance + o.variance, math.Max(e.jump, o.jump)}
}

// draw gives each user to the new variation with the same probability. Whatever the users are like, the variance is
// then exact, but it has to include the harm: with few users in the new variation, it takes a lot to be sure.
func (u *users) draw(before, after seen, share float64) excess {
	average := before.add(after).rate()
	out := excess{sum: after.value - average*after.total}
	for _, t := range u.known {
		both := t.before.add(t.after)
		own := both.value - average*both.total
		out.variance += share*(1-share)*own*own + 2*(1-share)*own*t.carried
		out.jump = math.Max(out.jump, math.Abs(own))
	}
	out.variance = math.Max(out.variance, 0)
	return out
}

// compare assumes that the users of the new variation differ from each other as much as the ones of the old variation.
// The harm does not hide itself in the variance: a few users are enough when they are unlike all the others.
// It takes enough of them: a few users do not tell how unlike the others can be. Many visits of one user are one user.
func (u *users) compare(before, after seen) excess {
	average := before.rate()
	var squares, weights, most, heaviest, newWeights float64
	for _, t := range u.known {
		if t.before.total > 0 {
			own := t.before.value - average*t.before.total
			squares += own * own
			weights += t.before.total * t.before.total
			most = math.Max(most, math.Abs(own)/t.before.total)
		}
		heaviest = math.Max(heaviest, t.after.total)
		newWeights += t.after.total * t.after.total
	}
	if weights == 0 || after.total == 0 || before.total*before.total < representative*weights {
		return excess{}
	}
	return excess{sum: after.rate() - average, jump: most * heaviest / after.total,
		variance: squares/weights*newWeights/(after.total*after.total) + squares/(before.total*before.total)}
}

// evidence is minus the logarithm of a bound of the probability of such a difference if the release does nothing. sign
// is -1 when the harm is a lack of value.
func (u *users) evidence(sign float64) float64 {
	before, after, share := u.drawn()
	now := u.draw(before, after, share)
	return max(now.unlikely(sign), u.past.add(now).unlikely(sign), u.compare(before, after).unlikely(sign))
}

// unlikely is Bennett's inequality.
func (e excess) unlikely(sign float64) float64 {
	if e.sum*sign <= 0 || e.variance <= 0 || e.jump <= 0 {
		return 0
	}
	x := e.jump * math.Abs(e.sum) / e.variance
	return e.variance / (e.jump * e.jump) * ((1+x)*math.Log1p(x) - x)
}

// identityMemory is how many outcomes tell if the services say who the users are: a new version of one of them may not
// do it anymore.
const identityMemory = 50

// Identified follows how many of the last outcomes came with a user.
type Identified struct{ known, unknown float64 }

// Add counts an outcome.
func (i *Identified) Add(known bool) {
	i.known *= 1 - 1.0/identityMemory
	i.unknown *= 1 - 1.0/identityMemory
	if known {
		i.known++
	} else {
		i.unknown++
	}
}

// Enough is false when the few users who are known do not represent the others: Sample.Users must be nil.
func (i *Identified) Enough() bool { return i.unknown <= i.known }
