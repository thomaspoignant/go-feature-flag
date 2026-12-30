package flipt

import (
	"cmp"
	"errors"
	"fmt"
	"hash/crc32"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
)

// Fields of the evaluation context.
const (
	contextEntity  = "entityId"
	contextContext = "context" // attributes, always texts
	// contextEngine says whose answers are wanted. The two evaluators of Flipt do not agree on everything: by default the
	// answers are those of its server, given to the SDKs that call its evaluation API. EngineClient asks for those of the
	// engine inside the SDKs that evaluate locally.
	contextEngine = "engine"
	EngineClient  = "client"
	contextTrace  = "\x00trace"
)

// trace remembers what an answer of Flipt contains besides the variation.
type trace struct {
	segments []string // keys of the matched segments
	missed   bool     // a rule matched, but the user is in none of its shares
}

type state struct {
	client     bool
	entity     string
	attributes map[string]string
	trace      *trace
}

type dialect struct{}

var (
	_ engine.Dialect           = dialect{}
	_ engine.ConditionCompiler = dialect{}
)

// Prepare implements engine.Dialect.
func (dialect) Prepare(ctx map[string]any) (any, error) {
	st := &state{client: ctx[contextEngine] == EngineClient, attributes: map[string]string{}}
	switch id := ctx[contextEntity].(type) {
	case nil:
	case string:
		st.entity = id
	default:
		return nil, errors.New("the entity id must be a text")
	}
	switch list := ctx[contextContext].(type) {
	case nil:
	case map[string]string:
		st.attributes = list
	case map[string]any:
		for k, v := range list {
			s, ok := v.(string)
			if !ok {
				return nil, fmt.Errorf("the attribute %q must be a text", k)
			}
			st.attributes[k] = s
		}
	default:
		return nil, errors.New("the context must be an object")
	}
	if st.trace, _ = ctx[contextTrace].(*trace); st.trace == nil {
		st.trace = &trace{}
	}
	return st, nil
}

// CheckRequirement implements engine.Dialect.
func (dialect) CheckRequirement(*engine.Eval, *flagfile.Requirement) (bool, error) {
	return false, errors.New("requires does not exist in Flipt")
}

// CompileOp implements engine.Dialect. CompileCondition does the work.
func (d dialect) CompileOp(c *flagfile.Condition, scope engine.Scope) (engine.Matcher, error) {
	return d.CompileCondition(c, scope)
}

// CompileCondition implements engine.ConditionCompiler. Every constraint of every segment is evaluated, even when the
// result is already known: for the first servers, one invalid value anywhere makes the evaluation fail.
func (dialect) CompileCondition(c *flagfile.Condition, scope engine.Scope) (engine.Matcher, error) {
	if scope.Segment != "" {
		m, err := compileSegment(c, answersOf(scope.File))
		if err != nil {
			return nil, err
		}
		return func(e *engine.Eval) (bool, error) {
			return m(e.Prepared.(*state)) //nolint:forcetypeassert // set by Prepare
		}, nil
	}
	keys, all, err := segmentKeys(c)
	if err != nil {
		return nil, err
	}
	type member struct {
		key   string
		last  bool // no other segment of the rule has this key after it
		match matcher
	}
	members := make([]member, len(keys))
	for i, key := range keys {
		s := scope.File.Segments[key]
		if s == nil {
			return nil, fmt.Errorf("the segment %q does not exist", key)
		}
		if _, _, err := constraints(s); err != nil {
			return nil, fmt.Errorf("segment %q: %w", key, err)
		}
		m, err := compileSegment(s.Rules[0].If, answersOf(scope.File))
		if err != nil {
			return nil, fmt.Errorf("segment %q: %w", key, err)
		}
		native := segmentKey(scope.File, key)
		members[i] = member{native, !slices.ContainsFunc(keys[i+1:], func(k string) bool {
			return segmentKey(scope.File, k) == native
		}), m}
	}
	return func(e *engine.Eval) (bool, error) {
		st := e.Prepared.(*state) //nolint:forcetypeassert // set by Prepare
		st.trace.segments = nil
		var failure error
		used := 0
		for _, m := range members {
			if st.client && !m.last {
				continue // the engine of the SDKs keeps the segments of a rule by key
			}
			used++
			ok, err := m.match(st)
			failure = cmp.Or(failure, err)
			if ok {
				st.trace.segments = append(st.trace.segments, m.key)
			}
		}
		if failure != nil {
			return false, failure
		}
		matched := len(st.trace.segments)
		if all && matched == used || !all && matched > 0 {
			return true, nil
		}
		st.trace.segments = nil
		return false, nil
	}, nil
}

