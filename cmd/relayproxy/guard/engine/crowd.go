package engine

import "math"

// crowd estimates how many users share the traffic. With 5% of a crowd, the new variation gets 5% of the requests. With
// 5% of a few heavy users it gets anything between 1% and 20%, and what it measures is mostly who these users are.
type crowd struct {
	percentage float64
	visits     Counts  // since the step
	deviation  float64 // sum over the steps of the inverse of the number of users that explains the split
	steps      float64
	total      float64
	ticks      float64
}

const (
	// crowdPerRate is the number of equivalent users assumed for each outcome per second, before they are measured. It
	// has the weight of crowdPrior steps.
	crowdPerRate = 3
	crowdPrior   = 2
	// crowdMinimum is how many outcomes make a split meaningful.
	crowdMinimum = 100
	// crowdErrors is the number of standard errors that separate a difference between users from a harm.
	crowdErrors = 3
	// heavyUser is how many times more than the average user a heavy one sends.
	heavyUser = 3
	// buyerSpread is the standard deviation of the propensity to convert between users, relative to the average.
	// slowSpread is the one of the share of slow requests, relative to the one between requests.
	buyerSpread = 2
	slowSpread  = 0.5
)

func (c *crowd) observe(s Sample, ph phase, settled bool) {
	c.total += s.Control.Total + s.Treatment.Total
	c.ticks++
	if ph.percentage != c.percentage {
		c.steps, c.deviation = c.measure()
		c.percentage, c.visits = ph.percentage, Counts{}
	}
	if settled {
		c.visits = c.visits.add(counts(s))
	}
}

// measure adds the current step to the previous ones.
func (c *crowd) measure() (steps, deviation float64) {
	n, p := c.visits.ControlTotal+c.visits.TreatmentTotal, c.percentage/100
	if n < crowdMinimum || p <= 0 || p >= 1 {
		return c.steps, c.deviation
	}
	gap := c.visits.TreatmentTotal/n - p
	return c.steps + 1, c.deviation + math.Max(gap*gap/(p*(1-p))-1/n, 0)
}

// noise is the difference between the variations, in standard deviations between users, that the choice of the users
// explains.
func (c *crowd) noise(tickSeconds float64) float64 {
	p := math.Min(math.Max(c.percentage/100, 0.001), 0.999)
	return crowdErrors * math.Sqrt(c.concentration(tickSeconds)*(1/p+1/(1-p)))
}

// concentration is the inverse of the number of equivalent users.
func (c *crowd) concentration(tickSeconds float64) float64 {
	steps, deviation := c.measure()
	return math.Min((deviation+crowdPrior/math.Max(crowdPerRate*c.rate(tickSeconds), 1))/(steps+crowdPrior), 1)
}

func (c *crowd) rate(tickSeconds float64) float64 { return c.total / math.Max(c.ticks*tickSeconds, 1) }

// client is how many outcomes per second a heavy user can have.
func (c *crowd) client(tickSeconds float64) float64 {
	return heavyUser * c.concentration(tickSeconds) * c.rate(tickSeconds)
}
