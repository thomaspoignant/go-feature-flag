package unleash

import (
	"errors"
	"fmt"
	"math/big"
	"math/rand/v2"
	"net"
	"net/netip"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Masterminds/semver/v3"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
)

// Conditions that are not constraints of Unleash.
const (
	// condSegment is true when the user is in every segment of its values.
	condSegment = "segment"
	// condRollout is true when the user is in the first bucket of its split.
	condRollout = "rollout"
	// condUsers, condAddresses and condHosts are the lists of the legacy strategies.
	condUsers     = "userWithId"
	condAddresses = "remoteAddress"
	condHosts     = "applicationHostname"
	// condCustom is a strategy that only the applications know. It is false here.
	condCustom = "customStrategy"
)

// Bucketing methods.
const (
	// methodRollout is murmur3(salt:value) from 1 to 100, compared with the weight.
	methodRollout = "unleash-rollout"
	// methodRandom draws again at each evaluation.
	methodRandom = "unleash-random"
	// methodVariant is murmur3(salt:value) from 1 to the sum of the weights.
	methodVariant = "unleash-variant"
)

// Extra fields read by the dialect.
const (
	extraCaseInsensitive = "caseInsensitive"
	extraOverrides       = "overrides"
	extraEnabled         = "enabled"
	// extraFlagSalt says that the strategy has no groupId: its rollout uses an empty one, and its variants the name of
	// the flag.
	extraFlagSalt = "groupIdMissing"
	// extraInvalid is a percentage that is not a number, and extraNoGroupID says that a legacy rollout has no groupId:
	// the strategy matches nobody.
	extraInvalid   = "invalidPercentage"
	extraNoGroupID = "noGroupId"
	// extraWritten is how the percentage was written, when it was not in the usual way. Changing the weight wins.
	extraWritten = "percentageWritten"
	// extraNotSupported is written by the import on a condition that was already wrong in Unleash: unknown segment or
	// operator, invalid value. It holds the reason. The SDKs do not agree on them, so a new one is refused.
	extraNotSupported = "notSupported"
)

// Fields of a flag, a strategy, a variant or a payload, in the document and in the value of a variation.
const (
	keyName    = "name"
	keyEnabled = "enabled"
	keyType    = "type"
)

// Parameters of the strategies.
const (
	paramPercentage = "percentage"
	paramGroupID    = "groupId"
)

// Names of the variations without a variant.
const (
	variationDisabled = "disabled"
	variationEnabled  = "enabled"
)

type dialect struct{}

var _ engine.ConditionCompiler = dialect{}

func (dialect) Prepare(ctx map[string]any) (any, error) { return newUser(ctx), nil }

func contextOf(e *engine.Eval) user {
	u, _ := e.Prepared.(user)
	return u
}

// check compares a user to a constraint. It is false when the user has no valid value.
type check func(e *engine.Eval, u user) bool

// CompileCondition implements engine.ConditionCompiler. The conditions are checked in the order of the SDKs, whatever
// the one of the flag file: it matters when a segment does not exist.
func (d dialect) CompileCondition(c *flagfile.Condition, scope engine.Scope) (engine.Matcher, error) {
	list, err := flatten(c)
	if err != nil {
		return nil, err
	}
	var first, segments, others []flagfile.Condition
	for i := range list {
		switch c := &list[i]; {
		case c.Op == condCustom:
			first = append(first, *c)
		case c.Op == condSegment && !c.Negate && len(segments) > 0:
			segments[0].Values = slices.Concat(segments[0].Values, c.Values)
		case c.Op == condSegment:
			segments = append(segments, *c)
		default:
			others = append(others, *c)
		}
	}
	matchers := make([]engine.Matcher, 0, len(list))
	for i := range list {
		if err := checkSupported(&list[i], scope.File); err != nil && list[i].Extra[extraNotSupported] != err.Error() {
			return nil, err
		}
	}
	for _, c := range slices.Concat(first, segments, others) {
		m, err := d.CompileOp(&c, scope)
		if err != nil {
			return nil, err
		}
		matchers = append(matchers, m)
	}
	return func(e *engine.Eval) (bool, error) {
		for _, m := range matchers {
			if ok, err := m(e); !ok || err != nil {
				return false, err
			}
		}
		return true, nil
	}, nil
}

