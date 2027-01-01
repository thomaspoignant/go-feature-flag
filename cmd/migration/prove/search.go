package prove

import (
	"cmp"
	"math"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
)

// This file looks for a user who reaches a part of a flag. It starts from generated users and changes one attribute at
// a time, to satisfy the conditions of the rule and not the ones of the rules before it. Our engine says how many
// conditions are still wrong. It knows nothing about the operators of a vendor: it tries the values of the conditions,
// and others around them, and keeps the ones that have the wanted effect. So a user is never found by mistake, but a
// user can exist and not be found.

// target is a part of a flag that users can reach.
type target struct {
	rule      int // defaultRule for the default rule
	variation string
	// out is for the users who match the rule, and are left out by its split or its rollout.
	out bool
	// via is the flag that gives the answer of the rule, and viaRule the rule that wins there: the groups of an
	// experiment are the outcomes of the layer of Statsig that serves it.
	via     string
	viaRule int
}

const defaultRule = -1

// label is the name of the target in the report.
func (t target) label() string {
	name := func(rule int) string {
		if rule == defaultRule {
			return engine.ReasonDefault
		}
		return ruleLabel(rule)
	}
	out := name(t.rule)
	if t.variation != "" {
		out += " → " + t.variation
	}
	if t.via != "" {
		out += " → " + t.via + " " + name(t.viaRule)
	}
	if t.out {
		out += leftOut
	}
	return out
}

// groupsOf lists the rules of the experiment that a rule of Statsig serves: its groups, and the ones for the users who
// are in none of them.
func groupsOf(file *flagfile.File, i int, r *flagfile.Rule) []target {
	if r == nil || !delegates(file, r) {
		return nil
	}
	experiment := file.Flags[r.Flag]
	if experiment.Disable {
		return nil
	}
	var out []target
	for j := range experiment.Targeting {
		out = append(out, target{rule: i, via: r.Flag, viaRule: j})
	}
	if experiment.DefaultRule != nil {
		out = append(out, target{rule: i, via: r.Flag, viaRule: defaultRule})
	}
	return out
}

const leftOut = " (left out)"

// targets lists the parts of a flag that a user could reach: its rules, then the variations of each split.
func targets(file *flagfile.File, def *flagfile.Flag) []target {
	var out []target
	add := func(i int, r *flagfile.Rule) {
		if r == nil {
			return
		}
		out = append(out, target{rule: i})
		for _, t := range variationsOf(file, i, r) {
			if servedBy(r, t.variation) {
				out = append(out, t)
			}
		}
	}
	for i := range def.Targeting {
		add(i, &def.Targeting[i])
	}
	add(defaultRule, def.DefaultRule)
	return out
}

// delegates tells if another flag answers for a rule. The rule answers itself when that flag does not exist.
func delegates(file *flagfile.File, r *flagfile.Rule) bool {
	return r.Flag != "" && file.Flags[r.Flag] != nil
}

// variationsOf lists the variations of the split of a rule.
func variationsOf(file *flagfile.File, i int, r *flagfile.Rule) []target {
	if r == nil || r.Split == nil || delegates(file, r) {
		return nil
	}
	var out []target
	for _, b := range r.Split.Buckets {
		if t := (target{rule: i, variation: b.Variation}); b.Variation != "" && !slices.Contains(out, t) {
			out = append(out, t)
		}
	}
	return out
}

// Extra fields of the splits that say who is served besides the weight.
const (
	extraRange       = "range"            // GrowthBook: the places of the bucket, instead of a weight
	extraCoverage    = "coverage"         // GrowthBook: the part of every bucket that is served
	extraPassthrough = "passthrough"      // GrowthBook: the bucket is never served
	extraOverrides   = "overrides"        // Unleash: users who always have this variant
	extraBandit      = "contextualBandit" // GrowthBook: gives the weights, instead of the buckets
	methodAutotune   = "statsig-autotune"
)

// servedBy tells if a split can give a variation to somebody.
func servedBy(r *flagfile.Rule, variation string) bool {
	s := r.Split
	if n, ok := s.Extra[extraCoverage].(float64); ok && n == 0 {
		return false
	}
	total := 0.0
	for _, b := range s.Buckets {
		total += weightOf(s, b)
	}
	before, limit := 0.0, whole(s.Method)
	for i, b := range s.Buckets {
		taken := limit > 0 && before >= limit
		before += weightOf(s, b)
		if s.Method == methodFlagsmith && i == 0 && b.Variation == variation {
			return true // the Go SDK gives the first place of all to the first option, even without weight
		}
		if s.Method == methodFlagsmith && r.If == nil && i == len(s.Buckets)-1 && b.Variation == variation {
			return true // the users without identity
		}
		if taken || b.Variation != variation || b.Extra[extraPassthrough] == true {
			continue
		}
		if s.Extra[extraBandit] != nil {
			return true
		}
		if pair, ok := b.Extra[extraRange].([]any); ok {
			if len(pair) != 2 || pair[0] != pair[1] {
				return true
			}
			continue
		}
		overrides, _ := b.Extra[extraOverrides].([]any)
		// The last bucket of LaunchDarkly takes what the others leave.
		rest := i == len(s.Buckets)-1 && strings.HasPrefix(s.Method, launchDarkly) && total < launchDarklyTotal
		if b.Weight > 0 || len(overrides) > 0 || rest || s.Method == methodAutotune {
			return true
		}
	}
	return false
}

