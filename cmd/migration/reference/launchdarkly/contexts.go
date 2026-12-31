//nolint:goconst // names of the documents of the vendor, written here without the code that they check
package launchdarkly

import (
	"encoding/json"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"time"
)

type clause struct {
	ContextKind string `json:"contextKind"`
	Attribute   string `json:"attribute"`
	Op          string `json:"op"`
	Values      []any  `json:"values"`
	Negate      bool   `json:"negate"`
}

type target struct {
	ContextKind string   `json:"contextKind"`
	Values      []string `json:"values"`
}

type ruleShape struct {
	Clauses []clause `json:"clauses"`
	Rollout *struct {
		ContextKind string `json:"contextKind"`
		BucketBy    string `json:"bucketBy"`
	} `json:"rollout"`
	BucketBy           string `json:"bucketBy"`
	RolloutContextKind string `json:"rolloutContextKind"`
}

type shape struct {
	Flags map[string]struct {
		Targets        []target    `json:"targets"`
		ContextTargets []target    `json:"contextTargets"`
		Rules          []ruleShape `json:"rules"`
		Fallthrough    ruleShape   `json:"fallthrough"`
	} `json:"flags"`
	Segments map[string]struct {
		Included         []string    `json:"included"`
		Excluded         []string    `json:"excluded"`
		IncludedContexts []target    `json:"includedContexts"`
		ExcludedContexts []target    `json:"excludedContexts"`
		Rules            []ruleShape `json:"rules"`
	} `json:"segments"`
}

// aims is what a random user can be aimed at.
type aims struct {
	rules    []ruleShape
	targets  []target
	segments map[string][]ruleShape
	members  map[string][]target
	kinds    []string
	bucketBy []clause
}

const maxDepth = 5

// Contexts implements prove.Reference. Most users are built to match one rule chosen at random, with values on both
// sides of its limits; the rest of their attributes comes from other rules.
func (Reference) Contexts(raw []byte) (func(r *rand.Rand) map[string]any, error) {
	var s shape
	if err := json.Unmarshal(raw, &s); err != nil {
		return nil, err
	}
	a := &aims{segments: map[string][]ruleShape{}, members: map[string][]target{}}
	kinds := map[string]bool{"user": true}
	addRule := func(r ruleShape) {
		a.rules = append(a.rules, r)
		for _, c := range r.Clauses {
			kinds[kindOf(c.ContextKind)] = true
		}
		by, kind := r.BucketBy, r.RolloutContextKind
		if r.Rollout != nil {
			by, kind = r.Rollout.BucketBy, r.Rollout.ContextKind
		}
		kinds[kindOf(kind)] = true
		if by != "" {
			a.bucketBy = append(a.bucketBy, clause{ContextKind: kind, Attribute: by})
		}
	}
	addTargets := func(list []target) {
		for _, t := range list {
			kinds[kindOf(t.ContextKind)] = true
			if len(t.Values) > 0 {
				a.targets = append(a.targets, t)
			}
		}
	}
	for _, k := range slices.Sorted(maps.Keys(s.Flags)) {
		f := s.Flags[k]
		addTargets(f.Targets)
		addTargets(f.ContextTargets)
		for _, r := range f.Rules {
			addRule(r)
		}
		addRule(f.Fallthrough)
	}
	for _, k := range slices.Sorted(maps.Keys(s.Segments)) {
		sg := s.Segments[k]
		members := slices.Concat([]target{{Values: sg.Included}, {Values: sg.Excluded}},
			sg.IncludedContexts, sg.ExcludedContexts)
		addTargets(members)
		a.members[k], a.segments[k] = members, sg.Rules
		for _, r := range sg.Rules {
			addRule(r)
		}
	}
	a.kinds = slices.Sorted(maps.Keys(kinds))
	return a.user, nil
}

func kindOf(k string) string {
	if k == "" {
		return "user"
	}
	return k
}

type draft map[string]map[string]any

func (a *aims) user(r *rand.Rand) map[string]any {
	d := draft{}
	for range r.IntN(3) {
		a.aim(r, d, a.rules[r.IntN(len(a.rules))], 0)
	}
	if len(a.bucketBy) > 0 && r.IntN(2) == 0 {
		b := a.bucketBy[r.IntN(len(a.bucketBy))]
		set(d.attrs(b.ContextKind), b, []any{"b" + strconv.Itoa(r.IntN(1e6)), float64(r.IntN(1000)), 1.5, true}[r.IntN(4)])
	}
	if len(a.targets) > 0 && r.IntN(5) == 0 {
		t := a.targets[r.IntN(len(a.targets))]
		d.attrs(t.ContextKind)["key"] = t.Values[r.IntN(len(t.Values))]
	}
	// The rule aimed at last wins, so that its conditions are not overwritten.
	a.aim(r, d, a.rules[r.IntN(len(a.rules))], 0)
	if len(d) == 0 || r.IntN(4) == 0 {
		d.attrs(a.kinds[r.IntN(len(a.kinds))])
	}
	if r.IntN(10) > 0 {
		d.attrs("user")
	}
	for _, kind := range slices.Sorted(maps.Keys(d)) { // the order of a map changes, and a seed must give the same users
		if key, ok := d[kind]["key"].(string); !ok || key == "" {
			d[kind]["key"] = fmt.Sprintf("%s-%08x", kind, r.Uint32())
		}
	}
	out := d.context(r)
	if r.IntN(60) == 0 {
		oddContext(r, out)
	}
	return out
}

