package prove

import (
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
)

// This file says why a part of a flag cannot be reached. It only uses what is true for every operator of every vendor:
// a condition cannot be true and false for the same user. So it finds the usual mistakes, a rule hidden by another one
// for example, and never says that a part is out of reach when it is only hard to reach.

// proof is a formula: everything that must be true, or false, for a user.
type proof struct {
	file *flagfile.File
	// ids numbers the conditions that are the same.
	ids map[string]int
	// opposite is the same condition with the other value of "negate". They are never both true.
	opposite map[int]int
	steps    int
	// facts are the conditions whose operator is known.
	facts map[int]*fact
	// rollouts are the conditions of Unleash on the place of a user.
	rollouts map[int]*flagfile.Condition
	// where is the segment being written, and depth how many of them.
	where string
	depth int
	// local tells that all the users are compared with the evaluator of Flipt inside its SDKs. Its server reads some
	// conditions in another way.
	local bool
	loops bool                         // Flagsmith: segments that read the answer of a flag can depend on themselves
	full  func(s *flagfile.Split) bool // every user gets a variation
	next  map[formulaKey][]formula     // what follow found
	// results tells what a condition can give, when it does not depend on the user.
	results func(c *flagfile.Condition) (results, bool)
}

type formulaKind int

const (
	isAll formulaKind = iota
	isAny
	isTrue  // the condition is true
	isFalse // the condition is not true
)

type formula struct {
	kind formulaKind
	kids []formula
	id   int
}

func allOf(list ...formula) formula { return formula{kind: isAll, kids: list} }
func anyOf(list ...formula) formula { return formula{kind: isAny, kids: list} }

// certainly and never are the formulas without condition.
func certainly() formula { return allOf() }
func never() formula     { return anyOf() }

func (p *proof) id(key string) int {
	id, ok := p.ids[key]
	if !ok {
		id = len(p.ids)
		p.ids[key] = id
	}
	return id
}

// condition writes a condition of a flag, or its opposite.
func (p *proof) condition(c *flagfile.Condition, want bool) formula {
	switch {
	case c == nil:
		return p.list(nil, true, want)
	case !want && p.mayBreak(c, 0):
		return certainly() // then "not" is not true either: nothing is sure
	case c.Op != "":
		return p.leaf(c, want)
	case c.Not != nil:
		return p.condition(c.Not, !want)
	case len(c.All) == 0 && len(c.Any) > 0:
		return p.list(c.Any, false, want)
	}
	return p.list(c.All, true, want)
}

// mayBreak tells if a condition of GrowthBook has a part that is malformed. When GrowthBook evaluates this part, the
// whole rule does not match, even inside "not".
func (p *proof) mayBreak(c *flagfile.Condition, depth int) bool {
	const maxDepth = 20
	if c == nil || p.file.Source.Vendor != vendorGrowthBook {
		return false
	}
	if c.Op == opInvalid || depth > maxDepth || p.mayBreak(c.Not, depth+1) {
		return true
	}
	if c.Op == "savedGroup" {
		if group := p.file.Segments[oneText(c.Values)]; group != nil {
			for i := range group.Rules {
				if p.mayBreak(group.Rules[i].If, depth+1) {
					return true
				}
			}
		}
	}
	for _, list := range [][]flagfile.Condition{c.All, c.Any} {
		for i := range list {
			if p.mayBreak(&list[i], depth+1) {
				return true
			}
		}
	}
	return false
}

func (p *proof) list(list []flagfile.Condition, all, want bool) formula {
	out := formula{kind: isAny}
	if all == want {
		out.kind = isAll
	}
	for i := range list {
		out.kids = append(out.kids, p.condition(&list[i], want))
		if p.fails(&list[i]) {
			break // the next ones are not evaluated
		}
	}
	return out
}

// fails tells if the evaluation of a condition is an error for every user.
func (p *proof) fails(c *flagfile.Condition) bool {
	if c.Op == "" {
		return false
	}
	r, ok := p.results(c)
	return ok && !r.yes && !r.no || p.unknownType(c)
}

