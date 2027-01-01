package sim_test

import (
	"slices"
	"time"

	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard/sim"
)

func shop() sim.Service {
	return sim.Service{RPS: 100, Users: 1000, HeavyTail: 0.5, Churn: 0.01, ErrorRate: 0.01, LatencyMS: 80, Spread: 0.5,
		Conversion: 0.1, Buyers: 0.5}
}

func fast() sim.Setup { return sim.Setup{StepDuration: time.Minute} }

func scraped(s sim.Setup) sim.Setup {
	s.Scrape = 5 * time.Second
	return s
}

func merge(a, b map[string]engine.Sample) map[string]engine.Sample {
	out := map[string]engine.Sample{}
	for name, s := range b {
		s.Control, s.Treatment = sum(a[name].Control, s.Control), sum(a[name].Treatment, s.Treatment)
		out[name] = s
	}
	return out
}

func sum(a, b engine.Arm) engine.Arm {
	b.Total, b.Bad, b.Buckets = a.Total+b.Total, a.Bad+b.Bad, slices.Clone(b.Buckets)
	for i, v := range a.Buckets {
		b.Buckets[i] += v
	}
	return b
}

func failures(arm engine.Arm) float64 { return arm.Bad / arm.Total }

// below is the share of the requests of the new variation under a bound.
func below(t sim.Tick, bound int) float64 {
	arm := t.Samples["latency"].Treatment
	return arm.Buckets[bound] / arm.Total
}
