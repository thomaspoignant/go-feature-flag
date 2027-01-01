package prove

import (
	"hash/fnv"
	"math/rand/v2"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
)

// Mixer is implemented by the references whose users can be written in several forms, when adding the attributes of a
// user to another one needs more than writing them over.
type Mixer interface {
	// Mix returns a new user with the attributes of both. The ones of b win.
	Mix(a, b map[string]any) map[string]any
}

// aimAt is the search for the parts of one flag that no user reached yet.
type aimAt struct {
	flag   string
	left   []target
	search *searcher
	found  []aimedUser
	spent  int64
	// parts is the one of run.
	parts    func(string, map[string]any, engine.Answer, time.Time, []rolloutRule) []string
	rollouts []rolloutRule
}

type aimedUser struct {
	user map[string]any
	flag string
	// value is written at a place of the user, when there is one. See tryListed.
	at    place
	value any
}

func (u aimedUser) build() map[string]any {
	if len(u.at) == 0 {
		return u.user
	}
	return with(u.user, u.at, u.value)
}

const (
	// answerWork is the work of comparing one answer, in the unit of searcher.work. It was measured: the search does it
	// in less time than the evaluators of the vendors.
	answerWork = 13
	// leastWork is for the runs with few users or flags. It takes a few hundredths of a second.
	leastWork = 100_000
	// firstRound is the work spent on each part in the first round. Every round spends more on fewer parts.
	firstRound  = 4_000
	roundGrowth = 4
	rounds      = 6
	// samplesKept is how many generated users the search starts from.
	samplesKept = 300
	// quickPart is the part of the work for the first tries, see quickly.
	quickPart = 3
	// The quick round may take this much for two tries for each part, also when the budget is smaller.
	mostQuick = 2_000_000
	// rulesPerWork is how many rules our engine evaluates for one unit of work.
	rulesPerWork = 8
	// clockFactor stops the search when it takes this much longer than planned, on a machine or a file where the work
	// is not what was measured.
	clockFactor = 2
	leastClock  = 10 * time.Second
)

// aim looks for users for the parts of the flags that no user reached, and compares them like the others. took is the
// time of the first users.
func (run *run) aim(took time.Duration) (stopped bool) {
	effort := run.opts.Aim
	if effort == 0 {
		effort = 1
	}
	if effort < 0 || run.opts.Random == 0 {
		run.values = run.listed() // they are counted
		return false
	}
	samples := run.samples()
	known := learnPlaces(samples)
	sender, _ := run.ref.(Sender)
	sends := func(at []string, v any) bool { return isJSON(v) && (sender == nil || sender.Sends(at, v)) }
	defer func() {
		run.found = len(run.aimed)
		run.tryListed(known, samples, sends)
	}()
	run.values = run.listed()
	run.comparing = int64(effort * max(listedWork, float64(run.opts.Random)*float64(run.sizeOfAll)))
	budget := int64(effort * max(leastWork, float64(run.opts.Random)*float64(len(run.flags))*answerWork))
	tasks := run.tasks(known, samples, sends)
	offer, explained := int64(firstRound), false
	if len(tasks) == 0 {
		return false
	}
	clock := max(leastClock, time.Duration(float64(took)*effort*clockFactor))
	deadline := time.Now().Add(clock)
	// With thousands of parts, two tries for each of them are worth more than a long search for a few.
	quick := max(budget/quickPart, int64(min(effort, 1)*float64(min(run.twoPasses(tasks), mostQuick))))
	budget -= min(run.quickly(tasks, quick), max(budget/quickPart, budget-quick))
	tasks = run.stillLeft(tasks)
	for round := range rounds {
		parts := countParts(tasks)
		if !explained && parts > 0 && (round > 0 || budget/parts < firstRound) {
			// The first round also tries the parts that certainly nobody reaches, when there is time for it: a wrong
			// reason has then a chance to be seen.
			tasks, explained = run.withoutImpossible(tasks), true
			parts = countParts(tasks)
		}
		if parts == 0 {
			break
		}
		offer = min(offer, budget/parts)
		if offer < firstRound/roundGrowth {
			break
		}
		if run.searchAll(tasks, offer, deadline, round > 0) {
			return true
		}
		var found []aimedUser
		for _, t := range tasks {
			found = append(found, t.found...)
			budget -= t.spent
			run.searched += t.spent
			t.found, t.spent = nil, 0
		}
		budget -= run.compareAimed(found, budget)
		tasks = run.stillLeft(tasks)
		offer *= roundGrowth
	}
	return false
}

