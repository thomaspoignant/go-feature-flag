package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"text/tabwriter"
	"time"
)

const (
	// servedAfter is how long a previous percentage may still be served: the polling interval of the evaluation, and
	// the time of a request.
	servedAfter = 2500 * time.Millisecond
	// noticed is how long after the start of the blindness a decision made before it may still be written.
	noticed = 1500 * time.Millisecond

	resumeTimeout = 100 * time.Second
	catchTimeout  = 45 * time.Second
)

// Check is something that must be true whatever breaks.
type Check struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail,omitempty"`
}

// experiment is a guarded release during which something breaks.
type experiment struct {
	name       string
	eval       string        // relay by default
	blindAfter time.Duration // the default of the relay proxy when 0
	run        func(ctx context.Context, c *chaos)
}

type chaos struct {
	*Release
	checks []Check
}

func (c *chaos) check(ok bool, name, format string, args ...any) {
	c.checks = append(c.checks, Check{Name: name, OK: ok, Detail: fmt.Sprintf(format, args...)})
}

var harm = Scenario{Name: "chaos", Kind: faultError, Size: 0.4, Share: 1}

func experiments() []experiment {
	return []experiment{
		{name: "prometheus-killed", blindAfter: 5 * time.Second, run: prometheusKilled},
		{name: "prometheus-killed-end-of-step", run: prometheusKilledLate},
		{name: "relay-killed", run: relayKilled},
		{name: "both-relays-killed", eval: evalInProcess, run: bothRelaysKilled},
		{name: "flag-file-corrupted", run: fileCorrupted},
		{name: "flag-file-locked", run: fileLocked},
		{name: "relay-frozen", run: relayFrozen},
		{name: "network-cut", blindAfter: 5 * time.Second, run: networkCut},
		{name: "network-cut-one-relay", run: networkCutOneRelay},
	}
}

func runChaos(args []string) error {
	fs := flag.NewFlagSet("chaos", flag.ExitOnError)
	setup := setupFlags(fs)
	only := fs.String("only", "", "only the experiments whose name contains this text")
	rps := fs.Float64("rps", 60, "checkouts per second")
	_ = fs.Parse(args)
	setup.Dir = filepath.Join(setup.Dir, "chaos")
	setup.Relays = 2
	setup.Steps, setup.Step = "10,25,50,100", 15*time.Second
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := setup.prepare(ctx); err != nil {
		return err
	}
	var wg sync.WaitGroup
	slots := make(chan struct{}, max(1, setup.Parallel))
	all := experiments()
	results := make([][]Check, len(all))
	for i, e := range all {
		if !strings.Contains(e.name, *only) {
			continue
		}
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			results[i] = e.execute(ctx, *setup, *rps)
			fmt.Fprintf(os.Stderr, "%s %s is over\n", time.Now().Format(time.TimeOnly), e.name)
		})
	}
	wg.Wait()
	return reportChaos(all, results)
}

func reportChaos(all []experiment, results [][]Check) error {
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	failed := 0
	for i, checks := range results {
		for _, c := range checks {
			verdict := "ok"
			if !c.OK {
				verdict = "FAILED"
				failed++
			}
			_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", all[i].name, verdict, c.Name, c.Detail)
		}
	}
	_ = w.Flush()
	if failed > 0 {
		return fmt.Errorf("%d checks failed", failed)
	}
	return nil
}

