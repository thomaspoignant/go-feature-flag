package prove

import (
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
)

// This file finds what a condition can be, when it depends on no attribute: on another flag, on the time, on the
// settings of the project, or on a value that nobody can have.

// noVariation is in the results of spread when some users get nothing.
const noVariation = "\x00"

// spread lists what a split gives, for a vendor that shares the users between so few places that all of them can be
// tried: what a variation has can disappear when it is rounded, or be behind the ones before it. It is nil for the
// others.
func (rs *reasons) spread(key string, s *flagfile.Split) map[string]bool {
	if rs.run.en.File.Source.Vendor != vendorFlipt || rs.run.done == 0 {
		return nil
	}
	id := fmt.Sprintf("%s\x00%p", key, s)
	out, ok := rs.spreads[id]
	if !ok {
		out = map[string]map[string]bool{}
		for _, evaluator := range []string{fliptLocal, fliptServer} {
			if out[evaluator] = rs.spreadOf(key, s, evaluator); out[evaluator] == nil {
				out = nil
				break
			}
		}
		rs.spreads[id] = out
	}
	if out == nil {
		return nil
	}
	if rs.run.onlyLocal() {
		if !maps.Equal(out[fliptLocal], out[fliptServer]) {
			rs.suppose(locally)
		}
		return out[fliptLocal]
	}
	both := maps.Clone(out[fliptLocal])
	maps.Copy(both, out[fliptServer])
	return both
}

// The two evaluators of Flipt: the engine inside its SDKs, and its server.
const (
	fliptLocal  = "client"
	fliptServer = "server"
)

// onlyLocal tells if every user is compared with the engine of the SDKs.
func (run *run) onlyLocal() bool {
	for n := range min(run.done, len(run.opts.Users)+1) {
		if run.user(n)[fieldEngine] != fliptLocal {
			return false
		}
	}
	return true
}

func (rs *reasons) spreadOf(key string, s *flagfile.Split, evaluator string) map[string]bool {
	split, err := rs.run.en.Splitter(s, engine.Scope{Flag: key})
	if err != nil {
		return nil
	}
	const identifiers = 15_000 // fifteen for each of the thousand places
	out, user := map[string]bool{}, map[string]any{fieldEngine: evaluator}
	for i := range identifiers {
		user[fieldEntityID] = strconv.Itoa(i)
		e, err := rs.run.en.Start(key, user, time.Now())
		if err != nil {
			return nil
		}
		switch got, ok, err := split(e); {
		case err != nil:
			return nil
		case ok:
			out[got.Variation] = true
		default:
			out[noVariation] = true
		}
	}
	return out
}

func (rs *reasons) serves(key string, s *flagfile.Split, variation string) bool {
	if got := rs.spread(key, s); got != nil {
		return got[variation]
	}
	return servedBy(&flagfile.Rule{Split: s}, variation)
}

// full tells if a split gives a variation to every user.
func (rs *reasons) full(key string, s *flagfile.Split) bool {
	if got := rs.spread(key, s); got != nil {
		return !got[noVariation]
	}
	return takesAll(s)
}

// takesAll is full for the vendors that need no try.
func takesAll(s *flagfile.Split) bool {
	total := 0.0
	for _, b := range s.Buckets {
		total += weightOf(s, b)
	}
	switch s.Method {
	case "launchdarkly-rollout", "launchdarkly-experiment", methodVariant, methodFlagsmith, methodAutotune:
		return true
	case "statsig-percentage":
		return total*100 > 9999 // the last of its ten thousand places
	case methodConfigCat: // every user has an identifier, even an empty one. See withoutUser for no user at all.
		return total >= 100 && (s.Attribute == "" || s.Attribute == "Identifier")
	}
	return false
}

// weightOf is the weight that the vendor uses.
func weightOf(s *flagfile.Split, b flagfile.Bucket) float64 {
	if s.Method == methodConfigCat {
		return math.Trunc(b.Weight)
	}
	return b.Weight
}

