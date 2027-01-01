// Package prove replays users through a vendor's own evaluator and through this service, and lists every difference.
package prove

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors"
)

// Outcome is an answer as an application sees it, written the same way for both sides.
type Outcome struct {
	Value     any    `json:"value"`
	Variation string `json:"variation,omitempty"`
	Reason    string `json:"reason,omitempty"`
}

// Evaluator is the vendor's own evaluator loaded with a native definition. It is used by one goroutine.
type Evaluator interface {
	Evaluate(flag string, ctx map[string]any) Outcome
	Close()
}

// Skipper is implemented by an Evaluator that knows that some answers cannot be compared: random draws, or a case where
// the evaluator is alone against the other SDKs of the vendor. Those answers are counted apart, never as identical.
type Skipper interface {
	// Skip says why the answer of a flag is not compared for a user, or returns an empty text. With sdk, the answers
	// of the SDK for both documents are still compared.
	Skip(flag string, user map[string]any) (why string, sdk bool)
}

// ReasonText is implemented by the references whose reasons are texts for people. Another reason with the same value is
// still a difference, but it changes nothing for an application. See FlagReport.OnlyReason.
type ReasonText interface {
	ReasonIsText()
}

// Drawn is the reason of a Skipper for the answers that the vendor draws at random each time.
const Drawn = "the answer is drawn at random at each evaluation"

// Loner is implemented by the evaluators that answer every flag at once, to answer for one flag only.
type Loner interface {
	// Alone tells if it is possible with this document.
	Alone() bool
	EvaluateAlone(flag string, user map[string]any) Outcome
}

// ask gives the answer of an evaluator. alone tells that no other flag will be asked for this user.
func ask(e Evaluator, flag string, user map[string]any, alone bool) Outcome {
	if l, ok := e.(Loner); ok && alone && l.Alone() {
		return l.EvaluateAlone(flag, user)
	}
	return e.Evaluate(flag, user)
}

// Sender is implemented by the references whose SDKs do not take every JSON value. The aimed users only have what an
// application can send: the others would show differences that nobody can meet.
type Sender interface {
	// Sends tells if a user can have a value at a place, given by the names of the objects and then of the attribute.
	Sends(place []string, value any) bool
}

// Peer is implemented by the references of the vendors whose evaluators do not all agree, when the context says which
// one is wanted.
type Peer interface {
	// Peer writes in a user of the operator the evaluator that this reference runs, so that our engine answers like it.
	// It must not change the user it receives.
	Peer(user map[string]any) map[string]any
}

// ErrTooLong is for the documents that the evaluator of the vendor cannot load in a reasonable time.
var ErrTooLong = errors.New("the evaluator of the vendor would take too long")

// Reference gives access to the vendor's own evaluator. It must not use the engine nor the importer.
type Reference interface {
	Vendor() string
	// Version names the evaluator, for the report.
	Version() string
	New(raw []byte) (Evaluator, error)
	// Normalize writes an answer of our engine the way Evaluate writes the vendor's.
	Normalize(file *flagfile.File, flag string, a engine.Answer) Outcome
	// Contexts returns a generator of users aimed at the flags: its values come from the conditions of the native
	// definition (and just around them), so that every rule gets matched.
	Contexts(raw []byte) (func(r *rand.Rand) map[string]any, error)
	// RandomEnvironment generates a native definition using every feature of the vendor.
	RandomEnvironment(r *rand.Rand, flags int) []byte
}

var references = map[string]Reference{} //nolint:gochecknoglobals

// Register adds a reference. It is called by package reference/all.
func Register(r Reference) { references[r.Vendor()] = r }

// Get returns the reference of a vendor.
func Get(vendor string) (Reference, error) {
	if r, ok := references[vendor]; ok {
		return r, nil
	}
	return nil, fmt.Errorf("no evaluator to compare with for vendor %q", vendor)
}

