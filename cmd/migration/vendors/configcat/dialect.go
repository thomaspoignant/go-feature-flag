package configcat

import (
	"crypto/sha1" // #nosec G505 -- the bucketing of ConfigCat, not used for security
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
)

type dialect struct{}

var _ engine.Dialect = dialect{}

// errIgnored is a condition that cannot be evaluated for this user (attribute missing or invalid). It is different from
// false: the rule is ignored even when the condition is "is not in segment".
var errIgnored = errors.New("condition ignored")

func (dialect) Prepare(ctx map[string]any) (any, error) { return newUser(ctx), nil }

func prepared(e *engine.Eval) *user {
	u, _ := e.Prepared.(*user)
	return u
}

// Remembers implements engine.Rememberer.
func (dialect) Remembers(*flagfile.File) (flags, segments bool) { return true, false }

// CheckRequirement implements engine.Dialect. In ConfigCat, a prerequisite is a condition of a rule.
func (dialect) CheckRequirement(_ *engine.Eval, r *flagfile.Requirement) (bool, error) {
	return false, fmt.Errorf("requirement on %q: %w", r.Flag, errRequires)
}

var errRequires = fmt.Errorf(`"requires" does not exist in ConfigCat, use a %q condition in a rule`, opFlagEquals)

// CompileOp implements engine.Dialect.
func (dialect) CompileOp(c *flagfile.Condition, scope engine.Scope) (engine.Matcher, error) {
	m, err := compileOp(c, scope)
	if err != nil || scope.Segment != "" {
		return m, err
	}
	// ConfigCat refuses to evaluate a flag that depends on a cycle, whatever its first rules say.
	if hasCycle(scope.File, scope.Flag) {
		return func(*engine.Eval) (bool, error) { return false, engine.ErrCycle }, nil
	}
	return func(e *engine.Eval) (bool, error) {
		ok, err := m(e)
		if errors.Is(err, errIgnored) {
			return false, nil
		}
		return ok, err
	}, nil
}

func compileOp(c *flagfile.Condition, scope engine.Scope) (engine.Matcher, error) {
	if c.Negate || c.Split != nil {
		return nil, fmt.Errorf(`condition %q: "negate" and "split" do not exist in ConfigCat`, c.Op)
	}
	switch c.Op {
	case opAlways:
		return func(*engine.Eval) (bool, error) { return true, nil }, nil
	case opInvalid:
		return broken(errors.New("a condition is empty")), nil
	case opInSegment, opNotInSegment:
		return segmentMatcher(c)
	case opFlagEquals, opFlagDiffers:
		return flagMatcher(c, scope)
	}
	if strings.HasPrefix(c.Op, opUnknown) {
		return broken(fmt.Errorf("comparator %q", c.Op)), nil
	}
	n := operatorNumber(c.Op)
	if n < 0 {
		return nil, fmt.Errorf("unknown condition %q", c.Op)
	}
	return userMatcher(&operators[n], c, scope)
}

func broken(err error) engine.Matcher {
	return func(*engine.Eval) (bool, error) { return false, err }
}

func segmentMatcher(c *flagfile.Condition) (engine.Matcher, error) {
	key, err := one[string](c)
	if err != nil {
		return nil, err
	}
	return func(e *engine.Eval) (bool, error) {
		if prepared(e) == nil {
			return false, errIgnored
		}
		if !e.HasSegment(key) {
			return false, fmt.Errorf("segment %q does not exist", key)
		}
		in, err := e.Segment(key)
		return in == (c.Op == opInSegment) && err == nil, err
	}, nil
}

func flagMatcher(c *flagfile.Condition, scope engine.Scope) (engine.Matcher, error) {
	parent := scope.File.Flags[c.Attribute]
	if parent == nil {
		return broken(fmt.Errorf("prerequisite flag %q does not exist", c.Attribute)), nil
	}
	if flagged(c.Extra, extraNoValue) {
		return broken(fmt.Errorf("prerequisite flag %q is compared to nothing", c.Attribute)), nil
	}
	value, err := exactValue(c)
	if err != nil {
		return nil, err
	}
	setting := flagType(parent)
	want := typed{value, kindOf(value, text(c.Extra, extraType), setting)}
	if setting != typeUnknown && setting != want.kind {
		return broken(fmt.Errorf("prerequisite flag %q is of type %s, not %s", c.Attribute, setting, want.kind)), nil
	}
	return func(e *engine.Eval) (bool, error) {
		a, err := e.Flag(c.Attribute)
		if err != nil {
			return false, fmt.Errorf("prerequisite flag %q: %w", c.Attribute, err)
		}
		got := typed{a.Value, variationType(parent, a.Variation)}
		return (got.compared() == want.compared()) == (c.Op == opFlagEquals), nil
	}, nil
}