// results are the answers that a condition can give to all the users together. It has none when it always fails, and
// the whole flag with it.
type results struct {
	yes, no bool
	// answers has the result for each answer of the flag that the condition reads.
	answers map[string]bool
}

func (r results) has(want bool) bool { return want && r.yes || !want && r.no }

// impossible names the condition that is never true, when there is one alone.
func (rs *reasons) brokenGate(key string) bool {
	if out, ok := rs.broke[key]; ok {
		return out
	}
	rs.reading = append(rs.reading, key)
	defer func() { rs.reading = rs.reading[:len(rs.reading)-1] }()
	out := rs.broken(key, 0)
	if len(rs.reading) == 1 && !rs.work.ended { // otherwise it can depend on the gates being looked at
		rs.broke[key] = out
	}
	return out
}

// broken tells if a flag of Statsig is an error for every user, because of an operator that the SDKs do not know.
func (rs *reasons) broken(key string, depth int) bool {
	const maxDepth = 10
	def := rs.run.en.File.Flags[key]
	if def == nil || def.Disable || depth > maxDepth || rs.run.en.File.Source.Vendor != vendorStatsig {
		return false
	}
	first := def.DefaultRule
	if len(def.Targeting) > 0 {
		first = &def.Targeting[0]
	}
	if first == nil {
		return false
	}
	p := rs.proof(key)
	never, always := p.condition(first.If, false), p.condition(first.If, true)
	if p.possible(never) {
		return false
	}
	return !p.possible(always) || rs.broken(first.Flag, depth+1)
}

// flagRead gives the flag whose answer decides alone of a condition, for the conditions that only depend on a flag.
func flagRead(c *flagfile.Condition) string {
	switch c.Op {
	case "flagEquals", "flagNotEquals", "prerequisite": // ConfigCat, GrowthBook
		return c.Attribute
	case "pass_gate", "fail_gate": // Statsig
		if len(c.Values) > 0 {
			if gate, ok := c.Values[0].(string); ok {
				return "gate:" + gate
			}
		}
	}
	return ""
}

func (rs *reasons) ofCondition(scope engine.Scope, c *flagfile.Condition) (results, bool) {
	flag := scope.Flag
	switch c.Op {
	case "always":
		return results{yes: true}, true
	case "never", "customStrategy":
		return results{no: true}, true
	case opRollout:
		return ofRollout(rs.run.en.File.Source.Vendor, c.Split)
	case "segment":
		if file := rs.run.en.File; file.Source.Vendor == vendorUnleash && slices.ContainsFunc(c.Values, func(v any) bool {
			id, _ := v.(string)
			return file.Segments[id] == nil
		}) {
			return results{}, true // the whole flag is off
		}
	case opInvalid:
		// GrowthBook goes on with the next rule. ConfigCat fails.
		return results{no: rs.run.en.File.Source.Vendor == vendorGrowthBook}, true
	case "inRange":
		if len(c.Values) == 0 {
			return results{no: true}, true
		}
	case "in_segment_list":
		if list := rs.run.en.File.Segments[oneText(c.Values)]; list != nil && emptyList(list) {
			return results{no: true}, true
		}
	}
	if rs.run.en.File.Source.Vendor == vendorConfigCat &&
		(strings.HasPrefix(c.Op, "unknown:") || c.Extra["noValue"] == true) {
		return results{}, true // the evaluation of the flag fails
	}
	parent := flagRead(c)
	switch {
	case parent != "" && len(rs.reading) < 10 && !slices.Contains(rs.reading, parent) && rs.brokenGate(parent):
		return results{}, true
	case parent != "":
	case rs.run.en.File.Source.Vendor == vendorStatsig:
		return rs.withoutAttribute(scope, c)
	default:
		return rs.constant(scope, c)
	}
	key := flag + "\x00" + fmt.Sprintf("%p", c)
	known, ok := rs.known[key]
	if !ok {
		match, err := rs.run.en.Matcher(c, engine.Scope{Flag: flag})
		if err != nil {
			return results{}, false
		}
		known.limits = rs.supposing(func() { known.results, known.ok = rs.ofFlag(flag, parent, match) })
		rs.known[key] = known
	}
	if !known.ok {
		rs.unsure++
	}
	rs.suppose(known.limits...)
	return known.results, known.ok
}