type matcher func(st *state) (bool, error)

func compileSegment(c *flagfile.Condition, b behaviour) (matcher, error) {
	list, one, err := flat(c)
	if err != nil {
		return nil, err
	}
	leaves := make([]*constraint, len(list))
	for i := range list {
		if leaves[i], err = newConstraint(&list[i], b); err != nil {
			return nil, err
		}
	}
	return func(st *state) (bool, error) {
		result, decided := !one || len(leaves) == 0, false
		var failure error
		for _, l := range leaves {
			ok, err := l.match(st)
			failure = cmp.Or(failure, err)
			switch {
			case decided:
			case !slices.Contains(knownTypes, l.kind): // the segment does not match, whatever the next ones say
				result, decided = false, true
			case ok == one:
				result, decided = one, true
			}
		}
		return result && failure == nil, failure
	}, nil
}

// CompileSplit implements engine.Dialect.
func (dialect) CompileSplit(s *flagfile.Split, scope engine.Scope) (engine.Splitter, error) {
	if s.Salt != "" || len(s.Buckets) == 0 {
		return nil, errors.New("a split of Flipt has buckets and no salt: it always uses the key of the flag")
	}
	switch s.Method {
	case methodThreshold:
		if len(s.Buckets) != 1 {
			return nil, errors.New("a threshold has one bucket")
		}
		b := s.Buckets[0]
		return func(e *engine.Eval) (engine.Outcome, bool, error) {
			st := e.Prepared.(*state) //nolint:forcetypeassert // set by Prepare
			st.trace.segments = nil
			in := float32(crc32.ChecksumIEEE([]byte(st.entity+e.FlagKey))%100) < float32(b.Weight)
			return engine.Outcome{Variation: b.Variation}, in, nil
		}, nil
	case methodVariant:
	default:
		return nil, fmt.Errorf("unknown split method %q, expected %q or %q", s.Method, methodVariant, methodThreshold)
	}
	repeat, err := repeatOf(s)
	if err != nil {
		return nil, err
	}
	client, server := newShares(slices.Repeat(s.Buckets, repeat), clientLimits), newShares(s.Buckets, serverLimits)
	if answersOf(scope.File).second {
		server = newShares(s.Buckets, secondLimits)
	}
	return func(e *engine.Eval) (engine.Outcome, bool, error) {
		st := e.Prepared.(*state) //nolint:forcetypeassert // set by Prepare
		place := int(crc32.ChecksumIEEE([]byte(e.FlagKey+st.entity)) % 1000)
		var name string
		var ok bool
		if st.client {
			name, ok = client.last(place)
		} else {
			name, ok = server.first(place)
		}
		st.trace.missed = !ok
		return engine.Outcome{Variation: name}, ok, nil
	}, nil
}

// shares are the limits of the buckets, on a scale of 1000.
type shares struct {
	limits     []int
	variations []string
}

func newShares(buckets []flagfile.Bucket, limits func(weights []float32) []int) shares {
	var out shares
	var weights []float32
	for _, b := range buckets {
		if w := float32(b.Weight); w > 0 {
			weights, out.variations = append(weights, w), append(out.variations, b.Variation)
		}
	}
	out.limits = limits(weights)
	return out
}

// clientLimits makes the shares add up to 100% and rounds the limits.
func clientLimits(weights []float32) []int { return scaledLimits(weights, 0.5) }

// secondLimits is for the evaluation API of Flipt 2: it cuts the limits instead, and the last share goes to the end.
func secondLimits(weights []float32) []int {
	out := scaledLimits(weights, 0)
	if len(out) > 0 {
		out[len(out)-1] = 1000
	}
	return out
}

