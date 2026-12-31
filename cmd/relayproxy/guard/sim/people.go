package sim

import (
	"math"
	"math/rand/v2"
)

// Crowds are the ways the users of PeopleService can differ from each other.
var Crowds = []string{"regulars", "tourists", "buyers", "devices", "networks", "whales", "machines", "mixed"}

// PeopleService draws a service whose users are unlike each other: how often they come, what they buy, how fast their
// device is and how often their requests fail belong to them, and follow them in the variation they get.
func PeopleService(r *rand.Rand, crowd string) Service {
	rps := between(r, 10, 500)
	s := Service{
		RPS: math.Round(rps), Users: max(20, int(rps*between(r, 3, 60))), HeavyTail: 0.3 + r.Float64()*1.2,
		Churn: between(r, 0.0005, 0.03), ErrorRate: between(r, 0.0005, 0.03), BrokenUsers: r.Float64() * 0.002,
		LatencyMS: between(r, 10, 1000), Spread: 0.25 + r.Float64()*0.7, Conversion: between(r, 0.005, 0.25),
		Buyers: r.Float64() * 0.8, UserSpeed: 0.05 + r.Float64()*0.35, Flaky: r.Float64() * 0.6,
		ConversionDelay: seconds(float64(r.IntN(2)) * between(r, 1, 40)),
	}
	mixed := crowd == "mixed"
	if mixed || crowd == "regulars" { // the same users all along, many visits each
		s.Users, s.Churn = max(20, int(rps*between(r, 1, 12))), between(r, 0.0001, 0.002)
	}
	if crowd == "tourists" { // most of them come once or twice
		s.Users, s.Churn = max(20, int(rps*between(r, 5, 60))), between(r, 0.03, 0.2)
	}
	if mixed || crowd == "buyers" { // some never buy, the others do not buy the same
		s.Buyers, s.Visitors = between(r, 0.5, 2), r.Float64()*0.9
	}
	if mixed || crowd == "devices" {
		s.UserSpeed, s.SlowUsers = between(r, 0.2, 0.9), r.Float64()*0.3
	}
	if mixed || crowd == "networks" {
		s.Flaky, s.BrokenUsers = between(r, 0.5, 2), r.Float64()*0.01
	}
	if mixed || crowd == "whales" {
		s.HeavyTail = between(r, 1.3, 2.5)
	}
	if crowd == "machines" { // a handful of clients
		s.Users, s.Churn = int(between(r, 15, 200)), between(r, 0.00001, 0.001)
	}
	if r.Float64() < 0.5 { // the past of a user only tells a part of what they do next
		s.Drift = seconds(between(r, 120, 3600))
		if r.Float64() < 0.5 {
			s.Sated = seconds(between(r, 10, 600))
		}
		if r.Float64() < 0.5 {
			s.Discovery = seconds(between(r, 10, 300))
		}
	}
	if r.Float64() < 0.4 { // some are not logged in
		s.Anonymous = between(r, 0.02, 0.6)
	}
	return s
}

// PeopleHealthy draws a harmless release for users who are unlike each other.
func PeopleHealthy(r *rand.Rand) Scenario {
	crowd := Crowds[r.IntN(len(Crowds))]
	s := HarshHealthy(r)
	if r.Float64() < 0.5 { // half of them have nothing else going on
		s = Scenario{Swing: r.Float64() * 0.6, SwingPeriod: seconds(between(r, 60, 3600))}
	}
	s.Name, s.Service = crowd, PeopleService(r, crowd)
	return s
}

// PeopleFaulty draws a harmful release of a family for the same users.
func PeopleFaulty(r *rand.Rand, family string) Scenario {
	s := HarshFaulty(r, family)
	before := s.Service.ErrorRate
	s.Service = PeopleService(r, Crowds[r.IntN(len(Crowds))])
	s.Service.ErrorRate = min(s.Service.ErrorRate, before) // the size of the errors was drawn for this rate
	return s
}
