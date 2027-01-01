package engine

import "math"

// crossover compares the users with themselves: what they do while the new variation is served, and what they do when
// it is withdrawn. A few users who are unlike all the others explain a difference between the variations, not this one.
// Each time that the new variation is withdrawn is another comparison: the engine chooses when, not the users. One user
// who never buys with it, and always does without it, ends up being a proof.
type crossover struct {
	percentage float64
	known      map[uint64]crossed
	withdrawn  bool
	// cycles are the changes of all the users together, each time that the new variation was withdrawn.
	cycles []cycle
	// trials is how many times the new variation was withdrawn and served again.
	trials int
	// compared is how many outcomes of the users of the new variation the last withdrawal compared.
	compared float64
}

// cycle is how much the users of the new variation changed, more than the ones of the old variation. When these are
// few, what they do is mostly noise: shared only counts them for their part.
type cycle struct{ change, shared, size float64 }

type crossed struct {
	treated bool
	period
	// past are the previous times.
	past []period
}

// period is what a user did from a time that the new variation was served to the next one.
type period struct {
	with, without seen
	// again is true when it began after the first trial: what the users did before is why it started.
	again bool
}

func (p period) complete() bool { return p.with.total > 0 && p.without.total > 0 }

// next starts another comparison for the users who were seen with and without the new variation.
func (x *crossover) next() {
	change, ok := x.cycle()
	if ok {
		x.cycles = append(x.cycles, change)
	}
	x.compared = change.size
	x.trials++
	for id, c := range x.known {
		if c.complete() {
			c.past, c.period = append(c.past, c.period), period{again: true}
			x.known[id] = c
		}
	}
}

// observe adds the outcomes of a tick. Withdrawing the new variation keeps what came before, serving it to other users
// does not.
func (x *crossover) observe(percentage float64, users []Outcome, value func(o Outcome) float64) {
	if percentage > 0 && percentage != x.percentage {
		x.percentage, x.known = percentage, map[uint64]crossed{}
	}
	if percentage > 0 && x.withdrawn {
		x.next()
	}
	x.withdrawn = percentage == 0
	for _, o := range users {
		c, ok := x.known[o.User]
		added := seen{o.Total, value(o)}
		switch {
		case !ok && (percentage == 0 || o.Total == 0 || len(x.known) >= maxUsers):
			continue
		case percentage == 0 && o.Treatment, ok && percentage > 0 && o.Total == 0 && c.treated != o.Treatment:
			continue // what comes late from another percentage
		case percentage == 0:
			c.without = c.without.add(added)
		case !ok:
			c = crossed{treated: o.Treatment, period: period{with: added, again: x.trials > 0}}
		case c.treated != o.Treatment:
			c = crossed{treated: o.Treatment, period: period{with: added, again: x.trials > 0}}
		default:
			c.with = c.with.add(added)
		}
		x.known[o.User] = c
	}
}

// change is how much more value the users have with the new variation than without, for the ones who had it or not.
// What they had without it is multiplied by kept and increased by more first. After the first trial, only the next ones
// count.
func (x *crossover) change(treated bool, kept, more float64) (out changed) {
	for _, c := range x.known {
		if c.treated != treated {
			continue
		}
		for _, p := range c.past {
			if p.again || x.trials == 0 {
				out.add(p, kept, more)
			}
		}
		if c.again || x.trials == 0 {
			out.add(c.period, kept, more)
		}
	}
	return out
}

// cycle is how much the users of the new variation changed the last time that it was withdrawn, more than the others.
func (x *crossover) cycle() (out cycle, ok bool) {
	var with, old changed
	for _, c := range x.known {
		if c.treated {
			with.add(c.period, 1, 0)
		} else {
			old.add(c.period, 1, 0)
		}
	}
	if with.size == 0 {
		return cycle{}, false
	}
	out = cycle{with.sum / with.size, with.sum / with.size, with.size}
	if old.size > 0 {
		out.change -= old.sum / old.size
		out.shared -= old.sum / (old.size + with.size)
	}
	return out, true
}

