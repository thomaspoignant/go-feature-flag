package prove

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
)

// This file tries every value of the conditions at least once, and the values beside them. Random users only have a few
// of the values of a long list: one that is wrong would not be seen. For each condition it takes a user for whom the
// condition decides of the answer, and writes the values one after the other in this user.

// listed is a condition with values.
type listed struct {
	c      *flagfile.Condition // the first one, when several ones with the same operator are joined by "or"
	owners []owner             // where users meet it
	values []any
	beside []any // values that are not in the condition, but close to it

	// What prepare found. at is nil when the condition decides of the answer of no known user.
	flag string
	base map[string]any
	at   place
	many bool // the value is written in a list
	cost int64

	// left counts the values that were not tried, by reason.
	left map[string]int64
	// hidden tells that users only meet it in the rules of owners.
	hidden bool
}

// Why some values of the conditions were not tried.
const (
	ValuesNoWork   = "a larger --aim tries more of them"
	ValuesNoSearch = "they are only tried with --random and --aim"
	ValuesNoEffect = "no user was found whose answer depends on them"
	ValuesSkipped  = "the answers of the users who have them could not be compared"
)

func (l *listed) leave(why string, n int) {
	if n <= 0 {
		return
	}
	if l.left == nil {
		l.left = map[string]int64{}
	}
	l.left[why] += int64(n)
}

type owner struct {
	flag string
	rule int
}

const (
	// listedWork is the least work spent on the values, in the unit of searcher.work. It takes a few seconds.
	listedWork = 5_000_000
	// shortList is how many values a condition has at most, to try also the values beside each of them.
	shortList = 20
	maxOwners = 3
)

// tryListed compares the users with the values of the conditions.
func (run *run) tryListed(known *places, samples []map[string]any, sends func([]string, any) bool) {
	// As long as the generated users, like the other users that are built. See aim.
	budget := max(int64(cmp.Or(run.opts.Aim, 1)*listedWork), run.comparing)
	all := run.values
	p := &preparation{
		run: run, places: known, samples: samples, sends: sends, now: time.Now(), size: run.size,
		users: map[int]map[string]any{},
	}
	// The preparation has a third of the work. When it is not enough, only some of the conditions are tried.
	const part, evaluations = 3, 16
	need := func(l *listed) int64 { return evaluations * p.size[l.owners[0].flag] }
	total := int64(0)
	for _, l := range all {
		total += need(l)
	}
	ready := all
	if limit := budget / part; total > limit {
		ready = spaced(all, int(float64(len(all))*float64(limit)/float64(total)))
		chosen := map[*listed]bool{}
		for _, l := range ready {
			chosen[l] = true
		}
		for _, l := range all {
			if !chosen[l] {
				l.leave(ValuesNoWork, len(l.values))
			}
		}
	}
	p.each(ready, need)
	budget -= p.spent.Load()
	ready = slices.DeleteFunc(slices.Clone(ready), func(l *listed) bool {
		if l.at == nil {
			l.leave(ValuesNoEffect, len(l.values))
		}
		return l.at == nil
	})
	slices.SortStableFunc(ready, func(a, b *listed) int { return cmp.Compare(len(a.values), len(b.values)) })
	run.tryValues(ready, budget, p)
}