// whole is the sum of weights after which the next variations of a split have nothing, 0 when there is no such sum.
func whole(method string) float64 {
	switch {
	case method == methodFlagsmith, method == methodConfigCat:
		return 100
	case strings.HasPrefix(method, launchDarkly): // one more, for the rounding of the sum
		return launchDarklyTotal + 1
	}
	return 0
}

const (
	methodFlagsmith   = "flagsmith"
	methodConfigCat   = "configcat-percentage"
	launchDarkly      = "launchdarkly-"
	launchDarklyTotal = 100_000
)

func ruleOf(def *flagfile.Flag, i int) *flagfile.Rule {
	if i == defaultRule {
		return def.DefaultRule
	}
	return &def.Targeting[i]
}

// atom is the smallest part that the engine evaluates: a condition with an operator, a requirement, or a split. It is
// true or false for a user.
type atom struct {
	eval func(e *engine.Eval) (bool, error)
	// broken is a part that the engine refuses alone. It is never satisfied.
	broken bool
	flag   string // the flag, or segment, that has it

	attributes []string
	kind       string
	values     []any
	written    *flagfile.Condition  // nil for a split
	own        []any                // the values of written one by one, read when they are needed
	nested     []flagfile.Condition // conditions on the elements of a list
	split      bool
	flags      []string // the flags and segments whose answer it depends on
	segments   []string

	moves [2][]move // what made it false, and true
	tried [2]int
	calls int             // of splitMoves
	goal  goal            // what is wanted from the first flag that it depends on
	bad   map[string]bool // goals reached without the wanted effect
}

type goal struct {
	flag   string
	target target
	set    bool
}

// inner is the goal in the flag that gives the answer.
func (t target) inner() goal { return goal{t.via, target{rule: t.viaRule}, true} }

// wanted names a goal, and what it was for.
func (g goal) wanted(result bool) string {
	return g.flag + "\x00" + g.target.label() + "\x00" + strconv.FormatBool(result)
}

// node is a condition, in the shape of the flag file.
type node struct {
	op   nodeKind
	kids []*node
	atom *atom
}

type nodeKind int

const (
	nodeAll nodeKind = iota
	nodeAny
	nodeNot
	nodeAtom
)

// move gives a value to an attribute.
type move struct {
	place place
	value any
}

func (m move) apply(user map[string]any) map[string]any { return with(user, m.place, m.value) }

type compiledRule struct {
	def    *flagfile.Rule
	match  *node
	served *atom            // the split gives a variation
	gives  map[string]*atom // the split gives this variation
	out    *node            // the users that the rollout of Unleash leaves out
}

type compiledFlag struct {
	requires  []*atom
	rules     []compiledRule
	byDefault *compiledRule
}

type compiledSegment struct {
	rules    []*node
	excludes []bool
}

// searcher looks for users for one flag. It is used by one goroutine at a time.
type searcher struct {
	en       *engine.Engine
	places   *places
	samples  []map[string]any
	combine  func(a, b map[string]any) map[string]any
	flagKeys map[string][]string          // names that conditions can use for a flag
	sends    func(p []string, v any) bool // see Sender
	now      time.Time
	r        *rand.Rand

	flags    map[string]*compiledFlag
	segments map[string]*compiledSegment
	atoms    []*atom
	common   map[string][]any // values by name of attribute
	// work counts the evaluations, in tenths of the evaluation of a flag. It limits the search instead of the time, so
	// that the result only depends on the seed.
	work, limit int64
	// deep is the work after which the flags and segments that a condition needs are not looked into for this user: with
	// flags that depend on each other, the work can double at each level.
	deep int64
}

const (
	workStart  = 6
	workAtom   = 1
	workNested = 200 // for one user, see searcher.deep
	quickLimit = 2_000
)

func (s *searcher) start(flag string, user map[string]any) *engine.Eval {
	s.work += workStart
	s.deep = min(s.limit, s.work+workNested)
	e, err := s.en.Start(flag, user, s.now)
	if err != nil {
		return nil
	}
	return e
}

// holds evaluates an atom. A failure is never what is wanted.
func (s *searcher) holds(e *engine.Eval, a *atom, want bool) bool {
	s.work += workAtom
	if a.broken || e == nil {
		return false
	}
	before := e.FlagKey
	if a.flag != "" {
		e.FlagKey = a.flag
	}
	evaluated := e.Evaluated()
	ok, err := a.eval(e)
	s.work += int64(e.Evaluated()-evaluated) * workAtom
	e.FlagKey = before
	return err == nil && ok == want
}