// checkSupported finds what the SDKs do not support in a condition.
func checkSupported(c *flagfile.Condition, file *flagfile.File) error {
	values, err := texts(c.Values)
	if err != nil {
		return err
	}
	if c.Op == condSegment {
		for _, id := range values {
			if file.Segments[id] == nil {
				return fmt.Errorf("segment %q does not exist", id)
			}
		}
	}
	if !isConstraint(c.Op) {
		return nil
	}
	if len(values) == 0 && listOperator(c.Op) && c.Op != opIn && c.Op != opNotIn {
		return fmt.Errorf("%s needs at least one value", c.Op)
	}
	if strings.HasPrefix(c.Op, "DATE_") && c.Attribute != fieldCurrentTime {
		return fmt.Errorf("%s can only be used on %q: the Node.js SDK ignores any other field", c.Op, fieldCurrentTime)
	}
	ck, err := compileConstraint(c, values)
	if err == nil && ck == nil {
		return fmt.Errorf("unknown operator %q, or invalid value %q", c.Op, values)
	}
	if err == nil && c.Op == opRegex {
		_, err = regexp.Compile(strings.Join(values, ""))
	}
	return err
}

// CompileOp compiles one condition.
func (dialect) CompileOp(c *flagfile.Condition, scope engine.Scope) (engine.Matcher, error) {
	values, err := texts(c.Values)
	if err != nil {
		return nil, err
	}
	switch c.Op {
	case condSegment:
		return compileSegment(values, c.Negate, scope)
	case condRollout:
		return compileRollout(c)
	case condCustom:
		return never, nil
	}
	var ck check
	switch c.Op {
	case condUsers:
		ck = inList(fieldUserID, values)
	case condAddresses:
		ck = compileAddresses(fieldRemoteAddress, values)
	case condHosts:
		ck = compileHosts(values)
	default:
		if ck, err = compileConstraint(c, values); err != nil {
			return nil, err
		}
	}
	if ck == nil {
		return never, nil
	}
	negate := c.Negate
	return func(e *engine.Eval) (bool, error) { return ck(e, contextOf(e)) != negate, nil }, nil
}

func never(*engine.Eval) (bool, error) { return false, nil }

// compileConstraint returns nil when the constraint is never met, even inverted: unknown operator or invalid value.
func compileConstraint(c *flagfile.Condition, values []string) (check, error) {
	field := c.Attribute
	if listOperator(c.Op) {
		return compileList(c, field, values), nil
	}
	value := ""
	switch len(values) {
	case 0:
	case 1:
		value = values[0]
	default:
		return nil, fmt.Errorf("%s expects one value, got %d", c.Op, len(values))
	}
	switch c.Op {
	case opNumEq, opNumLt, opNumLte, opNumGt, opNumGte:
		return compileNumber(c.Op, field, value), nil
	case opDateBefore, opDateAfter:
		return compileDate(c.Op, field, value), nil
	case opSemverEq, opSemverLt, opSemverGt, opSemverLte, opSemverGte:
		return compileSemver(c.Op, field, value), nil
	case opRegex:
		if caseInsensitive(c) {
			value = "(?i)" + value
		}
		re, err := regexp.Compile(value)
		if err != nil {
			// As in the SDKs, an invalid expression matches nobody, and everybody when the constraint is inverted.
			return func(*engine.Eval, user) bool { return false }, nil //nolint:nilerr
		}
		return func(_ *engine.Eval, u user) bool {
			v, ok := u[field]
			return ok && re.MatchString(v)
		}, nil
	}
	return nil, nil
}

func caseInsensitive(c *flagfile.Condition) bool {
	ci, _ := c.Extra[extraCaseInsensitive].(bool)
	return ci
}