// tryValues compares a user for each value, then for the ones beside them.
func (run *run) tryValues(ready []*listed, budget int64, p *preparation) {
	var users []aimedUser
	add := func(l *listed, values []any) (sent, kept int) {
		if n := max(0, budget/l.cost); int64(len(values)) > n {
			values = spaced(values, int(n))
		}
		budget -= int64(len(values)) * l.cost
		for _, v := range values {
			if v, ok := p.written(l.at, v, l.many); ok {
				users = append(users, aimedUser{user: l.base, flag: l.flag, at: l.at, value: v})
				sent++
			}
		}
		return sent, len(values)
	}
	compare := func() {
		run.aimed = append(run.aimed, users...)
		run.compare(len(users), func(n int) (map[string]any, []string) {
			return users[n].build(), []string{users[n].flag}
		})
		users = nil
	}
	of, sent := map[string][]*listed{}, map[*listed]int64{}
	for _, l := range ready {
		n, kept := add(l, l.values)
		l.leave(ValuesNoWork, len(l.values)-kept)
		l.leave(ValuesNoEffect, kept-n) // the SDKs cannot send them
		of[l.flag], sent[l] = append(of[l.flag], l), int64(n)
	}
	for _, w := range run.workers {
		clear(w.skipped)
	}
	compare()
	for flag, list := range of {
		skipped := int64(0)
		for _, w := range run.workers {
			skipped += w.skipped[flag]
		}
		for _, l := range list { // which one of the conditions does not matter for the report
			n := min(skipped, sent[l])
			l.leave(ValuesSkipped, int(n))
			skipped -= n
		}
	}
	for _, l := range ready {
		add(l, l.beside)
	}
	compare()
}

// countValues writes in the report which values were tried. The ones of the rules that certainly no user reaches do not
// count.
func (run *run) countValues(r *Report) {
	for _, l := range run.values {
		if l.left == nil && l.flag == "" { // no search
			l.leave(ValuesNoSearch, len(l.values))
		}
		n := int64(len(l.values))
		tried := n
		for _, left := range l.left {
			tried -= left
		}
		if tried == 0 && l.hidden && !slices.ContainsFunc(l.owners, func(o owner) bool { return !r.neverReached(o) }) {
			continue
		}
		r.Values += n
		r.ValuesTried += tried
		if l.left == nil {
			continue
		}
		fr := r.Flags[l.owners[0].flag]
		if fr.ValuesNotTried == nil {
			fr.ValuesNotTried = map[string]int64{}
		}
		for why, n := range l.left {
			fr.ValuesNotTried[why] += n
		}
	}
}

// neverReached tells if no user can reach a rule.
func (r *Report) neverReached(o owner) bool {
	return slices.ContainsFunc(r.Flags[o.flag].Unreached, func(u Unreached) bool {
		return u.Certain && (u.Part == everyRule || u.Part == target{rule: o.rule}.label())
	})
}

// spaced keeps n elements of a list, at the same distance from each other.
func spaced[T any](list []T, n int) []T {
	out := make([]T, 0, n)
	for i := range n {
		out = append(out, list[i*len(list)/n])
	}
	return out
}

// valuesPerWork is how many values of a list the evaluators of a vendor look at for one unit of work, when they do not
// have them in a set. It was measured with a list of 50,000 texts.
func valuesPerWork(vendor string) float64 {
	switch vendor {
	case vendorGrowthBook, vendorLaunchDarkly:
		return 10_000
	case vendorConfigCat:
		return 1_000
	case vendorUnleash:
		return 100
	case vendorStatsig:
		return 40
	}
	return 4 // Flagsmith and Flipt read the text of the list again each time
}

// valuesOf counts the values of a condition, also the ones inside a text.
func valuesOf(c *flagfile.Condition) (n float64) {
	for _, v := range c.Values {
		switch v := v.(type) {
		case []any:
			n += float64(len(v))
		case string:
			n += float64(1 + strings.Count(v, ","))
		default:
			n++
		}
	}
	return n
}