func (s *searcher) flag(key string) *compiledFlag {
	if f, ok := s.flags[key]; ok {
		return f
	}
	def := s.en.File.Flags[key]
	f := &compiledFlag{}
	s.flags[key] = f
	for i := range def.Requires {
		q := &def.Requires[i]
		a := &atom{flag: key, flags: []string{q.Flag}}
		a.eval = func(e *engine.Eval) (bool, error) { return e.Requirement(q) }
		f.requires, s.atoms = append(f.requires, a), append(s.atoms, a)
	}
	scope := engine.Scope{Flag: key}
	for i := range def.Targeting {
		f.rules = append(f.rules, s.rule(&def.Targeting[i], scope))
	}
	if def.DefaultRule != nil {
		r := s.rule(def.DefaultRule, scope)
		f.byDefault = &r
	}
	return f
}

func (s *searcher) rule(def *flagfile.Rule, scope engine.Scope) compiledRule {
	r := compiledRule{def: def, match: s.node(def.If, scope)}
	if rest, rollout := rolloutOf(s.en.File, def); rollout != nil {
		r.out = &node{op: nodeAll, kids: []*node{{op: nodeNot, kids: []*node{s.node(rollout, scope)}}}}
		for _, c := range rest {
			r.out.kids = append(r.out.kids, s.node(c, scope))
		}
	}
	if def.Split == nil || delegates(s.en.File, def) {
		return r
	}
	split, err := s.en.Splitter(def.Split, scope)
	gives := func(test func(engine.Outcome) bool) *atom {
		a := &atom{flag: scope.Flag, broken: err != nil, split: true}
		a.attributes, a.kind = []string{def.Split.Attribute}, def.Split.Kind
		a.eval = func(e *engine.Eval) (bool, error) {
			out, ok, err := split(e)
			return ok && test(out), err
		}
		for _, b := range def.Split.Buckets {
			a.values = append(a.values, textsOf(b.Extra)...)
		}
		return a
	}
	r.served = gives(func(engine.Outcome) bool { return true })
	r.gives = map[string]*atom{}
	for _, b := range def.Split.Buckets {
		r.gives[b.Variation] = gives(func(o engine.Outcome) bool { return o.Variation == b.Variation })
	}
	return r
}

// textsOf gives the texts inside the extra fields of a bucket: Unleash writes there who always gets a variant.
func textsOf(v any) []any {
	switch v := v.(type) {
	case string:
		return []any{v}
	case []any:
		var out []any
		for _, x := range v {
			out = append(out, textsOf(x)...)
		}
		return out
	case map[string]any:
		var out []any
		for _, k := range sortedKeys(v) {
			out = append(out, textsOf(v[k])...)
		}
		return out
	}
	return nil
}

func (s *searcher) node(c *flagfile.Condition, scope engine.Scope) *node {
	switch {
	case c == nil:
		return &node{op: nodeAll}
	case c.Op != "":
		return &node{op: nodeAtom, atom: s.condition(c, scope)}
	case c.Not != nil:
		return &node{op: nodeNot, kids: []*node{s.node(c.Not, scope)}}
	}
	n, list := &node{op: nodeAll}, c.All
	if len(list) == 0 && len(c.Any) > 0 {
		n.op, list = nodeAny, c.Any
	}
	for i := range list {
		n.kids = append(n.kids, s.node(&list[i], scope))
	}
	return n
}

func (s *searcher) condition(c *flagfile.Condition, scope engine.Scope) *atom {
	match, err := s.en.Matcher(c, scope)
	a := &atom{eval: match, broken: err != nil, flag: scope.Flag, attributes: []string{attributeOf(c)}, kind: c.Kind}
	a.written = c
	if c.Split != nil {
		a.split = true
		a.attributes = append(a.attributes, c.Split.Attribute)
	}
	a.nested = c.All
	s.atoms = append(s.atoms, a)
	s.collect(a, c, 0)
	for _, name := range a.attributes {
		if name != "" {
			key := plainName(name)
			s.common[key] = append(s.common[key], a.values[:min(len(a.values), 50)]...)
		}
	}
	return a
}

// attributeOf is the name of the attribute that a condition reads. A constraint of Flipt on the identifier of the user
// can have any name.
func attributeOf(c *flagfile.Condition) string {
	if strings.HasPrefix(c.Op, fieldEntityID+".") {
		return fieldEntityID
	}
	return c.Attribute
}