func (e experiment) execute(ctx context.Context, setup Setup, rps float64) []Check {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if e.eval != "" {
		setup.Eval = e.eval
	}
	setup.BlindAfter = e.blindAfter
	notRun := func(err error) []Check { return []Check{{Name: "runs", Detail: err.Error()}} }
	stack, err := newStack(setup, e.name, Scenario{Name: e.name, Kind: faultNone, RPS: rps}, true)
	if err != nil {
		return notRun(err)
	}
	defer stack.close()
	stack.breakable = true
	r, err := begin(ctx, stack)
	if err != nil {
		return notRun(err)
	}
	c := &chaos{Release: r}
	if !r.waitFor(ctx, resumeTimeout, func(s snapshot) bool { return s.Status == statusRamping }) {
		return notRun(errors.New("the release did not start"))
	}
	sleep(ctx, 5*time.Second)
	e.run(ctx, c)
	sleep(ctx, afterwards/2)
	c.checkServed()
	content, _ := json.MarshalIndent(map[string]any{"checks": c.checks, "timeline": r.history(),
		"decisions": stack.decisions(ctx)}, "", "  ")
	_ = os.WriteFile(filepath.Join(stack.dir, "result.json"), content, 0o600)
	return c.checks
}

// heldDuring checks that the percentage does not climb during a period.
func (c *chaos) heldDuring(ctx context.Context, d time.Duration, name string) {
	from := time.Now()
	sleep(ctx, d)
	highest, before := 0.0, 0.0
	var climbed time.Duration
	for _, s := range c.history() {
		switch {
		case !s.valid:
		case s.At.Before(from.Add(noticed)):
			before = s.Percentage
		case s.Percentage > max(before, highest):
			if climbed == 0 {
				climbed = s.At.Sub(from)
			}
			highest = s.Percentage
		}
	}
	detail := fmt.Sprintf("stays at %g%% for %s", before, d)
	if highest > before {
		detail = fmt.Sprintf("climbs from %g%% to %g%%, first %.1fs after", before, highest, climbed.Seconds())
	}
	c.check(highest <= before, "never climbs "+name, "%s", detail)
}

func (c *chaos) resumes(ctx context.Context) {
	from, start := c.current(), time.Now()
	ok := c.waitFor(ctx, resumeTimeout, func(s snapshot) bool {
		return s.Percentage > from.Percentage && s.Status != statusRolledBack
	})
	now := c.current()
	c.check(ok, "resumes", "from %g%% to %g%% after %.0fs (%s)", from.Percentage, now.Percentage,
		time.Since(start).Seconds(), now.Status)
}

func (c *chaos) breakRelease(ctx context.Context) time.Time {
	if err := c.injectFault(ctx, harm); err != nil {
		c.check(false, "injects the fault", "%v", err)
	}
	return time.Now()
}

func (c *chaos) catches(ctx context.Context, since time.Time, name string) {
	ok := c.waitFor(ctx, catchTimeout, func(s snapshot) bool { return s.Status == statusRolledBack })
	now := c.current()
	c.check(ok, name, "%s %.1fs after, at step %d: %s", now.Status, now.At.Sub(since).Seconds(), now.Step, now.Reason)
}

func (c *chaos) staysRolledBack(ctx context.Context, d time.Duration, name string) {
	sleep(ctx, d)
	now := c.current()
	c.check(now.Status == statusRolledBack, name, "%s at %g%%", now.Status, now.Percentage)
}

func prometheusKilled(ctx context.Context, c *chaos) {
	c.signal(promName, syscall.SIGKILL)
	c.heldDuring(ctx, 40*time.Second, "without Prometheus")
	if err := c.restart(promName); err != nil {
		c.check(false, "restarts Prometheus", "%v", err)
	}
	c.resumes(ctx)
}

// prometheusKilledLate leaves the default blindAfter and kills Prometheus when the step is almost over: nothing but the
// silence of the telemetry can stop the next one.
func prometheusKilledLate(ctx context.Context, c *chaos) {
	c.waitFor(ctx, resumeTimeout, func(s snapshot) bool { return s.Step == 1 })
	sleep(ctx, 12*time.Second)
	prometheusKilled(ctx, c)
}