// sizes measures the work of one answer of each flag, in our engine and in the ones of the vendor.
func (run *run) sizes() map[string]int64 {
	const rules, expression = 1, 25 // for each condition
	file := run.en.File
	perValue := 1 / valuesPerWork(file.Source.Vendor)
	segments := map[string]float64{}
	var walk func(c *flagfile.Condition) float64
	walk = func(c *flagfile.Condition) float64 {
		if c == nil {
			return 0
		}
		out := walk(c.Not)
		if c.Op != "" {
			out += rules
		}
		if c.Op == "REGEX" { // the SDK of Flagsmith compiles it for each user
			out += expression
		}
		out += perValue * valuesOf(c)
		for _, name := range segmentsOf(file, c) {
			n, ok := segments[name]
			if !ok {
				segments[name] = 0 // for the segments that contain each other
				for i := range file.Segments[name].Rules {
					n += walk(file.Segments[name].Rules[i].If)
				}
				segments[name] = n
			}
			out += n
		}
		for _, list := range [][]flagfile.Condition{c.All, c.Any} {
			for i := range list {
				out += walk(&list[i])
			}
		}
		return out
	}
	const most = 1e12
	out := make(map[string]int64, len(run.flags))
	for _, key := range run.flags {
		n := float64(answerWork)
		if def := file.Flags[key]; def != nil && !def.Disable {
			for i := range def.Targeting {
				n += walk(def.Targeting[i].If)
			}
		}
		out[key] = int64(min(n, most))
	}
	return out
}

// checkedWork is the work of a comparison without aimed users. It takes less than a minute.
const checkedWork = 15_000_000

// fewer gives the number of generated users that this work allows, for the projects with long lists or with flags that
// require many others.
func (run *run) fewer() int {
	users := min(run.opts.Random, int(checkedWork/max(1, run.sizeOfAll)))
	list, plain, cycles, sampled := run.nestedSample(run.opts.Random)
	cost := nestedCost(append(list, plain...), sampled, mostNested)
	if run.en.File.Source.Vendor == vendorStatsig {
		cost += float64(cycles*cycleCost) / float64(sampled)
	}
	if cost > 0 {
		users = min(users, int(run.nestedWork()/cost))
	}
	return min(run.opts.Random, max(fewUsers, users))
}

// compareSkipped looks for other users when fewer were generated, for the flags without any answer that could be
// compared: being in Report.Incomplete must not depend on the speed.
func (run *run) compareSkipped(asked int) {
	const batch = 50
	for work := int64(0); run.done < len(run.opts.Users)+asked && work < checkedWork; {
		var left []string
		for _, key := range run.flags {
			all := &FlagReport{NotCompared: map[string]int64{}}
			for _, w := range run.workers {
				fr := w.report.Flags[key]
				all.engine += fr.engine
				for why, n := range fr.NotCompared {
					all.NotCompared[why] += n
				}
			}
			if all.NotCompared[TooLong] == 0 && all.incomplete() {
				left = append(left, key)
				work += batch * (run.size[key] + int64(run.references[key]))
			}
		}
		if len(left) == 0 {
			return
		}
		first := run.done
		run.compare(min(batch, len(run.opts.Users)+asked-first), func(n int) (map[string]any, []string) {
			return run.random(first + n), left
		})
	}
}

// segmentsOf lists the segments that a condition names.
func segmentsOf(file *flagfile.File, c *flagfile.Condition) []string {
	if !strings.Contains(c.Op, "egment") && c.Op != "savedGroup" && !isInGroup(c) {
		return nil
	}
	var out []string
	for _, v := range c.Values {
		if name, ok := v.(string); ok && file.Segments[name] != nil {
			out = append(out, name)
		}
	}
	return out
}

// listed finds the conditions with values, in the order of the flags. A condition of a segment is there once.
func (run *run) listed() []*listed {
	file := run.en.File
	c := &collector{
		file: file, lost: newLost(file, run.imported),
		known: map[*flagfile.Condition]*listed{}, joined: map[string]*listed{}, uses: map[string]int{},
	}
	eachCondition(file, func(_ string, condition *flagfile.Condition) {
		for _, name := range segmentsOf(file, condition) {
			c.uses[name]++
		}
	})
	for _, key := range run.flags {
		def := file.Flags[key]
		if def == nil || def.Disable {
			continue
		}
		seen := map[string]bool{}
		for i := range def.Targeting {
			c.walk(def.Targeting[i].If, nil, where{owner{key, i}, "flag " + key, seen, true})
		}
	}
	return c.list
}

