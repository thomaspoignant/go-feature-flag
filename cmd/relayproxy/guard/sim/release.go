package sim

import (
	"math"
	"time"

	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard/engine"
)

// Result is how a release went.
type Result struct {
	Scenario   string        `json:"scenario"`
	Harmful    bool          `json:"harmful"`
	RolledBack bool          `json:"rolledBack"`
	Completed  bool          `json:"completed"`
	Reason     string        `json:"reason"`
	Metric     string        `json:"metric"`
	Probes     int           `json:"probes"`
	Length     time.Duration `json:"length"`
	// Seconds goes from the first harmed request to the last one.
	Seconds float64 `json:"seconds"`
	// Exposed is the highest percentage of the audience served while the harm was active.
	Exposed float64 `json:"exposed"`
	Harmed  float64 `json:"harmed"`
	// Struck is false when the release ended before its harmful effect started.
	Struck bool `json:"struck"`
}

// Policy decides the percentage to serve. at is the simulated time.
type Policy interface {
	Percentage() float64
	Tick(at time.Time, seen Tick, available bool) (done, rolledBack bool, reason, metric string)
}

// Epoch is the start of the simulated releases.
var Epoch = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

// Run runs a release with a policy, until it ends or limit is over.
func Run(s Scenario, setup Setup, p Policy, seed uint64, limit time.Duration, watch func(at time.Time, t Tick, percentage float64),
) Result {
	setup = setup.WithDefaults()
	w := NewWorld(s, seed)
	w.PerUser = setup.PerUser
	res := Result{Scenario: s.Name, Harmful: s.Harmful}
	lag := int(math.Round(float64(setup.Lag) / float64(setup.Tick)))
	queue := make([]Tick, 0, lag+1)
	type applied struct {
		at         time.Time
		percentage float64
	}
	var pending []applied
	served, wanted := 0.0, 0.0
	var start, first, last, stopped time.Time
	for at := Epoch; at.Sub(Epoch) < limit; at = at.Add(setup.Tick) {
		for len(pending) > 0 && !pending[0].at.After(at) {
			served = pending[0].percentage
			pending = pending[1:]
			if start.IsZero() && served > 0 {
				start = at
			}
		}
		since := time.Duration(-1)
		if !start.IsZero() {
			since = at.Sub(start)
		}
		t := w.Step(since, setup.Tick, served)
		if t.Active {
			if first.IsZero() {
				first = at
			}
			last = at.Add(setup.Tick)
			res.Harmed += t.Harmed
			res.Exposed = math.Max(res.Exposed, served)
		}
		if watch != nil {
			watch(at, t, served)
		}
		if !stopped.IsZero() {
			if len(pending) == 0 {
				break
			}
			continue
		}
		queue = append(queue, t)
		if len(queue) <= lag {
			continue
		}
		seen := queue[0]
		queue = queue[1:]
		available := true
		for _, b := range s.Blackouts {
			if from := time.Duration(b.At); since >= from && since < from+time.Duration(b.Duration) {
				available = false
			}
		}
		done, back, reason, metric := p.Tick(at, seen, available)
		if now := p.Percentage(); now != wanted {
			if now == 0 && !back {
				res.Probes++
			}
			wanted = now
			pending = append(pending, applied{at.Add(setup.Propagation), now})
		}
		if done {
			stopped = at
			res.Length = at.Sub(Epoch)
			res.RolledBack, res.Completed, res.Reason, res.Metric = back, !back, reason, metric
		}
	}
	if !first.IsZero() {
		res.Struck, res.Seconds = true, last.Sub(first).Seconds()
	}
	if stopped.IsZero() {
		res.Length = limit
	}
	return res
}

// Guarded is the policy of this package's reason to be.
type Guarded struct {
	Release *engine.Release
	Last    engine.Decision
}

// NewGuarded returns the guarded policy.
func NewGuarded(setup Setup) *Guarded {
	setup = setup.WithDefaults()
	return &Guarded{Release: engine.NewRelease(setup.Plan(), engine.State{}, setup.Tick)}
}