// compareAimed compares every flag for the users that were found. When it would take too long, because there are many
// flags, only the flag that each user is aimed at is compared.
func (run *run) compareAimed(found []aimedUser, budget int64) (work int64) {
	perUser := int64(len(run.flags)) * answerWork
	all := int64(len(found))*perUser <= budget/2 && float64(len(found))*float64(run.sizeOfAll) <= float64(run.comparing)/2
	if !all {
		perUser = answerWork
	}
	for _, u := range found {
		if all {
			run.comparing -= run.sizeOfAll
		} else {
			run.comparing -= run.size[u.flag]
		}
	}
	run.aimed = append(run.aimed, found...)
	run.compare(len(found), func(n int) (map[string]any, []string) {
		if all {
			return found[n].user, run.flags
		}
		return found[n].user, []string{found[n].flag}
	})
	return int64(len(found)) * perUser
}

func countParts(tasks []*aimAt) int64 {
	parts := 0
	for _, t := range tasks {
		parts += len(t.left)
	}
	return int64(parts)
}

func (run *run) stillLeft(tasks []*aimAt) []*aimAt {
	return keep(tasks, func(t *aimAt) []target { return run.notReached(t.flag, t.left) })
}

// withoutImpossible leaves out the parts that certainly nobody reaches.
func (run *run) withoutImpossible(tasks []*aimAt) []*aimAt {
	const part = 3 // the rest is for the end, when more users are known
	keys := make([]string, len(tasks))
	for i, t := range tasks {
		keys[i] = t.flag
	}
	order := map[string]*aimAt{}
	for _, t := range tasks {
		order[t.flag] = t
	}
	for i, key := range run.bySize(keys) {
		run.reasons.share(reasonWork*(part-1)/part, len(keys)-i)
		for _, p := range order[key].left {
			run.reasons.of(key, p)
		}
	}
	return keep(tasks, func(t *aimAt) []target {
		return slices.DeleteFunc(t.left, func(p target) bool {
			_, certain := run.reasons.of(t.flag, p)
			return certain
		})
	})
}

func keep(tasks []*aimAt, left func(t *aimAt) []target) []*aimAt {
	return slices.DeleteFunc(tasks, func(t *aimAt) bool {
		t.left = left(t)
		return len(t.left) == 0
	})
}

// notReached keeps the parts of a flag that were compared for no user.
func (run *run) notReached(flag string, list []target) []target {
	return slices.DeleteFunc(list, func(t target) bool {
		return slices.ContainsFunc(run.workers, func(w *worker) bool { return w.compared[flag][t.label()] })
	})
}

// targets lists the parts of a flag that a user could reach.
func (run *run) targets(key string, def *flagfile.Flag) []target {
	out := targets(run.en.File, def)
	for i := range def.Targeting {
		if run.reasons.leavesOut(key, &def.Targeting[i]) {
			out = append(out, target{rule: i, out: true})
		}
		out = append(out, groupsOf(run.en.File, i, &def.Targeting[i])...)
	}
	out = append(out, groupsOf(run.en.File, defaultRule, def.DefaultRule)...)
	if run.reasons.leavesOut(key, def.DefaultRule) {
		out = append(out, target{rule: defaultRule, out: true})
	}
	return out
}

// tasks prepares the search of each flag that has something left.
func (run *run) tasks(known *places, samples []map[string]any, sends func([]string, any) bool) []*aimAt {
	var out []*aimAt
	for _, key := range run.flags {
		def := run.en.File.Flags[key]
		if def == nil || def.Disable {
			continue
		}
		left := run.notReached(key, run.targets(key, def))
		if len(left) > 0 {
			out = append(out, &aimAt{flag: key, left: left, parts: run.parts, rollouts: run.rollouts[key]})
		}
	}
	names, now := flagNames(run.en.File), time.Now()
	mix := merged
	if m, ok := run.ref.(Mixer); ok {
		mix = m.Mix
	}
	for _, t := range out {
		h := fnv.New64a()
		_, _ = h.Write([]byte(t.flag))
		t.search = &searcher{
			en: run.en, places: known, samples: samples, combine: mix, flagKeys: names, sends: sends, now: now,
			r:     rand.New(rand.NewPCG(run.opts.Seed, h.Sum64())), // #nosec G404 -- reproducible on purpose
			flags: map[string]*compiledFlag{}, segments: map[string]*compiledSegment{}, common: map[string][]any{},
		}
	}
	return out
}

// samples gives some of the first users, to start from.
func (run *run) samples() []map[string]any {
	samples := make([]map[string]any, 0, samplesKept)
	for _, u := range run.opts.Users[:min(len(run.opts.Users), samplesKept/3)] {
		samples = append(samples, Clone(u))
	}
	for n := range min(run.opts.Random, samplesKept-len(samples)) {
		samples = append(samples, Clone(run.random(len(run.opts.Users)+n)))
	}
	return samples
}

