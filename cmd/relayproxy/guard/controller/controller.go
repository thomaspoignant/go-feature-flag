// Package controller runs the guarded rollouts of the flag files the relay proxy can write.
//
// The flag file is the only state shared by the relay proxies. Each of them may run the controller: a decision is only
// applied to the state it was made from, so the first one to write wins and the others adopt its decision.
package controller

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard/flagfile"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard/plan"
	"go.uber.org/zap"
)

const (
	defaultInterval     = time.Second
	defaultReadInterval = 5 * time.Second
	writeAttempts       = 4
	writeTimeout        = 10 * time.Second
	historySize         = 50
)

var errGone = errors.New("the guarded rollout is no longer in the flag file")

// Target is a flag file that contains guarded rollouts.
type Target struct {
	Flagset string
	Store   guard.Store
	Format  string
	// Refresh makes this relay proxy serve the new content, and its peers too when the decision may be ours.
	Refresh func(ctx context.Context, peers bool)

	id string
}

// Options configures a Controller.
type Options struct {
	Targets []Target
	Open    guard.SourceFactory
	Logger  *zap.Logger
	// Interval is the time between two reads of the telemetry. Default: 1s
	Interval time.Duration
	// ReadInterval is the time between two reads of the flag files. Default: 5s
	ReadInterval time.Duration
	// OnDecision is called after each decision written by this controller.
	OnDecision func(Record)
}

// Record is a decision written to the flag file.
type Record struct {
	At       time.Time         `json:"at"`
	Flagset  string            `json:"flagset"`
	Flag     string            `json:"flag"`
	Rule     string            `json:"rule,omitempty"`
	State    engine.State      `json:"state"`
	Cause    *engine.Evidence  `json:"cause,omitempty"`
	Evidence []engine.Evidence `json:"evidence,omitempty"`
}

// Status is what the controller knows about a release.
type Status struct {
	Flagset  string            `json:"flagset"`
	Flag     string            `json:"flag"`
	Rule     string            `json:"rule,omitempty"`
	From     string            `json:"from"`
	To       string            `json:"to"`
	State    engine.State      `json:"state"`
	Waiting  string            `json:"waiting,omitempty"`
	Evidence []engine.Evidence `json:"evidence,omitempty"`
	Error    string            `json:"error,omitempty"`
	History  []Record          `json:"history,omitempty"`
}

// Controller runs the releases.
type Controller struct {
	opts Options
	now  func() time.Time

	mu       sync.Mutex
	releases map[string]*release
	history  map[string][]Record
	// invalid are the releases that are not watched: they are broken, or their flag is disabled.
	invalid map[string]Status
	// decisions counts the decisions, to tell if a file was read before the last one.
	decisions uint64
	running   sync.WaitGroup
}

type release struct {
	target *Target
	flag   string
	rule   string
	plan   plan.GuardedRollout
	busy   bool
	// unwritten is true until the file has a state for this release.
	unwritten bool
	// decided is the number of the last decision, see Controller.decisions.
	decided  uint64
	engine   *engine.Release
	source   guard.Source
	waiting  string
	evidence []engine.Evidence
	err      error
	// broken is why the guarded rollout of the file is not valid anymore.
	broken error
}

// New returns a controller, Run starts it.
func New(opts Options) *Controller {
	if opts.Interval <= 0 {
		opts.Interval = defaultInterval
	}
	if opts.ReadInterval <= 0 {
		opts.ReadInterval = defaultReadInterval
	}
	if opts.Logger == nil {
		opts.Logger = zap.NewNop()
	}
	opts.Targets = slices.Clone(opts.Targets)
	for i := range opts.Targets {
		opts.Targets[i].id = strconv.Itoa(i)
	}
	return &Controller{opts: opts, now: time.Now, releases: map[string]*release{}, history: map[string][]Record{},
		invalid: map[string]Status{}}
}

// Run watches the releases until the context is canceled. The releases stay on their last approved percentage.
func (c *Controller) Run(ctx context.Context) {
	ticker := time.NewTicker(c.opts.Interval)
	defer ticker.Stop()
	defer c.close()
	c.running.Go(func() { c.follows(ctx) })
	for {
		select {
		case <-ctx.Done():
			c.running.Wait()
			return
		case <-ticker.C:
			c.tick(ctx)
		}
	}
}

