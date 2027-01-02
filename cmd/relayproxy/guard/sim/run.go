package sim

import (
	"container/heap"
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

	habits habits
	// arrived is when the user came first, drifted when the habits were last updated, rested when they convert again.
	arrived, drifted, rested time.Duration

	failedUntil, timedUntil time.Duration
}

// habits are standard normal, what the user does is derived from them.
type habits struct {
	rate, speed, buyer, flaky float64
	visitor, slow, anonymous  bool
}

// conversion happens some time after the request, in the variation that the user saw.
type conversion struct {
	at      time.Duration
	treated bool
	user    uint64
	// anonymous is true when nobody knows the user
	anonymous bool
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
	later    pending
	levels   []level     // one per effect
	causes   [][]float64 // the same, tick by tick, for the ones that have an echo
	now      time.Duration
	// PerUser counts a failing user once, see Setup.
	PerUser bool
	// timed and visited tell if enough outcomes come with a user, as the source of the traces does.
	timed, visited engine.Identified
}

// NewWorld draws the users of the service.
func NewWorld(s Scenario, seed uint64) *World {
	w := &World{scenario: s, levels: make([]level, len(s.Effects)),
		causes: make([][]float64, len(s.Effects)),
		rng:    rand.New(rand.NewPCG(seed, 0x9e3779b97f4a7c15))} //nolint:gosec // a simulation
	w.speeds = s.Service.UserSpeed
	if w.speeds == 0 {
		w.speeds = 0.2
	}
	w.users = make([]user, max(s.Service.Users, 1))
	for i := range w.users {
		w.users[i] = w.newUser()
	}
	w.index()
	if s.Service.ConversionBefore {
		w.before()
	}
	return w
}

func (w *World) newUser() user {
	s := w.scenario.Service
	w.ids++
	u := user{
		id:     w.ids * 0xbf58476d1ce4e5b9,
		bucket: w.rng.Float64() * 100, picked: w.rng.Float64(), broken: w.rng.Float64() < s.BrokenUsers,
		habits:  habits{rate: w.rng.NormFloat64(), speed: w.rng.NormFloat64(), buyer: w.rng.NormFloat64()},
		arrived: w.now, drifted: w.now,
	}
	if s.Visitors > 0 {
		u.habits.visitor = w.rng.Float64() < s.Visitors
	}
	if s.Flaky > 0 {
		u.habits.flaky = w.rng.NormFloat64()
	}
	if s.SlowUsers > 0 {
		u.habits.slow = w.rng.Float64() < s.SlowUsers
	}
	if s.Anonymous > 0 {
		u.habits.anonymous = w.rng.Float64() < s.Anonymous
	}
	w.behave(&u)
	return u
}

// behave derives what a user does from the habits.
func (w *World) behave(u *user) {
	s, h := w.scenario.Service, u.habits
	u.rate, u.speed = math.Exp(h.rate*s.HeavyTail), math.Exp(h.speed*w.speeds)
	u.buyer = math.Exp(h.buyer*s.Buyers-s.Buyers*s.Buyers/2) / (1 - s.Visitors)
	u.flaky = math.Exp(h.flaky*s.Flaky - s.Flaky*s.Flaky/2)
	if h.visitor {
		u.buyer = 0
	}
	if h.slow {
		u.speed *= 3
	}
}

// drift makes the habits of all the users a bit less like what they were.
func (w *World) drift() {
	for i := range w.users {
		u := &w.users[i]
		kept := math.Exp(-(w.now - u.drifted).Seconds() / time.Duration(w.scenario.Service.Drift).Seconds())
		u.drifted = w.now
		for _, h := range []*float64{&u.habits.rate, &u.habits.speed, &u.habits.buyer, &u.habits.flaky} {
			*h = kept**h + math.Sqrt(1-kept*kept)*w.rng.NormFloat64()
		}
		w.behave(u)
	}
	w.index()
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

const (
	driftInterval = 10 * time.Second
	// hardly multiplies the conversions of the users who just came, or who just converted.
	hardly = 0.2
)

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
		if s.Users != nil {
			s.Users = append(slices.Clip(before.Users), s.Users...)
		}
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
	if w.scenario.Service.Drift > 0 && w.now%driftInterval < dt {
		w.drift()
	}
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
	if w.PerUser {
		t.errors.Users = known(t.errors.Users, w.visited)
		t.latency.Users, t.conversion.Users = known(t.latency.Users, w.timed), known(t.conversion.Users, w.visited)
	}
	out.Samples = map[string]engine.Sample{
		metricErrors: t.errors, metricLatency: t.latency, metricConversion: t.conversion}
	return out
}