// quickly gives a few tries to every part, starting with the conditions of its own rule only: that is enough for most
// of the rules, like a list of users. The flags share the work by their number of parts.
func (run *run) quickly(tasks []*aimAt, budget int64) (work int64) {
	parts := countParts(tasks)
	if parts == 0 {
		return 0
	}
	run.share(tasks, func(_ int, t *aimAt) {
		part := float64(len(t.left)) / float64(parts)
		// With thousands of rules, comparing the users takes longer than finding them.
		users := 1 + int(part*float64(run.comparing)/float64(run.size[t.flag]))
		t.quickly(int64(part*float64(budget)), users)
	})
	var found []aimedUser
	for _, t := range tasks {
		found = append(found, t.found...)
		work += t.spent
		run.searched += t.spent
		t.found, t.spent = nil, 0
	}
	return work + run.compareAimed(found, budget)
}

// twoPasses is about the work of two tries for each part. The user of the first one often meets a rule before it.
func (run *run) twoPasses(tasks []*aimAt) (work int64) {
	const passes, try = 2, 100
	for _, t := range tasks {
		rules := len(run.en.File.Flags[t.flag].Targeting)
		work += passes * int64(len(t.left)) * int64(try+rules/rulesPerWork)
	}
	return work
}

func (t *aimAt) quickly(work int64, users int) {
	const tries = 4
	s := t.search
	before := s.work
	defer func() { t.spent = s.work - before }()
	found := map[string]bool{}
	for try := range tries {
		for _, p := range t.left {
			if s.work-before > work || len(t.found) >= users {
				return
			}
			if found[p.label()] {
				continue
			}
			user := s.quick(t.flag, p, try)
			if user == nil {
				continue
			}
			s.work += workStart + int64(len(s.en.File.Flags[t.flag].Targeting))/rulesPerWork
			parts := t.parts(t.flag, user, s.en.EvaluateAt(t.flag, user, s.now), s.now, t.rollouts)
			if !slices.ContainsFunc(parts, func(label string) bool { return !found[label] && isLeft(t.left, label) }) {
				continue
			}
			for _, label := range parts {
				found[label] = true
			}
			t.found = append(t.found, aimedUser{user: Clone(user), flag: t.flag})
		}
	}
}

func isLeft(list []target, label string) bool {
	return slices.ContainsFunc(list, func(t target) bool { return t.label() == label })
}

// share gives the tasks to the workers. Each one has its own state, so the workers can take them in any order.
func (run *run) share(tasks []*aimAt, do func(worker int, t *aimAt)) {
	var next atomic.Int64
	var wg sync.WaitGroup
	for n := range run.workers {
		wg.Go(func() {
			for i := int(next.Add(1)) - 1; i < len(tasks); i = int(next.Add(1)) - 1 {
				do(n, tasks[i])
			}
		})
	}
	wg.Wait()
}

// searchAll searches for every flag. Each one has its own state, so the workers can share them in any order. With
// onlyCompared, a user whose answer cannot be compared is not enough.
func (run *run) searchAll(tasks []*aimAt, offer int64, deadline time.Time, onlyCompared bool) (stopped bool) {
	var next atomic.Int64
	var late atomic.Bool
	var wg sync.WaitGroup
	for _, w := range run.workers {
		wg.Go(func() {
			accept := func(string, map[string]any) bool { return true }
			if skipper, ok := w.want.(Skipper); ok && onlyCompared {
				accept = func(flag string, user map[string]any) bool {
					why, _ := skipper.Skip(flag, user)
					return why == ""
				}
			}
			for {
				i := int(next.Add(1)) - 1
				if i >= len(tasks) {
					return
				}
				if tasks[i].run(offer, deadline, accept) {
					late.Store(true)
				}
			}
		})
	}
	wg.Wait()
	return late.Load()
}

func (t *aimAt) run(offer int64, deadline time.Time, accept func(flag string, user map[string]any) bool) (late bool) {
	s := t.search
	before := s.work
	defer func() { t.spent = s.work - before }()
	found := map[string]bool{}
	for _, p := range t.left {
		if found[p.label()] {
			continue
		}
		user := s.search(t.flag, p, offer, deadline, func(user map[string]any) bool {
			parts := t.parts(t.flag, user, s.en.EvaluateAt(t.flag, user, s.now), s.now, t.rollouts)
			return slices.Contains(parts, p.label()) && accept(t.flag, user)
		})
		if user != nil {
			for _, label := range t.parts(t.flag, user, s.en.EvaluateAt(t.flag, user, s.now), s.now, t.rollouts) {
				found[label] = true
			}
			t.found = append(t.found, aimedUser{user: Clone(user), flag: t.flag})
		}
		if time.Now().After(deadline) {
			return true
		}
	}
	return false
}
