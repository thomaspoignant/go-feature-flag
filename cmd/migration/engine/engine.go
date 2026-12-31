// Package engine evaluates the extended flag file. The order of the evaluation is shared by every vendor; what
// differs (operators, hashes, attribute lookup) is provided by a Dialect.
package engine

import (
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
)

// Reasons of an Answer.
const (
	ReasonOff         = "OFF"
	ReasonRequirement = "REQUIREMENT_FAILED"
	ReasonRule        = "RULE"
	ReasonDefault     = "DEFAULT"
	ReasonNotFound    = "FLAG_NOT_FOUND"
	ReasonError       = "ERROR"
)

// Answer is the result of an evaluation. Without a variation, the SDK serves the default value of the application.
type Answer struct {
	Value any `json:"value"`
	// Variation is empty when the default value of the application is served.
	Variation string `json:"variation,omitempty"`
	Reason    string `json:"reason"`
	// Rule is the index of the matching targeting rule, -1 when no rule matched.
	Rule     int    `json:"rule"`
	RuleName string `json:"ruleName,omitempty"`
	RuleKind string `json:"ruleKind,omitempty"`
	// Requirement is the flag whose answer prevented the evaluation.
	Requirement  string `json:"requirement,omitempty"`
	InExperiment bool   `json:"inExperiment,omitempty"`
	Error        string `json:"error,omitempty"`
	// ErrorRule is the index of the targeting rule that failed, only with ReasonError. It is -1 for another error.
	ErrorRule int `json:"-"`
	// LeftOut has the rules that matched before the answer, and whose split gave nothing. -1 is the default rule.
	LeftOut []int `json:"-"`
	// Delegate is the answer of the flag DelegateFlag, when the rule serves the answer of another flag.
	DelegateFlag string  `json:"delegateFlag,omitempty"`
	Delegate     *Answer `json:"delegate,omitempty"`
}

// Matcher is a compiled condition.
type Matcher func(e *Eval) (bool, error)

// Outcome is the bucket chosen by a split.
type Outcome struct {
	Variation    string
	InExperiment bool
}

// Splitter is a compiled split. ok is false when the user is in no bucket.
type Splitter func(e *Eval) (outcome Outcome, ok bool, err error)

// Dialect holds what is specific to a vendor.
type Dialect interface {
	// Prepare converts the context once per evaluation; the result is available in Eval.Prepared.
	Prepare(ctx map[string]any) (any, error)
	// CompileOp compiles a leaf condition (Op is set). Negate and Split of the condition belong to the dialect.
	CompileOp(c *flagfile.Condition, scope Scope) (Matcher, error)
	// CompileSplit compiles the split of a rule.
	CompileSplit(s *flagfile.Split, scope Scope) (Splitter, error)
	// CheckRequirement tells if the requirement is met. An error makes the whole evaluation fail.
	CheckRequirement(e *Eval, r *flagfile.Requirement) (bool, error)
}

// Exhaustive is implemented by the dialects that evaluate every condition of an "all" list even after a false one, so
// that a condition that fails always makes the evaluation fail.
type Exhaustive interface{ Exhaustive() bool }

// ConditionCompiler is implemented by the dialects whose conditions have more results than true and false. It compiles
// the whole condition of a rule or segment, CompileOp is then not called.
type ConditionCompiler interface {
	CompileCondition(c *flagfile.Condition, scope Scope) (Matcher, error)
}

// Resolver is implemented by the dialects that complete a file before it is compiled, for example to say what a
// disabled flag serves. It must not change the file it receives. Engine.File is the result.
type Resolver interface {
	Resolve(file *flagfile.File) (*flagfile.File, error)
}

// Finisher is implemented by the dialects that change the answer of a flag, for example the type of its value for
// one SDK. It must not change the value it receives, which is the one of the flag file. Eval.FlagKey is the flag.
type Finisher interface {
	Finish(e *Eval, a Answer) Answer
}

// Delegator is implemented by the dialects whose rules can serve the answer of another flag. The other vendors have
// nothing like it, so their SDKs would never see it.
type Delegator interface {
	Delegates()
}

// Rememberer is implemented by the dialects whose flags and segments can depend on each other without a limit. When
// several flags need the same one, its answer is computed once for each evaluation: with flags that each need the next
// two, the work would otherwise double at each level.
type Rememberer interface {
	// Remembers tells if a flag, or a segment, read twice during one evaluation always has the same answer, when
	// nothing in it called Eval.Unstable. What Prepare returned can only change in a way that no answer shows.
	Remembers(file *flagfile.File) (flags, segments bool)
}

// Scope says what is being compiled: a flag or a segment.
type Scope struct {
	File    *flagfile.File
	Flag    string
	Segment string
}

