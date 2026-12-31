//go:build js && wasm

// Command playground exposes the engine and the simulator to a web page: the page runs the code of the relay proxy.
//
//	GOOS=js GOARCH=wasm go build -ldflags="-s -w" -o guard.wasm ./cmd/relayproxy/guard/playground
package main

import (
	"encoding/json"
	"math/rand/v2"
	"syscall/js"
	"time"

	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard/sim"
)

type request struct {
	Scenario     sim.Scenario `json:"scenario"`
	StepDuration sim.Duration `json:"stepDuration"`
	Traces       bool         `json:"traces"`
	Seed         uint64       `json:"seed"`
	Policy       string       `json:"policy"`
	Limit        sim.Duration `json:"limit"`
	// Healthy asks for that many random harmless releases instead of the scenario.
	Healthy int `json:"healthy"`
}

type point struct {
	Percentage float64    `json:"p"`
	Errors     [4]float64 `json:"e"` // total and bad of the old variation, then of the new one
	Slow       [4]float64 `json:"l"` // same with the requests over the threshold
	Harmed     float64    `json:"h"`
	Waiting    string     `json:"w,omitempty"`
}

type event struct {
	Second int          `json:"t"`
	State  engine.State `json:"state"`
}

type response struct {
	Result sim.Result `json:"result"`
	Points []point    `json:"points,omitempty"`
	Events []event    `json:"events,omitempty"`
	Undone int        `json:"undone"`
	Runs   int        `json:"runs"`
}

func main() {
	js.Global().Set("guardRun", js.FuncOf(func(_ js.Value, args []js.Value) any {
		var r request
		if err := json.Unmarshal([]byte(args[0].String()), &r); err != nil {
			return `{"error":` + quote(err.Error()) + `}`
		}
		raw, err := json.Marshal(run(r))
		if err != nil {
			return `{"error":` + quote(err.Error()) + `}`
		}
		return string(raw)
	}))
	js.Global().Call("guardReady")
	select {}
}

func quote(s string) string {
	raw, _ := json.Marshal(s)
	return string(raw)
}

func run(r request) response {
	setup := sim.Setup{StepDuration: time.Duration(r.StepDuration), PerUser: r.Traces}.WithDefaults()
	limit := time.Duration(r.Limit)
	if limit == 0 {
		limit = time.Hour
	}
	out := response{}
	if r.Healthy > 0 {
		for i := range r.Healthy {
			seed := r.Seed + uint64(i) //nolint:gosec // an index
			s := sim.Healthy(rand.New(rand.NewPCG(seed, 7)))
			res := sim.Run(s, setup, sim.NewGuarded(setup), seed, limit, nil)
			out.Runs++
			if res.RolledBack {
				out.Undone++
			}
		}
		return out
	}
	var policy sim.Policy
	guarded := sim.NewGuarded(setup)
	switch r.Policy {
	case "clock":
		policy = &sim.Clock{Setup: setup}
	case "pager":
		policy = sim.NewPager(setup)
	default:
		policy = guarded
	}
	slow := threshold(r.Scenario.Service)
	last := engine.State{}
	record := func(at time.Time, t sim.Tick, percentage float64) {
		p := point{Percentage: percentage, Harmed: t.Harmed}
		e, l := t.Samples["errors"], t.Samples["latency"]
		p.Errors = [4]float64{e.Control.Total, e.Control.Bad, e.Treatment.Total, e.Treatment.Bad}
		p.Slow = [4]float64{l.Control.Total, l.Control.Total - l.Control.Buckets[slow],
			l.Treatment.Total, l.Treatment.Total - l.Treatment.Buckets[slow]}
		if policy == sim.Policy(guarded) {
			p.Waiting = guarded.Last.Waiting
			if s := guarded.Release.State(); s != last {
				last = s
				out.Events = append(out.Events, event{int(at.Sub(sim.Epoch).Seconds()), s})
			}
		}
		out.Points = append(out.Points, p)
	}
	out.Result = sim.Run(r.Scenario, setup, policy, r.Seed, limit, record)
	if policy == sim.Policy(guarded) {
		if s := guarded.Release.State(); s != last {
			out.Events = append(out.Events, event{int(s.Since.Sub(sim.Epoch).Seconds()), s})
		}
	}
	return out
}

// threshold is the first bucket over 3 times the median.
func threshold(s sim.Service) int {
	for i, b := range sim.Bounds {
		if b >= 3*s.LatencyMS/1000 {
			return i
		}
	}
	return len(sim.Bounds) - 1
}