func userMatcher(op *operator, c *flagfile.Condition, scope engine.Scope) (engine.Matcher, error) {
	o := operands{salt: text(scope.File.Extra, extraSalt), scope: scope.Flag, attribute: c.Attribute}
	if scope.Segment != "" {
		o.scope = scope.File.Segments[scope.Segment].Name
	}
	var err error
	if flagged(c.Extra, extraNoValue) {
		return ifUser(func(*engine.Eval) (bool, error) {
			return false, fmt.Errorf("the comparison value of %q is missing", c.Attribute)
		}), nil
	}
	switch op.operand {
	case operandText:
		o.text, err = one[string](c)
	case operandNumber:
		o.number, err = one[float64](c)
	default:
		o.list, err = stringValues(c.Values)
	}
	if err != nil {
		return nil, err
	}
	match := op.build(o)
	if match == nil {
		return ifUser(func(*engine.Eval) (bool, error) {
			return false, fmt.Errorf("the comparison value of %q is invalid", c.Attribute)
		}), nil
	}
	return ifUser(func(e *engine.Eval) (bool, error) {
		ok, valid := match(prepared(e))
		if !valid {
			return false, errIgnored
		}
		return ok != op.negate, nil
	}), nil
}

func ifUser(m engine.Matcher) engine.Matcher {
	return func(e *engine.Eval) (bool, error) {
		if prepared(e) == nil {
			return false, errIgnored
		}
		return m(e)
	}
}

// one gives the only value of a condition.
func one[T any](c *flagfile.Condition) (T, error) {
	if len(c.Values) == 1 {
		if v, ok := c.Values[0].(T); ok {
			return v, nil
		}
	}
	var zero T
	return zero, fmt.Errorf("condition %q on %q needs one value of type %T", c.Op, c.Attribute, zero)
}

func stringValues(list []any) ([]string, error) {
	out := make([]string, len(list))
	for i, v := range list {
		s, ok := v.(string)
		if !ok {
			return nil, fmt.Errorf("value %v is not a text, add quotes", v)
		}
		out[i] = s
	}
	return out, nil
}

// operands are what a comparator compares to.
type operands struct {
	attribute   string
	text        string
	number      float64
	list        []string
	salt, scope string
}

// test tells if the user matches. valid is false when the attribute is missing or invalid.
type test func(u *user) (ok, valid bool)

// onText builds a test on the text of the attribute.
func (o operands) onText(match func(s string) bool) test {
	return func(u *user) (bool, bool) {
		s, ok := u.text(o.attribute)
		return ok && match(s), ok
	}
}

func equals(o operands) test { return o.onText(func(s string) bool { return s == o.text }) }

func equalsHashed(o operands) test {
	return o.onText(func(s string) bool { return hashText(s, o.salt, o.scope) == o.text })
}

func oneOf(o operands) test {
	return o.onText(func(s string) bool { return slices.Contains(o.list, s) })
}

func oneOfHashed(o operands) test {
	set := hashes(o.list)
	return o.onText(func(s string) bool { return set[hash(s, o.salt, o.scope)] })
}

func anyOf(match func(s, part string) bool) func(o operands) test {
	return func(o operands) test {
		return o.onText(func(s string) bool {
			return slices.ContainsFunc(o.list, func(part string) bool { return match(s, part) })
		})
	}
}

func startsWithAnyOf(o operands) test { return anyOf(strings.HasPrefix)(o) }
func endsWithAnyOf(o operands) test   { return anyOf(strings.HasSuffix)(o) }
func containsAnyOf(o operands) test   { return anyOf(strings.Contains)(o) }