// Engine is a compiled flag file, safe for concurrent use.
type Engine struct {
	File     *flagfile.File
	dialect  Dialect
	flags    map[string]*flag
	segments map[string]*segment
	// See Rememberer.
	keepFlags, keepSegments bool
}

type flag struct {
	def         *flagfile.Flag
	rules       []rule
	defaultRule *rule
}

type rule struct {
	def   *flagfile.Rule
	match Matcher
	split Splitter
}

type segment struct {
	rules []segmentRule
}

type segmentRule struct {
	match   Matcher
	exclude bool
}

// New compiles a flag file.
func New(file *flagfile.File, dialect Dialect) (*Engine, error) {
	if r, ok := dialect.(Resolver); ok {
		var err error
		if file, err = r.Resolve(file); err != nil {
			return nil, err
		}
	}
	en := &Engine{
		File: file, dialect: dialect,
		flags: make(map[string]*flag, len(file.Flags)), segments: make(map[string]*segment, len(file.Segments)),
	}
	for key, def := range file.Segments {
		if def == nil {
			return nil, fmt.Errorf("segment %q is empty", key)
		}
		s := &segment{rules: make([]segmentRule, 0, len(def.Rules))}
		for i := range def.Rules {
			m, err := en.condition(def.Rules[i].If, Scope{File: file, Segment: key})
			if err != nil {
				return nil, fmt.Errorf("segment %q, rule %d: %w", key, i, err)
			}
			s.rules = append(s.rules, segmentRule{match: m, exclude: def.Rules[i].Exclude})
		}
		en.segments[key] = s
	}
	for key, def := range file.Flags {
		if def == nil {
			return nil, fmt.Errorf("flag %q is empty", key)
		}
		f := &flag{def: def, rules: make([]rule, 0, len(def.Targeting))}
		for i := range def.Targeting {
			r, err := en.compileRule(&def.Targeting[i], Scope{File: file, Flag: key})
			if err != nil {
				return nil, fmt.Errorf("flag %q, rule %d: %w", key, i, err)
			}
			f.rules = append(f.rules, r)
		}
		if def.DefaultRule != nil {
			if def.DefaultRule.If != nil {
				return nil, fmt.Errorf("flag %q: %w", key, errDefaultRule)
			}
			r, err := en.compileRule(def.DefaultRule, Scope{File: file, Flag: key})
			if err != nil {
				return nil, fmt.Errorf("flag %q, default rule: %w", key, err)
			}
			f.defaultRule = &r
		}
		en.flags[key] = f
	}
	if r, ok := dialect.(Rememberer); ok {
		en.keepFlags, en.keepSegments = r.Remembers(file)
	}
	return en, nil
}

func (en *Engine) compileRule(def *flagfile.Rule, scope Scope) (rule, error) {
	if err := en.checkRule(def); err != nil {
		return rule{}, err
	}
	m, err := en.condition(def.If, scope)
	if err != nil {
		return rule{}, err
	}
	r := rule{def: def, match: m}
	if def.Split != nil {
		if r.split, err = en.dialect.CompileSplit(def.Split, scope); err != nil {
			return rule{}, err
		}
	}
	return r, nil
}

func always(*Eval) (bool, error) { return true, nil }

func (en *Engine) condition(c *flagfile.Condition, scope Scope) (Matcher, error) {
	if err := en.checkForm(c); err != nil {
		return nil, err
	}
	if x, ok := en.dialect.(ConditionCompiler); ok && c != nil {
		return x.CompileCondition(c, scope)
	}
	return en.compile(c, scope)
}

func (en *Engine) compile(c *flagfile.Condition, scope Scope) (Matcher, error) {
	switch {
	case c == nil:
		return always, nil
	case c.Op != "":
		return en.dialect.CompileOp(c, scope)
	case c.Not != nil:
		m, err := en.compile(c.Not, scope)
		if err != nil {
			return nil, err
		}
		return func(e *Eval) (bool, error) {
			ok, err := m(e)
			return !ok && err == nil, err
		}, nil
	case len(c.All) > 0:
		return en.compileList(c.All, scope, false)
	case len(c.Any) > 0:
		return en.compileList(c.Any, scope, true)
	}
	return always, nil
}

// compileList stops at the first condition equal to stopOn: true for "any", false for "all".
func (en *Engine) compileList(list []flagfile.Condition, scope Scope, stopOn bool) (Matcher, error) {
	ms := make([]Matcher, 0, len(list))
	for i := range list {
		m, err := en.compile(&list[i], scope)
		if err != nil {
			return nil, err
		}
		ms = append(ms, m)
	}
	if x, ok := en.dialect.(Exhaustive); ok && !stopOn && x.Exhaustive() {
		return exhaustive(ms), nil
	}
	return func(e *Eval) (bool, error) {
		for _, m := range ms {
			if ok, err := m(e); err != nil || ok == stopOn {
				return ok && err == nil, err
			}
		}
		return !stopOn, nil
	}, nil
}