// oddContext adds what does not change an answer but can make the SDK refuse the whole context.
func oddContext(r *rand.Rand, c map[string]any) {
	switch kind := c["kind"]; {
	case kind == nil:
		c["secondary"] = []any{"text", 3.0, nil}[r.IntN(3)]
		c["privateAttributeNames"] = []any{nil, []any{"email"}, []any{3.0}, "email"}[r.IntN(4)]
	case kind == "multi" && r.IntN(2) == 0:
		c[""] = map[string]any{"key": "u"}
		if u, ok := c["user"]; ok && r.IntN(2) == 0 {
			c[""] = u
			delete(c, "user")
		}
	case kind == "multi":
		c["extra"] = map[string]any{"key": "u", "kind": []any{"device", "", "multi", 3.0}[r.IntN(4)]}
	default:
		c["_meta"] = []any{
			"text", nil, map[string]any{}, map[string]any{"privateAttributes": "email"},
			map[string]any{"privateAttributes": []any{3.0}}, map[string]any{"privateAttributes": []any{"email", "/a/b"}},
		}[r.IntN(6)]
	}
}

func (d draft) attrs(kind string) map[string]any {
	kind = kindOf(kind)
	if d[kind] == nil {
		d[kind] = map[string]any{}
	}
	return d[kind]
}

func (d draft) context(r *rand.Rand) map[string]any {
	if len(d) == 1 {
		for kind, attrs := range d {
			if kind == "user" && r.IntN(4) == 0 {
				return oldUser(attrs)
			}
			attrs["kind"] = kind
			return attrs
		}
	}
	return d.multi()
}

func (d draft) multi() map[string]any {
	out := map[string]any{"kind": "multi"}
	for kind, attrs := range d {
		out[kind] = attrs
	}
	return out
}

// oldUser writes the format used before contexts existed.
func oldUser(attrs map[string]any) map[string]any {
	out, custom := map[string]any{}, map[string]any{}
	for k, v := range attrs {
		_, isString := v.(string)
		switch k {
		case "key", "anonymous":
			out[k] = v
		case "name", "email", "country", "ip", "firstName", "lastName", "avatar":
			if isString {
				out[k] = v
			} else {
				custom[k] = v
			}
		default:
			custom[k] = v
		}
	}
	out["custom"] = custom
	return out
}

func (a *aims) aim(r *rand.Rand, d draft, rule ruleShape, depth int) {
	for _, c := range rule.Clauses {
		if len(c.Values) == 0 {
			continue
		}
		v := c.Values[r.IntN(len(c.Values))]
		if c.Op == "segmentMatch" {
			if s, ok := v.(string); ok && depth < maxDepth {
				a.aimSegment(r, d, s, depth+1)
			}
			continue
		}
		if c.Attribute == "kind" {
			if s, ok := v.(string); ok && !c.Negate && slices.Contains(a.kinds, s) {
				d.attrs(s)
			}
			continue
		}
		value := near(r, c.Op, v)
		if c.Negate && r.IntN(4) > 0 {
			value = other(r, value)
		}
		if r.IntN(8) == 0 {
			value = []any{other(r, value), value}
		}
		set(d.attrs(c.ContextKind), c, value)
	}
	if ro := rule.Rollout; ro != nil && r.IntN(4) > 0 {
		// Spread the users in the buckets, unless a condition already needs this attribute.
		by := clause{ContextKind: ro.ContextKind, Attribute: ro.BucketBy}
		attrs := d.attrs(ro.ContextKind)
		used := slices.ContainsFunc(rule.Clauses, func(c clause) bool { return c.Attribute == by.Attribute })
		if by.Attribute != "" && by.Attribute != "key" && !used {
			set(attrs, by, "b"+strconv.Itoa(r.IntN(1e6)))
		}
	}
}

func (a *aims) aimSegment(r *rand.Rand, d draft, key string, depth int) {
	members, rules := a.members[key], a.segments[key]
	if len(rules) > 0 && r.IntN(3) > 0 {
		a.aim(r, d, rules[r.IntN(len(rules))], depth)
		return
	}
	if len(members) > 0 {
		if m := members[r.IntN(len(members))]; len(m.Values) > 0 {
			d.attrs(m.ContextKind)["key"] = m.Values[r.IntN(len(m.Values))]
		}
	}
}