// repeated is the evidence that the same users change each time that the new variation is withdrawn. Whoever they are,
// the moment is the only thing that changes: a single user can be enough. What they did the first time is why the
// trials started, it does not count.
func (x *crossover) repeated(value func(c cycle) float64, sign float64) float64 {
	cycles := x.cycles
	if last, ok := x.cycle(); ok && x.withdrawn {
		cycles = append(cycles[:len(cycles):len(cycles)], last)
	}
	if len(cycles) < 1+leastCycles {
		return 0
	}
	all := changed{}
	for _, c := range cycles[1:] {
		v := value(c)
		all.sum += v
		all.squares += v * v
		all.units++
	}
	return student(all.sum/all.units, all.variance(), all.units-1, sign)
}

// changed adds up what changed for some users, each time that the new variation was withdrawn.
type changed struct{ sum, squares, size, units float64 }

func (c *changed) add(p period, kept, more float64) {
	if !p.complete() {
		return
	}
	both := p.with.total * p.without.total / (p.with.total + p.without.total)
	own := both * (p.with.rate() - p.without.rate()*kept - more)
	c.sum += own
	c.squares += own * own
	c.size += both
	c.units++
}

// evidence is minus the logarithm of a bound of the probability of such a sum, in the direction of sign, when it is as
// likely to be negative. It is divided by what was seen and not by an assumed variance, so it holds whatever the users
// are like: it takes several of them.
func (c *changed) evidence(sign float64) float64 {
	if c.sum*sign <= 0 || c.squares <= 0 {
		return 0
	}
	return c.sum * c.sum / c.squares / 2
}

// variance is the one of the average change.
func (c *changed) variance() float64 {
	return math.Max(c.squares-c.sum*c.sum/c.units, 0) / (c.units - 1) / c.units
}

// student is the evidence that the durations changed. The habits of the users are much more alike there: 4 users who
// all get slower by about as much are enough.
func student(change, variance, freedom, sign float64) float64 {
	if change*sign <= 0 || freedom < 1 {
		return 0
	}
	return math.Ln2 + freedom/2*math.Log1p(change*change/math.Max(variance, 1e-12)/freedom)
}

// rates are the average values of the users of the old and of the new variation while it is served.
func (x *crossover) rates() (old, seenNow float64) {
	var before, after seen
	for _, c := range x.known {
		arm := &before
		if c.treated {
			arm = &after
		}
		for _, p := range c.past {
			*arm = arm.add(p.with)
		}
		*arm = arm.add(c.with)
	}
	return before.rate(), after.rate()
}

// evidence is minus the logarithm of a bound of the probability to see the value of the users of the new variation
// change so much with it, in the direction of sign, if what it does is to keep a share of it and to add more. What
// happens to the users of the old variation at the same time counts too.
func (x *crossover) evidence(kept, more, sign float64) float64 {
	with, old := x.change(true, kept, more), x.change(false, 1, 0)
	out := with.evidence(sign)
	if old.size > 0 && with.size > 0 {
		scale := with.size / old.size
		both := changed{sum: with.sum - old.sum*scale, squares: with.squares + old.squares*scale*scale}
		out = math.Min(out, both.evidence(sign))
	}
	return out
}

// slowness is the same for the durations.
func (x *crossover) slowness(more, sign float64) float64 {
	with, old := x.change(true, 1, more), x.change(false, 1, 0)
	if with.units < 2 {
		return 0
	}
	average := with.sum / with.units
	out := student(average, with.variance(), with.units-1, sign)
	if old.units >= 2 {
		scale := with.size / with.units / (old.size / old.units)
		out = math.Min(out, student(average-old.sum/old.units*scale, with.variance()+old.variance()*scale*scale,
			math.Min(with.units, old.units)-1, sign))
	}
	return out
}

// alike is the evidence that the users of the new variation are on the right side of a limit while they have it, when
// the ones of the old variation have the rate old. Nothing is assumed about them, each of them is one observation.
func (x *crossover) alike(old, limit, sign float64) float64 {
	var with, others changed
	for _, c := range x.known {
		all := c.with
		for _, p := range c.past {
			all = all.add(p.with)
		}
		if c.treated {
			own := all.value - limit*all.total
			with.sum, with.squares, with.size = with.sum+own, with.squares+own*own, with.size+all.total
		} else {
			own := all.value - old*all.total
			others.squares, others.size = others.squares+own*own, others.size+all.total
		}
	}
	if others.size == 0 {
		return 0
	}
	scale := with.size / others.size
	with.squares += others.squares * scale * scale
	return with.evidence(sign)
}