// Options of Run.
type Options struct {
	// Raw is the native definition, given to the vendor's evaluator.
	Raw []byte
	// File is the imported file, given to our engine. When nil, Raw is imported and goes through YAML.
	File *flagfile.File
	// Users are replayed first; then Random users are generated from Seed.
	Users  []map[string]any
	Random int
	Seed   uint64
	// MaxDifferences is how many differences are detailed, 20 by default. All of them are counted.
	MaxDifferences int
	Workers        int
	// Aim is the work spent, after the random users, on users aimed at the rules and variations not reached yet. 1, the
	// default, is about as long as the random users at most. A negative number, or no random user, turns it off.
	Aim float64
	// OnlyDifferences leaves NeverServed and Unreached empty: with thousands of rules, they take longer than the
	// comparison. No user is aimed.
	OnlyDifferences bool
	// Rendered tells that Raw is the document made from File, and not an original. What the import makes from it can
	// then be written in another way: FlagReport.Changed only has the flags that are drawn at random, or that give
	// another answer to one of the users who were not compared, and the names of the variations do not count.
	Rendered bool
}

// Difference is an answer that would change for a user.
type Difference struct {
	Flag string `json:"flag"`
	// Path is "engine" when our engine evaluates, "sdk" when the vendor's SDK evaluates the document we serve.
	Path     string         `json:"path"`
	User     map[string]any `json:"user"`
	Expected Outcome        `json:"expected"`
	Got      Outcome        `json:"got"`
	Why      string         `json:"why"`
	number   int            // of the user
}

// FlagReport is the result for a flag.
type FlagReport struct {
	Compared  int64 `json:"compared"`
	Different int64 `json:"different"`
	// OnlyReason counts the differences that have the same value and variation, for the vendors with a ReasonText.
	OnlyReason int64 `json:"onlyReason,omitempty"`
	// NeverServed lists the rules and variations that were compared for no user: they are not proven. "rule 1 (left
	// out)" stands for the users who match a rule, and get nothing from its split.
	NeverServed []string `json:"neverServed,omitempty"`
	// Unreached says why no user reached a part of the flag. It has everything in NeverServed, and also the variations
	// of weight 0 and the flags that are off.
	Unreached []Unreached `json:"unreached,omitempty"`
	// NotCompared counts the answers that could not be compared, by reason. See Skipper.
	NotCompared map[string]int64 `json:"notCompared,omitempty"`
	// Changed lists what is not as the import makes it from Options.Raw, when some answers were not compared, or when no
	// compared user reached a part of the flag: the flag itself, or what it needs, like "the segment \"beta\"". Maybe no
	// user showed an error there, so the flag is in Report.Incomplete. It is empty when every part was compared.
	Changed []string `json:"changed,omitempty"`
	// UnreachedBefore lists the parts of the flag in Options.Raw that no compared user reached, when it is not the same
	// flag in Options.File: a rule that is no longer there is not in Unreached.
	UnreachedBefore []string `json:"unreachedBefore,omitempty"`
	// ValuesNotTried counts the values of the conditions of this flag that no compared user had, by reason. See
	// Report.Values.
	ValuesNotTried map[string]int64 `json:"valuesNotTried,omitempty"`
	engine         int64            // the answers of our engine that were compared
}

// Report is the result of Run.
type Report struct {
	Vendor    string `json:"vendor"`
	Reference string `json:"reference"`
	Users     int64  `json:"users"`
	Aimed     int64  `json:"aimed,omitempty"` // users aimed at a part not reached yet, among Users
	// Beside counts the users who have a value of a condition or one beside it, among Users. Values counts the values of
	// the conditions, and ValuesTried the ones that such a user had when the answer of the flag depends on it.
	Beside         int64                  `json:"beside,omitempty"`
	Values         int64                  `json:"values,omitempty"`
	ValuesTried    int64                  `json:"valuesTried,omitempty"`
	UsersIdentical int64                  `json:"usersIdentical"`
	Answers        int64                  `json:"answers"`
	Identical      int64                  `json:"identical"`
	NotCompared    int64                  `json:"notCompared,omitempty"`
	Flags          map[string]*FlagReport `json:"flags"`
	Differences    []Difference           `json:"differences,omitempty"`
	// Visibility has the settings that say which browsers and phones receive a flag, when they are not the same.
	Visibility []VisibilityDifference `json:"visibility,omitempty"`
	// Incomplete lists the flags that were not compared at all, or not for every user because the evaluator of the
	// vendor would take too long, and the ones with a FlagReport.Changed. Without a difference, nothing is known about
	// the rest. The answers that a vendor draws at random are not a reason to be there when nothing changed.
	Incomplete []string `json:"incomplete,omitempty"`
	// AimStopped tells that the clock stopped the search of aimed users. Another run can then find more of them.
	AimStopped bool              `json:"aimStopped,omitempty"`
	Warnings   []vendors.Warning `json:"warnings,omitempty"`
	work       work
}

