package prove

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
)

// Unreached is a part of a flag that no user reached, or only users whose answers could not be compared.
type Unreached struct {
	Part string `json:"part"`
	// Why starts with NotFound or NotCompared when it is not certain.
	Why string `json:"why"`
	// Certain tells that no user can reach it. Otherwise no user was found, but one may exist.
	Certain bool `json:"certain"`
}

// everyRule is the part of a flag that is off.
const everyRule = "every rule"

// explain says why the parts that no user reached were not.
func (run *run) explain(r *Report) {
	reasons := run.reasons
	reasons.forget()
	for _, key := range run.flags {
		def, fr := run.en.File.Flags[key], r.Flags[key]
		if def == nil {
			continue
		}
		if def.Disable {
			fr.Unreached = []Unreached{{Part: everyRule, Why: "the flag is switched off", Certain: true}}
			continue
		}
		add := func(t target, why string, certain bool) {
			fr.Unreached = append(fr.Unreached, Unreached{Part: t.label(), Why: why, Certain: certain})
		}
		check := func(i int, rule *flagfile.Rule) {
			if rule == nil {
				return
			}
			if t := (target{rule: i}); len(run.notReached(key, []target{t})) > 0 {
				fr.NeverServed = append(fr.NeverServed, t.label())
				why, certain := reasons.of(key, t)
				add(t, why, certain)
				return // its variations have the same reason
			}
			for _, t := range run.notReached(key, variationsOf(i, rule)) {
				if servedBy(rule, t.variation) {
					fr.NeverServed = append(fr.NeverServed, t.label())
				}
				why, certain := reasons.of(key, t)
				add(t, why, certain)
			}
		}
		for i := range def.Targeting {
			check(i, &def.Targeting[i])
		}
		check(defaultRule, def.DefaultRule)
	}
}

// reasons finds the reasons for every flag. A reason can depend on the ones of another flag.
type reasons struct {
	run *run
	// never is why each rule cannot be reached, empty when a user may exist.
	never map[string]reason
	known map[string]knownResults
	// spreads are the results of spread.
	spreads map[string]map[string]map[string]bool
	reading []string          // the gates being looked at, by brokenGate
	limits  []string          // what the reason being written supposes about the users
	certain map[string]string // what is sure, by flag and part
}

func newReasons(run *run) *reasons {
	return &reasons{
		run: run, never: map[string]reason{}, known: map[string]knownResults{},
		spreads: map[string]map[string]map[string]bool{}, certain: map[string]string{},
	}
}

// forget leaves out what was not sure: the last users can have shown more.
func (rs *reasons) forget() {
	maps.DeleteFunc(rs.never, func(_ string, r reason) bool { return r.why == "" })
	maps.DeleteFunc(rs.known, func(_ string, r knownResults) bool { return !r.ok })
}

// of is why, and remembers what is sure.
func (rs *reasons) of(key string, t target) (why string, certain bool) {
	id := key + "\x00" + t.label()
	if why, ok := rs.certain[id]; ok {
		return why, true
	}
	if rs.run.isReached(key, t.label()) {
		return NotCompared, false
	}
	if why, certain = rs.why(key, t); certain {
		rs.certain[id] = why
	}
	return why, certain
}

type reason struct {
	why    string
	limits []string
}

func (rs *reasons) why(key string, t target) (why string, certain bool) {
	before := rs.limits
	rs.limits = nil
	why, certain = rs.search(key, t)
	for _, limit := range rs.limits {
		if certain && !strings.Contains(why, limit) {
			why += limit
		}
	}
	if certain && slices.ContainsFunc(rs.limits, func(l string) bool { return strings.HasPrefix(l, unlessNamed) }) {
		why, certain = NotFound+": "+why, false // such a user may exist
	}
	limits := rs.limits
	rs.limits = before
	rs.suppose(limits...)
	return why, certain
}

// The reasons that are not certain.
const (
	NotFound    = "no user found"
	NotCompared = "users reached it, but their answers could not be compared"
)

// controlled tells if a variation is the control of an experiment of Flagsmith for users without identity, whatever its
// weight is.
func (rs *reasons) controlled(r *flagfile.Rule, variation string) bool {
	if r.Split.Method != methodFlagsmith || r.Split.Buckets[len(r.Split.Buckets)-1].Variation != variation || r.If == nil {
		return false
	}
	return slices.ContainsFunc(r.If.Values, func(v any) bool {
		id, _ := v.(string)
		segment := rs.run.en.File.Segments[id]
		if segment == nil {
			return false
		}
		free, _ := withoutIdentity(segment)
		return free
	})
}

