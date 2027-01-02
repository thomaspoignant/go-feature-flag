package sim

import (
	"math"
	"slices"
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
func Run(s Scenario, setup Setup, p Policy, seed uint64, limit time.Duration,
	watch func(at time.Time, t Tick, percentage float64),
) Result {
	setup = setup.WithDefaults()
	if s.Scrape > 0 && !setup.PerUser {
		setup.Scrape = time.Duration(s.Scrape)
	}
	w := NewWorld(s, seed)
	w.PerUser = setup.PerUser
	res := Result{Scenario: s.Name, Harmful: s.Harmful}
	pipe := pipeline{setup: setup, lag: int(math.Round(float64(setup.Lag) / float64(setup.Tick)))}
	flag := served{propagation: setup.Propagation, withdrawal: setup.Withdrawal}
	var first, last time.Time
	stopped := false
	for at := Epoch; at.Sub(Epoch) < limit; at = at.Add(setup.Tick) {
		since := flag.update(at)
		t := w.Step(since, setup.Tick, flag.percentage)
		if t.Active {
			if first.IsZero() {
				first = at
			}
			last = at.Add(setup.Tick)
			res.Harmed += t.Harmed
			res.Exposed = math.Max(res.Exposed, flag.percentage)
		}
		if watch != nil {
			watch(at, t, flag.percentage)
		}
		if stopped {
			if len(flag.pending) == 0 {
				break
			}
			continue
		}
		seen, ok := pipe.read(at, t)
		if !ok {
			continue
		}
		done, back, reason, metric := p.Tick(at, seen, !s.blackout(since))
		if flag.want(at, p.Percentage()) && p.Percentage() == 0 && !back {
			res.Probes++
		}
		if done {
			stopped = true
			res.Length = at.Sub(Epoch)
			res.RolledBack, res.Completed, res.Reason, res.Metric = back, !back, reason, metric
		}
	}
	if !first.IsZero() {
		res.Struck, res.Seconds = true, last.Sub(first).Seconds()
	}
	if !stopped {
		res.Length = limit
		if g, ok := p.(*Guarded); ok {
			res.Reason = g.Last.Waiting
		}
	}
	return res
}

// served is the percentage that the application gets, some time after it is decided.
type served struct {
	propagation        time.Duration
	withdrawal         time.Duration // the same for a lower percentage
	percentage, wanted float64
	pending            []applied
	start              time.Time
}

type applied struct {
	at         time.Time
	percentage float64
}

// update returns the time since the first exposed user, negative before.
func (f *served) update(at time.Time) time.Duration {
	for len(f.pending) > 0 && !f.pending[0].at.After(at) {
		f.percentage = f.pending[0].percentage
		f.pending = f.pending[1:]
		if f.start.IsZero() && f.percentage > 0 {
			f.start = at
		}
	}
	if f.start.IsZero() {
		return -1
	}
	return at.Sub(f.start)
}

func (f *served) want(at time.Time, percentage float64) (changed bool) {
	if percentage == f.wanted {
		return false
	}
	after := f.propagation
	if percentage < f.wanted {
		after = f.withdrawal
	}
	f.wanted = percentage
	// whoever is late reads the last version of the file
	f.pending = slices.DeleteFunc(f.pending, func(a applied) bool { return !a.at.Before(at.Add(after)) })
	f.pending = append(f.pending, applied{at.Add(after), percentage})
	return true
}

// pipeline delays the telemetry, and only shows it at each scrape.
type pipeline struct {
	setup    Setup
	lag      int
	queue    []Tick
	scraping Tick
}

func (p *pipeline) read(at time.Time, t Tick) (seen Tick, ok bool) {
	p.queue = append(p.queue, t)
	if len(p.queue) <= p.lag {
		return Tick{}, false
	}
	p.scraping = p.scraping.add(p.queue[0])
	p.queue = p.queue[1:]
	if at.Sub(Epoch)%max(p.setup.Scrape, p.setup.Tick) == 0 {
		seen, p.scraping = p.scraping, Tick{}
	}
	if every := p.setup.UnnamedEvery; every > 0 && at.Sub(Epoch)%every >= every-p.setup.Unnamed {
		for name, s := range seen.Samples {
			s.Users = nil
			seen.Samples[name] = s
		}
	}
	return seen, true
}

func (s Scenario) blackout(since time.Duration) bool {
	return slices.ContainsFunc(s.Blackouts, func(b Window) bool {
		return since >= time.Duration(b.At) && since < time.Duration(b.At)+time.Duration(b.Duration)
	})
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
	d := g.Release.Tick(observation(at, t, ok))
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

func observation(at time.Time, t Tick, ok bool) engine.Observation {
	o := engine.Observation{At: at, Exposures: &engine.Exposures{}}
	if ok && t.Samples != nil {
		o.Samples, o.Exposures = t.Samples, &engine.Exposures{Control: t.Control, Treatment: t.Treatment}
		c := t.Samples[metricConversion]
		o.Reports = &engine.Exposures{Control: c.Control.Total, Treatment: c.Treatment.Total}
	}
	return o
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
	return &Pager{Clock: Clock{Setup: setup.WithDefaults()}, ErrorRate: 0.05, Slow: 0.10,
		For: time.Minute, Reaction: 5 * time.Minute}
}

// Tick implements Policy.
func (p *Pager) Tick(at time.Time, t Tick, ok bool) (bool, bool, string, string) {
	if ok {
		e, l := t.Samples[metricErrors], t.Samples[metricLatency]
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
		symptom = metricErrors
	} else if sum.TreatmentRate() > p.Slow {
		symptom = metricLatency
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
	over, _, _, _ := p.Clock.Tick(at, t, ok) //nolint:dogsled // the clock only knows when it ends
	return over && p.paged.IsZero(), false, "", ""
}