// work is what was done after the first users. The tests look at it: the time depends on the machine.
type work struct{ reasons, aim int64 }

// Exact tells if every answer was identical, and if browsers and phones receive the same flags.
func (r *Report) Exact() bool {
	return r.Answers > 0 && r.Answers == r.Identical && len(r.Visibility) == 0
}

type worker struct {
	report   Report
	reached  map[string]map[string]int  // number of the first user who reached each part
	compared map[string]map[string]bool // the parts reached by a user whose answer was compared
	before   map[string]map[string]bool // the same with the original, for the flags in run.edited
	texts    bool                       // see ReasonText
	want     Evaluator
	rendered Evaluator
	number   int // of the user being compared
	// skipped counts the users not compared by flag. See run.tryListed.
	skipped map[string]int64
	unlike  map[string]bool // see run.answersElse
	// rollouts are the ones of run that left nobody out yet.
	rollouts map[string][]rolloutRule
}

// Run compares both sides.
func Run(vendor vendors.Vendor, ref Reference, opts Options) (*Report, error) { //nolint:funlen,gocognit
	file := opts.File
	imported, warnings, err := vendor.Import(opts.Raw)
	if err != nil {
		return nil, fmt.Errorf("import: %w", err)
	}
	if file == nil {
		data, err := imported.Marshal("yaml")
		if err != nil {
			return nil, err
		}
		if file, err = flagfile.Parse(data); err != nil {
			return nil, err
		}
	}
	en, err := engine.New(file, vendor.Dialect())
	if err != nil {
		return nil, err
	}
	payload, err := vendor.Render(file)
	if err != nil {
		return nil, fmt.Errorf("render: %w", err)
	}
	contexts, err := ref.Contexts(opts.Raw)
	if err != nil {
		return nil, err
	}
	draws := mostDraws(imported)
	if opts.MaxDifferences == 0 {
		opts.MaxDifferences = 20
	}
	if p, ok := ref.(Peer); ok {
		users := make([]map[string]any, len(opts.Users))
		for i, u := range opts.Users {
			users[i] = p.Peer(u)
		}
		opts.Users = users
	}
	if opts.Workers <= 0 {
		opts.Workers = runtime.GOMAXPROCS(0)
	}
	// The flags of the vendor drive the comparison: one lost by the import must be seen.
	keys := map[string]bool{}
	for k := range imported.Flags {
		keys[k] = true
	}
	for k := range file.Flags {
		keys[k] = true
	}
	flags := make([]string, 0, len(keys))
	for k := range keys {
		flags = append(flags, k)
	}
	slices.Sort(flags)

	total := len(opts.Users) + opts.Random
	ws := make([]*worker, opts.Workers)
	for i := range ws {
		w := &worker{
			reached: map[string]map[string]int{}, compared: map[string]map[string]bool{}, skipped: map[string]int64{},
			unlike: map[string]bool{}, before: map[string]map[string]bool{},
		}
		_, w.texts = ref.(ReasonText)
		w.report.Flags = map[string]*FlagReport{}
		for _, f := range flags {
			w.report.Flags[f], w.reached[f], w.compared[f] = &FlagReport{}, map[string]int{}, map[string]bool{}
		}
		if w.want, err = ref.New(opts.Raw); err != nil {
			return nil, fmt.Errorf("vendor evaluator: %w", err)
		}
		defer w.want.Close()
		if w.rendered, err = ref.New(payload); err != nil {
			return nil, fmt.Errorf("vendor evaluator with our document: %w", err)
		}
		defer w.rendered.Close()
		ws[i] = w
	}
	run := &run{
		en: en, file: file, imported: imported, ref: ref, flags: flags, opts: opts, workers: ws, localOf: -1,
		again:  sync.OnceValues(func() (*engine.Engine, error) { return engine.New(imported, vendor.Dialect()) }),
		random: func(n int) map[string]any { return randomUser(contexts, opts.Seed, n, draws) },
	}
	run.size, run.needs = run.sizes(), needsOf(file)
	run.definitions = sync.OnceValues(func() (*definitions, error) {
		return newDefinitions(vendor, imported, file, !opts.Rendered)
	})
	if err := run.costOfOriginal(); err != nil {
		return nil, err
	}
	if err := run.findEdited(); err != nil {
		return nil, err
	}
	for _, n := range run.size {
		run.sizeOfAll += n
	}
	run.reasons, run.rollouts = newReasons(run), rolloutsOf(en)
	for _, w := range ws {
		w.rollouts = map[string][]rolloutRule{}
		for key, list := range run.rollouts {
			w.rollouts[key] = slices.Clone(list)
		}
	}
	if opts.OnlyDifferences {
		run.opts.Random = run.fewer()
		total = len(opts.Users) + run.opts.Random
	}
	started := time.Now()
	run.limitNested(total)
	run.compare(total, func(n int) (map[string]any, []string) {
		return run.user(n), flags
	})
	if opts.OnlyDifferences {
		r := merge(ws, vendor.Name(), ref.Version(), warnings, opts.MaxDifferences)
		return r, run.conclude(r)
	}
	stopped := run.aim(time.Since(started))
	r := merge(ws, vendor.Name(), ref.Version(), warnings, opts.MaxDifferences)
	r.Aimed, r.AimStopped = int64(run.found), stopped
	r.Beside = int64(len(run.aimed) - run.found)
	run.explain(r)
	run.onlySkipped(r)
	run.onlyBefore(r)
	run.countValues(r)
	if !opts.Rendered {
		r.Visibility = visibilityOf(imported, file)
	}
	r.work = work{run.reasons.work.spent, run.searched}
	return r, run.conclude(r)
}

