//nolint:goconst // names of the documents of the vendor, written here without the code that they check
package unleash

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/big"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Masterminds/semver/v3"
	sdk "github.com/Unleash/unleash-go-sdk/v5"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/prove"
)

// Some answers cannot be compared with the Go SDK: random draws, and the few cases where it is alone against the other
// SDKs of Unleash (see the documentation of package vendors/unleash).
//
// To skip only the users who are really concerned, two more flags are given to the SDK for each strategy, and the SDK
// itself says how far a user goes. The first has the strategy alone. The second has it without what cannot be
// compared: a user for whom it is off does not match the strategy, whatever the rest would answer.

func exactProbe(flag string, i int) string   { return fmt.Sprintf("%s\x00%d", flag, i) }
func relaxedProbe(flag string, i int) string { return fmt.Sprintf("%s\x00%d relaxed", flag, i) }

type problem struct {
	why string
	// sdk is true when the SDK always gives the same answer, so that its answers can still be compared.
	sdk bool
}

const (
	randomDraw = prove.Drawn
	emptyEntry = "an empty entry of a list matches the users without value in the Go SDK only"
	mappedIP   = "an IPv4 address written as an IPv6 one is in the IPv4 ranges in the Go SDK only"
	unusual    = "a number or a date written in an unusual way is not read by the Go SDK as by the others"
	noAppName  = "the flag uses appName, which this user does not have, but the SDK cannot start without one"
)

// probes writes the additional flags.
func (d *document) probes() ([]json.RawMessage, error) {
	var out []json.RawMessage
	add := func(name string, s strategy) error {
		s.Variants = nil
		data, err := json.Marshal(flag{Name: name, Enabled: true, Strategies: []strategy{s}})
		out = append(out, data)
		return err
	}
	for _, name := range d.names {
		for i, s := range d.flags[name].Strategies {
			if d.isSafe(&s) {
				continue
			}
			if err := add(exactProbe(name, i), s); err != nil {
				return nil, err
			}
			if err := add(relaxedProbe(name, i), d.relax(s)); err != nil {
				return nil, err
			}
		}
	}
	return out, nil
}

// isSafe is only there to add no flag for the simplest strategy.
func (d *document) isSafe(s *strategy) bool {
	return s.Name == "default" && len(s.Constraints)+len(s.Segments) == 0 && d.checkProblem(s, fields{}).why == ""
}

func (d *document) constraints(s *strategy) []constraint {
	list := slices.Clone(s.Constraints)
	for _, id := range s.Segments {
		list = append(list, d.segments[id]...)
	}
	return list
}

func (d *document) relax(s strategy) strategy {
	for _, id := range s.Segments {
		if _, ok := d.segments[id]; !ok {
			return strategy{Name: "never"}
		}
	}
	s.Constraints = slices.DeleteFunc(d.constraints(&s), func(c constraint) bool { return c.mayDisagree() })
	s.Segments = nil
	nobody := fields{}
	if s.Name == "remoteAddress" || d.checkProblem(&s, nobody).why != "" {
		s.Name, s.Parameters = "default", nil
	}
	return s
}

func (ev *evaluator) probe(name string, user map[string]any) bool {
	return ev.client.IsEnabled(name, sdk.WithContext(toContext(user)))
}

// Skip implements prove.Skipper.
func (ev *evaluator) Skip(name string, user map[string]any) (string, bool) {
	f := ev.doc.flags[name]
	if f == nil || !f.Enabled {
		return "", false
	}
	u := fieldsOf(user)
	var found problem
	for _, d := range f.Dependencies {
		parent := ev.doc.flags[d.Feature]
		if parent == nil || !parent.Enabled || len(parent.Dependencies) > 0 {
			continue
		}
		checkVariants := len(d.Variants) > 0 && (d.Enabled == nil || *d.Enabled)
		p, own := ev.follow(parent, user, u, checkVariants)
		found = worst(found, p)
		if checkVariants && own && len(parent.Variants) > 0 {
			found = worst(found, problem{"the Go SDK does not check the variants set on the parent flag itself", true})
		}
	}
	p, _ := ev.follow(f, user, u, true)
	found = worst(found, p)
	return found.why, found.sdk
}

// worst keeps the problem that prevents the most comparisons.
func worst(a, b problem) problem {
	if a.why == "" || a.sdk && b.why != "" && !b.sdk {
		return b
	}
	return a
}