// collect finds the values of a condition, and the flags and segments it uses.
func (s *searcher) collect(a *atom, c *flagfile.Condition, depth int) {
	const maxValues, maxDepth = 5000, 6
	if depth > maxDepth {
		return
	}
	reference := func(text string) {
		for _, key := range s.flagKeys[text] {
			if !slices.Contains(a.flags, key) {
				a.flags = append(a.flags, key)
			}
		}
	}
	reference(c.Attribute)
	if names := parts(c.Attribute); len(names) > 2 { //nolint:mnd // like $.flags.<name>.enabled
		for _, name := range names[1:] {
			reference(name)
		}
	}
	for _, v := range c.Values {
		if len(a.values) < maxValues {
			a.values = append(a.values, v)
		}
		text, _ := v.(string)
		if text == "" {
			continue
		}
		if len(c.Values) < 100 { //nolint:mnd // a longer list is a list of users
			reference(text)
		}
		segment := s.en.File.Segments[text]
		if segment == nil || slices.Contains(a.segments, text) {
			continue
		}
		a.segments = append(a.segments, text)
		// The values of a list of users are compared with an attribute of the condition.
		for i := range segment.Rules {
			if segment.Rules[i].If != nil {
				s.collectValues(a, segment.Rules[i].If, depth+1)
			}
		}
	}
	for i := range c.All {
		s.collect(a, &c.All[i], depth+1)
	}
	for i := range c.Any {
		s.collect(a, &c.Any[i], depth+1)
	}
	if c.Not != nil {
		s.collect(a, c.Not, depth+1)
	}
}

func (s *searcher) collectValues(a *atom, c *flagfile.Condition, depth int) {
	flags, segments := a.flags, a.segments
	s.collect(a, c, depth)
	a.flags, a.segments = flags, segments
}

func (s *searcher) segment(key string) *compiledSegment {
	if g, ok := s.segments[key]; ok {
		return g
	}
	g := &compiledSegment{}
	s.segments[key] = g
	for _, r := range s.en.File.Segments[key].Rules {
		g.rules = append(g.rules, s.node(r.If, engine.Scope{Segment: key}))
		g.excludes = append(g.excludes, r.Exclude)
	}
	return g
}

// --- how far a user is

const (
	far      = 1000
	maxNests = 8
)

// distance counts the conditions to change before the condition is what is wanted.
func (s *searcher) distance(e *engine.Eval, n *node, want bool, depth int) int {
	switch n.op {
	case nodeAtom:
		return s.atomDistance(e, n.atom, want, depth)
	case nodeNot:
		return s.distance(e, n.kids[0], !want, depth)
	}
	if (n.op == nodeAll) == want { // every one
		total := 0
		for _, kid := range n.kids {
			total += s.distance(e, kid, want, depth)
		}
		return total
	}
	best := far
	for _, kid := range n.kids {
		if best = min(best, s.distance(e, kid, want, depth)); best == 0 {
			break
		}
	}
	return best
}

// atomDistance is 1 or more when the atom is wrong. When it depends on another flag, or on a segment, it is the
// distance to the answer wanted there.
func (s *searcher) atomDistance(e *engine.Eval, a *atom, want bool, depth int) int {
	if s.holds(e, a, want) {
		return 0
	}
	if depth >= maxNests || e == nil || s.work > s.deep {
		return 1
	}
	if len(a.flags) > 0 {
		g := s.goalOf(a, want)
		if !g.set {
			return 1
		}
		if d := s.flagDistance(e, g, depth+1); d > 0 {
			return d
		}
		a.bad[g.wanted(want)], a.goal.set = true, false
		return 1
	}
	best := far
	for _, key := range first5(a.segments) {
		best = min(best, s.segmentDistance(e, key, !inSegment(e, key), depth+1))
	}
	if best == far {
		return 1
	}
	return max(1, best)
}

func first5(list []string) []string { return list[:min(len(list), 5)] }

func inSegment(e *engine.Eval, key string) bool {
	in, err := e.Segment(key)
	return in && err == nil
}

// failedRequirement is the target of a user for whom a requirement of the flag is not met. It is only used on the way
// to another flag.
const failedRequirement = -2

// goalOf chooses the answer that is wanted from another flag. How the answer is read depends on the vendor, so the
// answers are tried one after the other.
func (s *searcher) goalOf(a *atom, want bool) goal {
	if a.goal.set {
		return a.goal
	}
	if a.bad == nil {
		a.bad = map[string]bool{}
	}
	var list []goal
	for _, key := range a.flags {
		def := s.en.File.Flags[key]
		if def == nil || def.Disable {
			continue
		}
		options := targets(s.en.File, def)
		for i := range def.Targeting {
			if r := &def.Targeting[i]; r.OnMiss == flagfile.OnMissOff && r.Split != nil && !takesAll(r.Split) {
				options = append(options, target{rule: i, out: true})
			}
		}
		if len(def.Requires) > 0 {
			options = append(options, target{rule: failedRequirement})
		}
		for _, t := range options {
			if g := (goal{key, t, true}); !a.bad[g.wanted(want)] {
				list = append(list, g)
			}
		}
	}
	if len(list) > 0 {
		a.goal = list[s.r.IntN(len(list))]
	}
	return a.goal
}