// constant gives the answer of a condition of Flagsmith on the environment, or on the settings of a feature: it is the
// same for all the users.
func (rs *reasons) constant(scope engine.Scope, c *flagfile.Condition) (results, bool) {
	names := parts(c.Attribute)
	if rs.run.en.File.Source.Vendor != vendorFlagsmith || len(names) < 2 || names[0] != "$" || rs.run.done == 0 {
		return results{}, false
	}
	switch root := strings.ToLower(names[1]); {
	case root == "environment", root == "features", root == "flags" && len(names) == 4 && names[3] == "name":
	default:
		return results{}, false
	}
	key := fmt.Sprintf("%s\x00%p", scope.Segment, c)
	if r, ok := rs.known[key]; ok {
		rs.suppose(r.limits...)
		return r.results, r.ok
	}
	rs.known[key] = knownResults{}
	set := *c
	set.Op, set.Values = "IS_SET", nil
	match, err1 := rs.run.en.Matcher(c, engine.Scope{Segment: scope.Segment})
	exists, err2 := rs.run.en.Matcher(&set, engine.Scope{Segment: scope.Segment})
	if err1 != nil || err2 != nil {
		return results{}, false
	}
	var out results
	// named tells that an attribute with the name of the path can change the answer.
	named := false
	for n := range min(rs.run.done, len(rs.run.opts.Users)+1) { // they can be for different SDKs
		user := maps.Clone(rs.run.user(n))
		delete(user, fieldTraits)
		e, err := rs.run.en.Start(scope.Flag, user, time.Now())
		if err != nil {
			return results{}, false
		}
		there, err1 := exists(e)
		ok, err2 := match(e)
		if err1 != nil || err2 != nil || !there && c.Op == opFlagsmithSplit { // it then uses the identity
			return results{}, false
		}
		out.yes, out.no = out.yes || ok, out.no || !ok
		named = named || !there || user[fieldEngine] != flagsmithGo
	}
	limit := inGo // it looks for an attribute only when the path has no value, the other ones look for it first
	if named {
		limit = fmt.Sprintf("%s %q", unlessNamed, c.Attribute)
	}
	rs.known[key] = knownResults{out, true, []string{limit}}
	rs.suppose(limit)
	return out, true
}

// withoutAttribute gives the answer of a condition of Statsig on the time, on the app, or on a gate that is not a name.
func (rs *reasons) withoutAttribute(scope engine.Scope, c *flagfile.Condition) (results, bool) {
	if f, ok := bucketFact(c); ok {
		return f.ofBuckets(), true
	}
	limit := ""
	switch {
	case c.Op == "pass_gate" || c.Op == "fail_gate":
	case c.Kind == "current_time":
		limit = atPresent
	case c.Kind == "target_app":
		limit = inThisApp
	case c.Op == "in_segment_list" || c.Op == "not_in_segment_list" || c.Op == opHashedID || c.Op == "gate_off":
		return results{}, len(c.Values) == 0 && strings.HasSuffix(c.Op, "in_segment_list")
	default:
		_, known := comparisons[vendorStatsig][c.Op]
		return results{}, !known && rs.unsupported(scope, c)
	}
	match, err := rs.run.en.Matcher(c, scope)
	if err != nil || rs.run.done == 0 {
		return results{}, false
	}
	e, err := rs.run.en.Start(scope.Flag, rs.run.user(0), time.Now())
	if err != nil {
		return results{}, false
	}
	if limit != "" {
		rs.suppose(limit)
	}
	ok, err := match(e)
	return results{yes: ok && err == nil, no: !ok && err == nil}, true
}

