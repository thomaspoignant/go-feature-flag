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
	// Why starts with NotFound or NotCompared when it is not certain. See also NotSearched.
	Why string `json:"why"`
	// Certain tells that no user can reach it. Otherwise no user was found, but one may exist.
	Certain bool `json:"certain"`
}

// everyRule is the part of a flag that is off.
const everyRule = "every rule"

// explain says why the parts that no user reached were not.
func (run *run) explain(r *Report) {
	run.reasons.forget()
	keys := run.bySize(run.flags)
	for i, key := range keys {
		run.reasons.share(reasonWork, len(keys)-i)
		def, fr := run.en.File.Flags[key], r.Flags[key]
		if def == nil {
			continue
		}
		if def.Disable {
			fr.Unreached = []Unreached{{Part: everyRule, Why: "the flag is switched off", Certain: true}}
			continue
		}
		for i := range def.Targeting {
			run.explainRule(key, fr, i, &def.Targeting[i])
		}
		if def.DefaultRule != nil {
			run.explainRule(key, fr, defaultRule, def.DefaultRule)
		}
	}
}

// onlySkipped adds what explain does not look at, like being switched off, when only users whose answer was not
// compared had it.
func (run *run) onlySkipped(r *Report) {
	for _, key := range run.flags {
		fr, parts := r.Flags[key], map[string]bool{}
		for _, w := range run.workers {
			for part := range w.reached[key] {
				parts[part] = true
			}
		}
		for _, w := range run.workers {
			for part := range w.compared[key] {
				delete(parts, part)
			}
		}
		for _, part := range sortedKeys(parts) {
			if !slices.ContainsFunc(fr.Unreached, func(u Unreached) bool {
				return part == u.Part || strings.HasPrefix(part, u.Part+" ")
			}) {
				fr.Unreached = append(fr.Unreached, Unreached{Part: part, Why: NotCompared})
			}
		}
	}
}

// onlyBefore fills FlagReport.UnreachedBefore.
func (run *run) onlyBefore(r *Report) {
	for key, changed := range run.edited {
		fr, was, is := r.Flags[key], run.imported.Flags[key], run.file.Flags[key]
		if was.Disable {
			continue
		}
		reached := func(label string) bool {
			return slices.ContainsFunc(run.workers, func(w *worker) bool { return w.before[key][label] })
		}
		alone := len(changed) == 1 && changed[0] == part{flag: true, key: key}.String()
		same := alone && sameWritten(was.Requires, is.Requires) // until a rule that changed
		for _, t := range targets(run.imported, was) {
			label := t.label()
			if t.variation == "" {
				same = same && t.rule < len(is.Targeting) && sameWritten(ruleOf(was, t.rule), ruleOf(is, t.rule))
			}
			// A rule that nobody can reach, and that did not change, is not a doubt.
			if reached(label) || same && slices.ContainsFunc(fr.Unreached, func(u Unreached) bool {
				return u.Certain && (u.Part == label || strings.HasPrefix(label, u.Part+" "))
			}) {
				continue
			}
			fr.UnreachedBefore = append(fr.UnreachedBefore, label)
		}
	}
}