func (s *searcher) flagDistance(e *engine.Eval, g goal, depth int) int {
	f := s.flag(g.flag)
	total, least := 0, far
	for _, a := range f.requires {
		if g.target.rule == failedRequirement {
			least = min(least, s.atomDistance(e, a, false, depth))
		} else {
			total += s.atomDistance(e, a, true, depth)
		}
	}
	if g.target.rule == failedRequirement {
		return least
	}
	for i := range f.rules {
		r := &f.rules[i]
		if i == g.target.rule {
			break
		}
		total += s.missDistance(e, r, depth)
	}
	r := f.rule(g.target.rule)
	if r == nil {
		return far
	}
	if g.target.out && r.out != nil {
		return total + s.distance(e, r.out, true, depth)
	}
	total += s.distance(e, r.match, true, depth)
	if g.target.via != "" {
		return total + s.flagDistance(e, g.target.inner(), depth+1)
	}
	if a := r.gives[g.target.variation]; a != nil {
		total += s.atomDistance(e, a, true, depth)
	} else if r.served != nil {
		total += s.atomDistance(e, r.served, !g.target.out, depth)
	}
	return total
}

func (f *compiledFlag) rule(i int) *compiledRule {
	if i == defaultRule {
		return f.byDefault
	}
	return &f.rules[i]
}

// missDistance is the distance to a user that a rule leaves to the next ones.
func (s *searcher) missDistance(e *engine.Eval, r *compiledRule, depth int) int {
	d := s.distance(e, r.match, false, depth)
	if d > 0 && r.served != nil && r.def.OnMiss == flagfile.OnMissNext {
		d = min(d, s.atomDistance(e, r.served, false, depth))
	}
	return d
}

func (s *searcher) segmentDistance(e *engine.Eval, key string, want bool, depth int) int {
	g := s.segment(key)
	all, best, before := 0, far, 0
	for i, n := range g.rules {
		if g.excludes[i] != want { // this rule gives the answer
			best = min(best, before+s.distance(e, n, true, depth))
			continue
		}
		d := s.distance(e, n, false, depth)
		before += d
		all += d
	}
	if !want {
		best = min(best, all)
	}
	return best
}

// --- what to change

// change is an atom to turn into true or false.
type change struct {
	atom *atom
	want bool
}

// choose walks down to one atom that is wrong, at random. It returns nil when there is none.
func (s *searcher) choose(e *engine.Eval, n *node, want bool, depth int) *change {
	switch n.op {
	case nodeAtom:
		return s.chooseIn(e, n.atom, want, depth)
	case nodeNot:
		return s.choose(e, n.kids[0], !want, depth)
	}
	var wrong []*node
	for _, kid := range n.kids {
		if s.distance(e, kid, want, depth) > 0 {
			wrong = append(wrong, kid)
		} else if (n.op == nodeAll) != want {
			return nil
		}
	}
	if len(wrong) == 0 {
		return nil
	}
	return s.choose(e, wrong[s.r.IntN(len(wrong))], want, depth)
}

func (s *searcher) chooseIn(e *engine.Eval, a *atom, want bool, depth int) *change {
	if s.holds(e, a, want) {
		return nil
	}
	own := &change{a, want}
	inside := 3 // how often the condition itself is tried, one time in three
	if len(a.attributes) == 1 && a.attributes[0] == "" {
		inside = 12 // it only names segments
	}
	if depth >= maxNests || s.work > s.deep {
		return own
	}
	var inner *change
	switch {
	case len(a.flags) > 0:
		if g := s.goalOf(a, want); g.set {
			inner = s.chooseFor(e, g, depth+1)
		}
	case len(a.segments) > 0 && s.r.IntN(inside) > 0:
		list := first5(a.segments)
		key := list[s.r.IntN(len(list))]
		inner = s.chooseSegment(e, key, !inSegment(e, key), depth+1)
	}
	if inner != nil {
		return inner
	}
	return own
}

func (s *searcher) chooseSegment(e *engine.Eval, key string, want bool, depth int) *change {
	g := s.segment(key)
	var giving, others []int
	for i := range g.rules {
		if g.excludes[i] != want {
			giving = append(giving, i)
		} else {
			others = append(others, i)
		}
	}
	last := len(g.rules)
	var list []*change
	if len(giving) > 0 && (want || s.r.IntN(2) == 0) {
		last = giving[s.r.IntN(len(giving))]
		list = append(list, s.choose(e, g.rules[last], true, depth))
	}
	for _, i := range others {
		if i < last {
			list = append(list, s.choose(e, g.rules[i], false, depth))
		}
	}
	return s.any(list)
}

func (s *searcher) any(list []*change) *change {
	list = slices.DeleteFunc(list, func(c *change) bool { return c == nil })
	if len(list) == 0 {
		return nil
	}
	return list[s.r.IntN(len(list))]
}