// known is what the source of the traces gives to the engine.
func known(users []engine.Outcome, by engine.Identified) []engine.Outcome {
	switch {
	case !by.Enough():
		return nil
	case users == nil:
		return []engine.Outcome{}
	}
	return users
}

// level is how much an effect that builds up is felt.
type level struct{ now, most float64 }

func (l *level) move(e Effect, cause float64, dt time.Duration) float64 {
	toward, slowness := cause, time.Duration(e.Buildup)
	if cause < l.now {
		toward, slowness = max(cause, l.most*e.Lasting), time.Duration(e.Recovery)
	}
	if slowness > 0 {
		toward = l.now + (toward-l.now)*(1-math.Exp(-dt.Seconds()/slowness.Seconds()))
	}
	l.now, l.most = toward, max(l.most, toward)
	if l.now < 0.01 {
		return 0
	}
	return l.now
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
		traffic *= 1 + sc.Swing*math.Sin(2*math.Pi*(sc.SwingStart+since.Seconds()/time.Duration(sc.SwingPeriod).Seconds()))
	}
	for i, e := range sc.Effects {
		from := since
		if e.FromStart {
			from = w.now
		}
		f := e.strengthAt(from, percentage)
		if e.Echo > 0 {
			w.causes[i] = append(w.causes[i], f)
			if n := len(w.causes[i]) - 1 - int(time.Duration(e.Echo)/dt); n >= 0 {
				f = math.Max(f, w.causes[i][n]/2)
			}
		}
		if e.Buildup > 0 || e.Recovery > 0 {
			f = w.levels[i].move(e, f, dt)
		}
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
	if w.now < u.rested || (u.arrived > 0 && w.now < u.arrived+time.Duration(sv.Discovery)) {
		r.converts *= hardly
	}
	if u.broken {
		r.fails = math.Min(1, r.fails*100)
	}
	for _, e := range active {
		touched := r.treated || e.Both || e.Shared
		if !touched || (e.Share > 0 && u.picked >= e.Share) ||
			(e.Only == OnlyAnonymous && !u.habits.anonymous) || (e.Only == OnlyNew && u.arrived == 0) {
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
		if w.PerUser && !u.habits.anonymous {
			s.Users = append(s.Users, engine.Outcome{User: u.id, Treatment: r.treated, Total: total, Bad: bad, Seconds: seconds})
		}
	}
	failed := w.rng.Float64() < r.fails
	if !failed && w.rng.Float64() < r.converts {
		if sv.Sated > 0 {
			u.rested = w.now + time.Duration(w.rng.ExpFloat64()*float64(sv.Sated))
		}
		if sv.ConversionDelay == 0 && sv.ConversionShape == ShapeExponential && sv.ConversionJob == 0 {
			c.Bad++
			converted = 1
		} else {
			at := w.reportedAt(w.now + w.reportedAfter(w.now))
			heap.Push(&w.later, conversion{at, r.treated, u.id, u.habits.anonymous})
		}
	}
	seen(&t.conversion, 1, converted, 0)
	w.visited.Add(!u.habits.anonymous)
	counted := !w.PerUser || u.habits.anonymous // each trace without a user is a user
	if w.PerUser {
		o := engine.Outcome{User: u.id, Treatment: r.treated, Total: 1}
		if u.habits.anonymous {
			o.User = 0
		}
		if failed {
			o.Bad = 1
		}
		t.errors.Users = append(t.errors.Users, o)
	}
	if counted || w.now >= u.failedUntil {
		e.Total++
		if failed {
			e.Bad++
			u.failedUntil = w.now + failureMemory
		}
	}
	if !counted && w.now < u.timedUntil {
		return
	}
	w.timed.Add(!u.habits.anonymous)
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
	for len(w.later) > 0 && w.later[0].at <= w.now {
		c, _ := heap.Pop(&w.later).(conversion)
		if w.PerUser && !c.anonymous {
			s.Users = append(s.Users, engine.Outcome{User: c.user, Treatment: c.treated, Bad: 1})
		}
		if c.treated {
			s.Treatment.Bad++
		} else {
			s.Control.Bad++
		}
	}
}

func (e Effect) strengthAt(since time.Duration, percentage float64) float64 {
	at := time.Duration(e.At)
	if since >= at && e.Period > 0 {
		period := int64((since - at) / time.Duration(e.Period))
		since = at + (since-at)%time.Duration(e.Period)
		since -= e.late(period)
	}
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