func relayKilled(ctx context.Context, c *chaos) {
	active := c.active(ctx)
	c.signal(relayName(active), syscall.SIGKILL)
	since := c.breakRelease(ctx)
	c.catches(ctx, since, "the other relay proxy catches the fault")
	if err := c.restart(relayName(active)); err != nil {
		c.check(false, "restarts the relay proxy", "%v", err)
	}
	c.staysRolledBack(ctx, 10*time.Second, "stays rolled back once the relay proxy is back")
}

func bothRelaysKilled(ctx context.Context, c *chaos) {
	for i := range c.relays() {
		c.signal(relayName(i), syscall.SIGKILL)
	}
	c.heldDuring(ctx, 20*time.Second, "without relay proxy")
	for i := range c.relays() {
		if err := c.restart(relayName(i)); err != nil {
			c.check(false, "restarts the relay proxies", "%v", err)
		}
	}
	c.resumes(ctx)
	since := c.breakRelease(ctx)
	c.catches(ctx, since, "catches a fault after the restart")
}

func fileCorrupted(ctx context.Context, c *chaos) {
	good := c.current().content
	if err := c.writeFlags("new-checkout: {variations: [\n\x00 <<<<<<< HEAD"); err != nil {
		c.check(false, "corrupts the file", "%v", err)
	}
	c.heldDuring(ctx, 25*time.Second, "with a corrupted flag file")
	if err := c.writeFlags(string(good)); err != nil {
		c.check(false, "repairs the file", "%v", err)
	}
	c.resumes(ctx)
}

// fileLocked holds the lock of the flag file, like a relay proxy that would be frozen in the middle of a write.
func fileLocked(ctx context.Context, c *chaos) {
	dir, err := os.Open(c.dir)
	if err == nil {
		err = syscall.Flock(int(dir.Fd()), syscall.LOCK_EX) //nolint:gosec // a file descriptor
	}
	if err != nil {
		c.check(false, "locks the file", "%v", err)
		return
	}
	since := c.breakRelease(ctx)
	c.heldDuring(ctx, 30*time.Second, "with a locked flag file")
	now := c.current()
	c.check(now.Status == statusRolledBack, "rolls back although another process holds the lock",
		"%s at %g%%, 30s after the fault", now.Status, now.Percentage)
	_ = dir.Close()
	unlocked := time.Now()
	c.catches(ctx, since, "the rollback is written once the lock is free")
	if at := c.current().At; at.After(unlocked) {
		c.check(at.Sub(unlocked) < 10*time.Second, "at once", "%.1fs after the lock is free", at.Sub(unlocked).Seconds())
	}
}

func relayFrozen(ctx context.Context, c *chaos) {
	active := c.active(ctx)
	c.signal(relayName(active), syscall.SIGSTOP)
	since := c.breakRelease(ctx)
	c.catches(ctx, since, "the other relay proxy catches the fault")
	sleep(ctx, 5*time.Second)
	c.signal(relayName(active), syscall.SIGCONT)
	c.staysRolledBack(ctx, 15*time.Second, "stays rolled back once the relay proxy wakes up")
}

func networkCut(ctx context.Context, c *chaos) {
	for _, l := range c.links {
		l.setCut(true)
	}
	start := time.Now()
	sleep(ctx, 10*time.Second)
	c.breakRelease(ctx)
	c.heldDuring(ctx, 20*time.Second, "while the relay proxies cannot reach Prometheus")
	for _, l := range c.links {
		l.setCut(false)
	}
	since := time.Now()
	c.catches(ctx, since, "catches the fault once the network is back")
	early := 0
	for _, s := range c.history() {
		if s.final() && s.At.After(start) && s.At.Before(since) {
			early++
		}
	}
	c.check(early == 0, "decides nothing while blind", "%d decisions", early)
}

func networkCutOneRelay(ctx context.Context, c *chaos) {
	c.links[c.active(ctx)].setCut(true)
	c.resumes(ctx)
	since := c.breakRelease(ctx)
	c.catches(ctx, since, "the other relay proxy catches the fault")
}
