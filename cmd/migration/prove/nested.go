package prove

import (
	"math"
	"math/rand/v2"
	"slices"
	"time"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
)

// The evaluators of the vendors remember nothing: when each flag requires the next two, their work doubles at each
// level. This file limits it, and says for which flags. A flag that only needs many others, without this repetition, is
// not limited before it takes minutes: its work is the one of a long flag, and it grows with the document only.

// TooLong is why some answers are not compared.
const TooLong = "the evaluator of the vendor evaluates the same required flags or segments too many times"

const (
	// mostNested is a second of work for one answer: no user is compared above it.
	mostNested = 1e6
	// maxAimed is the same for an aimed user, there are many of them.
	maxAimed = 10_000
	// fewUsers is how many users are always compared, and how many are looked at to choose the limits.
	fewUsers = 20
	// plainTimes is how many times an evaluator can follow each reference between flags and segments for a plain answer.
	// One is a tree, two leaves room for what is needed twice. The work that doubles is above it after a few levels.
	plainTimes = 2
	// plainWork is how many flags and segments the plain answers of all the users can read. It was measured with the Go
	// SDK of LaunchDarkly: 0.1 to 0.2 microsecond for each, so several minutes of one processor.
	plainWork = 2e9
	// plainCheck is the same for Options.OnlyDifferences, a few seconds: fewer users are then generated, see fewer.
	plainCheck = 3e7
	// slowerStatsig is for its SDK, which also gathers the gates read at each level. Above 50 gates for an answer,
	// reference/statsig makes it skip that for most users.
	slowerStatsig = 5
	// cycleCost is what an answer costs when flags need each other in a circle, in flags read: the SDK of Statsig goes
	// down 300 levels, then walks the stack for the error, 0.4 millisecond. It only makes check generate fewer users.
	cycleCost = 200
)

// nestedWork is how many required flags and segments the evaluators of the vendors can evaluate for all the users.
func (run *run) nestedWork() float64 {
	all := 1e7
	if run.opts.OnlyDifferences {
		all = 3e6 // a few seconds
	}
	return all / run.slower()
}

func (run *run) slower() float64 {
	if run.en.File.Source.Vendor == vendorStatsig {
		return slowerStatsig
	}
	return 1
}

// isPlain tells if the evaluators read few things several times for an answer. See limitNested.
func (run *run) isPlain(key string, nested float64) bool {
	return nested <= plainTimes*run.references[key]
}

// referencesOf counts the references between flags and segments that an evaluator can follow from each flag, each one
// once.
func referencesOf(file *flagfile.File) map[string]float64 {
	needs := map[part][]part{}
	list := func(p part) []part {
		found, ok := needs[p]
		if !ok {
			found = slices.DeleteFunc(needsOfPart(file, p), func(to part) bool {
				return to.flag && file.Flags[to.key] == nil || !to.flag && file.Segments[to.key] == nil
			})
			needs[p] = found
		}
		return found
	}
	out := make(map[string]float64, len(file.Flags))
	for key := range file.Flags {
		first := part{flag: true, key: key}
		seen, next := map[part]bool{first: true}, []part{first}
		for len(next) > 0 {
			from := next[len(next)-1]
			next = next[:len(next)-1]
			out[key] += float64(len(list(from)))
			for _, to := range list(from) {
				if !seen[to] {
					seen[to] = true
					next = append(next, to)
				}
			}
		}
	}
	return out
}

// nestedSample gives what the evaluators evaluate for each flag, for some of the users. The plain answers are apart.
// cycles is how many answers are an error because flags need each other in a circle.
func (run *run) nestedSample(users int) (list, plain []float64, cycles, sampled int) {
	if !run.remembers() {
		return nil, nil, 0, 1 // no flag requires another one
	}
	run.countReferences()
	sampled = max(1, min(users, fewUsers))
	for i := range min(users, sampled) {
		evaluate := run.forUser(run.user(i*users/sampled), time.Now())
		for _, key := range run.flags {
			a, n := evaluate(key)
			if a.Error == engine.ErrCycle.Error() {
				cycles++
			}
			switch {
			case n == 0:
			case run.isPlain(key, n):
				plain = append(plain, n)
			default:
				list = append(list, n)
			}
		}
	}
	return list, plain, cycles, sampled
}

