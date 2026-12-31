package growthbook

import (
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strings"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
)

// Operators of the flag file that are not the operator of GrowthBook without its "$". The value of an attribute is
// tested, or the element itself inside "elemMatch", "all" and "size", when the condition has no attribute.
const (
	opIs           = "is"           // the value written without operator: also compares lists and objects
	opIsIgnoreCase = "isIgnoreCase" // the same, inside "$alli"
	opSavedGroup   = "savedGroup"   // values: the segment. attribute: instead of the one of the segment
	opPrerequisite = "prerequisite" // attribute: the other flag. all: conditions on its "value"
	opInRange      = "inRange"      // values: list of [from, to]. split: how the user gets a number
	opNever        = "never"        // GrowthBook ignores the content and never matches
	opInvalid      = "invalid"      // GrowthBook fails, and the whole condition does not match
	opElemMatch    = "elemMatch"
	opAll          = "all"
	opSize         = "size"
	opRegex        = "regex"
	opRegexIgnore  = "regexi"
)

// Operators of GrowthBook, without their "$".
const (
	opIn         = "in"
	opNin        = "nin"
	opIni        = "ini"
	opNini       = "nini"
	opInGroup    = "inGroup"
	opNotInGroup = "notInGroup"
	opType       = "type"
)

// extraEmptyAttribute marks a condition on the attribute whose name is empty.
const extraEmptyAttribute = "emptyAttribute"

// result of a condition. GrowthBook has more than true and false: "unknown" for the operators that the SDK does not
// have, so that their negation does not match either, and "broken" when the SDK gives up the whole condition.
type result int8

const (
	no result = iota
	yes
	unknown
	broken
)

func resultOf(b bool) result {
	if b {
		return yes
	}
	return no
}

func (r result) not() result {
	switch r {
	case yes:
		return no
	case no:
		return yes
	}
	return r
}

// state of the evaluation of one condition.
type state struct {
	eval *engine.Eval
	// groups are the saved groups being evaluated: a cycle does not match.
	groups []string
	// err is the reason of a broken result that must stop the evaluation of the flag.
	err error
}

// test is a compiled condition on a value: the attributes of the user, or an element of a list.
type test func(s *state, v any) result

type dialect struct {
	groups  map[string]*group
	bandits map[string]*bandit
}

func newDialect() *dialect {
	return &dialect{groups: map[string]*group{}, bandits: map[string]*bandit{}}
}

var (
	_ engine.Dialect           = &dialect{}
	_ engine.ConditionCompiler = &dialect{}
	_ engine.Nester            = &dialect{}
)

// Nested implements engine.Nester.
func (*dialect) Nested(op string) bool {
	return op == opPrerequisite || op == opElemMatch || op == opAll || op == opSize
}

// Remembers implements engine.Rememberer.
func (*dialect) Remembers(*flagfile.File) (flags, segments bool) { return true, false }

// Prepare implements engine.Dialect.
func (*dialect) Prepare(ctx map[string]any) (any, error) { return plain(ctx), nil }

// CompileOp implements engine.Dialect. CompileCondition is used instead.
func (d *dialect) CompileOp(c *flagfile.Condition, scope engine.Scope) (engine.Matcher, error) {
	return d.CompileCondition(c, scope)
}

// CompileCondition implements engine.ConditionCompiler.
func (d *dialect) CompileCondition(c *flagfile.Condition, scope engine.Scope) (engine.Matcher, error) {
	t, err := d.compile(c, scope)
	if err != nil {
		return nil, err
	}
	return func(e *engine.Eval) (bool, error) {
		s := state{eval: e}
		r := t(&s, e.Prepared)
		return r == yes && s.err == nil, s.err
	}, nil
}

// CheckRequirement implements engine.Dialect.
func (*dialect) CheckRequirement(*engine.Eval, *flagfile.Requirement) (bool, error) {
	return false, errRequires
}

var errRequires = errors.New(`"requires" does not exist in GrowthBook: use a rule with the operator "prerequisite"`)