func hasWeight(s *flagfile.Split, variation string) bool {
	return slices.ContainsFunc(s.Buckets, func(b flagfile.Bucket) bool { return b.Variation == variation && b.Weight > 0 })
}

func (rs *reasons) suppose(limits ...string) {
	for _, limit := range limits {
		if !slices.Contains(rs.limits, limit) {
			rs.limits = append(rs.limits, limit)
		}
	}
}

func (rs *reasons) search(key string, t target) (string, bool) {
	rule := ruleOf(rs.run.en.File.Flags[key], t.rule)
	if t.variation != "" && rule.Split != nil && !servedBy(rule, t.variation) {
		switch {
		case rs.controlled(rule, t.variation):
			return NotFound, false
		case hasWeight(rule.Split, t.variation):
			return "the variations before it already take 100%", true
		}
		return "its weight is 0", true
	}
	if t.variation != "" && rule.Split != nil && !rs.serves(key, rule.Split, t.variation) {
		return "its share of the split is empty, once rounded and after the ones before it", true
	}
	outcome := t
	t.variation = ""
	id := key + "\x00" + t.label()
	known, ok := rs.never[id]
	rs.suppose(known.limits...)
	why := known.why
	if !ok {
		rs.never[id] = reason{} // for the flags that depend on each other
		why = rs.whyNot(key, t)
		if why != "" && rs.withoutUser(key, t) {
			why = ""
		}
		rs.never[id] = reason{why, slices.Clone(rs.limits)}
	}
	if why != "" {
		return why, true
	}
	if outcome.variation != "" && rule.Split != nil {
		if why = rs.few(key, outcome); why != "" {
			return why, true
		}
	}
	return NotFound, false
}

// withoutUser tells if an evaluation without any attribute reaches a part of a flag. The reasons are about users.
func (rs *reasons) withoutUser(key string, t target) bool {
	users := []map[string]any{nil, {}}
	if rs.run.en.File.Source.Vendor == vendorFlipt && rs.run.onlyLocal() {
		rs.suppose(locally)
		users = []map[string]any{{fieldEngine: fliptLocal}}
	}
	for _, user := range users {
		rule, outcome := labels(rs.run.en.Evaluate(key, user))
		if t.label() == rule || t.label() == outcome {
			return true
		}
	}
	return false
}

func (rs *reasons) proof(key string) *proof {
	p := &proof{file: rs.run.en.File, ids: map[string]int{}, opposite: map[int]int{}, facts: map[int]*fact{},
		rollouts: map[int]*flagfile.Condition{}}
	p.local = p.file.Source.Vendor == vendorFlipt && rs.run.onlyLocal()
	p.full = func(s *flagfile.Split) bool { return rs.full(key, s) }
	p.results = func(c *flagfile.Condition) (results, bool) {
		return rs.ofCondition(engine.Scope{Flag: key, Segment: p.where}, c)
	}
	p.loops = p.file.Source.Vendor == vendorFlagsmith && loops(p.file, key, nil, map[string]bool{})
	return p
}

// whyNot says why no user can reach a rule. It returns an empty text when one may exist.
func (rs *reasons) whyNot(key string, t target) string {
	def, rule := rs.run.en.File.Flags[key], ruleOf(rs.run.en.File.Flags[key], t.rule)
	if why := rs.whyNoRule(key, def); why != "" {
		return why
	}
	if rule.OnMiss == flagfile.OnMissNext && rule.Split != nil && rule.Flag == "" && !servesAny(rule.Split) &&
		rule.Split.Method != methodVariant { // Unleash then answers without a variant
		return "every weight of its split is 0"
	}
	if rs.broken(rule.Flag, 0) {
		return fmt.Sprintf("the flag %q that gives its answer is an error for every user", rule.Flag)
	}
	p := rs.proof(key)
	own := allOf(p.condition(rule.If, true), p.share(rule.Split, true))
	if !p.possible(own) {
		return rs.impossible(key, p, rule.If)
	}
	before := def.Targeting
	if t.rule != defaultRule {
		before = before[:t.rule]
	}
	var missed []formula
	for i := range before {
		if t.rule == defaultRule && rs.skips(key, p, &before[i], missed) {
			return ""
		}
		miss := p.misses(&before[i])
		if !p.possible(miss) {
			if !p.possible(p.condition(before[i].If, true)) {
				return ruleLabel(i) + " is an error for every user, and the flag stops there"
			}
			return ruleLabel(i) + " answers every user before it"
		}
		if !p.possible(allOf(own, miss)) {
			return "every user who matches it also matches " + ruleLabel(i) + ", which answers first"
		}
		missed = append(missed, miss)
	}
	if !p.possible(allOf(append(missed, own)...)) {
		return "the rules before it answer every user who matches it"
	}
	if rs.fewPlaces(key, p, allOf(append(missed, own)...)) {
		return "its conditions only accept a few users, and the rollouts leave all of them out"
	}
	return ""
}

