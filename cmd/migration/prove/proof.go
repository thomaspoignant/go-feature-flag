package prove

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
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
	// facts are the conditions whose operator is known.
	facts map[int]*fact
	// rollouts are the conditions of Unleash on the place of a user.
	rollouts map[int]*flagfile.Condition
	// where is the segment being written, and depth how many of them.
	where string
	depth int
	// drawn are the rollouts that only depend on the identifier of the user, in the order of the rules.
	drawn []int
	// local tells that all the users are compared with the evaluator of Flipt inside its SDKs. Its server reads some
	// conditions in another way.
	local bool
	loops bool                         // Flagsmith: segments that read the answer of a flag can depend on themselves
	full  func(s *flagfile.Split) bool // every user gets a variation
	next  map[literal][]literal        // what follow found
	// results tells what a condition can give, when it does not depend on the user.
	results func(c *flagfile.Condition) (results, bool)
	// supposing gives what the reason being written supposes about the users, after calling f.
	supposing func(f func()) (limits []string)
	suppose   func(limits ...string)

	groups   map[string]*group              // the facts, by attribute
	texts    map[*flagfile.Condition]string // see text
	segments map[string]segmentFormula
	known    []truth // by condition, for the formula being solved
	trail    []literal
	work     *budget // shared by the whole project
	left     int     // steps, for the formula being solved
	// keep asks for the conditions that were true or false in the first answer that was found.
	keep  bool
	model []literal
}

type segmentFormula struct {
	formula formula
	ok      bool
	limits  []string
}

func newProof(file *flagfile.File, work *budget) *proof {
	return &proof{
		file: file, work: work, ids: map[string]int{}, opposite: map[int]int{}, facts: map[int]*fact{},
		rollouts: map[int]*flagfile.Condition{}, next: map[literal][]literal{}, groups: map[string]*group{},
		texts: map[*flagfile.Condition]string{}, segments: map[string]segmentFormula{},
		results:   func(*flagfile.Condition) (results, bool) { return results{}, false },
		full:      func(*flagfile.Split) bool { return false },
		supposing: func(f func()) []string { f(); return nil },
		suppose:   func(...string) {},
	}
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
	case !p.work.take(1):
		return certainly() // nothing is known of it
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
		p.learn(id, f)
		p.draw(id, c)
		return formula{kind: kind, id: id}
	}
	if f, ok := bucketFact(c); ok && p.file.Source.Vendor == vendorStatsig {
		id := p.id(fmt.Sprintf("bucket %s %s %v", f.about, f.how, f.values))
		p.learn(id, f)
		return formula{kind: kind, id: id}
	}
	if c.Split != nil { // some are drawn again at each evaluation
		id := p.id(fmt.Sprintf("alone %d", len(p.ids)))
		if c.Op == opRollout {
			p.draw(id, c)
		}
		if c.Op == "inRange" && want { // a namespace of GrowthBook
			return allOf(formula{kind: kind, id: id}, formula{kind: isTrue, id: p.hashed(c.Split)})
		}
		return formula{kind: kind, id: id}
	}
	vendor, place := p.file.Source.Vendor, ""
	if strings.Contains(c.Op, "Hashed") || c.Op == opFlagsmithSplit || c.Op == opHashedID {
		place = p.where // the same condition is something else in another segment
	}
	name := place + "\x00" + p.text(c)
	id, other := p.id(fmt.Sprintf("%s %v", name, c.Negate)), p.id(fmt.Sprintf("%s %v", name, !c.Negate))
	p.opposite[id], p.opposite[other] = other, id
	if sure && len(read.answers) > 0 {
		p.learn(id, &fact{comparison: comparison{how: howAnswers}, about: "\x00" + flagRead(c), answers: read.answers})
	}
	if p.facts[id] == nil {
		if f := factOf(vendor, c, p.where); f != nil && (p.local || !strings.HasPrefix(c.Op, "number.is")) {
			p.learn(id, f)
		}
	}
	if f := p.facts[id]; want && f != nil && f.how != howAnswers && f.never(vendor) {
		return never()
	}
	return formula{kind: kind, id: id}
}

// text is a condition without its "negate". Two conditions with the same text are the same one.
func (p *proof) text(c *flagfile.Condition) string {
	out, ok := p.texts[c]
	if ok {
		return out
	}
	p.work.take(1 + len(c.Values))
	same := *c
	same.Negate = false
	if data, err := json.Marshal(same); err == nil {
		sum := sha256.Sum256(data) // some lists have hundreds of thousands of values
		out = hex.EncodeToString(sum[:])
	} else {
		out = fmt.Sprintf("alone %d", len(p.ids))
	}
	p.texts[c] = out
	return out
}

func (p *proof) draw(id int, c *flagfile.Condition) {
	if p.rollouts[id] != nil {
		return
	}
	p.rollouts[id] = c
	byUser := slices.Contains([]string{"", stickinessDefault, fieldUserID}, c.Split.Attribute)
	if byUser && c.Split.Method == methodRollout {
		p.drawn = append(p.drawn, id)
	}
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

// segment is the formula of the users who are in a segment, or out of it. Many rules can use the same one.
func (p *proof) segment(key string, segment *flagfile.Segment, in bool) (formula, bool) {
	id := fmt.Sprintf("%d %v %s", p.depth, in, key)
	out, ok := p.segments[id]
	if !ok {
		out.limits = p.supposing(func() { out.formula, out.ok = p.writeSegment(key, segment, in) })
		p.segments[id] = out
	}
	p.suppose(out.limits...)
	return out.formula, out.ok
}

func (p *proof) writeSegment(key string, segment *flagfile.Segment, in bool) (formula, bool) {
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
	p.learn(id, f)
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
	return f != nil && f.about == identifier && f.how == howEqual && f.domain == "" && f.single && !f.negative &&
		!f.fold && len(f.values) <= longest && !p.possible(all, formula{kind: isFalse, id: id})
}