// unlike evaluates a flag as the import makes it from Options.Raw. An error is not the same answer.
func (run *run) unlike(key string, user map[string]any, answer engine.Answer, now time.Time) bool {
	en, err := run.again()
	if err != nil {
		return true
	}
	other := run.ref.Normalize(run.imported, key, en.EvaluateAt(key, user, now))
	return !reflect.DeepEqual(rounded(other), rounded(run.ref.Normalize(run.file, key, answer)))
}

// answersElse tells if our engine does not give the same answer with the two definitions of a flag, for a user who was
// not compared. See Options.Rendered.
func (run *run) answersElse(key string) bool {
	return slices.ContainsFunc(run.workers, func(w *worker) bool { return w.unlike[key] })
}

// conclude looks at the definition of the flags with answers that were not compared, and lists the flags that are not
// proven.
func (run *run) conclude(r *Report) error {
	for _, key := range sortedKeys(r.Flags) {
		fr := r.Flags[key]
		if fr.notProven() {
			all, err := run.definitions()
			if err != nil {
				return err
			}
			if !run.opts.Rendered {
				fr.Changed = all.changed(key, nil)
			} else if fr.NotCompared[Drawn] > 0 || run.answersElse(key) {
				// What the document loses in a required flag is a difference in its own answers.
				fr.Changed = all.changed(key, func(flag string) bool {
					need := r.Flags[flag]
					return need != nil && need.Compared > 0 && len(need.NotCompared) == 0
				})
			}
		}
		if fr.incomplete() {
			r.Incomplete = append(r.Incomplete, key)
		}
	}
	return nil
}

// notProven tells if a mistake in the flag could be seen by nobody.
func (fr *FlagReport) notProven() bool {
	return len(fr.NotCompared)+len(fr.UnreachedBefore) > 0 ||
		slices.ContainsFunc(fr.Unreached, func(u Unreached) bool { return !u.Certain })
}

// findEdited prepares run.edited.
func (run *run) findEdited() error {
	if run.opts.Rendered || run.opts.File == nil || run.opts.OnlyDifferences {
		return nil
	}
	all, err := run.definitions()
	if err != nil || !all.anyChanged() {
		return err
	}
	if _, err := run.again(); err != nil {
		return err
	}
	run.edited = map[string][]string{}
	for _, key := range run.flags {
		both := run.file.Flags[key] != nil && run.imported.Flags[key] != nil
		if changed := all.changed(key, nil); len(changed) > 0 && both {
			run.edited[key] = changed
		}
	}
	return nil
}

