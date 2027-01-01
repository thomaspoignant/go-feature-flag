package statsig

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"strings"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
)

type dialect struct{}

var (
	_ engine.Dialect    = dialect{}
	_ engine.Exhaustive = dialect{}
)

var (
	// errUnsupported makes the SDKs answer false, or an empty value, without any rule.
	errUnsupported = errors.New("UNSUPPORTED: unknown condition type or operator")
	// errMissingID has the same effect. The Go SDK panics, and recovers, when an id list is checked without a value.
	errMissingID = errors.New("UNSUPPORTED: an id list is checked with a missing value")
)

// Exhaustive implements engine.Exhaustive: an unsupported condition breaks its rule even after a false one.
func (dialect) Exhaustive() bool { return true }

// Remembers implements engine.Rememberer. A segment is a list of hashed ids: its answer depends on the condition.
func (dialect) Remembers(*flagfile.File) (flags, segments bool) { return true, false }

func (dialect) Prepare(ctx map[string]any) (any, error) { return parseUser(ctx) }

func prepared(e *engine.Eval) *user {
	u, _ := e.Prepared.(*user)
	return u
}

// CheckRequirement implements engine.Dialect. Statsig has no requirement: gates are referenced by the conditions.
func (dialect) CheckRequirement(*engine.Eval, *flagfile.Requirement) (bool, error) {
	return false, errors.New(`"requires" does not exist in Statsig, use a pass_gate condition`)
}

// hash is the first 8 bytes of a SHA-256.
func hash(text string) uint64 {
	sum := sha256.Sum256([]byte(text))
	return binary.BigEndian.Uint64(sum[:8])
}

// hashID is how the ids are written in the id lists.
func hashID(id string) string {
	sum := sha256.Sum256([]byte(id))
	return base64.StdEncoding.EncodeToString(sum[:6]) // 6 bytes give 8 characters
}

func (dialect) CompileOp(c *flagfile.Condition, scope engine.Scope) (engine.Matcher, error) {
	switch c.Op {
	case opPassGate, opFailGate, opGateOff:
		return gateMatcher(c), nil
	case opInSegment, opNotInSegment:
		return listMatcher(c, scope)
	case opHashedID:
		set := make(map[string]struct{}, len(c.Values))
		for _, v := range c.Values {
			if s, ok := v.(string); ok {
				set[s] = struct{}{}
			}
		}
		return func(e *engine.Eval) (bool, error) {
			_, ok := set[prepared(e).hashedID]
			return ok, nil
		}, nil
	}
	get, err := source(c, scope)
	if err != nil {
		return nil, err
	}
	isList := c.Extra[extraNotAList] == nil
	match := compileOperator(c.Op, c.Values, isList)
	if c.Kind == kindUserBucket && (c.Op == opAny || c.Op == opNone) && isList && onlyNumbers(c.Values) {
		match = bucketOperator(c.Values, c.Op == opAny)
	}
	if get == nil || match == nil {
		return func(*engine.Eval) (bool, error) { return false, errUnsupported }, nil
	}
	return func(e *engine.Eval) (bool, error) { return match(get(e), e.Now), nil }, nil
}

func onlyNumbers(values []any) bool {
	for _, v := range values {
		if _, isText := v.(string); isText {
			return false
		}
		if _, ok := asNumber(v); !ok {
			return false
		}
	}
	return len(values) > 0
}

func gateMatcher(c *flagfile.Condition) engine.Matcher {
	fail := c.Op != opPassGate
	gate := ""
	ok := false
	if len(c.Values) > 0 {
		gate, ok = c.Values[0].(string)
	}
	if !ok {
		return func(*engine.Eval) (bool, error) { return fail, nil }
	}
	key := prefixGate + gate
	return func(e *engine.Eval) (bool, error) {
		a, err := e.Flag(key)
		if err != nil {
			if c.Op == opGateOff && errors.Is(err, errUnsupported) && !givesUp(e, key, map[string]bool{}) {
				return true, nil
			}
			return false, err
		}
		return (a.Value == true) != fail, nil
	}
}

// givesUp tells if a gate with an unsupported condition also has one that makes the Go SDK give up. That SDK checks all
// the conditions of a rule and the engine stops at the first error, which only an autotune can see. seen has the
// gates that were checked, and true for the ones in progress: the Go SDK gives up on a cycle.
func givesUp(e *engine.Eval, key string, seen map[string]bool) bool {
	if result, ok := seen[key]; ok {
		return result
	}
	a, err := e.Flag(key)
	if err == nil {
		return false
	}
	f := e.FlagDef(key)
	if !errors.Is(err, errUnsupported) {
		return true
	}
	if a.ErrorRule < 0 || a.ErrorRule >= len(f.Targeting) {
		return false
	}
	seen[key] = true
	for _, c := range conditionsOf(f.Targeting[a.ErrorRule].If) {
		if gate, ok := first(c.Values).(string); ok && (c.Op == opPassGate || c.Op == opFailGate) {
			if givesUp(e, prefixGate+gate, seen) {
				return true
			}
			continue
		}
		match, err := dialect{}.CompileOp(c, engine.Scope{File: e.Engine.File, Flag: key})
		if err != nil {
			return true
		}
		if _, err = match(e); err != nil && !errors.Is(err, errUnsupported) {
			return true
		}
	}
	seen[key] = false
	return false
}

