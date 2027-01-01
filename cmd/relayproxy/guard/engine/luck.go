package engine

import "time"

// luck follows the users of a metric, for each thing that is measured: over the whole release, and since the detectors
// started to suspect something, because a harm that starts late is diluted in what came before.
type luck struct {
	known         bool // the source knows the users
	whole, recent []*users
	// strangers are the outcomes without a user, for the same measures. What the users do says nothing about them.
	strangers, recentStrangers []Counts
	// named is when the source last knew the users, and unnamed the outcomes since then.
	named   time.Time
	unnamed []Counts
}

// unnamedAlone is how long the source may not know the users before what it says counts for strangers.
const unnamedAlone = time.Minute

// check forgets the users if the source has not known them for too long. What comes without them meanwhile is missing,
// it says nothing against what is known of them.
func (l *luck) check(at time.Time, s Sample, longest time.Duration) {
	switch {
	case s.Users != nil:
		l.known, l.named, l.unnamed = true, at, nil
	case s.Control.Total+s.Treatment.Total == 0:
	case !l.known || at.Sub(l.named) > longest:
		*l = luck{}
	}
}

// observe adds the outcomes of a tick: the ones of the users, and all of them for the same measures.
func (l *luck) observe(users []Outcome, all []Counts, value func(o Outcome, i int) float64, quiet bool) {
	if !l.known {
		return
	}
	for len(l.whole) < len(all) {
		l.whole, l.recent = append(l.whole, newUsers()), append(l.recent, newUsers())
		l.strangers, l.recentStrangers = append(l.strangers, Counts{}), append(l.recentStrangers, Counts{})
	}
	for users == nil && len(l.unnamed) < len(all) {
		l.unnamed = append(l.unnamed, Counts{})
	}
	for i, rest := range all {
		if quiet {
			l.recentStrangers[i] = Counts{}
			if len(l.recent[i].known) > 0 {
				l.recent[i] = newUsers()
			}
		}
		if users == nil {
			l.unnamed[i] = l.unnamed[i].add(rest)
			continue
		}
		for _, o := range users {
			v := value(o, i)
			rest = rest.without(o, v)
			l.whole[i].add(o.User, o.Treatment, o.Total, v)
			if !quiet {
				l.recent[i].add(o.User, o.Treatment, o.Total, v)
			}
		}
		l.strangers[i] = l.strangers[i].add(rest)
		if !quiet {
			l.recentStrangers[i] = l.recentStrangers[i].add(rest)
		}
	}
}

func (c Counts) without(o Outcome, bad float64) Counts {
	if o.Treatment {
		c.TreatmentTotal, c.TreatmentBad = c.TreatmentTotal-o.Total, c.TreatmentBad-bad
	} else {
		c.ControlTotal, c.ControlBad = c.ControlTotal-o.Total, c.ControlBad-bad
	}
	return c
}

func (l *luck) step() {
	for i := range l.whole {
		l.whole[i].step()
		l.recent[i] = newUsers()
		l.strangers[i], l.recentStrangers[i] = Counts{}, Counts{}
	}
	clear(l.unnamed)
}

// others are the outcomes without a user that say something on their own.
func (l *luck) others(measure int, at time.Time) []Counts {
	var out []Counts
	if measure < len(l.strangers) {
		out = append(out, l.strangers[measure], l.recentStrangers[measure])
	}
	if measure < len(l.unnamed) && at.Sub(l.named) > unnamedAlone {
		out = append(out, l.unnamed[measure])
	}
	return out
}

func (l *luck) forget(measure int) {
	if measure < len(l.unnamed) {
		l.unnamed[measure] = Counts{}
	}
	if measure < len(l.whole) {
		l.whole[measure], l.recent[measure] = newUsers(), newUsers()
		l.strangers[measure], l.recentStrangers[measure] = Counts{}, Counts{}
	}
}

func (l *luck) evidence(measure int, sign float64) float64 {
	if measure >= len(l.whole) {
		return 0
	}
	return max(l.whole[measure].evidence(sign), l.recent[measure].evidence(sign))
}

// sums are the outcomes of the users in the current step.
func (l *luck) sums(measure int) Counts {
	if measure >= len(l.whole) {
		return Counts{}
	}
	before, after, _ := l.whole[measure].drawn()
	return Counts{ControlTotal: before.total, ControlBad: before.value,
		TreatmentTotal: after.total, TreatmentBad: after.value}
}