type collector struct {
	file   *flagfile.File
	lost   lostValues
	known  map[*flagfile.Condition]*listed
	joined map[string]*listed // the first ones of each kind inside an "or"
	list   []*listed
	uses   map[string]int // the conditions that name each segment
}

// where is the place of a condition: the rule that users meet, the flag or the segment that has it, and the segments
// already seen for this flag.
type where struct {
	owner
	holder string
	seen   map[string]bool
	once   bool // nothing else has the segments on the way
}

// walk goes through a condition. or is the list that has it, when one of them is enough.
func (l *collector) walk(c, or *flagfile.Condition, w where) {
	if c == nil {
		return
	}
	l.walk(c.Not, nil, w)
	switch names := segmentsOf(l.file, c); {
	case c.Op == "":
		for i := range c.All {
			l.walk(&c.All[i], nil, w)
		}
		if len(c.All) > 0 {
			return
		}
		for i := range c.Any {
			l.walk(&c.Any[i], c, w)
		}
	case isInGroup(c):
		for _, name := range names {
			l.addMembers(name, c, w)
		}
	case strings.Contains(c.Op, "egment") || len(names) > 0:
		for _, name := range names {
			if w.seen[name] {
				continue
			}
			w.seen[name] = true
			inside := where{w.owner, "segment " + name, w.seen, w.once && l.uses[name] == 1}
			for i := range l.file.Segments[name].Rules {
				l.walk(l.file.Segments[name].Rules[i].If, nil, inside)
			}
		}
	case c.Split == nil && flagRead(c) == "" && len(c.Values) > 0:
		l.add(c, or, w)
	}
}

// isInGroup finds "$inGroup" and "$notInGroup" of GrowthBook: they compare their attribute with the list of a group.
func isInGroup(c *flagfile.Condition) bool { return c.Op == "inGroup" || c.Op == "notInGroup" }

// addMembers adds the members of a group, for the attribute of the condition that names it.
func (l *collector) addMembers(name string, c *flagfile.Condition, w where) {
	group := l.file.Segments[name]
	if len(group.Rules) != 1 || group.Rules[0].If == nil || group.Rules[0].If.Op != "in" {
		return // only a list has members
	}
	same := fmt.Sprintf("group %q %q", name, c.Attribute)
	if first := l.joined[same]; first != nil {
		l.known[c] = first
	} else {
		members := group.Rules[0].If
		values := append(valuesIn(l.file.Source.Vendor, members), l.lost.of("segment "+name, members)...)
		if len(values) == 0 {
			return
		}
		found := &listed{c: c, values: values, hidden: w.once && l.uses[name] == 1}
		l.joined[same], l.known[c], l.list = found, found, append(l.list, found)
	}
	l.add(c, nil, w)
}

func (l *collector) add(c, or *flagfile.Condition, w where) {
	found := l.known[c]
	if found == nil {
		values := append(valuesIn(l.file.Source.Vendor, c), l.lost.of(w.holder, c)...)
		if len(values) == 0 {
			return
		}
		same := fmt.Sprintf("%p %s %s %s %v", or, c.Op, c.Kind, c.Attribute, c.Negate)
		if first := l.joined[same]; first != nil && or != nil {
			first.values, l.known[c] = append(first.values, values...), first
			return
		}
		found = &listed{c: c, values: values, hidden: w.once}
		l.joined[same], l.known[c], l.list = found, found, append(l.list, found)
	}
	other := func(o owner) bool { return o.flag == w.flag }
	if len(found.owners) < maxOwners && !slices.ContainsFunc(found.owners, other) {
		found.owners = append(found.owners, w.owner)
	}
}