func compileList(c *flagfile.Condition, field string, values []string) check {
	var compare func(s, sub string) bool
	switch c.Op {
	case opIn:
		return inList(field, values)
	case opNotIn:
		in := inList(field, values)
		return func(e *engine.Eval, u user) bool { return !in(e, u) }
	case opInCIDR:
		return compileAddresses(field, values)
	case opStrContains:
		compare = strings.Contains
	case opStrStarts:
		compare = strings.HasPrefix
	default:
		compare = strings.HasSuffix
	}
	fold := caseInsensitive(c)
	if fold {
		for i := range values {
			values[i] = strings.ToLower(values[i])
		}
	}
	return func(_ *engine.Eval, u user) bool {
		v, ok := u[field]
		if !ok {
			return false
		}
		if fold {
			v = strings.ToLower(v)
		}
		return slices.ContainsFunc(values, func(s string) bool { return compare(v, s) })
	}
}

func inList(field string, values []string) check {
	set := make(map[string]struct{}, len(values))
	for _, v := range values {
		set[v] = struct{}{}
	}
	return func(_ *engine.Eval, u user) bool {
		v, ok := u[field]
		if ok {
			_, ok = set[v]
		}
		return ok
	}
}

func ordered(op string, cmp int) bool {
	switch op {
	case opNumEq, opSemverEq:
		return cmp == 0
	case opNumLt, opSemverLt, opDateBefore:
		return cmp < 0
	case opNumLte, opSemverLte:
		return cmp <= 0
	case opNumGt, opSemverGt, opDateAfter:
		return cmp > 0
	}
	return cmp >= 0
}

func parseNumber(s string) (*big.Float, error) {
	f, _, err := big.ParseFloat(s, 10, 0, big.ToNearestEven)
	return f, err
}

func compileNumber(op, field, value string) check {
	want, err := parseNumber(value)
	if err != nil {
		return nil
	}
	return func(_ *engine.Eval, u user) bool {
		got, err := parseNumber(u.value(field))
		return err == nil && ordered(op, got.Cmp(want))
	}
}

func compileDate(op, field, value string) check {
	want, err := time.Parse(time.RFC3339, value)
	if err != nil {
		return nil
	}
	return func(e *engine.Eval, u user) bool {
		s := u.value(field)
		if s == "" {
			return ordered(op, e.Now.Compare(want))
		}
		got, err := time.Parse(time.RFC3339, s)
		return err == nil && ordered(op, got.Compare(want))
	}
}

func compileSemver(op, field, value string) check {
	want, err := semver.StrictNewVersion(value)
	if err != nil {
		return nil
	}
	return func(_ *engine.Eval, u user) bool {
		got, err := semver.StrictNewVersion(u.value(field))
		return err == nil && ordered(op, got.Compare(want))
	}
}

// compileAddresses keeps IPv4 and IPv6 apart, as Node.js and Yggdrasil do: ::ffff:10.0.0.1 is not in 10.0.0.0/8.
func compileAddresses(field string, values []string) check {
	networks := make([]netip.Prefix, 0, len(values))
	for _, v := range values {
		if n, ok := parseNetwork(strings.TrimSpace(v)); ok {
			networks = append(networks, n)
		}
	}
	return func(_ *engine.Eval, u user) bool {
		ip, err := netip.ParseAddr(strings.TrimSpace(u.value(field)))
		if err != nil || ip.Zone() != "" {
			return false
		}
		return slices.ContainsFunc(networks, func(n netip.Prefix) bool { return n.Contains(ip) })
	}
}

// parseNetwork reads an address or a range.
func parseNetwork(v string) (netip.Prefix, bool) {
	address, _, isRange := strings.Cut(v, "/")
	ip, err := netip.ParseAddr(address)
	if err != nil || ip.Zone() != "" {
		return netip.Prefix{}, false
	}
	bits := ip.BitLen()
	if isRange {
		_, n, err := net.ParseCIDR(v)
		if err != nil {
			return netip.Prefix{}, false
		}
		bits, _ = n.Mask.Size()
	}
	return netip.PrefixFrom(ip, bits), true
}