// unknownType finds the constraints of Flipt whose type is not known: the segment does not match, unless it already
// did, and the next constraints change nothing.
func (p *proof) unknownType(c *flagfile.Condition) bool {
	if p.file.Source.Vendor != vendorFlipt || p.where == "" {
		return false
	}
	kind, _, _ := strings.Cut(c.Op, ".")
	return !slices.Contains([]string{"string", "number", "boolean", "datetime", fieldEntityID}, kind)
}

func (p *proof) leaf(c *flagfile.Condition, want bool) formula {
	if p.unknownType(c) {
		return constant(!want)
	}
	read, sure := p.results(c)
	if sure && !read.has(want) {
		return never()
	}
	if f, ok := p.members(c, want); ok {
		return f
	}
	kind := isFalse
	if want {
		kind = isTrue
	}
	if f, ok := rolloutFact(c); ok {
		id := p.id(fmt.Sprintf("rollout %s %v", f.about, f.values))
		p.facts[id], p.rollouts[id] = f, c
		return formula{kind: kind, id: id}
	}
	if f, ok := bucketFact(c); ok && p.file.Source.Vendor == vendorStatsig {
		id := p.id(fmt.Sprintf("bucket %s %s %v", f.about, f.how, f.values))
		p.facts[id] = f
		return formula{kind: kind, id: id}
	}
	if c.Split != nil { // some are drawn again at each evaluation
		id := p.id(fmt.Sprintf("alone %d", len(p.ids)))
		if c.Op == opRollout {
			p.rollouts[id] = c
		}
		return formula{kind: kind, id: id}
	}
	write := func(negate bool) string {
		same := *c
		same.Negate = negate
		data, err := json.Marshal(same)
		if err != nil {
			return fmt.Sprintf("alone %d", len(p.ids))
		}
		return string(data)
	}
	vendor, place := p.file.Source.Vendor, ""
	if strings.Contains(c.Op, "Hashed") || c.Op == opFlagsmithSplit || c.Op == opHashedID {
		place = p.where // the same condition is something else in another segment
	}
	id, other := p.id(place+write(c.Negate)), p.id(place+write(!c.Negate))
	p.opposite[id], p.opposite[other] = other, id
	if sure && len(read.answers) > 0 {
		p.facts[id] = &fact{comparison: comparison{how: howAnswers}, about: "\x00" + flagRead(c), answers: read.answers}
	}
	if p.facts[id] == nil {
		if f := factOf(vendor, c, p.where); f != nil && (p.local || !strings.HasPrefix(c.Op, "number.is")) {
			if f.never(vendor) && want {
				return never()
			}
			p.facts[id] = f
		}
	}
	return formula{kind: kind, id: id}
}

// members writes the conditions of the segments that a condition uses, for the vendors where it means nothing else.
func (p *proof) members(c *flagfile.Condition, want bool) (formula, bool) {
	const maxDepth = 6
	every, negative := false, c.Negate
	switch p.file.Source.Vendor + " " + c.Op {
	case vendorConfigCat + " isInSegment", vendorFlipt + " anySegment", vendorLaunchDarkly + " segmentMatch",
		vendorFlagsmith + " segment":
	case vendorConfigCat + " isNotInSegment":
		negative = true
	case vendorFlipt + " allSegments", vendorUnleash + " segment":
		every = true
	case vendorGrowthBook + " savedGroup":
		if c.Attribute != "" {
			return formula{}, false
		}
	default:
		return formula{}, false
	}
	if p.depth >= maxDepth {
		return formula{}, false
	}
	if p.file.Source.Vendor == vendorFlipt && p.sameSegment(c.Values) {
		return formula{}, false
	}
	in := want != negative
	list := formula{kind: isAny}
	if every == in {
		list.kind = isAll
	}
	for _, v := range c.Values {
		key, _ := v.(string)
		segment := p.file.Segments[key]
		if segment == nil {
			if p.file.Source.Vendor == vendorLaunchDarkly { // it has nobody
				list.kids = append(list.kids, constant(!in))
				continue
			}
			return formula{}, false
		}
		f, ok := p.segment(key, segment, in)
		if !ok {
			return formula{}, false
		}
		if in && !want && p.file.Source.Vendor == vendorConfigCat {
			// ConfigCat also ignores the condition when the segment needs an attribute that the user does not have.
			f = anyOf(f, formula{kind: isTrue, id: p.id("not read " + key)})
		}
		list.kids = append(list.kids, f)
	}
	return list, true
}

