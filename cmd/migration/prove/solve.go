package prove

import (
	"slices"
)

// This file decides if a formula of proof can be true. A flag can have thousands of rules and a rule hundreds of
// thousands of values, so all the work is counted, and it ends at a limit. The limit does not come from a clock: the
// same project must give the same report on every machine.

// budget is the work of the reasons of a project. One unit takes about as long as looking at one condition.
type budget struct {
	spent, limit int64
	// ended tells that something was not looked at. It is set back by the ones who need to know.
	ended bool
}

func (b *budget) take(n int) bool {
	b.spent += int64(n)
	b.ended = b.ended || b.over()
	return !b.over()
}

func (b *budget) over() bool { return b.spent > b.limit }

// literal is a condition, and what it is. It is written on one number, because there can be millions of them.
type literal int32

func literalOf(id int, value bool) literal {
	if value {
		return literal(id<<1 | 1) // #nosec G115 -- the number of conditions
	}
	return literal(id << 1) // #nosec G115 -- the number of conditions
}

func (l literal) id() int     { return int(l >> 1) }
func (l literal) value() bool { return l&1 == 1 }

// What is known of a condition, or of a formula.
type truth int8

const (
	unknown truth = iota
	isKnownFalse
	isKnownTrue
)

func truthOf(value bool) truth {
	if value {
		return isKnownTrue
	}
	return isKnownFalse
}

// maxProofSteps is for one formula: some would take forever.
const maxProofSteps = 2_000_000

// possible tells if formulas can be true together. When it takes too long, they can.
func (p *proof) possible(list ...formula) bool {
	p.left = maxProofSteps
	return p.solve(slices.Clone(list), nil)
}

// stopped tells that the answer is not known, for this formula or for all of them.
func (p *proof) stopped() bool { return p.left < 0 || p.work.over() }

func (p *proof) step(n int) bool {
	if p.left -= n; p.left < 0 {
		p.work.ended = true
		return false
	}
	return p.work.take(n)
}

// solve looks for conditions that make every formula of todo true, and one part of each formula of choices.
func (p *proof) solve(todo, choices []formula) bool {
	mark := len(p.trail)
	ok := p.search(todo, choices)
	for _, l := range p.trail[mark:] {
		p.known[l.id()] = unknown
	}
	p.trail = p.trail[:mark]
	return ok
}

func (p *proof) search(todo, choices []formula) bool {
	first := choices == nil
	for {
		ok, added := p.need(todo)
		if !ok {
			return false
		}
		if p.stopped() {
			return true
		}
		choices = shortestLast(choices, added)
		if first { // what is already decided leaves fewer choices
			if choices, ok = p.simplify(choices); !ok {
				return false
			}
			first = false
		}
		// The shortest choice first: the others can then be decided by it.
		todo = nil
		for len(choices) > 0 && todo == nil {
			next := choices[len(choices)-1]
			choices = choices[:len(choices)-1]
			options, done := p.options(next)
			if p.stopped() {
				return true
			}
			switch {
			case done:
			case len(options) == 0:
				return false
			case len(options) == 1:
				todo = slices.Clone(options)
			default:
				try := func(simple bool) bool {
					return slices.ContainsFunc(options, func(f formula) bool {
						return simple == (f.kind > isAny) && p.solve([]formula{f}, choices[:len(choices):len(choices)])
					})
				}
				return try(true) || try(false) // a whole segment has more ways to be wrong
			}
		}
		if todo == nil {
			if p.keep {
				p.model = slices.Clone(p.trail)
			}
			return true
		}
	}
}

// need makes the formulas true, except the ones that leave a choice, which it returns. It is false when it cannot.
func (p *proof) need(todo []formula) (ok bool, choices []formula) {
	for len(todo) > 0 {
		if !p.step(1) {
			return true, nil
		}
		f := todo[len(todo)-1]
		todo = todo[:len(todo)-1]
		switch f.kind {
		case isAll:
			todo = append(todo, f.kids...)
		case isAny:
			switch len(f.kids) {
			case 0:
				return false, nil
			case 1:
				todo = append(todo, f.kids[0])
			default:
				choices = append(choices, f)
			}
		default:
			if !p.assume(literalOf(f.id, f.kind == isTrue)) {
				return false, nil
			}
		}
	}
	return true, choices
}