// run is what the users are compared with.
type run struct {
	en   *engine.Engine
	file *flagfile.File
	// imported is what the import gives today, for the values that file no longer has.
	imported *flagfile.File
	again    func() (*engine.Engine, error) // the engine with imported, when it is needed
	// definitions compares imported and file, and edited has the flags that are not the same, with what changed.
	definitions func() (*definitions, error)
	edited      map[string][]string
	ref         Reference
	flags       []string
	opts        Options
	workers     []*worker
	random      func(n int) map[string]any
	done        int  // users compared
	local       bool // the result of onlyLocal, when localOf users were compared
	localOf     int
	// The work of one answer of each flag, of one answer of all of them, and how much of it the aimed users may take.
	size      map[string]int64
	sizeOfAll int64
	comparing int64
	// nested is how many required flags and segments the evaluators can evaluate for an answer. See tooLong. needs has
	// the gates that each rule of Statsig reads.
	nested float64
	needs  map[string][][]string
	// original has the work on the original, when file is another definition. An edit can make our engine stop at once
	// where the evaluator of the vendor, which also has the original, goes on. It is nil when nothing changed.
	original *nestedCounter
	// plain is the limit for the answers that read few things several times, and references says which ones they are.
	// See limitNested.
	plain      float64
	references map[string]float64
	aimed      []aimedUser
	found      int       // how many of aimed are for a part that nobody had reached
	values     []*listed // the conditions with values
	// searched is the work of the search of aimed users.
	searched int64
	reasons  *reasons
	// rollouts are the rules of Unleash with a rollout, by flag.
	rollouts map[string][]rolloutRule
}

// rolloutRule finds the users that the rollout of a rule leaves out. The engine only says that the rule does not match.
type rolloutRule struct {
	rule  int
	rest  []engine.Matcher
	takes engine.Matcher
}

func rolloutsOf(en *engine.Engine) map[string][]rolloutRule {
	out := map[string][]rolloutRule{}
	for key, def := range en.File.Flags {
		for i := range def.Targeting {
			rest, rollout := rolloutOf(en.File, &def.Targeting[i])
			if rollout == nil {
				continue
			}
			r, scope := rolloutRule{rule: i}, engine.Scope{Flag: key}
			var err error
			if r.takes, err = en.Matcher(rollout, scope); err != nil {
				continue
			}
			for _, c := range rest {
				m, err := en.Matcher(c, scope)
				if err != nil {
					m = func(*engine.Eval) (bool, error) { return false, nil }
				}
				r.rest = append(r.rest, m)
			}
			out[key] = append(out[key], r)
		}
	}
	return out
}

// leaves tells if a user has everything that the rule wants, except a place in its rollout.
func (r rolloutRule) leaves(e *engine.Eval) bool {
	for _, m := range r.rest {
		if ok, err := m(e); !ok || err != nil {
			return false
		}
	}
	in, err := r.takes(e)
	return !in && err == nil
}

// parts names what a user reached in a flag: the part that gave the answer, and the rules that left this user out.
// It only looks at the given rollouts.
func (run *run) parts(
	key string, user map[string]any, a engine.Answer, now time.Time, rollouts []rolloutRule,
) []string {
	rule, outcome := labels(a)
	out := []string{rule, outcome}
	for _, i := range a.LeftOut {
		out = append(out, target{rule: i, out: true}.label())
	}
	if d := a.Delegate; d != nil {
		switch d.Reason {
		case engine.ReasonRule:
			out = append(out, target{rule: a.Rule, via: a.DelegateFlag, viaRule: d.Rule}.label())
		case engine.ReasonDefault:
			out = append(out, target{rule: a.Rule, via: a.DelegateFlag, viaRule: defaultRule}.label())
		}
	}
	if len(rollouts) == 0 || a.Reason != engine.ReasonRule && a.Reason != engine.ReasonDefault {
		return out
	}
	e, err := run.en.Start(key, user, now)
	if err != nil {
		return out
	}
	for _, r := range rollouts {
		if (a.Reason == engine.ReasonDefault || r.rule < a.Rule) && r.leaves(e) {
			out = append(out, target{rule: r.rule, out: true}.label())
		}
	}
	return out
}

// user gives a user again, by number.
func (run *run) user(n int) map[string]any {
	given := len(run.opts.Users)
	switch {
	case n < given:
		return run.opts.Users[n]
	case n < given+run.opts.Random:
		return run.random(n)
	}
	return run.aimed[n-given-run.opts.Random].build()
}