// Percentage implements Policy.
func (g *Guarded) Percentage() float64 { return g.Release.State().Percentage }

// Tick implements Policy.
func (g *Guarded) Tick(at time.Time, t Tick, ok bool) (bool, bool, string, string) {
	o := engine.Observation{At: at}
	if ok {
		o.Samples, o.Exposures = t.Samples, &engine.Exposures{Control: t.Control, Treatment: t.Treatment}
		c := t.Samples["conversion"]
		o.Reports = &engine.Exposures{Control: c.Control.Total, Treatment: c.Treatment.Total}
	}
	d := g.Release.Tick(o)
	g.Last = d
	metric := ""
	if d.Cause != nil {
		metric = d.Cause.Metric
	}
	if d.Change {
		g.Release.Commit(d.Next)
	}
	st := g.Release.State()
	return st.Status.Final(), st.Status == engine.StatusRolledBack, st.Reason, metric
}

// Clock is the progressive rollout of today: the same steps, whatever happens.
type Clock struct {
	Setup Setup
	start time.Time
	now   float64
}

// Percentage implements Policy.
func (c *Clock) Percentage() float64 { return c.now }

// Tick implements Policy.
func (c *Clock) Tick(at time.Time, _ Tick, _ bool) (bool, bool, string, string) {
	if c.start.IsZero() {
		c.start = at
	}
	step := int(at.Sub(c.start) / c.Setup.StepDuration)
	if step >= len(c.Setup.Steps) {
		return true, false, "", ""
	}
	c.now = c.Setup.Steps[step]
	return false, false, "", ""
}

// Pager is the clock with an alert on fixed thresholds, and a person who reverts the flag by hand.
type Pager struct {
	Clock
	// ErrorRate and Slow (share of requests over 1s) page after For, the person reverts after Reaction.
	ErrorRate, Slow float64
	For, Reaction   time.Duration

	window  []engine.Counts
	since   time.Time
	paged   time.Time
	symptom string
}

// NewPager is a usual alert: 5% of errors or 10% of requests over 1s for 1 minute, reverted 5 minutes later.
func NewPager(setup Setup) *Pager {
	return &Pager{Clock: Clock{Setup: setup.WithDefaults()}, ErrorRate: 0.05, Slow: 0.10, For: time.Minute, Reaction: 5 * time.Minute}
}

// Tick implements Policy.
func (p *Pager) Tick(at time.Time, t Tick, ok bool) (bool, bool, string, string) {
	if ok {
		e, l := t.Samples["errors"], t.Samples["latency"]
		c := engine.Counts{ControlTotal: e.Control.Total + e.Treatment.Total, ControlBad: e.Control.Bad + e.Treatment.Bad}
		c.TreatmentTotal = l.Control.Total + l.Treatment.Total
		if len(l.Bounds) > 7 {
			c.TreatmentBad = c.TreatmentTotal - l.Control.Buckets[7] - l.Treatment.Buckets[7]
		}
		p.window = append(p.window, c)
		if size := int(time.Minute / p.Setup.Tick); len(p.window) > size {
			p.window = p.window[1:]
		}
	}
	sum := engine.Counts{}
	for _, c := range p.window {
		sum.ControlTotal += c.ControlTotal
		sum.ControlBad += c.ControlBad
		sum.TreatmentTotal += c.TreatmentTotal
		sum.TreatmentBad += c.TreatmentBad
	}
	symptom := ""
	if sum.ControlRate() > p.ErrorRate {
		symptom = "errors"
	} else if sum.TreatmentRate() > p.Slow {
		symptom = "latency"
	}
	if symptom == "" {
		p.since = time.Time{}
	} else if p.since.IsZero() {
		p.since = at
	}
	if p.paged.IsZero() && !p.since.IsZero() && at.Sub(p.since) >= p.For {
		p.paged, p.symptom = at, symptom
	}
	if !p.paged.IsZero() && at.Sub(p.paged) >= p.Reaction {
		p.now = 0
		return true, true, "reverted by hand", p.symptom
	}
	done, _, _, _ := p.Clock.Tick(at, t, ok)
	return done && p.paged.IsZero(), false, "", ""
}