// chooseFor finds a change on the way to a part of a flag.
func (s *searcher) chooseFor(e *engine.Eval, g goal, depth int) *change {
	f := s.flag(g.flag)
	var list []*change
	for _, a := range f.requires {
		list = append(list, s.chooseIn(e, a, g.target.rule != failedRequirement, depth))
	}
	if g.target.rule == failedRequirement {
		return s.any(list)
	}
	for i := range f.rules {
		if i == g.target.rule {
			break
		}
		r := &f.rules[i]
		if s.missDistance(e, r, depth) == 0 {
			continue
		}
		c := s.choose(e, r.match, false, depth)
		if r.served != nil && r.def.OnMiss == flagfile.OnMissNext && (c == nil || s.r.IntN(2) == 0) {
			c = &change{r.served, false}
		}
		list = append(list, c)
	}
	if r := f.rule(g.target.rule); r != nil && g.target.out && r.out != nil {
		list = append(list, s.choose(e, r.out, true, depth))
	} else if r != nil {
		list = append(list, s.choose(e, r.match, true, depth))
		if g.target.via != "" {
			list = append(list, s.chooseFor(e, g.target.inner(), depth+1))
		}
		want := !g.target.out
		if a := cmp.Or(r.gives[g.target.variation], r.served); a != nil && !s.holds(e, a, want) {
			list = append(list, &change{a, want})
		}
	}
	return s.any(list)
}

// moves finds values that make an atom what is wanted, for this user.
func (s *searcher) moves(user map[string]any, c *change) []move {
	a, side := c.atom, 0
	if c.want {
		side = 1
	}
	if a.broken {
		return nil
	}
	const enough, maxTries = 12, 160
	if a.split {
		return s.splitMoves(user, c, enough)
	}
	known := a.moves[side]
	if len(known) < 60 && a.tried[side] < 12 || s.r.IntN(8) == 0 {
		a.tried[side]++
		found := s.tryValues(user, c, enough, maxTries)
		if len(found) == 0 && len(known) == 0 {
			found = s.fromSamples(user, c)
		}
		for _, m := range found {
			if len(m.place) > 0 {
				known = append(known, m)
			}
		}
		if len(known) > 200 {
			known = known[len(known)-200:]
		}
		a.moves[side] = known
		if len(found) > 0 {
			return found
		}
	}
	return s.some(known, enough)
}

func (s *searcher) some(list []move, n int) []move {
	if len(list) <= n {
		return list
	}
	out := make([]move, n)
	for i := range out {
		out[i] = list[s.r.IntN(len(list))]
	}
	return out
}

func (s *searcher) works(user map[string]any, c *change, m move) bool {
	if _, gone := m.value.(removed); !gone && len(m.place) > 0 && !s.sends(m.place, m.value) {
		s.work += workAtom
		return false
	}
	return s.holds(s.start(c.atom.flag, m.apply(user)), c.atom, c.want)
}

// ownValues tries a few values exactly as the condition has them: enough for "email is one of".
func (s *searcher) ownValues(user map[string]any, c *change) []move {
	const values, places = 2, 8
	a := c.atom
	if !c.want || a.written == nil {
		return nil
	}
	if a.own == nil {
		a.own = valuesIn(s.en.File.Source.Vendor, a.written)
	}
	if len(a.own) == 0 {
		return nil
	}
	for _, name := range a.attributes {
		where := s.places.of(name, a.kind)
		for _, p := range where[:min(len(where), places)] {
			for range min(len(a.own), values) {
				m := move{p, a.own[s.r.IntN(len(a.own))]}
				if s.works(user, c, m) {
					return []move{m}
				}
			}
		}
	}
	return nil
}

// tryValues tries the values of the condition, and others, at the places where its attribute can be.
func (s *searcher) tryValues(user map[string]any, c *change, enough, maxTries int) []move {
	a := c.atom
	where := make([]place, 0, len(a.attributes))
	for _, name := range a.attributes {
		where = append(where, s.places.of(name, a.kind)...)
	}
	if len(where) == 0 {
		return nil
	}
	values := s.valuesOf(a)
	s.r.Shuffle(len(values), func(i, j int) { values[i], values[j] = values[j], values[i] })
	var out []move
	for i, v := range values[:min(len(values), maxTries)] {
		p := where[0] // the most common one
		if i%2 == 1 {
			p = where[s.r.IntN(len(where))]
		}
		m := move{p, s.compose(user, p, v)}
		if s.works(user, c, m) {
			if out = append(out, m); len(out) >= enough {
				break
			}
		}
	}
	return out
}

func (s *searcher) valuesOf(a *atom) []any {
	const sampled = 12
	pick := func(list []any) []any {
		out := make([]any, 0, len(list))
		for range min(len(list), sampled) {
			out = append(out, around(s.r, list[s.r.IntN(len(list))])...)
		}
		return out
	}
	out := append(pick(a.values), others(s.r)...)
	for _, name := range a.attributes {
		out = append(out, pick(s.common[plainName(name)])...)
	}
	if len(a.nested) > 0 {
		for range 20 {
			out = append(out, s.list(a.nested))
		}
	}
	if len(a.values) > 1 && len(a.values) < 20 {
		out = append(out, slices.Clone(a.values), append([]any{someText}, a.values...))
	}
	return out
}