// valuesIn reads the values of a condition. Some vendors write a list in a text.
func valuesIn(vendor string, c *flagfile.Condition) []any {
	var out []any
	for _, v := range c.Values {
		switch v := v.(type) {
		case []any:
			out = append(out, v...)
		case string:
			var list []any
			switch {
			case strings.HasPrefix(v, "[") && json.Unmarshal([]byte(v), &list) == nil:
				out = append(out, list...)
			case vendor == vendorFlagsmith && c.Op == "IN":
				for part := range strings.SplitSeq(v, ",") {
					out = append(out, part)
				}
			default:
				out = append(out, v)
			}
		case int:
			out = append(out, float64(v))
		default:
			out = append(out, v)
		}
	}
	return out
}

// lostValues has the values that the original has, and that the flag file does not have any more: nobody would try
// them.
type lostValues map[string][]any

func newLost(file, imported *flagfile.File) lostValues {
	if imported == nil {
		return nil
	}
	have := map[string]map[string]bool{}
	id := func(v any) string { return fmt.Sprintf("%T %v", v, v) }
	vendor := file.Source.Vendor
	eachCondition(file, func(holder string, c *flagfile.Condition) {
		name := holder + "\x00" + c.Attribute
		if have[name] == nil {
			have[name] = map[string]bool{}
		}
		for _, v := range valuesIn(vendor, c) {
			have[name][id(v)] = true
		}
	})
	out := lostValues{}
	eachCondition(imported, func(holder string, c *flagfile.Condition) {
		name := holder + "\x00" + c.Attribute
		for _, v := range valuesIn(vendor, c) {
			if known := have[name]; known != nil && !known[id(v)] {
				known[id(v)], out[name] = true, append(out[name], v)
			}
		}
	})
	return out
}

// of gives the lost values to the first condition that asks for them.
func (l lostValues) of(holder string, c *flagfile.Condition) []any {
	name := holder + "\x00" + c.Attribute
	defer delete(l, name)
	return l[name]
}

func eachCondition(file *flagfile.File, do func(holder string, c *flagfile.Condition)) {
	walk := func(holder string, c *flagfile.Condition) {
		walkCondition(c, func(c *flagfile.Condition) { do(holder, c) })
	}
	for _, key := range slices.Sorted(maps.Keys(file.Flags)) {
		for i := range file.Flags[key].Targeting {
			walk("flag "+key, file.Flags[key].Targeting[i].If)
		}
	}
	for _, key := range slices.Sorted(maps.Keys(file.Segments)) {
		if file.Segments[key] == nil {
			continue
		}
		for i := range file.Segments[key].Rules {
			walk("segment "+key, file.Segments[key].Rules[i].If)
		}
	}
}

// preparation finds a user for each condition.
type preparation struct {
	run     *run
	places  *places
	samples []map[string]any
	sends   func([]string, any) bool
	now     time.Time
	size    map[string]int64
	spent   atomic.Int64

	mu    sync.Mutex
	users map[int]map[string]any // the ones already generated again
}

// each shares the conditions between the workers. What is found for one does not depend on the others.
func (p *preparation) each(list []*listed, need func(l *listed) int64) {
	const patience = 5 // most of the conditions need a few evaluations
	var next atomic.Int64
	var wg sync.WaitGroup
	for range p.run.workers {
		wg.Go(func() {
			for i := int(next.Add(1)) - 1; i < len(list); i = int(next.Add(1)) - 1 {
				seed := rand.New(rand.NewPCG(p.run.opts.Seed, uint64(i))) // #nosec G404 G115 -- reproducible on purpose
				p.spent.Add(p.one(list[i], patience*need(list[i]), seed))
			}
		})
	}
	wg.Wait()
}

