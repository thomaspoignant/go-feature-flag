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
	harsh := flag.Bool("harsh", false, "draw the harsher catalogue")
	people := flag.Bool("people", false, "draw the catalogue of users who are unlike each other")
	tough := flag.Bool("tough", false, "draw the catalogue of what is easy to blame or to miss")
	relays := flag.Int("relays", 1, "number of controllers that run the release")
	restart := flag.Duration("restart", 0, "restart a controller that long after the first probe")
	restartEvery := flag.Duration("restart-every", 0, "restart a controller that often")
	unnamed := flag.Duration("unnamed", 0, "how long the traces do not say who the users are, each time")
	unnamedEvery := flag.Duration("unnamed-every", 3*time.Minute, "how often that happens")
	skew := flag.Duration("skew", 0, "how much the clock of each controller is ahead of the next one")
	dies := flag.Duration("dies", 0, "stop the first controller that long after the first probe")
	scrape := flag.Duration("scrape", 0, "time between two scrapes of the telemetry, 0 reads it each second")
	verbose := flag.Bool("v", false, "print the releases that went wrong")
	scenarios := flag.String("scenarios", "", "JSON array of scenarios to run instead of the generated ones")
	out := flag.String("out", "", "write the results as JSON")
	limit := flag.Duration("limit", time.Hour, "how long a release is followed")
	flag.Parse()

	setup := sim.Setup{StepDuration: *step, PerUser: *perUser, Scrape: *scrape,
		Relays: *relays, Restart: *restart, Skew: *skew, Dies: *dies,
		RestartEvery: *restartEvery, Unnamed: *unnamed, UnnamedEvery: *unnamedEvery}.WithDefaults()
	var jobs []job
	if *scenarios != "" {
		jobs = readJobs(*scenarios, *seed)
	} else {
		jobs = drawJobs(*harsh, *people, *tough, *healthy, *faulty, *seed)
	}
	results := make([]sim.Result, len(jobs))
	var wg sync.WaitGroup
	next := make(chan int)
	for range runtime.NumCPU() {
		wg.Go(func() {
			for i := range next {
				results[i] = sim.Run(jobs[i].scenario, setup, newPolicy(*policy, setup), jobs[i].seed, *limit, nil)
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

func newPolicy(name string, setup sim.Setup) sim.Policy {
	switch {
	case name == "clock":
		return &sim.Clock{Setup: setup}
	case name == "pager":
		return sim.NewPager(setup)
	case setup.Relays > 1 || setup.Restart > 0 || setup.RestartEvery > 0 || setup.Dies > 0:
		return sim.NewRelays(setup)
	default:
		return sim.NewGuarded(setup)
	}
}

func readJobs(file string, seed uint64) []job {
	raw, err := os.ReadFile(file)
	if err != nil {
		panic(err)
	}
	var all []sim.Scenario
	if err := json.Unmarshal(raw, &all); err != nil {
		panic(err)
	}
	jobs := make([]job, 0, len(all))
	for i, s := range all {
		group := "healthy"
		if s.Harmful {
			group = s.Name
		}
		jobs = append(jobs, job{s, seed + uint64(i), group})
	}
	return jobs
}

func drawJobs(harsh, people, tough bool, healthy, faulty int, seed uint64) []job {
	healthyOf, faultyOf, faults := sim.Healthy, sim.Faulty, sim.Faults
	if harsh {
		healthyOf, faultyOf, faults = sim.HarshHealthy, sim.HarshFaulty, sim.HarshFaults
	}
	if people {
		healthyOf, faultyOf, faults = sim.PeopleHealthy, sim.PeopleFaulty, sim.HarshFaults
	}
	if tough {
		healthyOf, faultyOf, faults = sim.PeopleHealthy, sim.ToughFaulty, sim.ToughFaults
	}
	draw := func(s, stream uint64) *rand.Rand {
		return rand.New(rand.NewPCG(s, stream)) //nolint:gosec // a simulation that can be repeated
	}
	jobs := make([]job, 0, healthy+faulty*len(faults))
	for i := range healthy {
		s := seed<<32 + uint64(i)
		if tough {
			family := sim.ToughHarmless[i%len(sim.ToughHarmless)]
			jobs = append(jobs, job{sim.ToughHealthy(draw(s, 1), family), s, "healthy " + family})
			continue
		}
		jobs = append(jobs, job{healthyOf(draw(s, 1)), s, "healthy"})
	}
	for f, family := range faults {
		for i := range faulty {
			s := seed<<32 + uint64(f+1)<<24 + uint64(i)
			jobs = append(jobs, job{faultyOf(draw(s, 2), family), s, family})
		}
	}
	return jobs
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
	fmt.Printf("%-14s %6s %8s %7s %7s %8s %7s %7s %7s %9s %8s %7s\n", "group", "runs", "undone", "done", "stuck",
		"probed", "p50 s", "p90 s", "max s", "exposed%", "harmed", "length")
	for _, g := range groups {
		var secs, exposed, harmed, length []float64
		back, done, stuck, probed, n := 0, 0, 0, 0, 0
		for _, i := range by[g] {
			r := results[i]
			if r.Harmful && !r.Struck {
				continue
			}
			n++
			length = append(length, r.Length.Minutes())
			if r.Probes > 0 {
				probed++
			}
			switch {
			case r.RolledBack:
				back++
				secs, exposed = append(secs, r.Seconds), append(exposed, r.Exposed)
				harmed = append(harmed, r.Harmed)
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
		fmt.Printf("%-14s %6d %8d %7d %7d %8d %7.0f %7.0f %7.0f %9.1f %8.0f %7.1f\n", g, n, back, done, stuck, probed,
			quantile(secs, 0.5), quantile(secs, 0.9), quantile(secs, 1), quantile(exposed, 0.5), quantile(harmed, 0.5),
			quantile(length, 0.5))
	}
}

func quantile(v []float64, q float64) float64 {
	if len(v) == 0 {
		return 0
	}
	slices.Sort(v)
	return v[int(q*float64(len(v)-1))]
}