func first(values []any) any {
	if len(values) == 0 {
		return nil
	}
	return values[0]
}

func listMatcher(c *flagfile.Condition, scope engine.Scope) (engine.Matcher, error) {
	get, err := source(c, scope)
	if err != nil {
		return nil, err
	}
	if get == nil {
		return func(*engine.Eval) (bool, error) { return false, errUnsupported }, nil
	}
	negative := c.Op == opNotInSegment
	return func(e *engine.Eval) (bool, error) {
		v := get(e)
		if len(c.Values) == 0 || c.Values[0] == nil {
			return false, errMissingID
		}
		list, okList := c.Values[0].(string)
		if okList && v == nil {
			return false, errMissingID
		}
		id, okID := v.(string)
		if !okID || !okList || !e.HasSegment(list) {
			return negative, nil
		}
		u := prepared(e)
		if u.hashedID == "" || u.hashedOf != id {
			u.hashedID, u.hashedOf = hashID(id), id
		}
		in, err := e.Segment(list)
		return in != negative, err
	}, nil
}

// source returns what gives the value to compare, nil for a type of condition that the SDK does not support.
func source(c *flagfile.Condition, scope engine.Scope) (func(e *engine.Eval) any, error) {
	name := c.Attribute
	switch c.Kind {
	case "", kindUserField:
		return func(e *engine.Eval) any { return prepared(e).field(name) }, nil
	case kindIP:
		return func(e *engine.Eval) any {
			u := prepared(e)
			if v := u.field(name); v != nil && v != "" {
				return v
			}
			return u.countryOfIP(name)
		}, nil
	case kindUA:
		return func(e *engine.Eval) any {
			u := prepared(e)
			if v := u.field(name); v != nil && v != "" {
				return v
			}
			return u.agentField(name)
		}, nil
	case kindEnvironment:
		return func(e *engine.Eval) any { return prepared(e).environmentField(name) }, nil
	case kindTime:
		return func(e *engine.Eval) any { return e.Now.Unix() }, nil
	case kindUnitID:
		return func(e *engine.Eval) any { return prepared(e).unit(name) }, nil
	case kindTargetApp:
		app := text(scope.File.Extra, "app_id")
		return func(e *engine.Eval) any {
			if u := prepared(e); u.hasTargetApp {
				return u.targetApp
			}
			return app
		}, nil
	case kindUserBucket:
		if c.Split == nil {
			return func(*engine.Eval) any { return nil }, nil
		}
		if c.Split.Method != methodUserBucket {
			return nil, fmt.Errorf("unknown bucketing method %q, expected %q", c.Split.Method, methodUserBucket)
		}
		salt, unit := c.Split.Salt, c.Split.Attribute
		return func(e *engine.Eval) any {
			return int64(hash(salt+"."+prepared(e).unit(unit)) % 1000) // #nosec G115 -- below 1000
		}, nil
	}
	return nil, nil //nolint:nilnil // documented
}

func (dialect) CompileSplit(s *flagfile.Split, scope engine.Scope) (engine.Splitter, error) {
	switch s.Method {
	case methodPercentage:
		return percentageSplitter(s, scope)
	case methodAutotune:
		return autotuneSplitter(s, scope)
	}
	return nil, fmt.Errorf("unknown bucketing method %q", s.Method)
}

// percentageSplitter gives the only bucket to a percentage of the units, with a precision of 0.01%.
func percentageSplitter(s *flagfile.Split, scope engine.Scope) (engine.Splitter, error) {
	if len(s.Buckets) != 1 {
		return nil, fmt.Errorf("a Statsig rule has one bucket, found %d", len(s.Buckets))
	}
	prefix := text(scope.File.Flags[scope.Flag].Extra, "salt") + "." + s.Salt + "."
	out, weight, unit := engine.Outcome{Variation: s.Buckets[0].Variation}, s.Buckets[0].Weight, s.Attribute
	return func(e *engine.Eval) (engine.Outcome, bool, error) {
		switch weight {
		case 0:
			return out, false, nil
		case 100:
			return out, true, nil
		}
		return out, float64(hash(prefix+prepared(e).unit(unit))%10000) < weight*100, nil
	}, nil
}

// lowerKnown writes the known names in lower case, because the SDK ignores their case.
func lowerKnown(name string, known ...string) string {
	for _, k := range known {
		if strings.EqualFold(k, name) {
			return k
		}
	}
	return name
}