// sameSegment tells if several segments of the file are the same one for Flipt. Some of its evaluators only use one.
func (p *proof) sameSegment(keys []any) bool {
	seen := map[any]any{}
	for _, v := range keys {
		key, _ := v.(string)
		var native any = key
		if s := p.file.Segments[key]; s != nil && s.Extra[fieldKey] != nil {
			native = s.Extra[fieldKey]
		}
		if before, ok := seen[native]; ok && before != v {
			return true
		}
		seen[native] = v
	}
	return false
}

func constant(value bool) formula {
	if value {
		return certainly()
	}
	return never()
}

func (p *proof) segment(key string, segment *flagfile.Segment, in bool) (formula, bool) {
	vendor := p.file.Source.Vendor
	free := false // Flagsmith uses it for a user without identity
	if vendor == vendorFlagsmith {
		var reads []string
		if free, reads = withoutIdentity(segment); len(reads) > 0 && p.loops {
			return formula{}, false
		}
	}
	if vendor == vendorGrowthBook && len(segment.Rules) != 1 {
		return formula{}, false // a list of values
	}
	where := p.where
	p.where = key
	p.depth++
	defer func() { p.where, p.depth = where, p.depth-1 }()
	out := never()
	var before []formula
	for i := range segment.Rules {
		r := &segment.Rules[i]
		if r.Exclude != in { // this rule gives the answer
			out.kids = append(out.kids, allOf(append(slices.Clone(before), p.condition(r.If, true))...))
			continue
		}
		before = append(before, p.condition(r.If, false))
	}
	if !in {
		out.kids = append(out.kids, allOf(before...))
	}
	if vendor == vendorFlagsmith && !free {
		anonymous := p.id("no identity")
		if in {
			return allOf(out, formula{kind: isFalse, id: anonymous}), true
		}
		return anyOf(out, formula{kind: isTrue, id: anonymous}), true
	}
	return out, true
}

// loops tells if the segments of a flag of Flagsmith read a flag that comes back to it. It is true when it is not sure.
func loops(file *flagfile.File, key string, path []string, done map[string]bool) bool {
	def := file.Flags[key]
	if def == nil || slices.Contains(path, key) {
		return true
	}
	if done[key] {
		return false
	}
	path = append(path, key)
	for i := range def.Targeting {
		if def.Targeting[i].If == nil {
			continue
		}
		for _, v := range def.Targeting[i].If.Values {
			id, _ := v.(string)
			if segment := file.Segments[id]; segment != nil {
				_, reads := withoutIdentity(segment)
				if slices.ContainsFunc(reads, func(name string) bool { return loops(file, name, path, done) }) {
					return true
				}
			}
		}
	}
	done[key] = true
	return false
}

// withoutIdentity tells if a segment of Flagsmith also works for a user without identity, and the flags that it reads.
func withoutIdentity(segment *flagfile.Segment) (free bool, reads []string) {
	free = true
	var walk func(c *flagfile.Condition)
	walk = func(c *flagfile.Condition) {
		if c == nil {
			return
		}
		if c.Op != "" {
			names := parts(c.Attribute)
			flags := len(names) > 1 && names[0] == "$" && strings.EqualFold(names[1], "flags")
			if flags {
				reads = append(reads, names[min(len(names)-1, 2)])
			}
			free = free && (flags || strings.HasPrefix(c.Attribute, "$.environment"))
		}
		for i := range c.All {
			walk(&c.All[i])
		}
		for i := range c.Any {
			walk(&c.Any[i])
		}
		walk(c.Not)
	}
	for i := range segment.Rules {
		walk(segment.Rules[i].If)
	}
	return free, reads
}

// possible tells if a formula can be true. When it takes too long, it can.
func (p *proof) possible(f formula) bool {
	p.steps = 0
	return p.solve([]formula{f}, map[int]bool{})
}

const maxProofSteps = 20_000

