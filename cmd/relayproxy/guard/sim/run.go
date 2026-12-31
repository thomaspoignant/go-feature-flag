package sim

import (
	"math"
	"math/rand/v2"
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

	failedUntil, timedUntil time.Duration
}

// World is the simulated service.
type World struct {
	scenario Scenario
	rng      *rand.Rand
	users    []user
	cum      []float64
	fresh    int
	now      time.Duration
	// PerUser counts a failing user once, see Setup.
	PerUser bool
}

// NewWorld draws the users of the service.
func NewWorld(s Scenario, seed uint64) *World {
	w := &World{scenario: s, rng: rand.New(rand.NewPCG(seed, 0x9e3779b97f4a7c15))} //nolint:gosec // a simulation
	w.users = make([]user, max(s.Service.Users, 1))
	for i := range w.users {
		w.users[i] = w.newUser()
	}
	w.index()
	return w
}

func (w *World) newUser() user {
	s := w.scenario.Service
	return user{
		bucket: w.rng.Float64() * 100, picked: w.rng.Float64(), broken: w.rng.Float64() < s.BrokenUsers,
		rate: math.Exp(w.rng.NormFloat64() * s.HeavyTail), speed: math.Exp(w.rng.NormFloat64() * 0.2),
	}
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

// Step runs the service for dt. since is the time since the first exposed user, negative before.
func (w *World) Step(since time.Duration, dt time.Duration, percentage float64) Tick {
	sc, sv := w.scenario, w.scenario.Service
	traffic := sv.RPS * dt.Seconds()
	if sc.Swing > 0 && sc.SwingPeriod > 0 {
		traffic *= 1 + sc.Swing*math.Sin(2*math.Pi*since.Seconds()/time.Duration(sc.SwingPeriod).Seconds())
	}
	active := make([]Effect, 0, len(sc.Effects))
	strength := make([]float64, 0, len(sc.Effects))
	for _, e := range sc.Effects {
		f := e.strength(since, percentage)
		if f <= 0 {
			continue
		}
		if e.Both && e.Traffic > 0 {
			traffic *= 1 + (e.Traffic-1)*f
		}
		active, strength = append(active, e), append(strength, f)
	}
	w.churn(dt)
	w.now += dt
	errs := engine.Sample{}
	lat := engine.Sample{Bounds: Bounds, Control: engine.Arm{Buckets: make([]float64, len(Bounds))},
		Treatment: engine.Arm{Buckets: make([]float64, len(Bounds))}}
	conv := engine.Sample{}
	out := Tick{}
	for range poisson(w.rng, max(traffic, 0)) {
		u := w.pick()
		treated := u.bucket < percentage
		if treated {
			out.Treatment++
		} else {
			out.Control++
		}
		pErr, slower, pConv, silent := sv.ErrorRate, u.speed, sv.Conversion, 0.0
		if u.broken {
			pErr = math.Min(1, pErr*100)
		}
		harmed := false
		for i, e := range active {
			if !(treated || e.Both || e.Shared) || (e.Share > 0 && u.picked >= e.Share) {
				continue
			}
			f := strength[i]
			pErr += (1 - pErr) * e.Errors * f
			if e.Slower > 0 {
				slower *= 1 + (e.Slower-1)*f
			}
			pConv *= 1 - e.Conversion*f
			silent = math.Max(silent, e.Silent*f)
			harmed = harmed || (!e.Both && sc.Harmful)
		}
		if harmed {
			out.Harmed++
			out.Active = true
		}
		if silent > 0 && w.rng.Float64() < silent {
			continue
		}
		e, l, c := &errs.Control, &lat.Control, &conv.Control
		if treated {
			e, l, c = &errs.Treatment, &lat.Treatment, &conv.Treatment
		}
		c.Total++
		failed := w.rng.Float64() < pErr
		if !failed && w.rng.Float64() < pConv {
			c.Bad++
		}
		if !w.PerUser || w.now >= u.failedUntil {
			e.Total++
			if failed {
				e.Bad++
				u.failedUntil = w.now + failureMemory
			}
		}
		if w.PerUser && w.now < u.timedUntil {
			continue
		}
		u.timedUntil = w.now + timingInterval
		l.Total++
		d := sv.LatencyMS / 1000 * slower * math.Exp(w.rng.NormFloat64()*sv.Spread)
		for i := len(Bounds) - 1; i >= 0 && d <= Bounds[i]; i-- {
			l.Buckets[i]++
		}
	}
	out.Samples = map[string]engine.Sample{"errors": errs, "latency": lat, "conversion": conv}
	return out
}

func (e Effect) strength(since time.Duration, percentage float64) float64 {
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