func exhaustive(ms []Matcher) Matcher {
	return func(e *Eval) (bool, error) {
		all := true
		for _, m := range ms {
			ok, err := m(e)
			if err != nil {
				return false, err
			}
			all = all && ok
		}
		return all, nil
	}
}

// ServeError is a rule that matched but cannot be served: unknown variation or invalid split. It is separate from the
// errors of the conditions because some vendors only see the first as "the requirement is not met".
type ServeError struct{ Err error }

func (e *ServeError) Error() string { return e.Err.Error() }

// Unwrap returns the cause.
func (e *ServeError) Unwrap() error { return e.Err }

// Eval is the state of one evaluation.
type Eval struct {
	Engine *Engine
	// FlagKey is the flag being evaluated; it changes while a required flag is evaluated.
	FlagKey  string
	Context  map[string]any
	Prepared any
	Now      time.Time
	flags    []string
	segments []string

	answers map[string]known[Answer]
	inside  map[string]known[bool]
	// unstable counts what makes the answers being computed only good for now: a cycle depends on where the evaluation
	// started, and some answers are drawn at random.
	unstable int
	// visits counts the flags and segments that an evaluator without memory looks at for the same answers, and repeated
	// the ones among them that this one already had.
	visits, repeated float64
	evaluated        int // the flags and segments evaluated by this one
}

// remember counts the visits of a result that is already known.
func (e *Eval) remember(visits float64) {
	e.visits += visits
	e.repeated += visits
}

// visit counts a flag or a segment. The result gives its visits, when it is done. There is a limit, because the numbers
// of a project with many levels are huge.
func (e *Eval) visit() (done func() float64) {
	const most = 1e18
	before := e.visits
	e.visits = 1
	e.evaluated++
	return func() float64 {
		own := min(e.visits, most)
		e.visits = min(before+own, most)
		return own
	}
}

// known is what was found for a flag or a segment, and its visits.
type known[T any] struct {
	result T
	visits float64
}

// Unstable tells that the answer being computed can be another one the next time, because it is drawn at random.
func (e *Eval) Unstable() { e.unstable++ }

// ErrCycle is returned when flags or segments reference each other.
var ErrCycle = errors.New("circular reference")

// Evaluate gives the answer of a flag for a context.
func (en *Engine) Evaluate(key string, ctx map[string]any) Answer {
	return en.EvaluateAt(key, ctx, time.Now())
}

// EvaluateAt is Evaluate at a given time.
func (en *Engine) EvaluateAt(key string, ctx map[string]any, now time.Time) Answer {
	if en.flags[key] == nil {
		return Answer{Reason: ReasonNotFound, Rule: -1}
	}
	prepared, err := en.dialect.Prepare(ctx)
	if err != nil {
		return failed(err)
	}
	e := &Eval{Engine: en, Context: ctx, Prepared: prepared, Now: now}
	a, _ := e.Flag(key)
	return a
}

// HasFlag tells if the flag exists.
func (e *Eval) HasFlag(key string) bool { return e.Engine.flags[key] != nil }

// FlagDef returns the definition of a flag, nil when it does not exist.
func (e *Eval) FlagDef(key string) *flagfile.Flag { return e.Engine.File.Flags[key] }

// Flag evaluates a flag within the current evaluation. The error is ErrCycle, or the one of a dialect.
func (e *Eval) Flag(key string) (Answer, error) {
	f := e.Engine.flags[key]
	if f == nil {
		return Answer{Reason: ReasonNotFound, Rule: -1}, nil
	}
	// The first flag is always evaluated: the dialects can look at what it reads.
	if k, ok := e.answers[key]; ok && len(e.flags) > 0 {
		e.remember(k.visits)
		return k.result, nil
	}
	if slices.Contains(e.flags, key) {
		e.Unstable()
		return failed(ErrCycle), ErrCycle
	}
	unstable, visited := e.unstable, e.visit()
	previous := e.FlagKey
	e.FlagKey = key
	e.flags = append(e.flags, key)
	a, err := e.eval(f)
	n := visited()
	if d, ok := e.Engine.dialect.(Finisher); ok && err == nil {
		a = d.Finish(e, a)
	}
	e.flags = e.flags[:len(e.flags)-1]
	e.FlagKey = previous
	if err != nil {
		out := failed(err)
		out.ErrorRule = a.Rule
		return out, err
	}
	// One that reads nothing else is quick to compute again.
	if e.Engine.keepFlags && n > 1 && e.unstable == unstable {
		if e.answers == nil {
			e.answers = map[string]known[Answer]{}
		}
		e.answers[key] = known[Answer]{a, n}
	}
	return a, nil
}