func (d *dialect) compile(c *flagfile.Condition, scope engine.Scope) (test, error) {
	switch {
	case c.Op != "":
		return d.compileOp(c, scope)
	case c.Not != nil:
		t, err := d.compile(c.Not, scope)
		if err != nil {
			return nil, err
		}
		return func(s *state, v any) result { return t(s, v).not() }, nil
	case len(c.Any) > 0:
		ts, err := d.compileList(c.Any, scope)
		return anyOf(ts), err
	}
	ts, err := d.compileList(c.All, scope)
	return allOf(ts), err
}

func (d *dialect) compileList(list []flagfile.Condition, scope engine.Scope) ([]test, error) {
	out := make([]test, len(list))
	for i := range list {
		var err error
		if out[i], err = d.compile(&list[i], scope); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func allOf(ts []test) test {
	if len(ts) == 1 {
		return ts[0]
	}
	return func(s *state, v any) result {
		out := yes
		for _, t := range ts {
			switch r := t(s, v); r {
			case no, broken:
				return r
			case unknown:
				out = unknown
			}
		}
		return out
	}
}

func anyOf(ts []test) test {
	return func(s *state, v any) result {
		out := no
		for _, t := range ts {
			switch r := t(s, v); r {
			case yes, broken:
				return r
			case unknown:
				out = unknown
			}
		}
		return out
	}
}

// attributePath gives the path of the tested value, nil for the value itself.
func attributePath(c *flagfile.Condition) []string {
	if c.Attribute == "" && c.Extra[extraEmptyAttribute] != true {
		return nil
	}
	return strings.Split(c.Attribute, ".")
}

func (d *dialect) compileOp(c *flagfile.Condition, scope engine.Scope) (test, error) {
	if c.Negate {
		return nil, fmt.Errorf(`operator %q: use "not" instead of "negate"`, c.Op)
	}
	switch c.Op {
	case opPrerequisite:
		return d.compilePrerequisite(c, scope)
	case opInRange:
		return compileInRange(c)
	case opSavedGroup:
		return d.compileSavedGroup(c, scope)
	case opNever:
		return func(*state, any) result { return no }, nil
	case opInvalid:
		return func(*state, any) result { return broken }, nil
	}
	t, err := d.compileValue(c, scope)
	if err != nil {
		return nil, fmt.Errorf("operator %q: %w", c.Op, err)
	}
	path := attributePath(c)
	if path == nil {
		return t, nil
	}
	if len(path) == 1 {
		return func(s *state, v any) result {
			if m, ok := v.(map[string]any); ok {
				return t(s, m[path[0]])
			}
			return t(s, lookup(v, path))
		}, nil
	}
	return func(s *state, v any) result { return t(s, lookup(v, path)) }, nil
}

func (d *dialect) compilePrerequisite(c *flagfile.Condition, scope engine.Scope) (test, error) {
	ts, err := d.compileList(c.All, scope)
	if err != nil {
		return nil, err
	}
	met := allOf(ts)
	return func(s *state, _ any) result {
		a, err := s.eval.Flag(c.Attribute)
		if err != nil {
			s.err = err
			return broken
		}
		// It is another condition: its failure is only "not met".
		return resultOf(met(&state{eval: s.eval}, map[string]any{"value": plain(a.Value)}) == yes)
	}, nil
}

// one gives the only value of a condition.
func one(c *flagfile.Condition) (any, error) {
	if len(c.Values) != 1 {
		return nil, fmt.Errorf("exactly one value is needed, got %d", len(c.Values))
	}
	return plain(c.Values[0]), nil
}

func oneText(c *flagfile.Condition) (string, error) {
	v, err := one(c)
	s, ok := v.(string)
	if err == nil && !ok {
		err = errors.New("the value must be a text")
	}
	return s, err
}

//nolint:gocyclo,cyclop,funlen // a flat list of operators
func (d *dialect) compileValue(c *flagfile.Condition, scope engine.Scope) (test, error) {
	if strings.HasPrefix(c.Op, "$") {
		return func(*state, any) result { return unknown }, nil
	}
	switch c.Op {
	case opIn, opNin, opIni, opNini:
		in := membership(c.Values, strings.Contains(c.Op, "ini"))
		want := !strings.HasPrefix(c.Op, "n")
		return func(_ *state, v any) result { return resultOf(in(v) == want) }, nil
	case opInGroup, opNotInGroup:
		return d.compileInGroup(c, scope)
	case opElemMatch, opAll, opSize:
		return d.compileNested(c, scope)
	case opRegex, opRegexIgnore:
		return compileRegex(c)
	}
	want, err := one(c)
	if err != nil {
		return nil, err
	}
	switch c.Op {
	case opIs:
		return func(_ *state, v any) result { return resultOf(deepEqual(v, want)) }, nil
	case opIsIgnoreCase:
		return func(_ *state, v any) result { return resultOf(equalFold(v, want)) }, nil
	case "eq":
		return func(_ *state, v any) result { return resultOf(strictEqual(want, v)) }, nil
	case "ne":
		return func(_ *state, v any) result { return resultOf(!strictEqual(want, v)) }, nil
	case "lt":
		return ordered(want, func(i int) bool { return i < 0 }), nil
	case "lte":
		return ordered(want, func(i int) bool { return i <= 0 }), nil
	case "gt":
		return ordered(want, func(i int) bool { return i > 0 }), nil
	case "gte":
		return ordered(want, func(i int) bool { return i >= 0 }), nil
	case "exists":
		exists, ok := want.(bool)
		if !ok {
			return nil, errors.New("the value must be true or false")
		}
		return func(_ *state, v any) result { return resultOf((v != nil) == exists) }, nil
	case opType:
		return func(_ *state, v any) result { return resultOf(typeName(v) == want) }, nil
	case "veq":
		return versions(want, no, func(i int) bool { return i == 0 }), nil
	case "vne":
		return versions(want, yes, func(i int) bool { return i != 0 }), nil
	case "vgt":
		return versions(want, no, func(i int) bool { return i > 0 }), nil
	case "vgte":
		return versions(want, no, func(i int) bool { return i >= 0 }), nil
	case "vlt":
		return versions(want, no, func(i int) bool { return i < 0 }), nil
	case "vlte":
		return versions(want, no, func(i int) bool { return i <= 0 }), nil
	}
	return nil, errors.New("it does not exist")
}

func ordered(want any, ok func(int) bool) test {
	return func(_ *state, v any) result {
		i, sorted := order(v, want)
		return resultOf(sorted && ok(i))
	}
}

// versions compares two texts, or two numbers. mismatch is the result for anything else.
func versions(want any, mismatch result, ok func(int) bool) test {
	text, kind := versionText(want), typeName(want)
	orderable := kind == "string" || kind == "number"
	return func(_ *state, v any) result {
		if !orderable || typeName(v) != kind {
			return mismatch
		}
		return resultOf(ok(strings.Compare(versionText(v), text)))
	}
}

// membership tells if a value, or one of its elements, is in a list.
func membership(values []any, ignoreCase bool) func(any) bool {
	texts := map[string]bool{}
	var others []any
	for _, v := range values {
		v = plain(v)
		if s, ok := v.(string); ok && !ignoreCase {
			texts[s] = true
			continue
		}
		others = append(others, v)
	}
	contains := func(v any) bool {
		if s, ok := v.(string); ok && !ignoreCase {
			return texts[s]
		}
		return slices.ContainsFunc(others, func(x any) bool {
			if ignoreCase {
				return equalFold(v, x)
			}
			return strictEqual(v, x)
		})
	}
	return func(v any) bool {
		if list, ok := v.([]any); ok {
			return slices.ContainsFunc(list, contains)
		}
		return contains(v)
	}
}

func compileRegex(c *flagfile.Condition) (test, error) {
	pattern, err := oneText(c)
	if err != nil {
		return nil, err
	}
	re, err := compilePattern(c.Op, pattern)
	if err != nil {
		// The SDK never matches. The importer warned about it.
		return func(*state, any) result { return no }, nil //nolint:nilerr
	}
	return func(_ *state, v any) result {
		s, ok := v.(string)
		return resultOf(ok && re.MatchString(s))
	}, nil
}

func compilePattern(op, pattern string) (*regexp.Regexp, error) {
	if op == opRegexIgnore {
		pattern = "(?i)" + pattern
	}
	return regexp.Compile(pattern)
}

func (d *dialect) compileNested(c *flagfile.Condition, scope engine.Scope) (test, error) {
	if len(c.Values) > 0 {
		return nil, errors.New(`write the nested conditions in "all"`)
	}
	ts, err := d.compileList(c.All, scope)
	if err != nil {
		return nil, err
	}
	switch c.Op {
	case opSize:
		if len(ts) == 0 {
			return nil, errors.New("a condition on the size is needed")
		}
		t := allOf(ts)
		return func(s *state, v any) result {
			list, ok := v.([]any)
			if !ok {
				return no
			}
			return t(s, float64(len(list)))
		}, nil
	case opElemMatch:
		some := someElement(allOf(ts), true)
		return func(s *state, v any) result {
			list, _ := v.([]any)
			return some(s, list)
		}, nil
	}
	each := make([]func(*state, []any) result, len(ts))
	for i, t := range ts {
		each[i] = someElement(t, false)
	}
	return func(s *state, v any) result {
		list, ok := v.([]any)
		if !ok {
			return no
		}
		out := yes
		for _, some := range each {
			switch r := some(s, list); r {
			case no, broken:
				return r
			case unknown:
				out = unknown
			}
		}
		return out
	}, nil
}

func someElement(t test, skipNull bool) func(*state, []any) result {
	return func(s *state, list []any) result {
		out := no
		for _, v := range list {
			if v == nil && skipNull {
				continue
			}
			switch r := t(s, v); r {
			case yes, broken:
				return r
			case unknown:
				out = unknown
			}
		}
		return out
	}
}

// span is a part of the numbers given by a bucketing method: from is included, to is not.
type span struct{ from, to float64 }

func (r span) contains(n float64) bool { return n >= r.from && n < r.to }

func spanOf(v any) (span, error) {
	list, _ := plain(v).([]any)
	if len(list) == 2 {
		from, ok1 := list[0].(float64)
		to, ok2 := list[1].(float64)
		if ok1 && ok2 {
			return span{from, to}, nil
		}
	}
	return span{}, errors.New("a range is a list of two numbers")
}

// hasher gives the number of a user, or false when the attribute is missing.
func hasher(s *flagfile.Split) (func(e *engine.Eval) (float64, bool), error) {
	if s.Method != methodV1 && s.Method != methodV2 {
		return nil, fmt.Errorf("unknown method %q, expected %q or %q", s.Method, methodV1, methodV2)
	}
	if s.Seed != nil || s.Kind != "" {
		return nil, errors.New("the seed is a text, in \"salt\", and there is no context kind")
	}
	attribute := hashAttribute(s)
	return func(e *engine.Eval) (float64, bool) {
		ctx, _ := e.Prepared.(map[string]any)
		// The attribute is not a path here.
		value, ok := hashable(ctx[attribute])
		if !ok {
			return 0, false
		}
		return bucket(s.Method, s.Salt, value), true
	}, nil
}

func hashAttribute(s *flagfile.Split) string {
	if s.Attribute == "" {
		return "id"
	}
	return s.Attribute
}

func compileInRange(c *flagfile.Condition) (test, error) {
	if c.Split == nil {
		return nil, fmt.Errorf(`operator %q: "split" is needed`, c.Op)
	}
	number, err := hasher(c.Split)
	if err != nil {
		return nil, fmt.Errorf("operator %q: %w", c.Op, err)
	}
	spans := make([]span, len(c.Values))
	for i, v := range c.Values {
		if spans[i], err = spanOf(v); err != nil {
			return nil, fmt.Errorf("operator %q: %w", c.Op, err)
		}
	}
	return func(s *state, _ any) result {
		n, ok := number(s.eval)
		return resultOf(ok && slices.ContainsFunc(spans, func(r span) bool { return r.contains(n) }))
	}, nil
}

// Fields of Split.Extra and Bucket.Extra.
const (
	extraCoverage    = "coverage"           // part of each bucket that is really served, 1 by default
	extraBandit      = "contextualBandit"   // name of the contextual bandit giving the weights
	extraContextual  = "contextual"         // the variations are hidden from the SDKs without contextual bandits
	extraDefaultHash = "defaultHashVersion" // the version is not written, an option of the JS SDK can change it
	extraRange       = "range"              // bucket: [from, to], instead of the weight
	extraPassthrough = "passthrough"        // bucket: the user is tracked, then the next rules are used
)

// split is a compiled split.
type split struct {
	number   func(e *engine.Eval) (float64, bool)
	buckets  []flagfile.Bucket
	served   int // buckets after this one have no variation
	coverage float64
	fixed    bool // ranges are written in the buckets
	spans    []span
	bandit   *bandit
}

// CompileSplit implements engine.Dialect.
func (d *dialect) CompileSplit(s *flagfile.Split, scope engine.Scope) (engine.Splitter, error) {
	c, err := d.compileSplit(s, scope)
	if err != nil {
		return nil, fmt.Errorf("split: %w", err)
	}
	return func(e *engine.Eval) (engine.Outcome, bool, error) {
		spans := c.spans
		if c.bandit != nil {
			if w := c.bandit.weights(e, c.served); w != nil {
				spans = weighted(w, c.coverage)
			}
		}
		n, ok := c.number(e)
		if !ok {
			return engine.Outcome{}, false, nil
		}
		i := slices.IndexFunc(spans, func(r span) bool { return r.contains(n) })
		if i < 0 || i >= c.served || c.buckets[i].Extra[extraPassthrough] == true {
			return engine.Outcome{}, false, nil
		}
		return engine.Outcome{Variation: c.buckets[i].Variation, InExperiment: c.served > 1}, true, nil
	}, nil
}

func (d *dialect) compileSplit(s *flagfile.Split, scope engine.Scope) (*split, error) {
	number, err := hasher(s)
	if err != nil {
		return nil, err
	}
	if s.Salt == "" && scope.Flag != "" {
		return nil, errors.New("the salt is missing")
	}
	c := &split{number: number, buckets: s.Buckets, coverage: 1}
	if v, ok := s.Extra[extraCoverage]; ok {
		if c.coverage, ok = plain(v).(float64); !ok || c.coverage < 0 || c.coverage > 1 {
			return nil, errors.New("the coverage must be between 0 and 1")
		}
	}
	weights := make([]float64, 0, len(s.Buckets))
	for i, b := range s.Buckets {
		if b.Variation != "" {
			if c.served != i {
				return nil, errors.New("only the last buckets can have no variation")
			}
			c.served++
			weights = append(weights, b.Weight)
		}
		if v, ok := b.Extra[extraRange]; ok {
			c.fixed = true
			if b.Weight != 0 {
				return nil, errors.New("a bucket has a range or a weight, not both")
			}
			r, err := spanOf(v)
			if err != nil {
				return nil, err
			}
			c.spans = append(c.spans, r)
			continue
		}
		c.spans = append(c.spans, span{})
	}
	switch {
	case c.served == 0:
		return nil, errors.New("there is no variation")
	case c.fixed:
		if c.served > 1 && slices.ContainsFunc(s.Buckets, func(b flagfile.Bucket) bool { return b.Weight != 0 }) {
			return nil, errors.New("all the buckets need a range, or none")
		}
		return c, nil
	case c.served != len(s.Buckets):
		return nil, errors.New("a bucket without variation needs a range")
	case c.served == 1:
		// A simple rollout.
		c.spans = []span{{0, weights[0] * c.coverage}}
		if c.coverage == 1 {
			c.spans[0].to = weights[0]
		}
		return c, nil
	case !validWeights(weights, len(weights)):
		return nil, errors.New("the weights must be positive and their sum must be 1")
	}
	c.spans = weighted(weights, c.coverage)
	if name, ok := s.Extra[extraBandit].(string); ok && scope.File != nil {
		c.bandit, err = d.bandit(name, scope)
	}
	return c, err
}

func validWeights(weights []float64, count int) bool {
	total := 0.0
	for _, w := range weights {
		if math.IsNaN(w) || math.IsInf(w, 0) || w < 0 {
			return false
		}
		total += w
	}
	return count > 0 && len(weights) == count && total >= 0.99 && total <= 1.01
}

func weighted(weights []float64, coverage float64) []span {
	out := make([]span, len(weights))
	start := 0.0
	for i, w := range weights {
		// The conversion forbids the processors to compute both operations at once, with another rounding.
		out[i] = span{start, start + float64(coverage*w)}
		start += w
	}
	return out
}