// sliceHashed compares the hash of the start, or of the end, of the text. Each value is "<length in bytes>_<hash>".
func sliceHashed(start bool) func(o operands) test {
	type part struct {
		length int
		hash   string
	}
	return func(o operands) test {
		parts := make([]part, len(o.list))
		for i, s := range o.list {
			fields := strings.Split(s, "_")
			length, err := strconv.Atoi(strings.TrimSpace(fields[0]))
			if err != nil || length < 0 || len(fields) < 2 || fields[1] == "" {
				return nil
			}
			parts[i] = part{length, fields[1]}
		}
		return o.onText(func(s string) bool {
			return slices.ContainsFunc(parts, func(p part) bool {
				if len(s) < p.length {
					return false
				}
				piece := s[len(s)-p.length:]
				if start {
					piece = s[:p.length]
				}
				return hashText(piece, o.salt, o.scope) == p.hash
			})
		})
	}
}

func versionOneOf(o operands) test {
	var versions []version
	for _, s := range o.list {
		if strings.TrimSpace(s) == "" {
			continue
		}
		v, ok := parseVersion(s)
		if !ok {
			return neverValid
		}
		versions = append(versions, v)
	}
	return func(u *user) (bool, bool) {
		got, ok := u.version(o.attribute)
		return ok && slices.ContainsFunc(versions, func(v version) bool { return v.compare(got) == 0 }), ok
	}
}

func neverValid(*user) (bool, bool) { return false, false }

// versionIs accepts the given results of the comparison.
func versionIs(results ...int) func(o operands) test {
	return func(o operands) test {
		want, ok := parseVersion(o.text)
		if !ok {
			return neverValid
		}
		return func(u *user) (bool, bool) {
			got, ok := u.version(o.attribute)
			return ok && slices.Contains(results, got.compare(want)), ok
		}
	}
}

func numberIs(match func(a, b float64) bool) func(o operands) test {
	return func(o operands) test {
		return func(u *user) (bool, bool) {
			got, ok := u.number(o.attribute)
			return ok && match(got, o.number), ok
		}
	}
}

func arrayContains(o operands) test {
	return func(u *user) (bool, bool) {
		list, ok := u.list(o.attribute)
		return ok && slices.ContainsFunc(list, func(s string) bool { return slices.Contains(o.list, s) }), ok
	}
}

func arrayHashed(o operands) test {
	set := hashes(o.list)
	return func(u *user) (bool, bool) {
		list, ok := u.list(o.attribute)
		return ok && slices.ContainsFunc(list, func(s string) bool { return set[hash(s, o.salt, o.scope)] }), ok
	}
}

// CompileSplit implements engine.Dialect.
func (dialect) CompileSplit(s *flagfile.Split, scope engine.Scope) (engine.Splitter, error) {
	if s.Method != methodPercentage {
		return nil, fmt.Errorf("unknown bucketing method %q, expected %q", s.Method, methodPercentage)
	}
	attribute := s.Attribute
	if attribute == "" {
		attribute = attributeIdentifier
	}
	return func(e *engine.Eval) (engine.Outcome, bool, error) {
		u := prepared(e)
		if u == nil {
			return engine.Outcome{}, false, nil
		}
		value, ok := u.text(attribute)
		if !ok && attribute != attributeIdentifier {
			return engine.Outcome{}, false, nil
		}
		sum := sha1.Sum([]byte(scope.Flag + value)) // #nosec G401 -- not used for security
		point := int64(binary.BigEndian.Uint32(sum[:4])>>4) % 100
		var end int64
		for _, b := range s.Buckets {
			if end += int64(b.Weight); point < end {
				return engine.Outcome{Variation: b.Variation}, true, nil
			}
		}
		return engine.Outcome{}, false, nil
	}, nil
}

// hasCycle tells if the prerequisites of a flag lead to a cycle.
func hasCycle(file *flagfile.File, key string) bool {
	const inProgress, done = 1, 2
	state := map[string]int{}
	var visit func(key string) bool
	visit = func(key string) bool {
		f := file.Flags[key]
		if f == nil || f.Disable || state[key] == done {
			return false
		}
		if state[key] == inProgress {
			return true
		}
		state[key] = inProgress
		for i := range f.Targeting {
			if slices.ContainsFunc(parents(f.Targeting[i].If), visit) {
				return true
			}
		}
		state[key] = done
		return false
	}
	return visit(key)
}

func parents(c *flagfile.Condition) []string {
	if c == nil {
		return nil
	}
	if c.Op == opFlagEquals || c.Op == opFlagDiffers {
		return []string{c.Attribute}
	}
	var out []string
	for i := range c.All {
		out = append(out, parents(&c.All[i])...)
	}
	return out
}