func (run *run) explainRule(key string, fr *FlagReport, i int, rule *flagfile.Rule) {
	missing := func(t target) bool { return len(run.notReached(key, []target{t})) > 0 }
	add := func(t target, why string, certain, served bool) {
		if served {
			fr.NeverServed = append(fr.NeverServed, t.label())
		}
		fr.Unreached = append(fr.Unreached, Unreached{Part: t.label(), Why: why, Certain: certain})
	}
	whole, certain := target{rule: i}, true
	hidden := missing(whole)
	if hidden { // its variations have the same reason
		var why string
		why, certain = run.reasons.of(key, whole)
		add(whole, why, certain, true)
	} else {
		for _, t := range run.notReached(key, variationsOf(run.en.File, i, rule)) {
			why, certain := run.reasons.of(key, t)
			add(t, why, certain, servedBy(rule, t.variation))
		}
		for _, t := range run.notReached(key, groupsOf(run.en.File, i, rule)) {
			why, certain := run.reasons.of(key, t)
			add(t, why, certain, !certain)
		}
	}
	out := target{rule: i, out: true}
	if !run.reasons.leavesOut(key, rule) || !missing(out) {
		return
	}
	if why, sure := run.reasons.of(key, out); !hidden || certain && !sure {
		add(out, why, sure, true)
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
	splits  map[*flagfile.Split]string // what identifies a split in spreads
	reading []string                   // the gates being looked at, by brokenGate
	// cuts counts what was not looked at because of a cycle between the gates, or for lack of work.
	cuts    int
	limits  []string          // what the reason being written supposes about the users
	certain map[string]string // what is sure, by flag and part
	flags   map[string]*rules
	writing map[string]bool // the flags whose formulas are being written
	parents map[string]flagAnswers
	broke   map[string]bool // the gates that are an error for every user
	// unsure counts what can change when more users are compared.
	unsure int
	work   *budget
}

// reasonWork is the work spent on the reasons of a project, at most. It takes about ten seconds.
var reasonWork int64 = 1_000_000_000 //nolint:gochecknoglobals // a constant that a test changes

// share leaves the same work for each of the flags that are left, below a limit for all of them.
func (rs *reasons) share(limit int64, flags int) {
	rs.work.ended = false
	rs.work.limit = rs.work.spent + max(0, limit-rs.work.spent)/int64(max(1, flags))
}

// supposing gives what f supposes about the users.
func (rs *reasons) supposing(f func()) []string {
	before := rs.limits
	rs.limits = nil
	f()
	limits := rs.limits
	rs.limits = before
	return limits
}

func newReasons(run *run) *reasons {
	return &reasons{
		run: run, never: map[string]reason{}, known: map[string]knownResults{},
		spreads: map[string]map[string]map[string]bool{}, splits: map[*flagfile.Split]string{},
		certain: map[string]string{}, flags: map[string]*rules{},
		writing: map[string]bool{},
		parents: map[string]flagAnswers{}, broke: map[string]bool{}, work: &budget{},
	}
}

// forget leaves out what was not sure: the last users can have shown more.
func (rs *reasons) forget() {
	maps.DeleteFunc(rs.never, func(_ string, r reason) bool { return r.why == "" && r.open })
	maps.DeleteFunc(rs.known, func(_ string, r knownResults) bool { return !r.ok })
	maps.DeleteFunc(rs.parents, func(_ string, r flagAnswers) bool { return !r.ok })
	maps.DeleteFunc(rs.flags, func(_ string, r *rules) bool { return r.open })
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
	// open tells that it can change when more users are compared, or that the work ended before its end.
	open, ended bool
}

// remember looks for a reason once.
func (rs *reasons) remember(id string, look func() string) string {
	r, ok := rs.never[id]
	if !ok {
		rs.never[id] = reason{open: true} // for the flags that depend on each other
		before, ended := rs.unsure, rs.work.ended
		rs.work.ended = false
		r.limits = rs.supposing(func() { r.why = look() })
		r.ended = rs.work.ended
		r.open = rs.unsure != before || r.ended
		rs.never[id] = r
		rs.work.ended = ended
	}
	if r.open {
		rs.unsure++
	}
	rs.work.ended = rs.work.ended || r.ended && r.why == ""
	rs.suppose(r.limits...)
	return r.why
}

func (rs *reasons) why(key string, t target) (why string, certain bool) {
	before, ended := rs.limits, rs.work.ended
	rs.limits, rs.work.ended = nil, false
	why, certain = rs.search(key, t)
	if why == NotFound && rs.work.ended {
		why = NotSearched
	}
	rs.work.ended = rs.work.ended || ended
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
	NotFound = "no user found"
	// NotSearched is for the projects with very long flags: such a part can also be one that nobody can reach.
	NotSearched = NotFound + ", and the search for a reason stopped at its limit"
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
	if t.via != "" {
		if why, certain := rs.of(t.via, target{rule: t.viaRule}); certain {
			return why, true
		}
		return NotFound, false
	}
	if t.variation != "" && rule.Split != nil && !servedBy(rule, t.variation) {
		switch {
		case rs.controlled(rule, t.variation):
			return NotFound, false
		case hasWeight(rule.Split, t.variation):
			return "the variations before it already take 100%", true
		case lastOfLaunchDarkly(rule.Split, t.variation):
			return NotFound + ": its weight is 0, but the last variation also has the users that the rounding leaves, " +
				"fewer than one in ten million", false
		}
		return "its weight is 0", true
	}
	if t.variation != "" && rule.Split != nil && !rs.serves(key, rule.Split, t.variation) {
		return "its share of the split is empty, once rounded and after the ones before it", true
	}
	outcome := t
	t.variation = ""
	why := rs.remember(key+"\x00"+t.label(), func() string {
		why := rs.whyNot(key, t)
		if why != "" && rs.withoutUser(rs.rules(key), t) {
			return ""
		}
		return why
	})
	if why == "" && rule.Split != nil && (outcome.variation != "" || outcome.out) {
		why = rs.few(key, outcome)
	}
	if why != "" {
		return why, true
	}
	return NotFound, false
}

// lastOfLaunchDarkly finds the variation that also has the places after the last weight. When the weights are 100%
// together, there is still the last place itself, because of the rounding.
func lastOfLaunchDarkly(s *flagfile.Split, variation string) bool {
	return strings.HasPrefix(s.Method, launchDarkly) && s.Buckets[len(s.Buckets)-1].Variation == variation
}

func (rs *reasons) proof(key string) *proof {
	p := newProof(rs.run.en.File, rs.work)
	p.local = p.file.Source.Vendor == vendorFlipt && rs.run.onlyLocal()
	p.full = func(s *flagfile.Split) bool { return rs.full(key, s) }
	p.results = func(c *flagfile.Condition) (results, bool) {
		return rs.ofCondition(engine.Scope{Flag: key, Segment: p.where}, c)
	}
	p.supposing, p.suppose = rs.supposing, rs.suppose
	p.loops = p.file.Source.Vendor == vendorFlagsmith && loops(p.file, key, nil, map[string]bool{})
	return p
}

// whyNot says why no user can reach a rule, or be left out by its split. It returns an empty text when one may exist.
func (rs *reasons) whyNot(key string, t target) string {
	def, rule := rs.run.en.File.Flags[key], ruleOf(rs.run.en.File.Flags[key], t.rule)
	if why := rs.remember(key+"\x00", func() string { return rs.whyNoRule(key, def) }); why != "" {
		return why
	}
	if !t.out && rule.OnMiss == flagfile.OnMissNext && rule.Split != nil &&
		!delegates(rs.run.en.File, rule) && !servesAny(rule.Split) &&
		rule.Split.Method != methodVariant { // Unleash then answers without a variant
		return "every weight of its split is 0"
	}
	if rs.brokenGate(rule.Flag) {
		return fmt.Sprintf("the flag %q that gives its answer is an error for every user", rule.Flag)
	}
	r := rs.rules(key)
	f, before := r.of(t)
	rs.suppose(f.limits...)
	own := allOf(f.match, f.share)
	if t.out {
		own = f.out
	}
	if !r.possible(own) {
		if t.out && r.possible(f.match) {
			return "its split leaves nobody out"
		}
		return rs.impossible(key, r.proof, rule.If)
	}
	if why := rs.blame(r, t, own, before); why != "" {
		return why
	}
	if rs.fewPlaces(r, t, allOf(own, allOf(r.misses[:before]...))) {
		return "its conditions only accept a few users, and the rollouts " + map[bool]string{
			false: "leave all of them out", true: "take all of them"}[t.out]
	}
	return ""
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

// leavesOut tells if some users can match a rule without being in its split, or in its rollout. They get the off
// variation, or the answer of a rule after it.
func (rs *reasons) leavesOut(key string, rule *flagfile.Rule) bool {
	if rule == nil || delegates(rs.run.en.File, rule) {
		return false
	}
	if _, rollout := rolloutOf(rs.run.en.File, rule); rollout != nil {
		r, sure := ofRollout(vendorUnleash, rollout.Split)
		return !sure || r.no
	}
	return rule.Split != nil && !rs.full(key, rule.Split)
}

// few finds the outcomes that the split of a rule gives to nobody, when the conditions only accept a few identifiers.
func (rs *reasons) few(key string, t target) string {
	def := rs.run.en.File.Flags[key]
	rule := ruleOf(def, t.rule)
	if _, rollout := rolloutOf(rs.run.en.File, rule); t.out && rollout != nil {
		return "" // see fewPlaces
	}
	about, user := rs.identifier(rule.Split)
	if user == nil {
		return ""
	}
	r := rs.rules(key)
	f, before := r.of(t)
	if t.rule == defaultRule && slices.ContainsFunc(def.Targeting, func(r flagfile.Rule) bool {
		return r.OnMiss == flagfile.OnMissDefault
	}) {
		return ""
	}
	path := allOf(f.match, allOf(r.misses[:before]...))
	split, err := rs.run.en.Splitter(rule.Split, engine.Scope{Flag: key})
	if err != nil {
		return ""
	}
	for _, id := range r.lists(about, path) {
		if !slices.ContainsFunc(r.facts[id].values, func(v any) bool {
			if !rs.evaluated(&flagfile.Flag{}, 1) {
				return true
			}
			e, err := rs.run.en.Start(key, user(v), time.Now())
			if err != nil {
				return true
			}
			if v == "" {
				return true // Unleash uses another field or draws a number, ConfigCat can see it as missing
			}
			got, ok, err := split(e)
			return err != nil || ok != t.out && (t.out || got.Variation == t.variation)
		}) {
			if t.out {
				return "its conditions only accept a few identifiers, and the split leaves none of them out"
			}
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