func (p *proof) solve(todo []formula, known map[int]bool) bool {
	var choices []formula
	var set []int
	defer func() {
		for _, id := range set {
			delete(known, id)
		}
	}()
	for len(todo) > 0 {
		if p.steps++; p.steps > maxProofSteps {
			return true
		}
		f := todo[len(todo)-1]
		todo = todo[:len(todo)-1]
		switch f.kind {
		case isAll:
			todo = append(todo, f.kids...)
		case isAny:
			if len(f.kids) == 1 {
				todo = append(todo, f.kids[0])
			} else {
				choices = append(choices, f)
			}
		default:
			want := f.kind == isTrue
			if v, ok := known[f.id]; ok {
				if v != want {
					return false
				}
				continue
			}
			known[f.id] = want
			set = append(set, f.id)
			if other, ok := p.opposite[f.id]; ok && want {
				todo = append(todo, formula{kind: isFalse, id: other})
			}
			todo = append(todo, p.follow(f.id, want)...)
		}
	}
	if len(choices) == 0 {
		return true
	}
	// The shortest choice first: an empty one is impossible.
	i := 0
	for j := range choices {
		if len(choices[j].kids) < len(choices[i].kids) {
			i = j
		}
	}
	rest := slices.Concat(choices[:i], choices[i+1:])
	return slices.ContainsFunc(choices[i].kids, func(kid formula) bool {
		return p.solve(append(slices.Clone(rest), kid), known)
	})
}

// follow lists what a condition says about the others on the same attribute.
func (p *proof) follow(id int, value bool) []formula {
	f := p.facts[id]
	if f == nil {
		return nil
	}
	if p.next == nil {
		p.next = map[formulaKey][]formula{}
	}
	key := formulaKey{id, 0, len(p.facts)}
	if value {
		key[1] = 1
	}
	out, ok := p.next[key]
	if ok {
		return out
	}
	for _, other := range slices.Sorted(maps.Keys(p.facts)) {
		if other == id {
			continue
		}
		if known, result := f.follows(value, p.facts[other]); known {
			kind := isFalse
			if result {
				kind = isTrue
			}
			out = append(out, formula{kind: kind, id: other})
		}
	}
	p.next[key] = out
	return out
}

// formulaKey is a condition, what it is, and how many facts were known.
type formulaKey [3]int

// takes is true when a rule that matches a user always gives the answer, or sends the user after all the rules.
func (p *proof) takes(r *flagfile.Rule) bool {
	return r.OnMiss != flagfile.OnMissNext || r.Split == nil || r.Flag != "" && p.file.Flags[r.Flag] != nil ||
		p.full(r.Split)
}

func (p *proof) misses(r *flagfile.Rule) formula {
	if p.takes(r) {
		return p.condition(r.If, false)
	}
	return anyOf(p.condition(r.If, false), p.share(r.Split, false))
}

// share is the condition of a split with one share. In Flipt, all the ones of a flag give the same place to a user: 20%
// after another 20% never takes anybody.
func (p *proof) share(s *flagfile.Split, want bool) formula {
	if s == nil || s.Method != fliptThreshold || len(s.Buckets) != 1 {
		return certainly()
	}
	f := &fact{comparison: ordered(domainNumber, howLess), about: "place"}
	limit := math.Ceil(s.Buckets[0].Weight)
	f.order, f.keys = [][]float64{{limit}}, []string{fmt.Sprint(limit)}
	id := p.id("place " + f.keys[0])
	p.facts[id] = f
	if want {
		return formula{kind: isTrue, id: id}
	}
	return formula{kind: isFalse, id: id}
}

const fliptThreshold = "flipt-threshold"

// needs tells if a formula is only true for the users whose identifier is in the list of a condition.
func (p *proof) needs(id int, identifier string, all formula) bool {
	const longest = 1000
	f := p.facts[id]
	// The same number can be written in several ways, and each one has its place.
	return f.about == identifier && f.how == howEqual && f.domain == "" && f.single && !f.negative && !f.fold &&
		len(f.values) <= longest && !p.possible(allOf(all, formula{kind: isFalse, id: id}))
}