func (p *preparation) one(l *listed, limit int64, r *rand.Rand) (work int64) {
	l.beside = beside(r, l.values)
	where := p.where(l.c)
	const some = 14 // the values of "greater than 2.4.0" and "before today" do not match
	tests := slices.Concat(
		[]any{l.values[0], l.values[len(l.values)-1], l.values[len(l.values)/2]},
		spaced(l.beside, min(len(l.beside), some)),
	)
	for _, o := range l.owners {
		for _, base := range p.bases(o, r) {
			for _, at := range where {
				for _, many := range []bool{false, true} {
					if p.decides(o.flag, base, at, many, tests, &work) {
						_, nested := p.run.forUser(base, p.now)(o.flag)
						l.flag, l.base, l.at, l.many = o.flag, base, at, many
						l.cost = p.size[o.flag] + int64(min(nested, maxAimed))
						return work
					}
					if work > limit {
						return work
					}
				}
			}
		}
	}
	return work
}

// where lists the places where the attribute of a condition can be.
func (p *preparation) where(c *flagfile.Condition) []place {
	const most = 4
	out := p.places.of(attributeOf(c), c.Kind)
	if c.Attribute == "" {
		out = slices.Concat(p.places.ids, out)
	}
	out = slices.DeleteFunc(slices.Clone(out), func(at place) bool { return !p.sends(at, someText) && !p.sends(at, 1.0) })
	return out[:min(len(out), most)]
}

// bases lists users who may show what a condition of a rule does: the first one who reached the rule, or a rule after
// it.
func (p *preparation) bases(o owner, r *rand.Rand) []map[string]any {
	var out []map[string]any
	for _, rule := range []int{o.rule, defaultRule, o.rule + 1} {
		if n, ok := p.run.reached(o.flag, target{rule: rule}.label()); ok {
			out = append(out, p.user(n))
		}
	}
	for range 3 {
		if len(p.samples) > 0 {
			out = append(out, p.samples[r.IntN(len(p.samples))])
		}
	}
	return out
}

func (p *preparation) user(n int) map[string]any {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.users[n] == nil {
		p.users[n] = Clone(p.run.user(n))
	}
	return p.users[n]
}

// decides tells if the answer of a flag changes with the value at a place.
func (p *preparation) decides(
	flag string, base map[string]any, at place, many bool, tests []any, work *int64,
) bool {
	first := ""
	for i, v := range append([]any{removed{}}, tests...) {
		v, ok := p.written(at, v, many)
		if !ok {
			continue
		}
		*work += p.size[flag]
		a := p.run.en.EvaluateAt(flag, with(base, at, v), p.now)
		got := strings.Join(p.run.parts(flag, nil, a, p.now, nil), "\n")
		if i == 0 || first == "" {
			first = got
		} else if got != first {
			return true
		}
	}
	return false
}

// written gives a value the form that a user can have.
func (p *preparation) written(at place, v any, many bool) (any, bool) {
	if _, gone := v.(removed); gone {
		return v, true
	}
	if n, ok := v.(float64); ok && !many && !p.sends(at, v) {
		v = formatNumber(n)
	}
	if many {
		v = []any{v}
	}
	return v, p.sends(at, v)
}

// beside lists values close to the ones of a condition: just under, just over, or with another case.
func beside(r *rand.Rand, values []any) []any {
	const most, near = 24, 0.001
	if len(values) > shortList {
		values = values[:3]
	}
	seen := map[string]bool{}
	id := func(v any) string { return fmt.Sprintf("%T %v", v, v) }
	for _, v := range values {
		seen[id(v)] = true
	}
	var out []any
	for _, v := range values {
		list := around(r, v)
		if n, ok := v.(float64); ok {
			list = append([]any{n - near, n + near}, list...)
		}
		for _, x := range list[:min(len(list), most)] {
			if !seen[id(x)] {
				seen[id(x)], out = true, append(out, x)
			}
		}
	}
	return out
}

// walkCondition goes through a condition and the ones inside.
func walkCondition(c *flagfile.Condition, do func(c *flagfile.Condition)) {
	if c == nil {
		return
	}
	if c.Op != "" {
		do(c)
	}
	walkCondition(c.Not, do)
	for _, list := range [][]flagfile.Condition{c.All, c.Any} {
		for i := range list {
			walkCondition(&list[i], do)
		}
	}
}