// unsupported tells if a condition of Statsig is one that the SDKs do not know: it is an error for every user.
func (rs *reasons) unsupported(scope engine.Scope, c *flagfile.Condition) bool {
	match, err := rs.run.en.Matcher(c, scope)
	if err != nil {
		return false
	}
	e, err := rs.run.en.Start(scope.Flag, nil, time.Now())
	if err != nil {
		return false
	}
	_, err = match(e)
	return err != nil
}

// ofRollout gives the answer of a rollout of Unleash, when it is the same for all the users.
func ofRollout(vendor string, s *flagfile.Split) (results, bool) {
	const all = 100
	if s == nil {
		return results{}, false
	}
	if len(s.Buckets) == 0 || s.Buckets[0].Weight <= 0 || s.Extra["noGroupId"] == true {
		return results{no: true}, true
	}
	if vendor != vendorUnleash { // the weights of LaunchDarkly go to 100000, and it needs the context
		return results{}, false
	}
	drawn := s.Method == "unleash-random" || slices.Contains([]string{"", stickinessDefault, "random"}, s.Attribute)
	return results{yes: true}, drawn && s.Buckets[0].Weight >= all // the others need the attribute
}

func oneText(values []any) string {
	if len(values) != 1 {
		return ""
	}
	s, _ := values[0].(string)
	return s
}

func emptyList(s *flagfile.Segment) bool {
	return !slices.ContainsFunc(s.Rules, func(r flagfile.SegmentRule) bool {
		return r.If == nil || r.If.Op != opHashedID || len(r.If.Values) > 0
	})
}

func (rs *reasons) ofRequirement(flag string, q *flagfile.Requirement) (results, bool) {
	r, ok := rs.ofFlag(flag, q.Flag, func(e *engine.Eval) (bool, error) { return e.Requirement(q) })
	if !ok {
		rs.unsure++
	}
	return r, ok
}

// ofFlag gives the results of a condition that only depends on the answer of another flag. It needs a user for each
// answer that this flag can give, among the ones who were compared.
func (rs *reasons) ofFlag(flag, parent string, match engine.Matcher) (results, bool) {
	out := results{answers: map[string]bool{}}
	const draws = 8 // some answers are drawn again at each evaluation
	try := func(user map[string]any, label string) bool {
		var first bool
		for i := range draws {
			if _, outcome := labels(rs.run.en.Evaluate(parent, user)); label != "" && outcome != label {
				return false
			}
			e, err := rs.run.en.Start(flag, user, time.Now())
			if err != nil {
				return false
			}
			ok, err := match(e)
			if err != nil {
				return label == "" // it fails for everybody
			}
			if i > 0 && ok != first {
				return false
			}
			first = ok
		}
		out.yes, out.no = out.yes || first, out.no || !first
		if label != "" {
			out.answers[label] = first
		}
		return true
	}
	def := rs.run.en.File.Flags[parent]
	if def == nil {
		return out, rs.run.done > 0 && try(rs.run.user(0), "")
	}
	answers, ok := rs.answers(parent, def)
	if !ok || len(answers) == 0 || !rs.evaluated(def, draws*len(answers)) {
		return out, false
	}
	for _, label := range answers {
		n, reached := rs.run.reached(parent, label)
		if !reached || !try(rs.run.user(n), label) {
			return out, false
		}
	}
	return out, true
}

// canFail tells if a flag of Unleash uses a segment that is missing. The flag is then off for some users, and this is
// not in the list of its answers.
func (rs *reasons) canFail(def *flagfile.Flag) bool {
	file := rs.run.en.File
	if file.Source.Vendor != vendorUnleash {
		return false
	}
	var missing func(c flagfile.Condition) bool
	missing = func(c flagfile.Condition) bool {
		return c.Op == "segment" && slices.ContainsFunc(c.Values, func(v any) bool {
			id, _ := v.(string)
			return file.Segments[id] == nil
		}) || slices.ContainsFunc(c.All, missing)
	}
	return slices.ContainsFunc(def.Targeting, func(r flagfile.Rule) bool { return r.If != nil && missing(*r.If) })
}

