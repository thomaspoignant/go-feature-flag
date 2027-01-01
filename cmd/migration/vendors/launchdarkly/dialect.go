package launchdarkly

import (
	"crypto/sha1" // #nosec G505 -- the bucketing of LaunchDarkly, not used for security
	"encoding/binary"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
)

// dialect is for one file: Resolve reads the keys of its definitions.
type dialect struct{ flagKeys, segmentKeys sharedKeys }

var _ engine.Dialect = (*dialect)(nil)

func (*dialect) Prepare(ctx map[string]any) (any, error) { return parseContext(ctx) }

func prepared(e *engine.Eval) *context {
	c, _ := e.Prepared.(*context)
	return c
}

// Remembers implements engine.Rememberer. See chain for the circular references.
func (*dialect) Remembers(*flagfile.File) (flags, segments bool) { return true, true }

// CheckRequirement implements engine.Dialect. A requirement that is broken by its conditions breaks the flag too, but
// one that has nothing valid to serve is only not met.
func (d *dialect) CheckRequirement(e *engine.Eval, r *flagfile.Requirement) (met bool, err error) {
	parent := e.FlagDef(r.Flag)
	if parent == nil {
		return false, nil
	}
	ctx, defined := prepared(e), definedKey(r.Flag, parent.Extra)
	way := &ctx.flags
	way.keys = append(way.keys, definedKey(e.FlagKey, e.FlagDef(e.FlagKey).Extra))
	defer func() { way.keys = way.keys[:len(way.keys)-1] }()
	if way.circular(r.Flag, defined, d.flagKeys) {
		e.Unstable() // from another flag or segment, there may be none
		return false, engine.ErrCycle
	}
	way.follow(r.Flag, defined, d.flagKeys, func() bool {
		var a engine.Answer
		a, err = e.Flag(r.Flag)
		if _, nothingToServe := errors.AsType[*engine.ServeError](err); nothingToServe {
			a.Variation, err = "", nil
		}
		met = !parent.Disable && a.Variation != "" && slices.Contains(r.Variations, a.Variation)
		return err == nil
	})
	if len(way.keys) == 1 && err == nil {
		ctx.required = append(ctx.required, defined)
		way.first(e.FlagKey, r.Flag, defined, d.flagKeys)
	}
	return met && err == nil, err
}

func (d *dialect) CompileOp(c *flagfile.Condition, scope engine.Scope) (engine.Matcher, error) {
	switch c.Op {
	case opSegmentMatch:
		return d.segmentMatcher(c), nil
	case opKey, opOtherKey:
		return keyMatcher(c)
	case opMissingKind:
		return func(e *engine.Eval) (bool, error) { return prepared(e).single(c.Kind) == nil, nil }, nil
	case opRollout:
		return rolloutMatcher(c, scope)
	}
	return clauseMatcher(c), nil
}

func (d *dialect) segmentMatcher(c *flagfile.Condition) engine.Matcher {
	return func(e *engine.Eval) (bool, error) {
		for _, v := range c.Values {
			key, ok := v.(string)
			if !ok {
				continue
			}
			in, err := d.inSegment(e, key)
			if err != nil {
				return false, err
			}
			if in {
				return !c.Negate, nil
			}
		}
		return c.Negate, nil
	}
}

func (d *dialect) inSegment(e *engine.Eval, key string) (in bool, err error) {
	def := e.Engine.File.Segments[key]
	if def == nil {
		return false, nil
	}
	way, defined := &prepared(e).segments, definedKey(key, def.Extra)
	if way.circular(key, defined, d.segmentKeys) {
		e.Unstable() // from another flag or segment, there may be none
		return false, engine.ErrCycle
	}
	way.keys = append(way.keys, defined)
	defer func() { way.keys = way.keys[:len(way.keys)-1] }()
	way.follow(key, defined, d.segmentKeys, func() bool {
		in, err = e.Segment(key)
		return err == nil
	})
	return in, err
}

func keyMatcher(c *flagfile.Condition) (engine.Matcher, error) {
	values, err := stringValues(c.Values)
	if err != nil {
		return nil, err
	}
	set := make(map[string]struct{}, len(values))
	for _, v := range values {
		set[v] = struct{}{}
	}
	return func(e *engine.Eval) (bool, error) {
		ctx := prepared(e)
		if c.Op == opOtherKey && ctx.onlyUser() {
			return false, nil
		}
		key, ok := ctx.key(c.Kind)
		if !ok {
			return false, nil
		}
		_, ok = set[key]
		return ok != c.Negate, nil
	}, nil
}

