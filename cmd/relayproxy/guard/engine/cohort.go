package engine

// cohort credits the conversions to the variation that their user gets now, not to the one of the visit they come from.
// A conversion can come long after its visit, nobody knows how long: after a raise, the users who just got the new
// variation still convert for what they saw before, and so do the others. Given to the old variation they would all
// speak for it. The users are the same on both sides, whatever the time they take: only who got the new variation is
// random, and what they do from then on is compared.
type cohort struct {
	percentage float64
	known      map[uint64]bool // true with the new variation
	visits     Counts          // since the percentage changed
}

// maxCohort is how many users are followed. What the next ones do later is ignored, for both variations.
const maxCohort = 200_000

// credit returns the sample of the users who came since the percentage changed.
func (c *cohort) credit(s Sample, percentage float64) Sample {
	if c.known == nil || percentage != c.percentage {
		*c = cohort{percentage: percentage, known: map[uint64]bool{}}
	}
	out := Sample{Users: make([]Outcome, 0, len(s.Users))}
	for _, o := range s.Users {
		if o.Total > 0 {
			if _, ok := c.known[o.User]; ok || len(c.known) < maxCohort {
				c.known[o.User] = o.Treatment
			}
		}
	}
	for _, o := range s.Users {
		treatment, ok := c.known[o.User]
		if !ok && o.Total == 0 {
			continue
		}
		if o.Total == 0 {
			o.Treatment = treatment
		}
		arm := &out.Control
		if o.Treatment {
			arm = &out.Treatment
		}
		arm.Total += o.Total
		arm.Bad += o.Bad
		out.Users = append(out.Users, o)
	}
	c.visits = c.visits.add(counts(out))
	return out
}