// assume says what a condition is, and everything that follows from it. It is false when this contradicts what is
// known.
func (p *proof) assume(l literal) bool {
	if missing := len(p.ids) - len(p.known); missing > 0 {
		p.known = append(p.known, make([]truth, missing)...)
	}
	set := func(l literal) bool {
		want := truthOf(l.value())
		if have := p.known[l.id()]; have != unknown {
			return have == want
		}
		p.known[l.id()] = want
		p.trail = append(p.trail, l)
		return true
	}
	if !set(l) {
		return false
	}
	if other, ok := p.opposite[l.id()]; ok && l.value() && !set(literalOf(other, false)) {
		return false
	}
	// What follows from these ones would say nothing more: they are all about the same value of the user.
	list := p.follow(l)
	if !p.step(1 + len(list)/4) { //nolint:mnd // it is quick
		return true
	}
	return !slices.ContainsFunc(list, func(l literal) bool { return !set(l) })
}

// simplify leaves out the choices that are made, and makes the ones that have only one option left.
func (p *proof) simplify(choices []formula) ([]formula, bool) {
	for again := true; again; {
		again = false
		var kept, added []formula
		for _, f := range choices {
			options, done := p.options(f)
			switch {
			case done:
			case len(options) == 0:
				return nil, false
			case len(options) == 1:
				ok, more := p.need(slices.Clone(options))
				if !ok {
					return nil, false
				}
				added, again = append(added, more...), true
			default:
				kept = append(kept, f)
			}
		}
		if p.stopped() {
			return nil, true
		}
		choices = shortestLast(kept, added)
	}
	return choices, true
}

// options lists the parts of a choice that can still be true. done tells that one of them is.
func (p *proof) options(f formula) (list []formula, done bool) {
	if slices.ContainsFunc(f.kids, func(kid formula) bool { return kid.kind > isAny && p.truth(kid) == isKnownTrue }) {
		return nil, true // the long parts do not matter
	}
	for i, kid := range f.kids {
		switch p.truth(kid) {
		case isKnownTrue:
			return nil, true
		case isKnownFalse:
			if list == nil {
				list = append(make([]formula, 0, len(f.kids)), f.kids[:i]...)
			}
		case unknown:
			if list != nil {
				list = append(list, kid)
			}
		}
	}
	if list == nil {
		return f.kids[:len(f.kids):len(f.kids)], false
	}
	return list, false
}

// truth is what is already known of a formula.
func (p *proof) truth(f formula) truth {
	if !p.step(1) {
		return unknown
	}
	switch f.kind {
	case isTrue, isFalse:
		if f.id >= len(p.known) || p.known[f.id] == unknown {
			return unknown
		}
		return truthOf((p.known[f.id] == isKnownTrue) == (f.kind == isTrue))
	case isAll, isAny:
	}
	stop, out := truthOf(f.kind == isAny), truthOf(f.kind == isAll)
	for _, simple := range []bool{true, false} { // a kid can be a whole segment
		for _, kid := range f.kids {
			if simple != (kid.kind > isAny) {
				continue
			}
			switch p.truth(kid) {
			case stop:
				return stop
			case unknown:
				out = unknown
			}
		}
	}
	return out
}

func shortestLast(choices, added []formula) []formula {
	if len(added) == 0 {
		return choices
	}
	out := slices.Concat(choices, added)
	slices.SortStableFunc(out, func(a, b formula) int { return len(b.kids) - len(a.kids) })
	return out
}

// group has the conditions on the same attribute.
type group struct {
	// byValue finds the conditions that compare something with a value. A flag can have a rule for each of its users.
	byValue map[string][]int
	equal   []int
	sets    []int // "the attribute exists"
	others  []int
	// mixed tells if some of the conditions of equal ignore the case, and not all. It was seen for the first ones.
	mixed   truth
	counted int
}

// learn remembers what a condition says.
func (p *proof) learn(id int, f *fact) {
	if p.facts[id] != nil {
		return
	}
	p.facts[id] = f
	g := p.groups[f.about]
	if g == nil {
		g = &group{byValue: map[string][]int{}}
		p.groups[f.about] = g
	}
	switch {
	case f.how == howSet:
		g.sets = append(g.sets, id)
	case f.byValue():
		g.equal = append(g.equal, id)
		name := f.comparisonName()
		for k := range f.keySet() {
			g.byValue[name+k] = append(g.byValue[name+k], id)
		}
		p.work.take(len(f.keys))
	default:
		g.others = append(g.others, id)
	}
}