func rolloutMatcher(c *flagfile.Condition, scope engine.Scope) (engine.Matcher, error) {
	if c.Split == nil || len(c.Split.Buckets) != 1 {
		return nil, errors.New("a rollout needs one bucket")
	}
	b := newBucketer(c.Split, scope)
	weight := float32(int(c.Split.Buckets[0].Weight)) / weightScale
	return func(e *engine.Eval) (bool, error) {
		value, hasKind, err := b.bucket(prepared(e))
		return err == nil && hasKind && value < weight, err
	}, nil
}

// clauseMatcher handles the conditions on attributes. An error is only raised when the condition is evaluated.
func clauseMatcher(c *flagfile.Condition) engine.Matcher {
	ref, err := parseReference(c.Attribute, c.Kind)
	if err != nil {
		return func(*engine.Eval) (bool, error) { return false, err }
	}
	matchOne := operator(c.Op, c.Values)
	if ref.raw == attrKind {
		return func(e *engine.Eval) (bool, error) {
			for _, kind := range prepared(e).kinds {
				if matchOne(kind) {
					return !c.Negate, nil
				}
			}
			return c.Negate, nil
		}
	}
	return func(e *engine.Eval) (bool, error) {
		attrs := prepared(e).single(c.Kind)
		if attrs == nil {
			return false, nil
		}
		v := ref.get(attrs)
		if v == nil {
			return false, nil // even when negated
		}
		if list, ok := v.([]any); ok {
			return slices.ContainsFunc(list, matchOne) != c.Negate, nil
		}
		return matchOne(v) != c.Negate, nil
	}
}

// operator returns a function telling if a value of the context matches at least one value of the condition.
func operator(op string, values []any) func(any) bool {
	switch op {
	case "in":
		return inOperator(values)
	case "startsWith":
		return stringOperator(values, strings.HasPrefix)
	case "endsWith":
		return stringOperator(values, strings.HasSuffix)
	case "contains":
		return stringOperator(values, strings.Contains)
	case "matches":
		return regexOperator(values)
	case "lessThan":
		return anyOf(values, asNumber, func(a, b float64) bool { return a < b })
	case "lessThanOrEqual":
		return anyOf(values, asNumber, func(a, b float64) bool { return a <= b })
	case "greaterThan":
		return anyOf(values, asNumber, func(a, b float64) bool { return a > b })
	case "greaterThanOrEqual":
		return anyOf(values, asNumber, func(a, b float64) bool { return a >= b })
	case "before":
		return dateOperator(values, time.Time.Before)
	case "after":
		return dateOperator(values, time.Time.After)
	case "semVerEqual":
		return anyOf(values, asVersion, func(a, b version) bool { return a.compare(b) == 0 })
	case "semVerLessThan":
		return anyOf(values, asVersion, func(a, b version) bool { return a.compare(b) < 0 })
	case "semVerGreaterThan":
		return anyOf(values, asVersion, func(a, b version) bool { return a.compare(b) > 0 })
	}
	return func(any) bool { return false }
}

func inOperator(values []any) func(any) bool {
	set := make(map[any]struct{}, len(values))
	for _, v := range values {
		if primitive(v) {
			set[normalized(v)] = struct{}{}
		}
	}
	return func(v any) bool {
		if !primitive(v) {
			return false
		}
		_, ok := set[normalized(v)]
		return ok
	}
}

func primitive(v any) bool {
	switch v.(type) {
	case string, bool, float64, int, int64:
		return true
	}
	return false
}

func normalized(v any) any {
	if n, ok := asNumber(v); ok {
		return n
	}
	return v
}

// anyOf converts the values once, and ignores the ones that cannot be.
func anyOf[T any](values []any, convert func(any) (T, bool), match func(ctx, value T) bool) func(any) bool {
	list := make([]T, 0, len(values))
	for _, v := range values {
		if t, ok := convert(v); ok {
			list = append(list, t)
		}
	}
	return func(v any) bool {
		c, ok := convert(v)
		return ok && slices.ContainsFunc(list, func(t T) bool { return match(c, t) })
	}
}