// scaledLimits makes the shares add up to 100%. The order of the operations, on 32 bits, matters: it decides on which
// side of a limit some users are.
func scaledLimits(weights []float32, rounding float32) []int {
	var total, sum float32
	for _, w := range weights {
		total += w
	}
	out := make([]int, len(weights))
	for i, w := range weights {
		share := float32(w/total) * 100
		sum = float32(sum + float32(share))
		scaled := float32(sum * 10)
		out[i] = int(float32(scaled + rounding))
	}
	return out
}

// serverLimits cuts each share to one decimal, for the evaluation API of Flipt 1. When they do not add up to 100%, the
// last users are in no bucket.
func serverLimits(weights []float32) []int {
	sum := 0
	out := make([]int, len(weights))
	for i, w := range weights {
		sum += int(float32(w * 10))
		out[i] = sum
	}
	return out
}

func (s shares) first(place int) (string, bool) {
	i, _ := slices.BinarySearch(s.limits, place+1)
	if i == len(s.limits) {
		return "", false
	}
	return s.variations[i], true
}

// last is first, except that between two equal limits it stops at the last one.
func (s shares) last(place int) (string, bool) {
	i, found := slices.BinarySearch(s.limits, place+1)
	if i == len(s.limits) {
		return "", false
	}
	for found && i+1 < len(s.limits) && s.limits[i+1] == s.limits[i] {
		i++
	}
	return s.variations[i], true
}

// constraint is a condition of a segment.
type constraint struct {
	kind, operator, property, value string
	behaviour                       behaviour

	clientTexts, serverTexts      []string
	clientTextsOK, serverTextsOK  bool
	clientInts                    []int64
	serverFloats                  []float64
	clientIntsOK, serverFloatsOK  bool
	clientInt, clientTime         int64
	clientIntOK, clientTimeOK     bool
	serverFloat                   float64
	serverTime                    time.Time
	serverFloatErr, serverTimeErr error
}

func constraintValue(c *flagfile.Condition) (string, error) {
	if len(c.Values) == 0 {
		return "", nil
	}
	v, ok := c.Values[0].(string)
	if !ok || len(c.Values) > 1 {
		return "", fmt.Errorf("condition %q: one value is needed, as a text", c.Op)
	}
	return v, nil
}

func newConstraint(c *flagfile.Condition, b behaviour) (*constraint, error) {
	kind, operator, ok := strings.Cut(c.Op, ".")
	if !ok || c.Negate || c.Split != nil {
		return nil, fmt.Errorf("condition %q: an operator is written <type>.<operator>, like string.eq", c.Op)
	}
	value, err := constraintValue(c)
	if err != nil {
		return nil, err
	}
	l := &constraint{kind: kind, operator: operator, property: c.Attribute, value: value, behaviour: b}
	list := operator == opOneOf || operator == opNotOneOf
	switch {
	case (kind == typeString || kind == typeEntity) && list:
		l.clientTexts, l.clientTextsOK = strictTexts(value)
		l.serverTexts, l.serverTextsOK = texts(value)
	case kind == typeNumber && list:
		l.clientInts, l.clientIntsOK = strictInts(value)
		l.serverFloats, l.serverFloatsOK = floats(value)
	case kind == typeNumber:
		l.clientInt, l.clientIntOK = readInt(value)
		l.serverFloat, l.serverFloatErr = readFloat(value)
	case kind == typeDatetime:
		l.clientTime, l.clientTimeOK = readTimestamp(value)
		l.serverTime, l.serverTimeErr = readTime(value)
	}
	return l, nil
}

func (l *constraint) match(st *state) (bool, error) {
	v := st.attributes[l.property]
	if l.kind == typeEntity {
		v = st.entity
	}
	switch l.kind {
	case typeString, typeEntity:
		return l.matchText(v, st.client), nil
	case typeNumber, typeBool, typeDatetime:
	default:
		return false, nil
	}
	present := v != ""
	if !st.client {
		present = strings.TrimSpace(v) != ""
	}
	switch {
	case l.operator == opPresent:
		return present, nil
	case l.operator == opNotPresent:
		return !present, nil
	case v == "":
		return false, nil
	case st.client:
		return l.matchClient(v), nil
	}
	ok, err := l.matchServer(v)
	if !l.behaviour.refuses {
		return ok && err == nil, nil
	}
	return ok, err
}

