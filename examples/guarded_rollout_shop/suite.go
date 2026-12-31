package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"text/tabwriter"
	"time"
)

func runSuite(args []string) error {
	fs := flag.NewFlagSet("suite", flag.ExitOnError)
	setup := setupFlags(fs)
	path := fs.String("scenarios", "scenarios-dev.json", "file of the scenarios")
	policies := fs.String("policies", policyGuard+","+policyClock, "ways to release: guard, clock")
	only := fs.String("only", "", "only the scenarios whose name contains this text")
	_ = fs.Parse(args)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	scenarios, err := readScenarios(*path)
	if err != nil {
		return err
	}
	scenarios = slices.DeleteFunc(scenarios, func(s Scenario) bool { return !strings.Contains(s.Name, *only) })
	if err := setup.prepare(ctx); err != nil {
		return err
	}
	results := runAll(ctx, *setup, scenarios, strings.Split(*policies, ","))
	content, err := json.MarshalIndent(results, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(setup.Dir, "results.json"), content, 0o600); err != nil {
		return err
	}
	if !setup.Quiet {
		printReleases(results)
	}
	printAggregates(results)
	return ctx.Err()
}

func runAll(ctx context.Context, setup Setup, scenarios []Scenario, policies []string) []Result {
	var mu sync.Mutex
	var results []Result
	var wg sync.WaitGroup
	slots := make(chan struct{}, max(1, setup.Parallel))
	for _, policy := range policies {
		for i, s := range scenarios {
			s.Onset *= setup.Seconds
			wg.Go(func() {
				slots <- struct{}{}
				defer func() { <-slots }()
				if ctx.Err() != nil {
					return
				}
				got := runRelease(ctx, setup, fmt.Sprintf("%02d-%s", i, policy), s, policy)
				mu.Lock()
				defer mu.Unlock()
				results = append(results, got...)
				if !setup.Quiet {
					fmt.Fprintf(os.Stderr, "%s %-28s %-6s %s %s\n", time.Now().Format(time.TimeOnly), s.Name,
						policy, got[0].Outcome, got[0].Error)
				}
			})
		}
	}
	wg.Wait()
	order := map[string]int{}
	for i, s := range scenarios {
		order[s.Name] = i
	}
	slices.SortStableFunc(results, func(a, b Result) int {
		if d := order[a.Scenario.Name] - order[b.Scenario.Name]; d != 0 {
			return d
		}
		return strings.Compare(b.Policy, a.Policy)
	})
	return results
}

// runRelease makes a release and measures it. The clock-only one also gives the result with an alert and a person.
func runRelease(ctx context.Context, setup Setup, name string, s Scenario, policy string) []Result {
	out := Result{Policy: policy, Scenario: s}
	fail := func(err error) []Result {
		out.Outcome, out.Error = "failed", err.Error()
		return []Result{out}
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stack, err := newStack(setup, name, s, policy == policyGuard)
	if err != nil {
		return fail(err)
	}
	defer stack.close()
	r, err := begin(ctx, stack)
	if err != nil {
		return fail(err)
	}
	if policy == policyGuard {
		r.waitFor(ctx, setup.Max, snapshot.final)
		out.Decisions = stack.decisions(ctx)
	} else {
		sleep(ctx, setup.Baseline+stack.clockDuration()+tail*time.Second)
	}
	sleep(ctx, afterwards)
	all, err := readTruth(stack.truthFile())
	if err != nil {
		return fail(err)
	}
	out.measure(all, r.started)
	if policy == policyGuard {
		out.measureTimeline(r.history(), r.started)
		return []Result{out}
	}
	out.Outcome, out.MaxPercent = statusCompleted, 100
	out.Seconds = time.Since(r.started).Seconds()
	return []Result{out, withPerson(out, all, r.started)}
}

func sleep(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

func printReleases(results []Result) {
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(w, "scenario\tpolicy\toutcome\tharm\tdecided after\tharmed requests\tin 10 minutes\texposed users\treason")
	for _, r := range results {
		harm, decided := "-", "-"
		if r.Harmed {
			harm = fmt.Sprintf("%.1fs", r.HarmSeconds)
			if r.StillHarming {
				harm += ", goes on"
			}
		}
		if r.Harmed && r.Outcome == statusRolledBack {
			decided = fmt.Sprintf("%.1fs", r.Detection)
		}
		_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%d\t%d\t%.0f%%\t%s\n", r.Scenario.Name, r.Policy, r.Outcome, harm,
			decided, r.HarmedRequests, r.Projected, 100*r.Exposed, r.Reason+r.Error)
	}
	_ = w.Flush()
	fmt.Println()
}

// printAggregates never names a scenario: the withheld ones stay unknown.
func printAggregates(results []Result) {
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(w, "policy\tharmful releases\trolled back\tstill harming at the end\tharm, median\tharm, worst\t"+
		"harmed requests in 10 minutes\tharmless releases\tundone by mistake\tunfinished\tfailed to run")
	for _, policy := range []string{policyGuard, policyClock, policyAlert} {
		if a := aggregate(results, policy); a.releases > 0 {
			_, _ = fmt.Fprintf(w, "%s\t%d\t%d\t%d\t%.1fs\t%.1fs\t%d\t%d\t%d\t%d\t%d\n", policy, a.harmful, a.caught,
				a.harming, median(a.harm), slices.Max(append(a.harm, 0)), a.requests, a.harmless, a.mistakes,
				a.unfinished, a.failed)
		}
	}
	_ = w.Flush()
}

type aggregates struct {
	releases, harmful, caught, harming, requests, harmless, mistakes, unfinished, failed int

	harm []float64
}

func aggregate(results []Result, policy string) aggregates {
	var a aggregates
	for _, r := range results {
		if r.Policy != policy {
			continue
		}
		a.releases++
		undone := r.Outcome == statusRolledBack
		switch {
		case r.Error != "":
			a.failed++
		case r.Scenario.Harmful():
			a.harmful++
			a.requests += r.Projected
			a.harm = append(a.harm, r.HarmSeconds)
			if undone {
				a.caught++
			}
			if r.StillHarming {
				a.harming++
			}
		default:
			a.harmless++
			if undone {
				a.mistakes++
			}
		}
		if r.Outcome == "unfinished" {
			a.unfinished++
		}
	}
	return a
}

func median(all []float64) float64 {
	if len(all) == 0 {
		return 0
	}
	sorted := slices.Sorted(slices.Values(all))
	return (sorted[(len(sorted)-1)/2] + sorted[len(sorted)/2]) / 2
}