// list writes a list whose elements are aimed at the conditions on elements.
func (s *searcher) list(nested []flagfile.Condition) []any {
	object, out := map[string]any{}, []any{}
	var walk func(c *flagfile.Condition)
	walk = func(c *flagfile.Condition) {
		if len(c.Values) > 0 {
			options := append(around(s.r, c.Values[s.r.IntN(len(c.Values))]), others(s.r)[2:]...)
			v := options[0]
			if s.r.IntN(2) == 0 {
				v = options[s.r.IntN(len(options))]
			}
			if c.Attribute != "" {
				object[c.Attribute] = v
			} else {
				out = append(out, v)
			}
			if n, ok := c.Values[0].(float64); ok && n >= 0 && n < 50 { // it can be a size
				for len(out) < int(n)+s.r.IntN(3)-1 {
					out = append(out, someText)
				}
			}
		}
		for i := range c.All {
			walk(&c.All[i])
		}
		for i := range c.Any {
			walk(&c.Any[i])
		}
		if c.Not != nil {
			walk(c.Not)
		}
	}
	for i := range nested {
		walk(&nested[i])
	}
	if len(object) > 0 {
		out = append(out, object)
	}
	return out
}

// compose keeps, one time in three, what the attribute already has: another condition can need it.
func (s *searcher) compose(user map[string]any, p place, v any) any {
	if s.r.IntN(3) > 0 {
		return v
	}
	old, ok := at(user, p)
	if !ok {
		return v
	}
	switch old := old.(type) {
	case []any:
		if list, ok := v.([]any); ok {
			return slices.Concat(old, list)
		}
		if _, gone := v.(removed); gone && len(old) > 0 {
			i := s.r.IntN(len(old))
			return slices.Concat(old[:i], old[i+1:])
		}
		return append(slices.Clone(old), v)
	case string:
		text, ok := v.(string)
		if !ok {
			break
		}
		switch s.r.IntN(3) {
		case 0:
			return old + text
		case 1:
			return text + old
		}
		return []any{old, text}
	}
	return v
}

// splitMoves tries many identifiers, for a user who must be in a part of a split. It also tries the values of the
// conditions, for a rule that wants both.
func (s *searcher) splitMoves(user map[string]any, c *change, enough int) []move {
	const listed, manyTries = 40, 6
	side := 0
	if c.want {
		side = 1
	}
	tries := 240 << min(c.atom.tried[side], manyTries) // a small share of the users needs many
	enough += min(c.atom.calls/2, 100)                 // and so do two shares that depend on the same identifier
	c.atom.calls++
	var where []place
	for _, name := range c.atom.attributes {
		if name != "" {
			where = append(where, s.places.of(name, c.atom.kind)...)
		}
	}
	if len(where) == 0 || s.r.IntN(4) == 0 {
		where = append(where, s.places.ids...)
	}
	if len(where) == 0 {
		return nil
	}
	var out []move
	try := func(p place, v any) bool {
		if m := (move{p, v}); s.works(user, c, m) {
			out = append(out, m)
		}
		return len(out) < enough
	}
	for i := range tries {
		p := where[0]
		if i%3 == 0 {
			p = where[s.r.IntN(len(where))]
		}
		v := s.another(user, p)
		if i < listed {
			name := plainName(p[len(p)-1])
			switch list := s.common[name]; {
			case len(list) > 0:
				v = list[s.r.IntN(len(list))]
			case len(c.atom.values) > 0:
				v = c.atom.values[s.r.IntN(len(c.atom.values))]
			case i == 0:
				v = removed{}
			}
		}
		if !try(p, v) || s.work > s.limit {
			break
		}
	}
	if len(out) == 0 {
		c.atom.tried[side]++
	}
	return out
}

// another gives a random identifier. When the user already has a value, half of them are values that resemble it: a
// condition can need a number, or a text that starts like this one.
func (s *searcher) another(user map[string]any, p place) any {
	old, ok := at(user, p)
	if !ok || s.r.IntN(2) == 0 {
		return randomID(s.r)
	}
	some := float64(s.r.IntN(2_000_000) - 1_000_000)
	switch old := old.(type) {
	case float64:
		return []any{old + some, old + some/1e6, some, math.Round(old) + some/1e3}[s.r.IntN(4)]
	case string:
		id := randomID(s.r)
		if n, err := strconv.ParseFloat(old, 64); err == nil {
			zeros := strings.Repeat("0", 1+s.r.IntN(40)) //nolint:mnd // the same number, written in another way
			options := []string{old + "." + zeros, old + zeros, zeros + old, formatNumber(n + some), formatNumber(n + some/1e6)}
			return options[s.r.IntN(len(options))]
		}
		return []any{old + id, id + old, old + "+" + strings.ReplaceAll(id, "-", ""), id}[s.r.IntN(4)]
	}
	return randomID(s.r)
}

// fromSamples looks for a generated user who already is what is wanted, and for what makes the difference.
func (s *searcher) fromSamples(user map[string]any, c *change) []move {
	const enough = 4
	var out []move
	for range min(len(s.samples), 60) {
		other := s.samples[s.r.IntN(len(s.samples))]
		if !s.holds(s.start(c.atom.flag, other), c.atom, c.want) {
			continue
		}
		before := len(out)
		for _, p := range s.places.all {
			v, ok := at(other, p)
			if !ok {
				if _, ok = at(user, p); !ok {
					continue
				}
				v = removed{}
			}
			if m := (move{p, v}); s.works(user, c, m) {
				out = append(out, m)
			}
		}
		if len(out) == before {
			out = append(out, move{nil, s.combine(user, other)}, move{nil, other})
		}
		if len(out) >= enough {
			break
		}
	}
	return out
}