// fewPlaces tells if a rule of Unleash only accepts a list of users, and if the rollouts, its own or the ones of the
// rules before it, send all of them somewhere else.
func (rs *reasons) fewPlaces(key string, p *proof, all formula) bool {
	if len(p.rollouts) == 0 {
		return false
	}
	type drawn struct {
		id    int
		match engine.Matcher
	}
	var rollouts []drawn
	for _, id := range slices.Sorted(maps.Keys(p.rollouts)) {
		c := p.rollouts[id]
		byUser := slices.Contains([]string{"", stickinessDefault, fieldUserID}, c.Split.Attribute)
		if !byUser || c.Split.Method != methodRollout {
			continue
		}
		if match, err := rs.run.en.Matcher(c, engine.Scope{Flag: key}); err == nil {
			rollouts = append(rollouts, drawn{id, match})
		}
	}
	reaches := func(v any) bool {
		if v == "" {
			return true // Unleash uses another field, or draws a number
		}
		e, err := rs.run.en.Start(key, map[string]any{fieldUserID: v}, time.Now())
		if err != nil {
			return true
		}
		list := []formula{all}
		for _, r := range rollouts {
			ok, err := r.match(e)
			if err != nil {
				return true
			}
			kind := isFalse
			if ok {
				kind = isTrue
			}
			list = append(list, formula{kind: kind, id: r.id})
		}
		return p.possible(allOf(list...))
	}
	for _, id := range slices.Sorted(maps.Keys(p.facts)) {
		if p.needs(id, "\x00"+fieldUserID, all) && !slices.ContainsFunc(p.facts[id].values, reaches) {
			return true
		}
	}
	return false
}

// skips tells if a user can go straight from a rule to the default rule.
func (rs *reasons) skips(key string, p *proof, r *flagfile.Rule, missed []formula) bool {
	return r.OnMiss == flagfile.OnMissDefault && r.Split != nil && !rs.full(key, r.Split) &&
		p.possible(allOf(append(slices.Clone(missed), p.condition(r.If, true))...))
}

// whyNoRule says why the evaluation of a flag never comes to its rules.
func (rs *reasons) whyNoRule(key string, def *flagfile.Flag) string {
	if file := rs.run.en.File; file.Source.Vendor == vendorConfigCat && circular(file, key, nil, map[string]bool{}) {
		return "the conditions on other flags come back to the same flag, which is an error"
	}
	for i := range def.Requires {
		q := &def.Requires[i]
		if r, ok := rs.ofRequirement(key, q); ok && !r.yes {
			return rs.requirement(q)
		}
	}
	if rs.run.en.File.Source.Vendor == vendorUnleash {
		return "" // a flag that is on without a variant meets a requirement on any variant
	}
	return contradictory(def.Requires)
}

// few finds the outcomes that the split of a rule gives to nobody, when the conditions only accept a few identifiers.
func (rs *reasons) few(key string, t target) string {
	def := rs.run.en.File.Flags[key]
	rule := ruleOf(def, t.rule)
	about, user := rs.identifier(rule.Split)
	if user == nil {
		return ""
	}
	p := rs.proof(key)
	path := []formula{p.condition(rule.If, true)}
	for i := range def.Targeting {
		if i == t.rule {
			break
		}
		if t.rule == defaultRule && def.Targeting[i].OnMiss == flagfile.OnMissDefault {
			return ""
		}
		path = append(path, p.misses(&def.Targeting[i]))
	}
	split, err := rs.run.en.Splitter(rule.Split, engine.Scope{Flag: key})
	if err != nil {
		return ""
	}
	for _, id := range slices.Sorted(maps.Keys(p.facts)) {
		if !p.needs(id, about, allOf(path...)) {
			continue
		}
		if !slices.ContainsFunc(p.facts[id].values, func(v any) bool {
			e, err := rs.run.en.Start(key, user(v), time.Now())
			if err != nil {
				return true
			}
			if v == "" {
				return true // Unleash uses another field or draws a number, ConfigCat can see it as missing
			}
			got, ok, err := split(e)
			return err != nil || ok && got.Variation == t.variation
		}) {
			return "its conditions only accept a few identifiers, and the split gives something else to all of them"
		}
	}
	return ""
}