// HasSegment tells if the segment exists.
func (e *Eval) HasSegment(key string) bool { return e.Engine.segments[key] != nil }

// Segment tells if the user is in the segment. An unknown segment contains nobody.
func (e *Eval) Segment(key string) (bool, error) {
	s := e.Engine.segments[key]
	if s == nil {
		return false, nil
	}
	if k, ok := e.inside[key]; ok {
		e.remember(k.visits)
		return k.result, nil
	}
	if slices.Contains(e.segments, key) {
		e.Unstable()
		return false, ErrCycle
	}
	unstable, visited := e.unstable, e.visit()
	e.segments = append(e.segments, key)
	in, err := s.has(e)
	e.segments = e.segments[:len(e.segments)-1]
	if n := visited(); e.Engine.keepSegments && n > 1 && err == nil && e.unstable == unstable {
		if e.inside == nil {
			e.inside = map[string]known[bool]{}
		}
		e.inside[key] = known[bool]{in, n}
	}
	return in, err
}

func (s *segment) has(e *Eval) (bool, error) {
	for _, r := range s.rules {
		if ok, err := r.match(e); ok || err != nil {
			return ok && err == nil && !r.exclude, err
		}
	}
	return false, nil
}

func failed(err error) Answer {
	return Answer{Reason: ReasonError, Rule: -1, ErrorRule: -1, Error: err.Error()}
}

func (e *Eval) eval(f *flag) (Answer, error) {
	if f.def.Disable {
		return serveOff(f, Answer{Reason: ReasonOff, Rule: -1})
	}
	for i := range f.def.Requires {
		ok, err := e.Engine.dialect.CheckRequirement(e, &f.def.Requires[i])
		if err != nil {
			return Answer{Rule: -1}, err
		}
		if !ok {
			return serveOff(f, Answer{Reason: ReasonRequirement, Rule: -1, Requirement: f.def.Requires[i].Flag})
		}
	}
	var leftOut []int
	for i := range f.rules {
		r := &f.rules[i]
		ok, err := r.match(e)
		if err != nil {
			return Answer{Rule: i}, err
		}
		if !ok {
			continue
		}
		a := Answer{Reason: ReasonRule, Rule: i, RuleName: r.def.Name, RuleKind: r.def.Kind, LeftOut: leftOut}
		a, ok, err = e.serve(f, r, a)
		if err != nil || ok {
			return a, err
		}
		leftOut = append(leftOut, i)
		a.LeftOut = leftOut
		if r.def.OnMiss == flagfile.OnMissOff {
			return serveOff(f, a)
		}
		if r.def.OnMiss == flagfile.OnMissDefault {
			break
		}
	}
	a := Answer{Reason: ReasonDefault, Rule: -1, LeftOut: leftOut}
	if f.defaultRule == nil {
		return a, nil
	}
	a.RuleName, a.RuleKind = f.defaultRule.def.Name, f.defaultRule.def.Kind
	served, ok, err := e.serve(f, f.defaultRule, a)
	if err != nil || ok {
		return served, err
	}
	a.LeftOut = append(a.LeftOut, -1)
	return serveOff(f, a)
}

func (e *Eval) serve(f *flag, r *rule, a Answer) (Answer, bool, error) {
	var name string
	switch {
	case r.def.Flag != "" && e.HasFlag(r.def.Flag):
		inner, err := e.Flag(r.def.Flag)
		if err != nil {
			return a, false, err
		}
		a.Value, a.Variation, a.InExperiment = inner.Value, inner.Variation, inner.InExperiment
		a.DelegateFlag, a.Delegate = r.def.Flag, &inner
		return a, true, nil
	case r.split != nil:
		out, ok, err := r.split(e)
		if err != nil {
			return a, false, &ServeError{err}
		}
		if !ok {
			return a, false, nil
		}
		name, a.InExperiment = out.Variation, out.InExperiment
	case r.def.Variation != nil:
		name = *r.def.Variation
	default:
		return a, true, nil
	}
	a, err := withVariation(f, a, name)
	return a, true, err
}

func serveOff(f *flag, a Answer) (Answer, error) {
	if f.def.OffVariation == nil {
		return a, nil
	}
	return withVariation(f, a, *f.def.OffVariation)
}

func withVariation(f *flag, a Answer, name string) (Answer, error) {
	v, ok := f.def.Variations[name]
	if !ok {
		return a, &ServeError{fmt.Errorf("variation %q does not exist", name)}
	}
	a.Variation, a.Value = name, v
	return a, nil
}