// nestedCost is the work for one user, with a limit for each answer. See tooLong.
func nestedCost(list []float64, sampled int, limit float64) (work float64) {
	for _, n := range list {
		if n <= mostNested {
			work += n / math.Ceil(max(1, n/limit))
		}
	}
	return work / float64(sampled)
}

// limitNested chooses how much the evaluators can evaluate for one answer. There is no limit below mostNested when the
// work for all the users is reasonable, so nothing is left out in most of the projects. The plain answers have their
// own limit, for the work that takes minutes: like a flag with many conditions, they take longer with more users, and
// that is what was asked.
func (run *run) limitNested(users int) {
	least := 10.0 // a lower limit compares fewer users, and every flag that loses some is named in the report
	if run.opts.OnlyDifferences {
		least = 3 // there are few users already
	}
	list, plain, _, sampled := run.nestedSample(users)
	choose := func(list []float64, work float64) (limit float64) {
		limit = mostNested
		for limit > least && float64(users)*nestedCost(list, sampled, limit) > work {
			limit = max(least, limit/2)
		}
		return limit
	}
	run.nested = choose(list, run.nestedWork())
	run.plain = mostNested
	if !run.opts.OnlyDifferences { // there are fewer users instead
		run.plain = choose(plain, plainWork/run.slower())
	}
}

// countReferences prepares isPlain.
func (run *run) countReferences() {
	if run.references != nil {
		return
	}
	run.references = referencesOf(run.en.File)
	if run.original != nil {
		for key, n := range referencesOf(run.imported) {
			run.references[key] = max(run.references[key], n)
		}
	}
}

// tooLong tells if the evaluators of the vendor would work too long for an answer. Some of the users are still
// compared: the ones that take twice the limit for one user in two. It only depends on the user, not on the workers.
func (run *run) tooLong(key string, number int, nested float64) bool {
	limit, aimed := run.nested, float64(maxAimed)
	if run.isPlain(key, nested) {
		limit, aimed = run.plain, run.plain
	}
	switch {
	case number >= len(run.opts.Users)+run.opts.Random:
		return nested > aimed
	case nested <= limit:
		return false
	}
	return nested > mostNested || number%int(math.Ceil(nested/limit)) != 0
}

// forUser is engine.ForUser, with what the evaluator of the vendor evaluates for each answer: with the file, or with
// the original when it is more.
func (run *run) forUser(user map[string]any, now time.Time) func(key string) (engine.Answer, float64) {
	evaluate := (&nestedCounter{en: run.en, needs: run.needs}).forUser(user, now)
	if run.original == nil {
		return evaluate
	}
	before := run.original.forUser(user, now)
	return func(key string) (engine.Answer, float64) {
		a, nested := evaluate(key)
		_, other := before(key)
		return a, max(nested, other)
	}
}

// costOfOriginal prepares run.original.
func (run *run) costOfOriginal() error {
	if run.opts.Rendered || run.opts.File == nil {
		return nil // the same definition
	}
	en, err := run.again()
	if err != nil || !en.Remembers() {
		return err
	}
	if all, err := run.definitions(); err != nil || !all.anyChanged() {
		return err
	}
	run.original = &nestedCounter{en: en, needs: needsOf(run.imported)}
	return nil
}

// remembers tells if a flag requires another one.
func (run *run) remembers() bool { return run.en.Remembers() || run.original != nil }

// nestedCounter counts what the evaluator of the vendor evaluates with one file.
type nestedCounter struct {
	en    *engine.Engine
	needs map[string][][]string // see needsOf
}