// follow goes through the strategies until the one that turns the flag on for sure. own is true when the variants of
// the flag itself may be used.
func (ev *evaluator) follow(f *flag, user map[string]any, u fields, variants bool) (found problem, own bool) {
	on := len(f.Strategies) == 0
	own = on
	for i := 0; i < len(f.Strategies) && !on; i++ {
		s := &f.Strategies[i]
		p := ev.doc.problem(s, u)
		if p.why == "" {
			on = ev.doc.isSafe(s) || ev.probe(exactProbe(f.Name, i), user)
			if !on {
				continue
			}
		} else if !ev.probe(relaxedProbe(f.Name, i), user) {
			continue
		}
		found = worst(found, p)
		if len(s.Variants) == 0 {
			own = true
		} else if variants {
			found = worst(found, variantProblem(s.Variants, u))
		}
	}
	if own && variants && len(f.Variants) > 0 {
		found = worst(found, variantProblem(f.Variants, u))
	}
	return found, own
}

func variantProblem(variants []variant, u fields) problem {
	if randomVariant(variants, u) {
		return problem{why: randomDraw}
	}
	if lacksAppName(variants[0].Stickiness, u) {
		return problem{noAppName, true}
	}
	for _, v := range variants {
		for _, o := range v.Overrides {
			if lacksAppName(o.ContextName, u) {
				return problem{noAppName, true}
			}
			if _, has := u[o.ContextName]; !has && slices.Contains(o.Values, "") {
				return problem{emptyEntry, true}
			}
		}
	}
	return problem{}
}

func lacksAppName(field string, u fields) bool { return field == "appName" && u["appName"] == "" }

// partial tells if a rollout depends on the user: under 1 and from 100 it does not.
func partial(v any) bool {
	s, ok := toText(v)
	if !ok {
		return false
	}
	f, err := strconv.ParseFloat(s, 64)
	return err == nil && f >= 1 && f < 100
}

func isDefault(stickiness string) bool { return stickiness == "" || stickiness == "default" }

// problem finds what cannot be compared in a strategy, except its variants.
func (d *document) problem(s *strategy, u fields) problem {
	if p := d.checkProblem(s, u); p.why != "" {
		return p
	}
	constraints := d.constraints(s)
	for i := range constraints {
		if lacksAppName(constraints[i].ContextName, u) {
			return problem{noAppName, true}
		}
		if why := constraints[i].disagreement(u); why != "" {
			return problem{why, true}
		}
	}
	return problem{}
}

// checkProblem looks at what the strategy itself checks.
func (d *document) checkProblem(s *strategy, u fields) problem {
	groupID, hasGroup := s.Parameters["groupId"]
	_, groupIsText := groupID.(string)
	if hasGroup && !groupIsText && (groupID != nil || s.Name == "flexibleRollout") {
		return problem{why: "the Go SDK does not support a groupId that is not a text"}
	}
	list := func(name string) []string {
		v, _ := s.Parameters[name].(string)
		if v == "" {
			return nil
		}
		return strings.Split(v, ",")
	}
	stickiness, hasStickiness := s.Parameters["stickiness"].(string)
	switch s.Name {
	case "gradualRolloutRandom":
		if partial(s.Parameters["percentage"]) {
			return problem{why: randomDraw}
		}
	case "userWithId":
		_, hasUser := u["userId"]
		blank := func(v string) bool { return strings.TrimSpace(v) == "" }
		if !hasUser && slices.ContainsFunc(list("userIds"), blank) {
			return problem{emptyEntry, true}
		}
	case "remoteAddress":
		if a := u["remoteAddress"]; strings.TrimSpace(a) != a {
			return problem{"only the Go SDK removes the spaces around the address of the user", true}
		}
		if isMapped(u["remoteAddress"], list("IPs")) {
			return problem{mappedIP, true}
		}
	case "applicationHostname":
		if slices.ContainsFunc(list("hostNames"), func(v string) bool { return strings.TrimSpace(v) != v }) {
			return problem{"only the Go SDK keeps the spaces around the names of the hosts", true}
		}
	case "flexibleRollout":
		if !hasStickiness {
			return problem{why: "the Go SDK panics on a rollout without stickiness"}
		}
		sticky := !isDefault(stickiness) || u["userId"] != "" || u["sessionId"] != ""
		if partial(s.Parameters["rollout"]) && (stickiness == "random" || !sticky) {
			return problem{why: randomDraw}
		}
		if lacksAppName(stickiness, u) {
			return problem{noAppName, true}
		}
	}
	if len(s.Variants) == 0 {
		return problem{}
	}
	if !groupIsText {
		return problem{"the Go SDK turns the flag off when a strategy has variants and no groupId", true}
	}
	if s.Variants[0].Stickiness == "" && !isDefault(stickiness) {
		return problem{"the Go SDK does not use the stickiness of the strategy for its variants", true}
	}
	return problem{}
}

var (
	// looseDate is a date that the others can read, and strictDate the ones that they do not refuse.
	looseDate  = regexp.MustCompile(`^\s*[+-]?\d+\s*-.*:.*:`)
	strictDate = regexp.MustCompile(`:\d\d(\.\d+)?(Z|[+-]([01]\d|2[0-3]):[0-5]\d)$`)
)