// compileHosts compares with the machine running this service, as every SDK does with its own.
func compileHosts(values []string) check {
	host := os.Getenv("HOSTNAME")
	if host == "" {
		var err error
		if host, err = os.Hostname(); err != nil {
			host = "undefined"
		}
	}
	host = strings.ToLower(host)
	ok := slices.ContainsFunc(values, func(v string) bool { return strings.ToLower(strings.TrimSpace(v)) == host })
	return func(*engine.Eval, user) bool { return ok }
}

var errNegatedSegment = errors.New("a segment condition cannot be negated, invert the constraints of the segment")

func compileSegment(ids []string, negate bool, scope engine.Scope) (engine.Matcher, error) {
	if negate {
		return nil, errNegatedSegment
	}
	if scope.Segment != "" {
		return nil, errors.New("a segment cannot use another segment")
	}
	for _, id := range ids {
		if scope.File.Segments[id] == nil {
			// The SDKs give up on the whole flag, whatever the other strategies.
			err := fmt.Errorf("segment %q does not exist", id)
			return func(*engine.Eval) (bool, error) { return false, err }, nil
		}
	}
	return func(e *engine.Eval) (bool, error) {
		for _, id := range ids {
			if ok, err := e.Segment(id); !ok || err != nil {
				return false, err
			}
		}
		return true, nil
	}, nil
}

func compileRollout(c *flagfile.Condition) (engine.Matcher, error) {
	s := c.Split
	if s == nil {
		return nil, errors.New("a rollout condition needs a split")
	}
	if len(s.Buckets) > 1 {
		return nil, errors.New("the split of a rollout condition has only one bucket")
	}
	if c.Negate {
		return nil, errors.New("a rollout condition cannot be negated")
	}
	if noGroup, _ := s.Extra[extraNoGroupID].(bool); noGroup || len(s.Buckets) == 0 {
		return never, nil
	}
	percentage := s.Buckets[0].Weight
	if s.Method == methodRandom {
		return func(*engine.Eval) (bool, error) {
			return percentage >= float64(rand.IntN(100)+1), nil // #nosec G404 -- not a secret
		}, nil
	}
	if s.Method != methodRollout {
		return nil, fmt.Errorf("unknown rollout method %q", s.Method)
	}
	if percentage <= 0 {
		return never, nil
	}
	salt, attribute := s.Salt, s.Attribute
	return func(e *engine.Eval) (bool, error) {
		u := contextOf(e)
		var id string
		switch attribute {
		case stickinessDefault, "":
			if id = u.value(fieldUserID); id == "" {
				id = u.value(fieldSessionID)
			}
			if id == "" {
				id = randomID()
			}
		case stickinessRandom:
			id = randomID()
		default:
			if id = u.value(attribute); id == "" {
				return false, nil
			}
		}
		return float64(normalized(salt, id, 100, rolloutSeed)) <= percentage, nil
	}, nil
}

func saltOf(s *flagfile.Split, scope engine.Scope) string {
	if missing, _ := s.Extra[extraFlagSalt].(bool); missing {
		return scope.Flag
	}
	return s.Salt
}

func randomID() string { return strconv.Itoa(rand.IntN(10000) + 1) } // #nosec G404 -- not a secret

type variantBucket struct {
	variation string
	weight    uint32
	overrides []override
}

type override struct {
	field  string
	values []string
}

