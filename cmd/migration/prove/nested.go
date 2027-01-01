package prove

import (
	"math"
	"math/rand/v2"
	"time"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
)

// The evaluators of the vendors remember nothing: when each flag requires the next two, their work doubles at each
// level. This file limits it, and says for which flags.

// TooLong is why some answers are not compared.
const TooLong = "the evaluator of the vendor evaluates the same required flags or segments too many times"

const (
	// mostNested is a second of work for one answer: no user is compared above it.
	mostNested = 1e6
	// maxAimed is the same for an aimed user, there are many of them.
	maxAimed = 10_000
	// fewUsers is how many users are always compared, and how many are looked at to choose the limits.
	fewUsers = 20
)

// nestedWork is how many required flags and segments the evaluators of the vendors can evaluate for all the users.
func (run *run) nestedWork() float64 {
	const slower = 5
	all := 1e7
	if run.opts.OnlyDifferences {
		all = 3e6 // a few seconds
	}
	if run.en.File.Source.Vendor == vendorStatsig { // its SDK also gathers the gates read at each level
		all /= slower
	}
	return all
}

// nestedSample gives what the evaluators evaluate for each flag, for some of the users.
func (run *run) nestedSample(users int) (list []float64, sampled int) {
	if !run.en.Remembers() {
		return nil, 1 // no flag requires another one
	}
	sampled = max(1, min(users, fewUsers))
	for i := range min(users, sampled) {
		evaluate := run.forUser(run.user(i*users/sampled), time.Now())
		for _, key := range run.flags {
			if _, n := evaluate(key); n > 0 {
				list = append(list, n)
			}
		}
	}
	return list, sampled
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
// work for all the users is reasonable, so nothing is left out in most of the projects.
func (run *run) limitNested(users int) {
	least := 100.0
	if run.opts.OnlyDifferences {
		least = 3 // there are few users already
	}
	list, sampled := run.nestedSample(users)
	run.nested = mostNested
	for run.nested > least && float64(users)*nestedCost(list, sampled, run.nested) > run.nestedWork() {
		run.nested = max(least, run.nested/2)
	}
}

// tooLong tells if the evaluators of the vendor would work too long for an answer. Some of the users are still
// compared: the ones that take twice the limit for one user in two. It only depends on the user, not on the workers.
func (run *run) tooLong(number int, nested float64) bool {
	switch {
	case number >= len(run.opts.Users)+run.opts.Random:
		return nested > maxAimed
	case nested <= run.nested:
		return false
	}
	return nested > mostNested || number%int(math.Ceil(nested/run.nested)) != 0
}

// forUser is engine.ForUser, with what the evaluator of the vendor evaluates for each answer. The SDKs of Statsig read
// all the conditions of a rule, also after one that is false or that they do not know, and our engine stops there.
func (run *run) forUser(user map[string]any, now time.Time) func(key string) (engine.Answer, float64) {
	evaluate := run.en.ForUser(user, now)
	if run.needs == nil {
		return evaluate
	}
	known := map[string]float64{}
	var count func(key string, a engine.Answer) float64
	count = func(key string, a engine.Answer) (n float64) {
		if n, ok := known[key]; ok {
			return n
		}
		known[key] = 0 // the SDK stops at a cycle
		rules := run.needs[key]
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
		if len(run.needs[key]) == 0 {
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