func set(attrs map[string]any, c clause, v any) {
	path := []string{c.Attribute} // a plain name without a kind, a path otherwise
	if c.ContextKind != "" && strings.HasPrefix(c.Attribute, "/") {
		path = strings.Split(c.Attribute[1:], "/")
		for i, p := range path {
			path[i] = strings.ReplaceAll(strings.ReplaceAll(p, "~1", "/"), "~0", "~")
		}
	}
	for i, p := range path {
		if i == len(path)-1 {
			switch _, isString := v.(string); {
			case p == "" || p == "kind" || p == "_meta":
			case (p == "key" || p == "name") && !isString:
			case p == "anonymous":
				if b, ok := v.(bool); ok {
					attrs[p] = b
				}
			default:
				attrs[p] = v
			}
			return
		}
		next, ok := attrs[p].(map[string]any)
		if !ok {
			if p == "" || p == "key" || p == "name" || p == "anonymous" || p == "kind" || p == "_meta" {
				return
			}
			next = map[string]any{}
			attrs[p] = next
		}
		attrs = next
	}
}

// near returns a value that matches the operator most of the time, and sits just next to the limit otherwise.
func near(r *rand.Rand, op string, v any) any {
	if r.IntN(12) == 0 {
		return other(r, v)
	}
	switch t := v.(type) {
	case string:
		switch op {
		case "startsWith":
			return t + strconv.Itoa(r.IntN(9))
		case "endsWith":
			return strconv.Itoa(r.IntN(9)) + t
		case "contains":
			return "a" + t + "z"
		case "matches":
			return sample(r, t)
		case "before", "after":
			return nearDate(r, t)
		case "semVerEqual", "semVerLessThan", "semVerGreaterThan":
			return nearVersion(r, t)
		}
		return t
	case float64:
		if op == "before" || op == "after" {
			return t + float64(r.IntN(3)-1)*1000
		}
		if op != "in" {
			return t + float64(r.IntN(5)-2)/2
		}
	}
	return v
}

// sample tries to match the simple patterns used by RandomEnvironment and by most real flags.
func sample(r *rand.Rand, pattern string) string {
	p := strings.NewReplacer("^", "", "$", "", `\.`, ".", ".*", "xyz", ".+", "xyz", `\d+`, strconv.Itoa(r.IntN(100)),
		"[a-z]+", "abc", "(?i)", "").Replace(pattern)
	if i := strings.IndexAny(p, "(|"); i >= 0 {
		options := strings.Split(strings.Trim(p, "()"), "|")
		return options[r.IntN(len(options))]
	}
	return p
}

func nearDate(r *rand.Rand, s string) any {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return s
	}
	t = t.Add(time.Duration(r.IntN(3)-1) * time.Millisecond)
	if r.IntN(2) == 0 {
		return float64(t.UnixMilli())
	}
	return t.In(time.FixedZone("", (r.IntN(9)-4)*3600)).Format(time.RFC3339Nano)
}

func nearVersion(r *rand.Rand, s string) string {
	switch r.IntN(8) {
	case 0:
		return s + "-beta.1"
	case 5:
		return "1.0.0-" + []string{"1", "alpha", "alpha.1", "alpha.beta", "rc.9", "rc.10", "rc.010"}[r.IntN(7)]
	case 1:
		return s + "+build.5"
	case 2:
		return "99.0.0"
	case 3:
		return "0.0.1"
	case 4:
		return s + ".1"
	}
	return s
}

func other(r *rand.Rand, v any) any {
	list := []any{"", "other", "OTHER", 0.0, -1.0, 1e15, 0.1, true, false, "2020-01-01T00:00:00Z", "1.0.0", "1",
		[]any{}, map[string]any{"a": 1.0}, []any{"other", 3.0, nil, []any{"x"}}, nil}
	if s, ok := v.(string); ok {
		list = append(list, strings.ToUpper(s), s+" ", []any{s})
	}
	return list[r.IntN(len(list))]
}

// Mix implements prove.Mixer: a context with one kind, or an old user, becomes a part of one with several kinds.
func (Reference) Mix(a, b map[string]any) map[string]any {
	out := kindsOf(a)
	for kind, attrs := range kindsOf(b) {
		both := maps.Clone(attrs)
		for name, v := range out[kind] {
			if _, ok := both[name]; !ok {
				both[name] = v
			}
		}
		out[kind] = both
	}
	return out.multi()
}

// kindsOf reads the attributes of each kind of a context. What the SDK would refuse is left out.
func kindsOf(c map[string]any) draft {
	without := func(attrs map[string]any, names ...string) map[string]any {
		out := maps.Clone(attrs)
		for _, name := range names {
			delete(out, name)
		}
		return out
	}
	switch kind, isText := c["kind"].(string); {
	case kind == "multi":
		d := draft{}
		for name, v := range c {
			if attrs, ok := v.(map[string]any); ok {
				d[name] = maps.Clone(attrs)
			}
		}
		return d
	case isText:
		return draft{kindOf(kind): without(c, "kind")}
	}
	attrs := without(c, "kind", "custom")
	custom, _ := c["custom"].(map[string]any)
	for name, v := range custom {
		if _, ok := attrs[name]; !ok {
			attrs[name] = v
		}
	}
	return draft{"user": attrs}
}
