package sim

import (
	"math"
	"math/rand/v2"
	"slices"
	"time"

	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard/engine"
)

// Bounds are the histogram buckets of the service, in seconds.
var Bounds = []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10}

type user struct {
	bucket float64 // position in the rollout, 0 to 100
	rate   float64
	broken bool
	picked float64 // position for the effects that hit a share of the users
	speed  float64
	buyer  float64 // multiplies the probability to convert, 1 on average
	flaky  float64 // same for the probability to fail

	id uint64

	failedUntil, timedUntil time.Duration
}

// conversion happens some time after the request, in the variation that the user saw.
type conversion struct {
	at      time.Duration
	treated bool
	user    uint64
}

// World is the simulated service.
type World struct {
	scenario Scenario
	rng      *rand.Rand
	users    []user
	cum      []float64
	fresh    int
	ids      uint64
	speeds   float64
	later    []conversion
	now      time.Duration
	// PerUser counts a failing user once, see Setup.
	PerUser bool
}

// NewWorld draws the users of the service.
func NewWorld(s Scenario, seed uint64) *World {
	w := &World{scenario: s, rng: rand.New(rand.NewPCG(seed, 0x9e3779b97f4a7c15))} //nolint:gosec // a simulation
	w.speeds = s.Service.UserSpeed
	if w.speeds == 0 {
		w.speeds = 0.2
	}
	w.users = make([]user, max(s.Service.Users, 1))
	for i := range w.users {
		w.users[i] = w.newUser()
	}
	w.index()
	return w
}

func (w *World) newUser() user {
	s := w.scenario.Service
	w.ids++
	u := user{
		id:     w.ids * 0xbf58476d1ce4e5b9,
		bucket: w.rng.Float64() * 100, picked: w.rng.Float64(), broken: w.rng.Float64() < s.BrokenUsers,
		rate: math.Exp(w.rng.NormFloat64() * s.HeavyTail), speed: math.Exp(w.rng.NormFloat64() * w.speeds),
		buyer: math.Exp(w.rng.NormFloat64()*s.Buyers - s.Buyers*s.Buyers/2), flaky: 1,
	}
	if s.Visitors > 0 {
		if w.rng.Float64() < s.Visitors {
			u.buyer = 0
		}
		u.buyer /= 1 - s.Visitors
	}
	if s.Flaky > 0 {
		u.flaky = math.Exp(w.rng.NormFloat64()*s.Flaky - s.Flaky*s.Flaky/2)
	}
	if s.SlowUsers > 0 && w.rng.Float64() < s.SlowUsers {
		u.speed *= 3
	}
	return u
}

func (w *World) index() {
	w.cum = w.cum[:0]
	sum := 0.0
	for _, u := range w.users {
		sum += u.rate
		w.cum = append(w.cum, sum)
	}
}