// follows reads the flag files regularly, apart from the ticks: a slow store does not blind the controller.
func (c *Controller) follows(ctx context.Context) {
	ticker := time.NewTicker(c.opts.ReadInterval)
	defer ticker.Stop()
	for {
		c.load(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (c *Controller) close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for k := range c.releases {
		c.drop(k)
	}
}

func (t *Target) key(flag, rule string) string {
	return strings.Join([]string{t.id, flag, rule}, "\x00")
}

// load reads the flag files, opens the new releases and follows the changes made by people and other controllers.
func (c *Controller) load(ctx context.Context) {
	for i := range c.opts.Targets {
		t := &c.opts.Targets[i]
		c.mu.Lock()
		since := c.decisions
		c.mu.Unlock()
		readCtx, cancel := context.WithTimeout(ctx, writeTimeout)
		content, _, err := t.Store.Read(readCtx)
		cancel()
		if err != nil {
			// The releases keep being watched with the last known content.
			c.opts.Logger.Error("guarded rollout: impossible to read the flag file",
				zap.String("flagset", t.Flagset), zap.Error(err))
			continue
		}
		found, err := flagfile.Find(content, t.Format)
		if err != nil {
			c.opts.Logger.Error("guarded rollout: invalid flag file", zap.String("flagset", t.Flagset), zap.Error(err))
			continue
		}
		if changed, unknown := c.reconcile(t, found, since); changed {
			t.Refresh(ctx, unknown)
		}
	}
}

// reconcile ignores the releases that were decided after since: what was read may be older than the decision.
// It tells if another state was adopted, and if this controller may have written it without knowing that it succeeded.
func (c *Controller) reconcile(t *Target, found []flagfile.Release, since uint64) (changed, unknown bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	present := map[string]bool{}
	for _, f := range found {
		k := t.key(f.FlagKey, f.Rule)
		present[k] = true
		if r, ok := c.releases[k]; ok && r.decided > since {
			continue
		}
		if f.Err == nil && f.Disabled {
			c.pause(k, t, f)
			continue
		}
		if f.Err != nil {
			changed = c.broken(k, t, f, f.Err) || changed
			continue
		}
		r, ok := c.releases[k]
		differs := ok && !sameState(r.engine.State(), stateOf(f.Plan))
		lost := differs && r.err != nil
		if err := c.follow(k, t, f); err != nil {
			changed = c.broken(k, t, f, err) || changed
			continue
		}
		changed, unknown = changed || differs, unknown || lost
		delete(c.invalid, k)
	}
	for k, r := range c.releases {
		if r.target == t && !present[k] {
			c.drop(k)
		}
	}
	for k := range c.invalid {
		if strings.HasPrefix(k, t.id+"\x00") && !present[k] {
			delete(c.invalid, k)
		}
	}
	return changed, unknown
}

// broken handles a guarded rollout that is not valid. If its release has already started, somebody made a mistake while
// users get the new variation: it is still watched with the previous plan, and can only be rolled back. The
// guard lets go of a rule that somebody has taken over. It tells if another state was adopted: the release is judged
// with what is really served.
func (c *Controller) broken(k string, t *Target, f flagfile.Release, err error) (changed bool) {
	r, ok := c.releases[k]
	if errors.Is(err, flagfile.ErrTakenOver) {
		c.invalidate(k, t, f, err)
		return ok
	}
	if ok && f.Plan.State != nil && !sameState(r.engine.State(), *f.Plan.State) {
		r.commit(*f.Plan.State)
		changed = true
	}
	if !ok || r.unwritten || r.engine.State().Status.Final() {
		c.invalidate(k, t, f, err)
		return changed
	}
	if r.broken == nil || r.broken.Error() != err.Error() {
		c.opts.Logger.Error("guarded rollout: invalid change during the release, it can only be rolled back",
			zap.String("flag", f.FlagKey), zap.String("rule", f.Rule), zap.Error(err))
	}
	r.broken = err
	return changed
}

func (c *Controller) invalidate(k string, t *Target, f flagfile.Release, err error) {
	c.drop(k)
	known := c.invalid[k].Error == err.Error()
	c.invalid[k] = Status{Flagset: t.Flagset, Flag: f.FlagKey, Rule: f.Rule, From: f.Plan.From, To: f.Plan.To,
		State: stateOf(f.Plan), Error: err.Error()}
	if known {
		return // logged once, not each time the file is read
	}
	c.opts.Logger.Error("guarded rollout: the release cannot be watched, it does not start",
		zap.String("flag", f.FlagKey), zap.String("rule", f.Rule), zap.Error(err))
}

// pause forgets a release whose flag is disabled: nobody is evaluated, so there is nothing to watch.
func (c *Controller) pause(k string, t *Target, f flagfile.Release) {
	c.drop(k)
	c.invalid[k] = Status{Flagset: t.Flagset, Flag: f.FlagKey, Rule: f.Rule, From: f.Plan.From, To: f.Plan.To,
		State: stateOf(f.Plan), Waiting: "the flag is disabled"}
}

func (c *Controller) drop(k string) {
	if r, ok := c.releases[k]; ok {
		r.closeSource()
		delete(c.releases, k)
	}
}

func (c *Controller) follow(k string, t *Target, f flagfile.Release) error {
	state := stateOf(f.Plan)
	if r, ok := c.releases[k]; ok && samePlan(r.plan, f.Plan) && !restarted(r, f.Plan) {
		r.broken = nil
		r.unwritten = r.unwritten && f.Plan.State == nil // another controller may have started the release
		if !sameState(r.engine.State(), state) {
			r.commit(state) // written by another controller, or by a person
		}
		return nil
	}
	served := 0.0 // before the plan was edited
	if r, ok := c.releases[k]; ok && !restarted(r, f.Plan) {
		served = r.engine.Served()
	}
	var source guard.Source // none when the release is over
	if !state.Status.Final() {
		var err error
		if source, err = c.opts.Open(t.Flagset, f.FlagKey, f.Plan); err != nil {
			return err
		}
	}
	c.drop(k) // not before: without a new source, the previous release is still watched
	e := engine.NewRelease(f.Plan.Engine(), state, c.opts.Interval)
	e.LimitTo(served) // the end of a probe must not expose more users than before it
	c.releases[k] = &release{target: t, flag: f.FlagKey, rule: f.Rule, plan: f.Plan, source: source, engine: e,
		unwritten: f.Plan.State == nil}
	return nil
}

// restarted is true when a person starts the release again. It must not be judged with what the previous one did.
func restarted(r *release, p plan.GuardedRollout) bool {
	if r.unwritten {
		return false
	}
	return p.State == nil || restarts(r.engine.State(), *p.State)
}

// restarts is true when next is not a step of the same release: a release is only watched before it starts.
func restarts(before, next engine.State) bool {
	return (before.Status.Final() && !next.Status.Final()) ||
		(before.Status != engine.StatusWatching && next.Status == engine.StatusWatching)
}

func stateOf(p plan.GuardedRollout) engine.State {
	if p.State == nil {
		return engine.State{Status: engine.StatusWatching}
	}
	return *p.State
}

func sameState(a, b engine.State) bool {
	// The percentage of the file only has a meaning while the release ramps.
	return a.Status == b.Status && a.Step == b.Step &&
		(a.Status != engine.StatusRamping || a.Percentage == b.Percentage) &&
		a.Since.Truncate(time.Second).Equal(b.Since.Truncate(time.Second))
}

func samePlan(a, b plan.GuardedRollout) bool {
	a.State, b.State = nil, nil
	rawA, errA := json.Marshal(a)
	rawB, errB := json.Marshal(b)
	return errA == nil && errB == nil && bytes.Equal(rawA, rawB)
}

// tick polls every release on its own: a telemetry or a store that hangs does not delay the rollback of another one.
func (c *Controller) tick(ctx context.Context) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, r := range c.releases {
		if r.busy || r.engine.State().Status.Final() {
			continue
		}
		r.busy = true
		c.running.Go(func() {
			defer func() {
				c.mu.Lock()
				defer c.mu.Unlock()
				r.busy = false
			}()
			defer c.survive(r)
			c.step(ctx, r)
		})
	}
}

// survive keeps the relay proxy alive after a bug in a release. It is opened again from the state of the flag file.
func (c *Controller) survive(r *release) {
	p := recover()
	if p == nil {
		return
	}
	c.opts.Logger.Error("guarded rollout: unexpected error, the release is opened again",
		zap.String("flag", r.flag), zap.Any("panic", p), zap.Stack("stack"))
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.releases[r.key()] == r {
		c.drop(r.key())
	}
}

func (r *release) key() string { return r.target.key(r.flag, r.rule) }

// commit follows a state of the file. Nothing is watched once the release is over.
func (r *release) commit(state engine.State) {
	r.engine.Commit(state)
	if state.Status.Final() {
		r.closeSource()
	}
}

func (r *release) closeSource() {
	if r.source != nil {
		r.source.Close()
		r.source = nil
	}
}

func (c *Controller) step(ctx context.Context, r *release) {
	now := c.now()
	if !c.begin(ctx, r, now) {
		return
	}
	c.mu.Lock()
	source := r.source
	c.mu.Unlock()
	if source == nil {
		return // it ended in the meantime
	}
	observation, err := source.Poll(ctx, now)
	observation.At = now
	before, d, broken := c.judge(r, observation, err)
	if err != nil {
		c.opts.Logger.Warn("guarded rollout: impossible to read the telemetry",
			zap.String("flag", r.flag), zap.Error(err))
	}
	if !d.Change || ctx.Err() != nil || (broken && d.Next.Status != engine.StatusRolledBack) {
		return
	}
	d.Next.Since = d.Next.Since.UTC().Truncate(time.Second)
	d.Next.Started = d.Next.Started.UTC().Truncate(time.Second)
	ctx, cancel := context.WithTimeout(ctx, writeTimeout)
	defer cancel()
	c.decide(ctx, r, before, d)
}

func (c *Controller) judge(r *release, o engine.Observation, err error) (
	before engine.State, d engine.Decision, broken bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	before = r.engine.State()
	d = r.engine.Tick(o)
	r.waiting, r.evidence, r.err = d.Waiting, d.Evidence, err
	return before, d, r.broken != nil
}

// begin writes the first state of a release. From then on the rule serves the current variation only, and a relay proxy
// that cannot write its decisions says so before anybody gets the new variation. It is true when the release has begun.
func (c *Controller) begin(ctx context.Context, r *release, now time.Time) bool {
	ctx, cancel := context.WithTimeout(ctx, writeTimeout)
	defer cancel()
	c.mu.Lock()
	before, unwritten := r.engine.State(), r.unwritten
	c.mu.Unlock()
	if !unwritten {
		return true
	}
	c.decide(ctx, r, before, engine.Decision{Next: engine.State{Status: engine.StatusWatching,
		Since: now.UTC().Truncate(time.Second), Reason: "the release starts, the current variation is watched first"}})
	c.mu.Lock()
	defer c.mu.Unlock()
	r.unwritten = r.unwritten && r.err != nil
	return !r.unwritten
}

func (c *Controller) decide(ctx context.Context, r *release, before engine.State, d engine.Decision) {
	log := c.opts.Logger.With(zap.String("flagset", r.target.Flagset), zap.String("flag", r.flag),
		zap.String("rule", r.rule), zap.String("status", string(d.Next.Status)),
		zap.Float64("percentage", d.Next.Percentage), zap.String("reason", d.Next.Reason))
	c.mu.Lock()
	replaced := c.releases[r.key()] != r
	c.mu.Unlock()
	if replaced {
		return // a person changed or restarted the release in the meantime
	}
	final, mine, err := c.write(ctx, r, before, d.Next)
	c.mu.Lock()
	r.err = err
	switch {
	case err != nil:
	case !mine && restarts(before, final):
		c.drop(r.key()) // it is opened again with nothing of what the previous release did
	default:
		r.commit(final)
		c.decisions++
		r.decided = c.decisions
	}
	c.mu.Unlock()
	switch {
	case err != nil:
		log.Error("guarded rollout: impossible to write the decision, it will be retried", zap.Error(err))
	case !mine:
		// It may also be our own decision, whose write was reported as failed.
		r.target.Refresh(ctx, true)
		log.Info("guarded rollout: another controller already decided", zap.String("adopted", string(final.Status)))
	default:
		r.target.Refresh(ctx, true)
		log.Info("guarded rollout: decision", zap.Any("cause", d.Cause))
		c.remember(r, Record{At: d.Next.Since, Flagset: r.target.Flagset, Flag: r.flag, Rule: r.rule,
			State: d.Next, Cause: d.Cause, Evidence: d.Evidence})
	}
}

func (c *Controller) remember(r *release, rec Record) {
	c.mu.Lock()
	k := r.key()
	c.history[k] = append(c.history[k], rec)
	c.history[k] = c.history[k][max(0, len(c.history[k])-historySize):]
	c.mu.Unlock()
	if c.opts.OnDecision != nil {
		c.opts.OnDecision(rec)
	}
}

// write applies next to the current content of the file and returns the state that the file has in the end. When the
// state of the file is not the one the decision was made from, the file wins, except for a rollback: undoing a
// release is always right as long as it is not over. mine is false when another controller decided.
func (c *Controller) write(ctx context.Context, r *release, before, next engine.State) (
	final engine.State, mine bool, err error) {
	for range writeAttempts {
		var content, updated []byte
		var revision string
		content, revision, err = r.target.Store.Read(ctx)
		if err != nil {
			return before, false, err
		}
		current, findErr := inFile(content, r)
		undo := next.Status == engine.StatusRolledBack && !current.Status.Final()
		if findErr != nil && (!undo || errors.Is(findErr, errGone) || errors.Is(findErr, flagfile.ErrTakenOver)) {
			return before, false, findErr
		}
		if !sameState(current, before) && !undo {
			return current, false, nil
		}
		updated, err = flagfile.Apply(content, r.target.Format, r.flag, r.rule, next)
		if err != nil {
			return before, false, err
		}
		err = r.target.Store.Write(ctx, updated, revision, message(r, next))
		if err == nil {
			return next, true, nil
		}
		if !errors.Is(err, guard.ErrConflict) {
			return before, false, err
		}
	}
	return before, false, err
}

// inFile returns the state of the release in the file.
func inFile(content []byte, r *release) (engine.State, error) {
	found, err := flagfile.Find(content, r.target.Format)
	if err != nil {
		return engine.State{}, err
	}
	for _, f := range found {
		if f.FlagKey != r.flag || f.Rule != r.rule {
			continue
		}
		if f.Err == nil && !samePlan(f.Plan, r.plan) {
			return stateOf(f.Plan), errors.New("the guarded rollout was modified, the decision does not apply anymore")
		}
		return stateOf(f.Plan), f.Err
	}
	return engine.State{}, errGone
}

func message(r *release, next engine.State) string {
	action := fmt.Sprintf("serve %s to %g%%", r.plan.To, next.Percentage)
	switch next.Status {
	case engine.StatusRolledBack:
		action = "roll back to " + r.plan.From
	case engine.StatusCompleted:
		action = "complete the release of " + r.plan.To
	case engine.StatusProbing:
		action = "withdraw " + r.plan.To + " for a moment"
	default:
	}
	return fmt.Sprintf("guard(%s): %s\n\n%s", r.flag, action, next.Reason)
}

// Statuses returns the releases, sorted by flagset, flag and rule.
func (c *Controller) Statuses() []Status {
	c.mu.Lock()
	defer c.mu.Unlock()
	all := maps.Clone(c.invalid)
	for k, r := range c.releases {
		s := Status{Flagset: r.target.Flagset, Flag: r.flag, Rule: r.rule, From: r.plan.From,
			To: r.plan.To, State: r.engine.State(), Waiting: r.waiting, Evidence: slices.Clone(r.evidence),
			History: slices.Clone(c.history[k])}
		if err := cmp.Or(r.broken, r.err); err != nil {
			s.Error = err.Error()
		}
		all[k] = s
	}
	out := make([]Status, 0, len(all))
	for _, k := range slices.Sorted(maps.Keys(all)) {
		out = append(out, all[k])
	}
	return out
}