// follow lists what a condition says about the others on the same attribute.
func (p *proof) follow(l literal) []literal {
	f := p.facts[l.id()]
	if f == nil {
		return nil
	}
	if out, ok := p.next[l]; ok {
		return out
	}
	var out []literal
	g := p.groups[f.about]
	add := func(id int, relation func(a, b *fact) (implies, excludes bool)) {
		if id == l.id() {
			return
		}
		if known, result := f.followsWith(l.value(), p.facts[id], relation); known {
			out = append(out, literalOf(id, result))
		}
	}
	compare := func(list []int) {
		for _, id := range list {
			if other := p.facts[id]; !p.work.take(1 + (len(f.values)+len(other.values))/4) { //nolint:mnd // it is quick
				return
			}
			add(id, relation)
		}
	}
	compare(g.sets)
	switch {
	case f.byValue():
		p.followValues(f, l, g, add)
		if f.how == howEqual {
			compare(g.others)
		}
	case f.how == howSet:
		compare(g.others)
		compare(g.equal)
	default:
		compare(g.others)
		if f.domain == "" && l.value() == f.negative { // a value of the other one can be one that this one refuses
			compare(g.equal)
		}
	}
	if !p.work.over() {
		p.next[l] = out
	}
	return out
}

// followValues compares lists of values by counting what they share.
func (p *proof) followValues(f *fact, l literal, g *group, add func(int, func(a, b *fact) (implies, excludes bool))) {
	shared, name := map[int]int{}, f.comparisonName()
	var found []int
	for _, k := range f.distinct() {
		if !p.work.take(1) {
			return
		}
		for _, id := range g.byValue[name+k] {
			if p.facts[id].fold != f.fold {
				continue
			}
			if shared[id] == 0 {
				found = append(found, id)
			}
			shared[id]++
		}
	}
	// A value that is in one list only says something about the other list when the user has one value.
	if l.value() && !f.negative && f.oneText() || g.folds(p) {
		found = g.equal
	}
	if !p.work.take(2 * len(found)) {
		return
	}
	for _, id := range found {
		other := p.facts[id]
		if other.fold != f.fold {
			if !p.work.take(len(f.values)) {
				return
			}
			add(id, relation)
			continue
		}
		add(id, func(a, b *fact) (implies, excludes bool) {
			n := shared[id]
			return n > 0 && n == len(a.keySet()), n == 0 && a.how == howEqual && b.how == howEqual && a.oneText() && b.readable()
		})
	}
}

// folds tells if some of the conditions ignore the case, and not all.
func (g *group) folds(p *proof) bool {
	if g.mixed == unknown || g.counted != len(g.equal) {
		g.counted = len(g.equal)
		g.mixed = truthOf(slices.ContainsFunc(g.equal, func(id int) bool {
			return p.facts[id].fold != p.facts[g.equal[0]].fold
		}))
	}
	return g.mixed == isKnownTrue
}

// byValue tells if a condition says nothing more than which values it has.
func (f *fact) byValue() bool {
	if f.domain != "" {
		return false
	}
	switch f.how {
	case howStarts, howEnds, howContains, howSet, howAnswers, howAllInList:
		return false
	}
	return true
}

func (f *fact) comparisonName() string { return f.how + "\x00" }

// oneText tells if a user who matches one of the values has this text and nothing else.
func (f *fact) oneText() bool { return f.how == howEqual && f.single && f.texts() }

// keySet has the values, as JSON texts.
func (f *fact) keySet() map[string]struct{} {
	if f.keyed == nil {
		f.keyed = make(map[string]struct{}, len(f.keys))
		for _, k := range f.keys {
			f.keyed[k] = struct{}{}
		}
	}
	return f.keyed
}

// distinct is keySet in the order of the values.
func (f *fact) distinct() []string {
	if len(f.keySet()) == len(f.keys) {
		return f.keys
	}
	seen := make(map[string]struct{}, len(f.keyed))
	return slices.DeleteFunc(slices.Clone(f.keys), func(k string) bool {
		_, before := seen[k]
		seen[k] = struct{}{}
		return before
	})
}

// texts tells if all the values are texts that every SDK reads in the same way.
func (f *fact) texts() bool {
	if f.simple == unknown {
		f.simple = truthOf(len(f.values) > 0 && !slices.ContainsFunc(f.values, func(v any) bool {
			s, ok := v.(string)
			return !ok || !simpleText.MatchString(s)
		}))
	}
	return f.simple == isKnownTrue
}

// readable is like texts, but a list without any value, or with an empty text, is one too.
func (f *fact) readable() bool {
	if f.texts() {
		return true
	}
	if f.legible == unknown {
		f.legible = truthOf(!slices.ContainsFunc(f.values, func(v any) bool {
			s, ok := v.(string)
			return !ok || s != "" && !simpleText.MatchString(s)
		}))
	}
	return f.legible == isKnownTrue
}
