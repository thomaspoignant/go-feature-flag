package engine

// luck follows the users of a metric, for each thing that is measured: over the whole release, and since the detectors
// started to suspect something, because a harm that starts late is diluted in what came before.
type luck struct {
	known         bool // the source knows the users
	whole, recent []*users
}

// check forgets the users if the source does not know them anymore.
func (l *luck) check(s Sample) {
	switch {
	case len(s.Users) > 0:
		l.known = true
	case s.Control.Total+s.Treatment.Total > 0:
		*l = luck{}
	}
}

func (l *luck) observe(all []Outcome, measures int, value func(o Outcome, measure int) float64, quiet bool) {
	if !l.known {
		return
	}
	for len(l.whole) < measures {
		l.whole, l.recent = append(l.whole, newUsers()), append(l.recent, newUsers())
	}
	for i := range measures {
		if quiet && len(l.recent[i].known) > 0 {
			l.recent[i] = newUsers()
		}
		for _, o := range all {
			v := value(o, i)
			l.whole[i].add(o.User, o.Treatment, o.Total, v)
			if !quiet {
				l.recent[i].add(o.User, o.Treatment, o.Total, v)
			}
		}
	}
}

func (l *luck) step() {
	for i := range l.whole {
		l.whole[i].step()
		l.recent[i] = newUsers()
	}
}

func (l *luck) forget(measure int) {
	if measure < len(l.whole) {
		l.whole[measure], l.recent[measure] = newUsers(), newUsers()
	}
}

func (l *luck) evidence(measure int, sign float64) float64 {
	if measure >= len(l.whole) {
		return 0
	}
	return max(l.whole[measure].evidence(sign), l.recent[measure].evidence(sign))
}