// CompileSplit compiles the variants of a rule. The answer is "enabled" when no variant can be chosen.
func (dialect) CompileSplit(s *flagfile.Split, scope engine.Scope) (engine.Splitter, error) {
	if s.Method != methodVariant {
		return nil, fmt.Errorf("unknown variant method %q", s.Method)
	}
	var total uint32
	buckets := make([]variantBucket, 0, len(s.Buckets))
	for _, b := range s.Buckets {
		if b.Weight < 0 || b.Weight > 1<<30 || b.Weight != float64(uint32(b.Weight)) {
			return nil, fmt.Errorf("the weight of variant %q must be a positive integer", b.Variation)
		}
		overrides, err := parseOverrides(b.Extra[extraOverrides])
		if err != nil {
			return nil, fmt.Errorf("variant %q: %w", b.Variation, err)
		}
		vb := variantBucket{variation: b.Variation, weight: uint32(b.Weight)}
		for _, o := range overrides {
			vb.overrides = append(vb.overrides, override{field: o.ContextName, values: o.Values})
		}
		buckets = append(buckets, vb)
		if total+vb.weight < total {
			return nil, errors.New("the weights of the variants are too big")
		}
		total += vb.weight
	}
	salt, attribute := saltOf(s, scope), s.Attribute
	return func(e *engine.Eval) (engine.Outcome, bool, error) {
		u := contextOf(e)
		for i := range buckets {
			if buckets[i].overridden(u) {
				return engine.Outcome{Variation: buckets[i].variation}, true, nil
			}
		}
		if total > 0 {
			target := normalized(salt, variantID(u, attribute), total, variantSeed)
			var sum uint32
			for i := range buckets {
				if sum += buckets[i].weight; sum >= target {
					return engine.Outcome{Variation: buckets[i].variation}, true, nil
				}
			}
		}
		return engine.Outcome{Variation: variationEnabled}, true, nil
	}, nil
}

func (b *variantBucket) overridden(u user) bool {
	for _, o := range b.overrides {
		// The SDKs do not look at the time for an override.
		if v, ok := u[o.field]; ok && o.field != fieldCurrentTime && slices.Contains(o.values, v) {
			return true
		}
	}
	return false
}

func variantID(u user, attribute string) string {
	fields := []string{attribute}
	if attribute == "" || attribute == stickinessDefault {
		fields = []string{fieldUserID, fieldSessionID, fieldRemoteAddress}
	}
	for _, f := range fields {
		if v := u.value(f); v != "" {
			return v
		}
	}
	return randomID()
}

func parseOverrides(v any) ([]nativeOverride, error) {
	var out []nativeOverride
	if err := convert(v, &out); err != nil {
		return nil, err
	}
	for i := range out {
		if out[i].Values == nil {
			out[i].Values = []string{} // the SDKs written in Rust refuse a document with null
		}
	}
	return out, nil
}

// CheckRequirement follows the dependencies of Unleash: the parent must exist and have no parent itself.
func (dialect) CheckRequirement(e *engine.Eval, r *flagfile.Requirement) (bool, error) {
	parent := e.FlagDef(r.Flag)
	if parent == nil || len(parent.Requires) > 0 {
		return false, nil
	}
	a, err := e.Flag(r.Flag)
	if errors.Is(err, engine.ErrCycle) {
		return false, err
	}
	// A parent that cannot be evaluated is off.
	on, variant := answerOf(a)
	if want, ok := r.Extra[extraEnabled].(bool); ok && !want {
		return !on, nil
	}
	if !on || len(r.Variations) == 0 {
		return on, nil
	}
	if variant != nil {
		return slices.Contains(r.Variations, variant.Name), nil
	}
	rule := parent.DefaultRule
	if a.Rule >= 0 {
		rule = &parent.Targeting[a.Rule]
	}
	if rule != nil && rule.Split != nil && rule.Split.Extra[extraFrom] != fromFlag {
		// The strategy has variants, but none could be chosen.
		return slices.Contains(r.Variations, variationDisabled), nil
	}
	return true, nil
}

// servedVariant is the variant of a variation.
type servedVariant struct {
	Name    string         `json:"name"`
	Payload *nativePayload `json:"payload,omitempty"`
}

type variationValue struct {
	Enabled bool           `json:"enabled"`
	Variant *servedVariant `json:"variant,omitempty"`
}

// answerOf reads an answer of the engine: is the flag on, and with which variant.
func answerOf(a engine.Answer) (bool, *servedVariant) {
	m, _ := a.Value.(map[string]any)
	on, _ := m[keyEnabled].(bool)
	v, _ := m["variant"].(map[string]any)
	if !on || v == nil {
		return on, nil
	}
	sv := &servedVariant{}
	sv.Name, _ = text(v[keyName])
	if p, _ := v["payload"].(map[string]any); p != nil {
		sv.Payload = &nativePayload{}
		sv.Payload.Type, _ = text(p[keyType])
		sv.Payload.Value, _ = text(p["value"])
	}
	return on, sv
}