func (w *World) pick() *user {
	x := w.rng.Float64() * w.cum[len(w.cum)-1]
	lo, hi := 0, len(w.cum)-1
	for lo < hi {
		if mid := (lo + hi) / 2; w.cum[mid] < x {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	return &w.users[lo]
}

func poisson(rng *rand.Rand, mean float64) int {
	if mean > 50 {
		return max(0, int(math.Round(mean+math.Sqrt(mean)*rng.NormFloat64())))
	}
	l, k, p := math.Exp(-mean), 0, 1.0
	for {
		p *= rng.Float64()
		if p <= l {
			return k
		}
		k++
	}
}

// With traces, a user who failed is not counted again for failureMemory, and is timed once per timingInterval.
const (
	failureMemory  = time.Minute
	timingInterval = 15 * time.Second
)

// Tick is what the service did during a tick.
type Tick struct {
	Samples map[string]engine.Sample `json:"samples"`
	// Harmed is the number of requests that a harmful effect made worse.
	Harmed float64 `json:"harmed"`
	// Requests is the number of requests of each variation.
	Control   float64 `json:"control"`
	Treatment float64 `json:"treatment"`
	// Active is true when a harmful effect touched a request.
	Active bool `json:"active"`
}

// add merges the telemetry of two ticks.
func (t Tick) add(o Tick) Tick {
	out := Tick{Harmed: t.Harmed + o.Harmed, Control: t.Control + o.Control, Treatment: t.Treatment + o.Treatment,
		Active: t.Active || o.Active, Samples: map[string]engine.Sample{}}
	for name, s := range o.Samples {
		before := t.Samples[name]
		s.Control, s.Treatment = addArms(before.Control, s.Control), addArms(before.Treatment, s.Treatment)
		s.Users = slices.Concat(before.Users, s.Users)
		out.Samples[name] = s
	}
	return out
}

func addArms(a, b engine.Arm) engine.Arm {
	out := engine.Arm{Total: a.Total + b.Total, Bad: a.Bad + b.Bad, Buckets: slices.Clone(b.Buckets)}
	for i, v := range a.Buckets {
		out.Buckets[i] += v
	}
	return out
}

// Step runs the service for dt. since is the time since the first exposed user, negative before.
func (w *World) Step(since time.Duration, dt time.Duration, percentage float64) Tick {
	traffic, active := w.conditions(since, dt, percentage)
	w.churn(dt)
	w.now += dt
	arm := func() engine.Arm { return engine.Arm{Buckets: make([]float64, len(Bounds))} }
	t := telemetry{latency: engine.Sample{Bounds: Bounds, Control: arm(), Treatment: arm()}}
	out := Tick{}
	for range poisson(w.rng, max(traffic, 0)) {
		u := w.pick()
		r := w.request(u, active, percentage)
		if r.harmed {
			out.Harmed++
			out.Active = true
		}
		switch {
		case r.fallback > 0 && w.rng.Float64() < r.fallback:
			r.treated = false
		case r.treated:
			out.Treatment++
		default:
			out.Control++
		}
		if r.silent > 0 && w.rng.Float64() < r.silent {
			continue
		}
		w.report(u, r, &t)
	}
	w.convert(&t.conversion)
	out.Samples = map[string]engine.Sample{
		metricErrors: t.errors, metricLatency: t.latency, metricConversion: t.conversion}
	return out
}

// activeEffect is an effect that happens now, with a strength from 0 to 1.
type activeEffect struct {
	Effect
	strength float64
}

// conditions returns the average number of requests, and what happens to them.
func (w *World) conditions(since, dt time.Duration, percentage float64) (traffic float64, active []activeEffect) {
	sc := w.scenario
	traffic = sc.Service.RPS * dt.Seconds()
	if sc.Swing > 0 && sc.SwingPeriod > 0 {
		traffic *= 1 + sc.Swing*math.Sin(2*math.Pi*since.Seconds()/time.Duration(sc.SwingPeriod).Seconds())
	}
	for _, e := range sc.Effects {
		f := e.strengthAt(since, percentage)
		if f <= 0 {
			continue
		}
		if e.Both && e.Traffic > 0 {
			traffic *= 1 + (e.Traffic-1)*f
		}
		active = append(active, activeEffect{e, f})
	}
	return traffic, active
}

// request holds the probabilities of what a request can become.
type request struct {
	treated, harmed                   bool
	fails, converts, silent, fallback float64
	slower                            float64
}

func (w *World) request(u *user, active []activeEffect, percentage float64) request {
	sv := w.scenario.Service
	r := request{treated: u.bucket < percentage, fails: math.Min(1, sv.ErrorRate*u.flaky), slower: u.speed,
		converts: math.Min(1, sv.Conversion*u.buyer)}
	if u.broken {
		r.fails = math.Min(1, r.fails*100)
	}
	for _, e := range active {
		touched := r.treated || e.Both || e.Shared
		if !touched || (e.Share > 0 && u.picked >= e.Share) {
			continue
		}
		r.fails += (1 - r.fails) * e.Errors * e.strength
		if e.Slower > 0 {
			r.slower *= 1 + (e.Slower-1)*e.strength
		}
		r.converts *= 1 - e.Conversion*e.strength
		r.silent = math.Max(r.silent, e.Silent*e.strength)
		r.fallback = math.Max(r.fallback, e.Fallback*e.strength)
		r.harmed = r.harmed || (!e.Both && w.scenario.Harmful)
	}
	return r
}

type telemetry struct{ errors, latency, conversion engine.Sample }

// report draws the outcome of a request and counts it.
func (w *World) report(u *user, r request, t *telemetry) {
	sv := w.scenario.Service
	e, l, c := &t.errors.Control, &t.latency.Control, &t.conversion.Control
	if r.treated {
		e, l, c = &t.errors.Treatment, &t.latency.Treatment, &t.conversion.Treatment
	}
	c.Total++
	converted, seen := 0.0, func(s *engine.Sample, total, bad, seconds float64) {
		if w.PerUser {
			s.Users = append(s.Users, engine.Outcome{User: u.id, Treatment: r.treated, Total: total, Bad: bad, Seconds: seconds})
		}
	}
	failed := w.rng.Float64() < r.fails
	if !failed && w.rng.Float64() < r.converts {
		if sv.ConversionDelay == 0 {
			c.Bad++
			converted = 1
		} else {
			delay := time.Duration(w.rng.ExpFloat64() * float64(sv.ConversionDelay))
			w.later = append(w.later, conversion{w.now + delay, r.treated, u.id})
		}
	}
	seen(&t.conversion, 1, converted, 0)
	if !w.PerUser || w.now >= u.failedUntil {
		e.Total++
		if failed {
			e.Bad++
			u.failedUntil = w.now + failureMemory
		}
	}
	if w.PerUser && w.now < u.timedUntil {
		return
	}
	u.timedUntil = w.now + timingInterval
	l.Total++
	d := sv.LatencyMS / 1000 * r.slower * math.Exp(w.rng.NormFloat64()*sv.Spread)
	seen(&t.latency, 1, 0, d)
	for i := len(Bounds) - 1; i >= 0 && d <= Bounds[i]; i-- {
		l.Buckets[i]++
	}
}

// convert counts the conversions of the earlier requests.
func (w *World) convert(s *engine.Sample) {
	w.later = slices.DeleteFunc(w.later, func(c conversion) bool {
		if c.at > w.now {
			return false
		}
		if w.PerUser {
			s.Users = append(s.Users, engine.Outcome{User: c.user, Treatment: c.treated, Bad: 1})
		}
		if c.treated {
			s.Treatment.Bad++
		} else {
			s.Control.Bad++
		}
		return true
	})
}

func (e Effect) strengthAt(since time.Duration, percentage float64) float64 {
	at := time.Duration(e.At)
	if since < at || (e.Duration > 0 && since >= at+time.Duration(e.Duration)) {
		return 0
	}
	if e.FromLoad > 0 && percentage < e.FromLoad {
		return 0
	}
	if !e.Both && percentage <= 0 {
		return 0
	}
	if e.Ramp > 0 {
		return math.Min(1, float64(since-at)/float64(e.Ramp))
	}
	return 1
}

func (w *World) churn(dt time.Duration) {
	n := poisson(w.rng, w.scenario.Service.Churn*dt.Seconds()*float64(len(w.users)))
	for range n {
		w.users[w.rng.IntN(len(w.users))] = w.newUser()
	}
	w.fresh += n
	if w.fresh > len(w.users)/50 {
		w.fresh = 0
		w.index()
	}
}