// variations lists what a rule can serve.
func (rs *reasons) variations(key string, i int, r *flagfile.Rule) []string {
	switch {
	case r.Split != nil:
		var served []string
		for _, t := range variationsOf(i, r) {
			if rs.serves(key, r.Split, t.variation) {
				served = append(served, t.variation)
			}
		}
		noWeight := !slices.ContainsFunc(r.Split.Buckets, func(b flagfile.Bucket) bool { return b.Weight > 0 })
		if r.Split.Method == methodVariant && noWeight {
			served = append(served, "enabled") // Unleash answers without a variant
		}
		return served
	case r.Variation != nil:
		return []string{*r.Variation}
	}
	return []string{""}
}

type flagAnswers struct {
	list   []string
	ok     bool
	limits []string
}

// answers lists the parts of a flag that can answer, with their variation. ok is false when the list is not sure.
func (rs *reasons) answers(key string, def *flagfile.Flag) (list []string, ok bool) {
	if rs.writing[key] {
		rs.unsure++
		return nil, false // flags that depend on each other
	}
	known, found := rs.parents[key]
	if !found {
		known.limits = rs.supposing(func() {
			known.list, known.ok = rs.listAnswers(key, def)
			known.ok = known.ok && !rs.canFail(def)
		})
		if len(rs.reading) == 0 && !rs.work.over() {
			rs.parents[key] = known
		}
	}
	rs.suppose(known.limits...)
	return known.list, known.ok
}

func (rs *reasons) listAnswers(key string, def *flagfile.Flag) (list []string, ok bool) {
	name := func(reason, variation string) string { return reason + " → " + variation }
	off := ""
	if def.OffVariation != nil {
		off = *def.OffVariation
	}
	if def.Disable {
		return []string{name(engine.ReasonOff, off)}, true
	}
	if len(def.Requires) > 0 {
		if label := name(engine.ReasonRequirement, off); rs.run.isReached(key, label) {
			list = append(list, label)
		} else {
			return nil, false
		}
	}
	add := func(i int, r *flagfile.Rule) bool {
		more, ok := rs.ruleAnswers(key, def, i, r, off)
		list = append(list, more...)
		return ok
	}
	for i := range def.Targeting {
		if !add(i, &def.Targeting[i]) {
			return nil, false
		}
	}
	if def.DefaultRule != nil && !add(defaultRule, def.DefaultRule) {
		return nil, false
	}
	return list, true
}

// ruleAnswers lists the answers of one rule.
func (rs *reasons) ruleAnswers(
	key string, def *flagfile.Flag, i int, r *flagfile.Rule, off string,
) (list []string, ok bool) {
	if r.Flag != "" {
		return nil, false
	}
	name := func(variation string) string { return target{rule: i}.label() + " → " + variation }
	for _, variation := range rs.variations(key, i, r) {
		if _, exists := def.Variations[variation]; !exists && variation != "" {
			continue // an error, not an answer
		}
		if rs.run.isReached(key, name(variation)) {
			list = append(list, name(variation))
		} else if _, certain := rs.why(key, target{rule: i, variation: variation}); !certain {
			return nil, false
		}
	}
	if r.Split == nil || r.OnMiss != flagfile.OnMissOff && i != defaultRule || rs.full(key, r.Split) {
		return list, true
	}
	// The users that the split leaves out get the off variation.
	out := target{rule: i, out: true}
	if rs.run.isReached(key, out.label()) {
		return append(list, name(off)), true
	}
	_, certain := rs.why(key, out)
	return list, certain
}

type knownResults struct {
	results results
	ok      bool
	limits  []string
}