func asString(v any) (string, bool) {
	s, ok := v.(string)
	return s, ok
}

func asNumber(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	}
	return 0, false
}

func stringOperator(values []any, match func(ctx, value string) bool) func(any) bool {
	return anyOf(values, asString, match)
}

func regexOperator(values []any) func(any) bool {
	list := make([]*regexp.Regexp, 0, len(values))
	for _, v := range values {
		if s, ok := v.(string); ok {
			if r, err := regexp.Compile(s); err == nil {
				list = append(list, r)
			}
		}
	}
	return func(v any) bool {
		s, ok := v.(string)
		return ok && slices.ContainsFunc(list, func(r *regexp.Regexp) bool { return r.MatchString(s) })
	}
}

func dateOperator(values []any, match func(a, b time.Time) bool) func(any) bool {
	usable := make([]any, 0, len(values))
	for _, v := range values {
		// Year 1 is the zero time of Go, which the official evaluator reads as "not a date" here.
		if t, ok := asTime(v); ok && !t.IsZero() {
			usable = append(usable, v)
		}
	}
	return anyOf(usable, asTime, match)
}

const (
	weightScale = 100000.0
	hashScale   = float32(0xFFFFFFFFFFFFFFF)
)

// bucketer places a context between 0 and 1: the first 15 hexadecimal digits of the SHA-1 of "key.salt.value" or
// "seed.value". Everything is in float32, like in the official evaluator.
type bucketer struct {
	prefix string
	kind   string
	ref    reference
	err    error
}

func newBucketer(s *flagfile.Split, scope engine.Scope) bucketer {
	b := bucketer{kind: s.Kind, ref: reference{path: []string{attrKey}}}
	switch {
	case s.Seed != nil:
		b.prefix = strconv.FormatInt(*s.Seed, 10) + "."
	case scope.Segment != "":
		extra := scope.File.Segments[scope.Segment].Extra
		b.prefix = definedKey(scope.Segment, extra) + "." + text(extra, "salt") + "."
	default:
		extra := scope.File.Flags[scope.Flag].Extra
		b.prefix = definedKey(scope.Flag, extra) + "." + text(extra, "salt") + "."
	}
	if s.Attribute != "" && s.Method != methodExperiment {
		b.ref, b.err = parseReference(s.Attribute, s.Kind)
	}
	return b
}

func (b *bucketer) bucket(ctx *context) (value float32, hasKind bool, err error) {
	if b.err != nil {
		return 0, false, b.err
	}
	attrs := ctx.single(b.kind)
	if attrs == nil {
		return 0, false, nil
	}
	var id string
	switch v := b.ref.get(attrs).(type) {
	case string:
		id = v
	default:
		n, ok := asNumber(v)
		if !ok || n != float64(int(n)) {
			return 0, true, nil
		}
		id = strconv.Itoa(int(n))
	}
	sum := sha1.Sum([]byte(b.prefix + id)) // #nosec G401 -- see above
	return float32(binary.BigEndian.Uint64(sum[:8])>>4) / hashScale, true, nil
}

func (*dialect) CompileSplit(s *flagfile.Split, scope engine.Scope) (engine.Splitter, error) {
	experiment := s.Method == methodExperiment
	if !experiment && s.Method != methodRollout {
		return nil, fmt.Errorf("unknown bucketing method %q", s.Method)
	}
	b := newBucketer(s, scope)
	return func(e *engine.Eval) (engine.Outcome, bool, error) {
		if len(s.Buckets) == 0 {
			return engine.Outcome{}, false, errors.New("nothing to serve")
		}
		value, hasKind, err := b.bucket(prepared(e))
		if err != nil {
			return engine.Outcome{}, false, err
		}
		var sum float32
		for i := range s.Buckets {
			sum += float32(int(s.Buckets[i].Weight)) / weightScale
			if value < sum {
				in := experiment && hasKind && !flagged(s.Buckets[i].Extra, "untracked")
				return engine.Outcome{Variation: s.Buckets[i].Variation, InExperiment: in}, true, nil
			}
		}
		// The weights may not reach 100% because of rounding: the last bucket takes the rest.
		last := s.Buckets[len(s.Buckets)-1]
		in := experiment && !flagged(last.Extra, "untracked")
		return engine.Outcome{Variation: last.Variation, InExperiment: in}, true, nil
	}, nil
}