// reached tells if a user reached a part of a flag, and gives the number of the first one.
func (run *run) reached(flag, label string) (first int, ok bool) {
	for _, w := range run.workers {
		if n, found := w.reached[flag][label]; found && (!ok || n < first) {
			first, ok = n, true
		}
	}
	return first, ok
}

func (run *run) isReached(flag, label string) bool {
	_, ok := run.reached(flag, label)
	return ok
}

// compare shares users between the workers. next gives a user, and the flags to compare.
func (run *run) compare(users int, next func(n int) (map[string]any, []string)) {
	var wg sync.WaitGroup
	for i, w := range run.workers {
		wg.Go(func() {
			for n := i; n < users; n += len(run.workers) {
				user, flags := next(n)
				w.number = run.done + n
				w.user(run, flags, user)
			}
		})
	}
	wg.Wait()
	run.done += users
}

func (w *worker) user(run *run, flags []string, user map[string]any) {
	file, ref, maxDiff := run.file, run.ref, run.opts.MaxDifferences
	same, now := true, time.Now()
	evaluate := run.forUser(user, now)
	skipper, _ := w.want.(Skipper)
	var original func(string) (engine.Answer, float64)
	if len(run.edited) > 0 {
		if en, err := run.again(); err == nil {
			original = en.ForUser(user, now)
		}
	}
	for _, f := range flags {
		answer, nested := evaluate(f)
		why, sdk := "", false
		if run.tooLong(f, w.number, nested) {
			why = TooLong
		} else if skipper != nil { // it can use the evaluator of the vendor
			why, sdk = skipper.Skip(f, user)
		}
		if !run.opts.OnlyDifferences {
			w.reach(f, run.parts(f, user, answer, now, w.rollouts[f]), why == "")
			w.rollouts[f] = slices.DeleteFunc(w.rollouts[f], func(r rolloutRule) bool {
				return w.compared[f][target{rule: r.rule, out: true}.label()]
			})
		}
		if original != nil && run.edited[f] != nil && why == "" {
			if w.before[f] == nil {
				w.before[f] = map[string]bool{}
			}
			before, _ := original(f)
			rule, outcome := labels(before)
			w.before[f][rule], w.before[f][outcome] = true, true
		}
		ok := true
		var want Outcome
		if why == "" || sdk {
			want = ask(w.want, f, user, len(flags) == 1)
		}
		if why == "" {
			w.report.Flags[f].engine++
			ok = w.compare(f, "engine", user, want, ref.Normalize(file, f, answer), answer, maxDiff)
		} else {
			w.skip(f, why, sdk)
			if run.opts.Rendered && why != Drawn && why != TooLong && !w.unlike[f] {
				w.unlike[f] = run.unlike(f, user, answer, now)
			}
		}
		if why == "" || sdk {
			ok = w.compare(f, "sdk", user, want, ask(w.rendered, f, user, len(flags) == 1), answer, maxDiff) && ok
		}
		same = same && ok
	}
	w.report.Users++
	if same {
		w.report.UsersIdentical++
	}
}

// incomplete tells if the flag is in Report.Incomplete.
func (fr *FlagReport) incomplete() bool {
	if fr.NotCompared[TooLong] > 0 || len(fr.Changed) > 0 {
		return true
	}
	for why := range fr.NotCompared {
		if why != Drawn && fr.engine == 0 {
			return true
		}
	}
	return false
}

// skip counts one answer not compared, or two when neither path is compared.
func (w *worker) skip(f, why string, sdk bool) {
	n := int64(2)
	if sdk {
		n = 1
	}
	w.report.NotCompared += n
	w.skipped[f]++
	fr := w.report.Flags[f]
	if fr.NotCompared == nil {
		fr.NotCompared = map[string]int64{}
	}
	fr.NotCompared[why] += n
}

func (w *worker) reach(f string, parts []string, compared bool) {
	for _, label := range parts {
		if _, ok := w.reached[f][label]; !ok {
			w.reached[f][label] = w.number
		}
		if compared {
			w.compared[f][label] = true
		}
	}
}

