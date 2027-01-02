package engine

import "math"

// victims counts the users who see failures, when the source knows them. A failing user retries a lot or gives up, and
// the others send most of the requests: a release that breaks a minority of the users hides among the requests. Here
// each user weighs the same and brings the share of their requests that fail.
type victims struct {
	known map[uint64]victim
	// strangers are the outcomes without a user. Nobody knows how many users they are.
	strangers Counts
	// unnamed are the outcomes since the source stopped to know the users, if it did.
	unnamed Counts
	// proven is the evidence of the previous steps. The users who get the new variation on each step are not the same, so
	// what they show adds up, for the new variation and against it.
	proven float64
	// hit is true when the new variation failed since the last tick.
	hit bool
}

// victim is what a user saw in the current step, and with the old variation before it.
type victim struct {
	before, after, past seen
	had                 bool // the new variation, before the current step
	here                bool // since the last change of the percentage
}

const (
	// victimsMargin is the additional evidence that the users have to bring to prove the harm alone, because they are
	// looked at each tick.
	victimsMargin = 1
	fewVictims    = 1
	// victimsDoubt is the evidence that refuses to leave a step.
	victimsDoubt = 3.5
)

// step starts to count again, and remembers what the users saw.
func (v *victims) step(proof float64) {
	v.proven, v.strangers, v.unnamed = math.Max(v.proven+proof, 0), Counts{}, Counts{}
	crowded := len(v.known) > maxUsers/2
	for id, u := range v.known {
		if crowded && !u.here {
			delete(v.known, id) // they left, and there must be room for the ones who come
			continue
		}
		if u.after.total == 0 {
			u.past = u.past.add(u.before)
		} else {
			u.had = true
		}
		u.before, u.after, u.here = seen{}, seen{}, false
		v.known[id] = u
	}
}

func (v *victims) observe(users []Outcome, served bool) {
	if v.known == nil {
		v.known = map[uint64]victim{}
	}
	v.hit = false
	if users != nil {
		v.unnamed = Counts{}
	}
	for _, o := range users {
		v.hit = v.hit || (o.Treatment && o.Bad > 0)
		if o.User == 0 {
			v.strangers = v.strangers.add(o.counts())
			continue
		}
		u, ok := v.known[o.User]
		if !ok && len(v.known) >= maxUsers {
			v.strangers = v.strangers.add(o.counts())
			continue
		}
		added := seen{o.Total, o.Bad}
		u.here = true
		switch {
		case !served:
			u.past = u.past.add(added)
		case o.Treatment:
			u.after = u.after.add(added)
		default:
			u.before = u.before.add(added)
		}
		v.known[o.User] = u
	}
}

func (o Outcome) counts() Counts {
	if o.Treatment {
		return Counts{TreatmentTotal: o.Total, TreatmentBad: o.Bad}
	}
	return Counts{ControlTotal: o.Total, ControlBad: o.Bad}
}

// tally are the users of each variation, and how many of them the failures amount to.
type tally struct {
	all Counts
	// In newly, what they saw before the step does not count: some users always fail.
	newly Counts
	// fresh is the same, for the users who just got the new variation: the ones who were there before the step, and the
	// ones who arrived since. When the same percentage is served again there are only the second ones, who saw less of
	// the step: both are compared with the ones who are like them.
	stayed, arrived Counts
}

func (t tally) fresh() Counts { return t.stayed.add(t.arrived) }

func (v *victims) tally() tally {
	out := tally{}
	for _, u := range v.known {
		fresh := &out.stayed
		if u.past.total == 0 {
			fresh = &out.arrived
		}
		switch {
		case u.before.total+u.after.total == 0:
		case u.before.total > 0 && u.after.total > 0: // a visit that began before the step, or a rule of the flag
		case u.after.total > 0:
			fails, more := u.after.rate(), math.Max(u.after.rate()-u.past.rate(), 0)
			out.all = out.all.add(Counts{TreatmentTotal: 1, TreatmentBad: fails})
			out.newly = out.newly.add(Counts{TreatmentTotal: 1, TreatmentBad: more})
			if !u.had {
				*fresh = fresh.add(Counts{TreatmentTotal: 1, TreatmentBad: more})
			}
		default:
			fails, more := u.before.rate(), math.Max(u.before.rate()-u.past.rate(), 0)
			out.all = out.all.add(Counts{ControlTotal: 1, ControlBad: fails})
			out.newly = out.newly.add(Counts{ControlTotal: 1, ControlBad: more})
			*fresh = fresh.add(Counts{ControlTotal: 1, ControlBad: more})
		}
	}
	return out
}

// few is true when so few users saw the failures of the new variation that they may be users who always fail.
func (v *victims) few() bool {
	if v.strangers.TreatmentBad+v.unnamed.TreatmentBad > 0 {
		return false
	}
	hit := 0
	for _, u := range v.known {
		if u.after.value > 0 {
			hit++
		}
	}
	return hit <= fewVictims
}

// harmed is the evidence that the new variation makes more users see failures, beyond the tolerance. The share of a
// user is between 0 and 1, so the bound holds whatever the users are like.
func (m *monitor) harmed() (Counts, float64) {
	t := m.victims.tally()
	best, proof := t.all, m.proof(t.all)
	if p := m.proof(t.newly); p > proof {
		best, proof = t.newly, p
	}
	if p := m.balance(t) + m.victims.proven; p > proof {
		best, proof = t.fresh(), p
	}
	return best, proof
}

// harmedNow is true when the current step shows the harm too, and not only the ones before it.
func (m *monitor) harmedNow() bool {
	t := m.victims.tally()
	return max(m.proof(t.all), m.proof(t.newly), m.balance(t)) > victimsDoubt/2
}

// balance is the evidence of the users who just got the new variation, negative when they say that it is harmless.
func (m *monitor) balance(t tally) float64 {
	check, out := lastCheck{metric: m.metric}, 0.0
	for _, c := range []Counts{t.stayed, t.arrived} {
		if c.ControlTotal < 1 || c.TreatmentTotal < 1 {
			continue
		}
		score := check.score(c) // how far they are from the tolerance, on one side or on the other one
		if p := score * score / 2; check.beyondTolerance(c) {
			out += p
		} else {
			out -= p
		}
	}
	return out
}

func (m *monitor) proof(c Counts) float64 {
	check := lastCheck{metric: m.metric}
	if !check.beyondTolerance(c) {
		return 0
	}
	score := check.score(c)
	return score * score / 2
}

// byUser replaces the evidence of the failures by the one of the users when only this one is a proof.
func (m *monitor) byUser(e Evidence) Evidence {
	if m.metric.Kind != KindErrors || !m.luck.known || e.conclude || !m.victims.hit {
		return e
	}
	c, proof := m.harmed()
	if proof < m.threshold+victimsMargin {
		return e
	}
	e.Detail, e.Counts, e.Since = "users who see failures", c, m.stepped
	e.log, e.suspicion, e.conclude, e.local, e.tolerable = proof, proof, true, false, false
	e.OneIn = oneIn(proof)
	return e
}