// --- the search

// search looks for a user who reaches a target, within an amount of work.
func (s *searcher) search(
	flag string, t target, work int64, deadline time.Time, hit func(user map[string]any) bool,
) map[string]any {
	s.limit = s.work + work
	g := goal{flag, t, true}
	for s.work < s.limit && time.Now().Before(deadline) {
		for _, a := range s.atoms {
			a.goal.set = false
		}
		user := s.first(g)
		if u := s.climb(user, g, hit); u != nil {
			return u
		}
	}
	return nil
}

// quick changes a generated user for the conditions of one rule, without looking at the rules before it.
func (s *searcher) quick(flag string, t target, try int) map[string]any {
	const steps, enough, tries = 6, 1, 12
	r := s.flag(flag).rule(t.rule)
	if r == nil {
		return nil
	}
	s.limit = s.work + quickLimit
	user := s.samples[s.r.IntN(len(s.samples))]
	for range steps {
		e := s.start(flag, user)
		if e == nil {
			return nil
		}
		c := s.chooseOwn(e, r, t)
		if c == nil {
			return user
		}
		var list []move
		if c.atom.split {
			list = s.splitMoves(user, c, enough)
		} else if !c.atom.broken {
			if list = s.ownValues(user, c); len(list) == 0 {
				list = s.tryValues(user, c, enough, tries<<try)
			}
		}
		if len(list) == 0 || s.work > s.limit {
			return nil
		}
		user = list[0].apply(user)
	}
	return nil
}

// chooseOwn finds a condition of a rule that is wrong.
func (s *searcher) chooseOwn(e *engine.Eval, r *compiledRule, t target) *change {
	if t.out && r.out != nil {
		return s.choose(e, r.out, true, 0)
	}
	if c := s.choose(e, r.match, true, 0); c != nil {
		return c
	}
	if t.via != "" {
		return s.chooseFor(e, t.inner(), 1)
	}
	if a := cmp.Or(r.gives[t.variation], r.served); a != nil && !s.holds(e, a, !t.out) {
		return &change{a, !t.out}
	}
	return nil
}

// first chooses where to start.
func (s *searcher) first(g goal) map[string]any {
	const compared = 12
	one := func() map[string]any { return s.samples[s.r.IntN(len(s.samples))] }
	if s.r.IntN(4) == 0 {
		return one()
	}
	mixed := s.r.IntN(2) == 0
	var best map[string]any
	least := far * far
	for range compared {
		u := one()
		if mixed {
			u = s.combine(s.combine(u, one()), one())
		}
		if d := s.userDistance(u, g); d < least {
			best, least = u, d
		}
	}
	return best
}

func (s *searcher) userDistance(user map[string]any, g goal) int {
	e := s.start(g.flag, user)
	if e == nil {
		return far * far
	}
	return s.flagDistance(e, g, 0)
}

// climb changes a user step by step.
func (s *searcher) climb(user map[string]any, g goal, hit func(user map[string]any) bool) map[string]any {
	const steps, patience = 60, 12
	distance, stuck := s.userDistance(user, g), 0
	for range steps {
		s.work += 10
		if hit(user) {
			return user
		}
		e := s.start(g.flag, user)
		if e == nil || distance == 0 || s.work > s.limit || stuck > patience {
			return nil
		}
		c := s.chooseFor(e, g, 0)
		if c == nil {
			distance, stuck = s.flagDistance(e, g, 0), stuck+1
			continue
		}
		var best map[string]any
		least := far * far
		for _, m := range s.moves(user, c) {
			next := m.apply(user)
			if d := s.userDistance(next, g); d < least {
				best, least = next, d
			}
		}
		if best == nil {
			stuck++
			continue
		}
		if least < distance {
			stuck = 0
		} else {
			stuck++
		}
		if least <= distance || s.r.IntN(5) == 0 {
			user, distance = best, least
		}
	}
	return nil
}

// merged writes the attributes of a user over the ones of another.
func merged(a, b map[string]any) map[string]any {
	out := make(map[string]any, len(a)+len(b))
	for k, v := range a {
		out[k] = v
	}
	for k, v := range b {
		x, ok1 := out[k].(map[string]any)
		y, ok2 := v.(map[string]any)
		if ok1 && ok2 {
			v = merged(x, y)
		}
		out[k] = v
	}
	return out
}

// flagNames gives the flags that a condition can mean with a name: their key, or what follows its prefix.
func flagNames(file *flagfile.File) map[string][]string {
	out := make(map[string][]string, len(file.Flags))
	for _, key := range sortedKeys(file.Flags) {
		out[key] = append(out[key], key)
		if _, name, ok := strings.Cut(key, ":"); ok {
			out[name] = append(out[name], key)
		}
	}
	return out
}