// labels names the part of the flag that gave an answer, without and with the variation.
func labels(a engine.Answer) (rule, outcome string) {
	rule = a.Reason
	if a.Reason == engine.ReasonRule {
		rule = ruleLabel(a.Rule)
	}
	return rule, rule + " → " + a.Variation
}

func ruleLabel(i int) string { return fmt.Sprintf("rule %d", i+1) }

func (w *worker) compare(
	f, path string, user map[string]any, want, got Outcome, a engine.Answer, maxDiff int,
) bool {
	fr := w.report.Flags[f]
	fr.Compared++
	w.report.Answers++
	if reflect.DeepEqual(want, got) || reflect.DeepEqual(rounded(want), rounded(got)) {
		w.report.Identical++
		return true
	}
	fr.Different++
	if w.texts && want.Variation == got.Variation && reflect.DeepEqual(want.Value, got.Value) {
		fr.OnlyReason++
	}
	if len(w.report.Differences) < maxDiff {
		w.report.Differences = append(w.report.Differences, Difference{
			Flag: f, Path: path, User: user, Expected: want, Got: got, Why: explain(path, want, got, a), number: w.number,
		})
	}
	return false
}

// rounded reads the numbers as the Go SDKs do. The digits that they lose are checked by the tests of reference/all.
func rounded(o Outcome) Outcome {
	o.Value = flagfile.Rounded(o.Value)
	return o
}

func explain(path string, want, got Outcome, a engine.Answer) string {
	where := "the default rule"
	switch a.Reason {
	case engine.ReasonRule:
		where = ruleLabel(a.Rule)
		if a.RuleName != "" {
			where += " (" + a.RuleName + ")"
		}
	case engine.ReasonOff:
		where = "the flag is off"
	case engine.ReasonRequirement:
		where = "the required flag " + a.Requirement
	case engine.ReasonNotFound:
		where = "the flag is missing from the imported file"
	case engine.ReasonError:
		where = "an error: " + a.Error
	}
	side := "our engine stopped at " + where
	if path == "sdk" {
		side = "the document we send to SDKs differs; " + side
	}
	if want.Variation != got.Variation {
		return fmt.Sprintf("variation %q instead of %q; %s", got.Variation, want.Variation, side)
	}
	if !reflect.DeepEqual(want.Value, got.Value) {
		return "same variation, other value; " + side
	}
	return fmt.Sprintf("same answer, reason %q instead of %q; %s", got.Reason, want.Reason, side)
}

func merge(
	ws []*worker, vendor, version string, warnings []vendors.Warning, maxDiff int,
) *Report {
	r := &Report{Vendor: vendor, Reference: version, Warnings: warnings, Flags: map[string]*FlagReport{}}
	for _, w := range ws {
		r.Users += w.report.Users
		r.UsersIdentical += w.report.UsersIdentical
		r.Answers += w.report.Answers
		r.Identical += w.report.Identical
		r.NotCompared += w.report.NotCompared
		r.Differences = append(r.Differences, w.report.Differences...)
		for f, fr := range w.report.Flags {
			if r.Flags[f] == nil {
				r.Flags[f] = &FlagReport{}
			}
			r.Flags[f].Compared += fr.Compared
			r.Flags[f].Different += fr.Different
			r.Flags[f].OnlyReason += fr.OnlyReason
			r.Flags[f].engine += fr.engine
			for why, n := range fr.NotCompared {
				if r.Flags[f].NotCompared == nil {
					r.Flags[f].NotCompared = map[string]int64{}
				}
				r.Flags[f].NotCompared[why] += n
			}
		}
	}
	// Each worker keeps its first differences, so the first ones of all do not depend on the number of workers.
	slices.SortStableFunc(r.Differences, func(a, b Difference) int { return cmp.Compare(a.number, b.number) })
	if len(r.Differences) > maxDiff {
		r.Differences = r.Differences[:maxDiff]
	}
	slices.SortStableFunc(r.Differences, func(a, b Difference) int { return strings.Compare(a.Flag, b.Flag) })
	return r
}

// Clone copies a context through JSON, as if it came from an HTTP request.
func Clone(ctx map[string]any) map[string]any {
	data, err := json.Marshal(ctx)
	if err != nil {
		return ctx
	}
	var out map[string]any
	if json.Unmarshal(data, &out) != nil {
		return ctx
	}
	return out
}
