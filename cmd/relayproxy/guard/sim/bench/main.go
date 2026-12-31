// Command bench runs thousands of simulated releases and prints how often, and how fast, they are undone.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"math/rand/v2"
	"os"
	"runtime"
	"slices"
	"sync"
	"time"

	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard/sim"
)

type job struct {
	scenario sim.Scenario
	seed     uint64
	group    string
}

func main() {
	healthy := flag.Int("healthy", 1000, "number of harmless releases")
	faulty := flag.Int("faulty", 100, "number of harmful releases per family")
	seed := flag.Uint64("seed", 1, "seed")
	policy := flag.String("policy", "guard", "guard, clock or pager")
	step := flag.Duration("step", 2*time.Minute, "duration of a step")
	perUser := flag.Bool("traces", false, "telemetry from traces that carry the user, instead of counters")
	verbose := flag.Bool("v", false, "print the releases that went wrong")
	scenarios := flag.String("scenarios", "", "JSON array of scenarios to run instead of the generated ones")
	out := flag.String("out", "", "write the results as JSON")
	flag.Parse()

	setup := sim.Setup{StepDuration: *step, PerUser: *perUser}.WithDefaults()
	var jobs []job
	if *scenarios != "" {
		raw, err := os.ReadFile(*scenarios)
		if err != nil {
			panic(err)
		}
		var all []sim.Scenario
		if err := json.Unmarshal(raw, &all); err != nil {
			panic(err)
		}
		for i, s := range all {
			group := "healthy"
			if s.Harmful {
				group = s.Name
			}
			jobs = append(jobs, job{s, *seed + uint64(i), group})
		}
	} else {
		for i := range *healthy {
			s := *seed<<32 + uint64(i)
			jobs = append(jobs, job{sim.Healthy(rand.New(rand.NewPCG(s, 1))), s, "healthy"})
		}
		for f, family := range sim.Faults {
			for i := range *faulty {
				s := *seed<<32 + uint64(f+1)<<24 + uint64(i)
				jobs = append(jobs, job{sim.Faulty(rand.New(rand.NewPCG(s, 2)), family), s, family})
			}
		}
	}
	results := make([]sim.Result, len(jobs))
	var wg sync.WaitGroup
	next := make(chan int)
	for range runtime.NumCPU() {
		wg.Go(func() {
			for i := range next {
				var p sim.Policy
				limit := 60 * time.Minute
				switch *policy {
				case "clock":
					p = &sim.Clock{Setup: setup}
				case "pager":
					p = sim.NewPager(setup)
				default:
					p = sim.NewGuarded(setup)
				}
				results[i] = sim.Run(jobs[i].scenario, setup, p, jobs[i].seed, limit, nil)
			}
		})
	}
	for i := range jobs {
		next <- i
	}
	close(next)
	wg.Wait()
	report(jobs, results, *verbose)
	if *out != "" {
		raw, _ := json.Marshal(results)
		if err := os.WriteFile(*out, raw, 0o600); err != nil {
			panic(err)
		}
	}
}

func report(jobs []job, results []sim.Result, verbose bool) {
	var groups []string
	by := map[string][]int{}
	for i, j := range jobs {
		if _, ok := by[j.group]; !ok {
			groups = append(groups, j.group)
		}
		by[j.group] = append(by[j.group], i)
	}
	fmt.Printf("%-12s %6s %8s %7s %7s %8s %7s %7s %7s %9s\n", "group", "runs", "undone", "done", "stuck", "probed", "p50 s", "p90 s", "max s", "exposed%")
	for _, g := range groups {
		var secs, exposed []float64
		back, done, stuck, probed, n := 0, 0, 0, 0, 0
		for _, i := range by[g] {
			r := results[i]
			if r.Harmful && !r.Struck {
				continue
			}
			n++
			if r.Probes > 0 {
				probed++
			}
			switch {
			case r.RolledBack:
				back++
				secs, exposed = append(secs, r.Seconds), append(exposed, r.Exposed)
			case r.Completed:
				done++
			default:
				stuck++
			}
			if verbose && (r.RolledBack != r.Harmful || (!r.RolledBack && !r.Completed)) {
				s, _ := json.Marshal(jobs[i].scenario)
				fmt.Printf("  seed=%d %+v\n    %s\n", jobs[i].seed, r, s)
			}
		}
		fmt.Printf("%-12s %6d %8d %7d %7d %8d %7.0f %7.0f %7.0f %9.1f\n", g, n, back, done, stuck, probed,
			quantile(secs, 0.5), quantile(secs, 0.9), quantile(secs, 1), quantile(exposed, 0.5))
	}
}

func quantile(v []float64, q float64) float64 {
	if len(v) == 0 {
		return 0
	}
	slices.Sort(v)
	return v[int(q*float64(len(v)-1))]
}