// identifier gives what a split shares, and how to write a user who only has it. It is nil when it is not known.
func (rs *reasons) identifier(s *flagfile.Split) (about string, user func(v any) map[string]any) {
	switch rs.run.en.File.Source.Vendor {
	case vendorFlipt:
		if rs.run.onlyLocal() {
			return fieldEntityID, func(v any) map[string]any { return map[string]any{fieldEntityID: v, fieldEngine: fliptLocal} }
		}
	case vendorConfigCat:
		name := cmp.Or(s.Attribute, "Identifier")
		return "\x00" + name, func(v any) map[string]any { return map[string]any{"Identifier": "any", name: v} }
	case vendorLaunchDarkly:
		if s.Attribute == "" || s.Attribute == fieldKey {
			kind := cmp.Or(s.Kind, "user")
			return kind + "\x00" + fieldKey, func(v any) map[string]any { return map[string]any{"kind": kind, fieldKey: v} }
		}
	case vendorUnleash:
		overridden := slices.ContainsFunc(s.Buckets, func(b flagfile.Bucket) bool { return b.Extra[extraOverrides] != nil })
		if !overridden && slices.Contains([]string{"", stickinessDefault, fieldUserID}, s.Attribute) {
			return "\x00" + fieldUserID, func(v any) map[string]any { return map[string]any{fieldUserID: v} }
		}
	}
	return "", nil
}

// circular tells if the conditions of a flag lead to a cycle. done has the flags without one.
func circular(file *flagfile.File, key string, path []string, done map[string]bool) bool {
	def := file.Flags[key]
	if def == nil || def.Disable || done[key] {
		return false
	}
	if slices.Contains(path, key) {
		return true
	}
	path = append(path, key)
	for i := range def.Targeting {
		if def.Targeting[i].If == nil {
			continue
		}
		for _, c := range def.Targeting[i].If.All {
			if c.Op != "" && flagRead(&c) != "" && circular(file, flagRead(&c), path, done) {
				return true
			}
		}
	}
	done[key] = true
	return false
}

func servesAny(s *flagfile.Split) bool {
	r := &flagfile.Rule{Split: s}
	return slices.ContainsFunc(s.Buckets, func(b flagfile.Bucket) bool { return servedBy(r, b.Variation) })
}

// contradictory finds two requirements that want different variations of the same flag.
func contradictory(list []flagfile.Requirement) string {
	for i, a := range list {
		for _, b := range list[:i] {
			if a.Flag == b.Flag && len(a.Variations) > 0 && len(b.Variations) > 0 && len(a.Extra)+len(b.Extra) == 0 &&
				!slices.ContainsFunc(a.Variations, func(v string) bool { return slices.Contains(b.Variations, v) }) {
				return fmt.Sprintf("it requires two different answers of the flag %q", a.Flag)
			}
		}
	}
	return ""
}

func (rs *reasons) requirement(q *flagfile.Requirement) string {
	what := fmt.Sprintf("the flag %q that it requires ", q.Flag)
	switch parent := rs.run.en.File.Flags[q.Flag]; {
	case parent == nil:
		return what + "does not exist"
	case parent.Disable:
		return what + "is switched off"
	}
	return what + "never gives the wanted answer"
}

func (rs *reasons) impossible(key string, p *proof, c *flagfile.Condition) string {
	list := []flagfile.Condition{*c}
	if c.Op == "" && len(c.All) > 0 {
		list = c.All
	}
	for i := range list {
		if list[i].Op == "" {
			continue
		}
		if r, ok := rs.ofCondition(engine.Scope{Flag: key}, &list[i]); ok && !r.yes {
			if parent := flagRead(&list[i]); parent != "" {
				return fmt.Sprintf("its condition on the flag %q is never true, whatever this flag answers", parent)
			}
			return fmt.Sprintf("its condition %q is never true", list[i].Op)
		}
		if !p.possible(p.condition(&list[i], true)) {
			return fmt.Sprintf("its condition %q is never true", list[i].Op)
		}
	}
	return "its conditions contradict each other"
}

const unlessNamed = ", unless a user has an attribute called"

const (
	inGo      = ", for the Go SDK of Flagsmith"
	locally   = ", for the SDKs of Flipt that evaluate locally"
	atPresent = ", at the time of this run"
	inThisApp = ", for the app of this SDK key"
)