func (l *constraint) matchText(v string, client bool) bool {
	trimmed := v
	if !client {
		trimmed = strings.TrimSpace(v)
	}
	switch {
	case l.operator == opEmpty:
		return trimmed == ""
	case l.operator == opNotEmpty:
		return trimmed != ""
	case v == "":
		return false
	}
	switch l.operator {
	case opEqual:
		return v == l.value
	case opNotEqual:
		return v != l.value
	case opPrefix:
		return strings.HasPrefix(trimmed, l.value)
	case opSuffix:
		return strings.HasSuffix(trimmed, l.value)
	case opContains:
		return strings.Contains(v, l.value)
	case opNotContains:
		return !strings.Contains(v, l.value)
	case opOneOf:
		if client {
			return l.clientTextsOK && slices.Contains(l.clientTexts, v)
		}
		return l.serverTextsOK && slices.Contains(l.serverTexts, v)
	case opNotOneOf:
		if client {
			return !l.clientTextsOK || !slices.Contains(l.clientTexts, v)
		}
		return l.serverTextsOK && !slices.Contains(l.serverTexts, v)
	}
	return false
}

// matchClient reads whole numbers on 32 bits, "true" and "false", and dates with a time and a zone. Anything else does
// not match.
func (l *constraint) matchClient(v string) bool {
	switch l.kind {
	case typeBool:
		return v == "true" && l.operator == opTrue || v == "false" && l.operator == opFalse
	case typeDatetime:
		t, ok := readTimestamp(v)
		return ok && l.clientTimeOK && compare(l.operator, cmp.Compare(t, l.clientTime))
	}
	n, ok := readInt(v)
	if !ok {
		return false
	}
	switch l.operator {
	case opOneOf:
		return l.clientIntsOK && slices.Contains(l.clientInts, n)
	case opNotOneOf:
		return l.clientIntsOK && !slices.Contains(l.clientInts, n)
	}
	return l.clientIntOK && compare(l.operator, cmp.Compare(n, l.clientInt))
}

func (l *constraint) matchServer(v string) (bool, error) {
	switch l.kind {
	case typeBool:
		b, err := strconv.ParseBool(v)
		if err != nil {
			return false, fmt.Errorf("parsing boolean from %q", v)
		}
		return b && l.operator == opTrue || !b && l.operator == opFalse, nil
	case typeDatetime:
		t, err := readTime(v)
		if err = cmp.Or(err, l.serverTimeErr); err != nil {
			return false, err
		}
		return compare(l.operator, t.Compare(l.serverTime)), nil
	}
	f, err := readFloat(v)
	if err != nil {
		return false, err
	}
	if l.operator == opOneOf || l.operator == opNotOneOf {
		if !l.serverFloatsOK {
			return false, fmt.Errorf("Invalid value for constraint %q", l.value) //nolint:staticcheck // text of Flipt
		}
		return slices.Contains(l.serverFloats, f) == (l.operator == opOneOf || l.behaviour.reversed), nil
	}
	if l.serverFloatErr != nil {
		return false, l.serverFloatErr
	}
	switch { // NaN is different from everything
	case f < l.serverFloat:
		return compare(l.operator, -1), nil
	case f > l.serverFloat:
		return compare(l.operator, 1), nil
	case f == l.serverFloat:
		return compare(l.operator, 0), nil
	}
	return l.operator == opNotEqual, nil
}

func compare(operator string, order int) bool {
	switch operator {
	case opEqual:
		return order == 0
	case opNotEqual:
		return order != 0
	case opLess:
		return order < 0
	case opLessOrEqual:
		return order <= 0
	case opGreater:
		return order > 0
	case opGreaterOrEqual:
		return order >= 0
	}
	return false
}