const (
	// crossedProof is the evidence that ends a trial when the users are compared with themselves, crossedAcquits the one
	// that the new variation does not do what it seemed to.
	crossedProof   = 5.0
	crossedAcquits = 3.0
	// crossedEarly is the additional evidence that ends a trial before its time: it is looked at each tick, and nobody has
	// the new variation meanwhile.
	crossedEarly = 2.0
	noDoubt      = 0.5
	// What an acquittal rules out is smallerClaim of the harm, within limits: the first users exaggerate it, and a
	// difference that fades out is not a proof that there is none.
	leastLoss, mostLoss         = 0.2, 0.25
	leastSlowness, mostSlowness = 0.1, 0.25 // in logarithm
	// leastCycles is how many times the same users have to change.
	leastCycles = 3
)

// paired is true when a trial compares each user with themselves. It says nothing of the outcomes without a user.
func (m *monitor) paired(detector int) bool {
	habits := m.metric.Kind == KindConversion || m.metric.Kind == KindLatency
	return m.luck.known && habits && m.strangers(detector) == nil
}

// cross gives the outcomes of the users to the crossovers, one for each measure.
func (m *monitor) cross(s Sample, ph phase, measures int, value func(o Outcome, i int) float64) {
	if !m.luck.known {
		m.crossovers = nil
		return
	}
	for len(m.crossovers) < measures {
		m.crossovers = append(m.crossovers, crossover{})
	}
	for i := range m.crossovers[:measures] {
		m.crossovers[i].observe(ph.percentage, s.Users, func(o Outcome) float64 { return value(o, i) })
	}
}

// crossed is what the users themselves say about a harm that a detector found: how sure it is, and if it is ruled out.
// over is true at the end of a trial.
func (m *monitor) crossed(detector int, over bool) (support float64, acquitted bool) {
	if len(m.crossovers) == 0 {
		return 0, false
	}
	if m.metric.Kind == KindConversion {
		x := &m.crossovers[0]
		old, now := x.rates()
		loss := within(smallerClaim*(1-now/math.Max(old, 1e-9)), leastLoss, mostLoss)
		support, against := x.evidence(1, 0, -1), x.evidence(1-loss, 0, 1)
		if support < noDoubt { // the ones who never buy do not tell what they keep, but they do not lose anything
			against = math.Max(against, x.evidence(1, -loss*old, 1))
		}
		tolerated := m.metric.Tolerance
		support = x.evidence(1-tolerated, 0, -1)
		if over {
			support = math.Max(support, x.repeated(func(c cycle) float64 { return c.change + tolerated*old }, -1))
			against = max(against, x.alike(old, old*(1-loss), 1),
				x.repeated(func(c cycle) float64 { return c.shared + loss*old }, 1))
		}
		return support, against >= crossedAcquits
	}
	read := 0
	acquitted = true
	for _, i := range []int{0, 1 + detector} { // see slowness
		if i >= len(m.crossovers) || len(m.crossovers[i].known) == 0 {
			continue
		}
		read++
		x := &m.crossovers[i]
		old, now := x.rates()
		tolerated := m.tolerated(i, old)
		more := math.Max(smallerClaim*(now-old), m.metric.MinChange)
		proof, against := x.evidence(1, tolerated, 1), x.evidence(1, more, -1)
		if i == 0 {
			more = within(smallerClaim*(now-old), leastSlowness, mostSlowness)
			proof, against = x.slowness(tolerated, 1), x.slowness(more, -1)
		}
		if over {
			proof = math.Max(proof, x.repeated(func(c cycle) float64 { return c.change - tolerated }, 1))
			against = max(against, x.alike(old, old+more, -1),
				x.repeated(func(c cycle) float64 { return c.shared - more }, -1))
		}
		support, acquitted = math.Max(support, proof), acquitted && against >= crossedAcquits
	}
	return support, acquitted && read > 0
}

// tolerated is how much each measure of the latency can change, see slowness. The cuts include the tolerance, unless
// the buckets are too wide for it.
func (m *monitor) tolerated(measure int, old float64) float64 {
	switch {
	case measure == 0:
		return math.Log1p(m.metric.Tolerance)
	case measure <= len(m.cuts) && m.cuts[measure-1].control == m.cuts[measure-1].treatment:
		return shifted(old, latencyOdds) - old
	default:
		return 0
	}
}

func within(x, low, high float64) float64 { return math.Min(math.Max(x, low), high) }