// address reads the address of a user, or the one of a range.
func address(v string) (ip netip.Addr, isRange bool) {
	v, _, isRange = strings.Cut(strings.TrimSpace(v), "/")
	ip, err := netip.ParseAddr(v)
	if err != nil {
		return netip.Addr{}, isRange
	}
	return ip, isRange
}

// isMapped tells if the user or a range has an IPv4 address written as an IPv6 one, but not both.
func isMapped(user string, ranges []string) bool {
	ip, _ := address(user)
	return ip.IsValid() && slices.ContainsFunc(ranges, func(v string) bool {
		n, isRange := address(v)
		return n.IsValid() && (n.Is4In6() != ip.Is4In6() || isRange && n.Is4In6())
	})
}

// mayDisagree tells if disagreement can find something, for any user.
func (c *constraint) mayDisagree() bool {
	switch c.Operator {
	case "REGEX", "IN_CIDR", "SEMVER_GTE", "SEMVER_LTE":
		return true
	case "IN", "NOT_IN", "STR_CONTAINS", "STR_STARTS_WITH", "STR_ENDS_WITH":
		return c.ContextName == "appName" || c.CaseInsensitive || slices.Contains(c.Values, "")
	}
	return true
}

// sameAsFloat64 tells if the precision of the Go SDK and the one of the others give the same comparison.
func (c *constraint) sameAsFloat64(got *big.Float, value string) bool {
	want, _, err := big.ParseFloat(c.Value, 10, 0, big.ToNearestEven)
	if err != nil {
		return true // the constraint is false in the Go SDK, for every user
	}
	g, _ := strconv.ParseFloat(value, 64) // it is an infinity when the number is too big
	w, _ := strconv.ParseFloat(c.Value, 64)
	isBinary := strings.ContainsAny(value+c.Value, "pP") // 1p5 is 1 * 2^5, only for Go
	return !isBinary && !math.IsInf(w, 0) && cmp.Compare(g, w) == got.Cmp(want)
}

func (c *constraint) disagreement(u fields) string {
	value, has := u[c.ContextName]
	kind, _, _ := strings.Cut(c.Operator, "_")
	valid := true
	switch {
	case c.Operator == "REGEX", c.Operator == "IN_CIDR", c.Operator == "SEMVER_GTE", c.Operator == "SEMVER_LTE":
		return "the Go SDK does not know the operator " + c.Operator
	case c.Operator == "IN", c.Operator == "NOT_IN", kind == "STR":
		if !has && slices.Contains(c.Values, "") {
			return emptyEntry
		}
		if kind == "STR" && c.CaseInsensitive && strings.ContainsAny(value+strings.Join(c.Values, ""), "İΣ") {
			return "the Go SDK does not write İ and Σ in lower case as the others"
		}
	case kind == "NUM":
		got, _, err := big.ParseFloat(value, 10, 0, big.ToNearestEven)
		valid = err == nil
		_, err = strconv.ParseFloat(value, 64)
		tooBig := !valid && errors.Is(err, strconv.ErrRange) // 1e9999999999 is an infinity, and no number for the Go SDK
		if value == "Infinity" || value == "+Infinity" || value == "-Infinity" || tooBig ||
			valid && !c.sameAsFloat64(got, value) {
			return unusual
		}
	case kind == "SEMVER":
		_, err := semver.StrictNewVersion(value)
		valid = err == nil
	case kind == "DATE" && value == "":
		if c.ContextName != "currentTime" {
			return "a date constraint on a missing field uses the current time in the Go SDK only"
		}
	case kind == "DATE":
		_, err := time.Parse(time.RFC3339, value)
		valid = err == nil
		if !valid && looseDate.MatchString(value) || valid && strictDate.FindString(value) == "" {
			return unusual
		}
	}
	if c.Inverted && !valid {
		return "an inverted " + kind + " constraint is false for a user without a valid value in the Go SDK only"
	}
	return ""
}

// fields are the fields present in the context of a user.
type fields map[string]string

func fieldsOf(user map[string]any) fields {
	u := fields{}
	if props, ok := user["properties"].(map[string]any); ok {
		for k, v := range props {
			if s, ok := toText(v); ok {
				u[k] = s
			}
		}
	}
	for k, v := range user {
		if s, ok := toText(v); ok {
			u[k] = s
		}
	}
	return u
}

func randomVariant(variants []variant, u fields) bool {
	weighted := 0
	for _, v := range variants {
		if v.Weight != 0 {
			weighted++
		}
	}
	if weighted < 2 {
		return false
	}
	if s := variants[0].Stickiness; !isDefault(s) {
		return u[s] == ""
	}
	return u["userId"] == "" && u["sessionId"] == "" && u["remoteAddress"] == ""
}