// forUser counts for a user. The SDKs of Statsig read all the conditions of a rule, also after one that is false or
// that they do not know, and our engine stops there.
func (c *nestedCounter) forUser(user map[string]any, now time.Time) func(key string) (engine.Answer, float64) {
	evaluate := c.en.ForUser(user, now)
	if c.needs == nil {
		return evaluate
	}
	known := map[string]float64{}
	var count func(key string, a engine.Answer) float64
	count = func(key string, a engine.Answer) (n float64) {
		if n, ok := known[key]; ok {
			return n
		}
		known[key] = 0 // the SDK stops at a cycle
		rules := c.needs[key]
		switch { // it reads the rules until the one that answers
		case a.Reason == engine.ReasonOff:
			rules = nil
		case a.Reason == engine.ReasonRule:
			rules = rules[:min(len(rules), a.Rule+1)]
		case a.Reason == engine.ReasonError && a.ErrorRule >= 0:
			rules = rules[:min(len(rules), a.ErrorRule+1)]
		}
		for _, needs := range rules {
			for _, need := range needs {
				inner, _ := evaluate(need)
				n += 1 + count(need, inner)
			}
		}
		known[key] = min(n, 1e18)
		return known[key]
	}
	return func(key string) (engine.Answer, float64) {
		a, _ := evaluate(key)
		if len(c.needs[key]) == 0 {
			return a, 0
		}
		return a, count(key, a)
	}
}

// needsOf lists the flags that each rule of Statsig reads. A flag that reads nothing else is not there.
func needsOf(file *flagfile.File) map[string][][]string {
	if file.Source.Vendor != vendorStatsig {
		return nil
	}
	out := map[string][][]string{}
	for key, def := range file.Flags {
		rules, some := make([][]string, len(def.Targeting)), false
		for i := range def.Targeting {
			walkCondition(def.Targeting[i].If, func(c *flagfile.Condition) {
				if need := flagRead(c); file.Flags[need] != nil {
					rules[i] = append(rules[i], need)
				}
			})
			if next := def.Targeting[i].Flag; file.Flags[next] != nil {
				rules[i] = append(rules[i], next)
			}
			some = some || len(rules[i]) > 0
		}
		if some {
			out[key] = rules
		}
	}
	return out
}

// --- generated users

// tooManyDraws stops a generator of users.
type tooManyDraws struct{}

// limited stops after a number of draws.
type limited struct {
	rand.Source
	left int
}

func (l *limited) Uint64() uint64 {
	if l.left--; l.left < 0 {
		panic(tooManyDraws{})
	}
	return l.Source.Uint64()
}

// mostDraws is how many random draws a user can need. A generator aims at the conditions of a flag, then at the ones of
// the flags that it requires: when each one requires several others, it could take a second for each user.
func mostDraws(file *flagfile.File) int {
	const least, each = 20_000, 20
	conditions := 0
	eachCondition(file, func(string, *flagfile.Condition) { conditions++ })
	return max(least, each*conditions)
}

// randomUser generates a user from its number only: the result does not depend on the number of workers. After too many
// draws it tries again, with less and less work: users aimed at the simpler flags remain.
func randomUser(contexts func(r *rand.Rand) map[string]any, seed uint64, n, draws int) map[string]any {
	const tries, least = 60, 500
	for try := range tries {
		stream := uint64(n) + uint64(try)<<40                                 // #nosec G115 -- n >= 0
		source := &limited{rand.NewPCG(seed, stream), max(least, draws>>try)} // #nosec G404 -- reproducible on purpose
		if user, ok := within(contexts, source); ok {
			return user
		}
	}
	return map[string]any{}
}

func within(contexts func(r *rand.Rand) map[string]any, source rand.Source) (user map[string]any, ok bool) {
	defer func() {
		if stopped := recover(); stopped != nil {
			if _, expected := stopped.(tooManyDraws); !expected {
				panic(stopped)
			}
		}
	}()
	return contexts(rand.New(source)), true // #nosec G404 -- reproducible on purpose
}
