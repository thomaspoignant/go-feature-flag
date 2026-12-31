package prove

import (
	"cmp"
	"maps"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
)

// rules has the formulas of a flag. They are written once for all its parts: a flag can have thousands of rules, and
// what is said about each one depends on all the rules before it.
type rules struct {
	*proof
	key  string
	def  *flagfile.Flag
	list []ruleFormula // the default rule is the last one
	// misses are the users that each rule leaves to the next ones, in the order of the rules.
	misses []formula
	// rollouts has how many conditions of Unleash on the place of a user were known after each rule was written.
	rollouts []int
	drawn    []drawnUser
	without  map[string]bool // the parts reached without any attribute
	open     bool            // it can change when more users are compared
}

type ruleFormula struct {
	match  formula // the user matches the conditions
	share  formula // and is in the share, when the splits of several rules depend on each other
	out    formula // the user matches, and the split or the rollout leaves this user out
	limits []string
}

// drawnUser is a rollout of Unleash that only depends on the identifier of the user.
type drawnUser struct {
	id    int
	match engine.Matcher
}

func (rs *reasons) rules(key string) *rules {
	if r := rs.flags[key]; r != nil {
		return r
	}
	before := rs.unsure
	rs.writing[key] = true
	defer delete(rs.writing, key)
	def := rs.run.en.File.Flags[key]
	r := &rules{proof: rs.proof(key), key: key, def: def}
	write := func(rule *flagfile.Rule) {
		var f ruleFormula
		var miss formula
		f.limits = rs.supposing(func() {
			f.match, f.share = r.condition(rule.If, true), r.share(rule.Split, true)
			f.out = allOf(f.match, r.share(rule.Split, false))
			if onlyNeedsAttribute(rule.Split) {
				f.out = allOf(f.match, formula{kind: isFalse, id: r.hashed(rule.Split)})
			}
			if rest, rollout := rolloutOf(rs.run.en.File, rule); rollout != nil {
				f.out = r.condition(rollout, false)
				for _, c := range rest {
					f.out = allOf(f.out, r.condition(c, true))
				}
			}
			miss = r.proof.misses(rule)
		})
		r.list, r.misses, r.rollouts = append(r.list, f), append(r.misses, miss), append(r.rollouts, len(r.proof.drawn))
	}
	for i := range def.Targeting {
		write(&def.Targeting[i])
	}
	if def.DefaultRule != nil {
		write(def.DefaultRule)
		r.misses = r.misses[:len(def.Targeting)]
	}
	for _, id := range r.proof.drawn {
		c := r.proof.rollouts[id]
		if match, err := rs.run.en.Matcher(c, engine.Scope{Flag: key}); err == nil {
			r.drawn = append(r.drawn, drawnUser{id, match})
		} else {
			r.drawn = append(r.drawn, drawnUser{id: id})
		}
	}
	r.open = rs.unsure != before
	rs.flags[key] = r
	return r
}

// of gives the formula of a part of the flag, and how many rules are before it.
func (r *rules) of(t target) (own ruleFormula, before int) {
	if t.rule == defaultRule {
		return r.list[len(r.list)-1], len(r.def.Targeting)
	}
	return r.list[t.rule], t.rule
}

// evaluated counts evaluations of a flag, or of a part of it.
func (rs *reasons) evaluated(def *flagfile.Flag, times int) bool {
	const flag, rule = 20, 4
	return rs.work.take(times * (flag + rule*len(def.Targeting)))
}

// withoutUser tells if an evaluation without any attribute reaches a part of a flag. The reasons are about users.
func (rs *reasons) withoutUser(r *rules, t target) bool {
	users := []map[string]any{nil, {}}
	if rs.run.en.File.Source.Vendor == vendorFlipt && rs.run.onlyLocal() {
		rs.suppose(locally)
		users = []map[string]any{{fieldEngine: fliptLocal}}
	}
	if r.without == nil {
		r.without = map[string]bool{}
		rs.evaluated(r.def, len(users))
		for _, user := range users {
			now := time.Now()
			a := rs.run.en.EvaluateAt(r.key, user, now)
			for _, label := range rs.run.parts(r.key, user, a, now, rs.run.rollouts[r.key]) {
				r.without[label] = true
			}
		}
	}
	return r.without[t.label()]
}

// blame says which rules hide a part, whose formula is own. It returns an empty text when a user may exist.
func (rs *reasons) blame(r *rules, t target, own formula, before int) string {
	if t.rule == defaultRule {
		for i := range before {
			if rs.skips(r, i) {
				return ""
			}
		}
	}
	hidden := func(rules int) bool { return !r.possible(own, allOf(r.misses[:rules]...)) }
	if !hidden(before) {
		return ""
	}
	// The first rules that are enough to hide it.
	last := min(before-1, sort.Search(before, func(n int) bool { return hidden(n + 1) }))
	alone := !r.possible(own, r.misses[last])
	for i := range last + 1 {
		if i == last || !alone {
			rs.suppose(r.list[i].limits...)
		}
	}
	switch {
	case !r.possible(r.misses[last]):
		if !r.possible(r.list[last].match) {
			return ruleLabel(last) + " is an error for every user, and the flag stops there"
		}
		return ruleLabel(last) + " answers every user before it"
	case alone:
		return "every user who matches it also matches " + ruleLabel(last) + ", which answers first"
	}
	return "the rules before it answer every user who matches it"
}

// skips tells if a user can go straight from a rule to the default rule.
func (rs *reasons) skips(r *rules, i int) bool {
	rule := &r.def.Targeting[i]
	return rule.OnMiss == flagfile.OnMissDefault && rule.Split != nil && !rs.full(r.key, rule.Split) &&
		r.possible(r.list[i].match, allOf(r.misses[:i]...))
}

// fewPlaces tells if a rule of Unleash only accepts a list of users, and if the rollouts, its own or the ones of the
// rules before it, send all of them somewhere else.
func (rs *reasons) fewPlaces(r *rules, t target, all formula) bool {
	n := r.rollouts[len(r.rollouts)-1]
	if t.rule != defaultRule {
		n = r.rollouts[t.rule]
	}
	rollouts := slices.DeleteFunc(slices.Clone(r.drawn[:n]), func(d drawnUser) bool { return d.match == nil })
	if n == 0 {
		return false
	}
	reaches := func(v any) bool {
		const work = 20
		if v == "" || !rs.work.take(work*(1+len(rollouts))) {
			return true // Unleash uses another field, or draws a number
		}
		e, err := rs.run.en.Start(r.key, map[string]any{fieldUserID: v}, time.Now())
		if err != nil {
			return true
		}
		list := make([]formula, 0, 1+len(rollouts))
		list = append(list, all)
		for _, d := range rollouts {
			ok, err := d.match(e)
			if err != nil {
				return true
			}
			kind := isFalse
			if ok {
				kind = isTrue
			}
			list = append(list, formula{kind: kind, id: d.id})
		}
		return r.possible(list...)
	}
	return slices.ContainsFunc(r.lists("\x00"+fieldUserID, all), func(id int) bool {
		return !slices.ContainsFunc(r.facts[id].values, reaches)
	})
}

// lists finds the lists of identifiers that have all the users for whom a formula is true.
func (p *proof) lists(identifier string, all formula) []int {
	p.keep, p.model = true, nil
	found := p.possible(all)
	p.keep = false
	if !found {
		return nil
	}
	// A list that has nobody in one answer, or was not needed for it, is not one of them.
	var out []int
	for _, l := range p.model {
		if l.value() && p.needs(l.id(), identifier, all) {
			out = append(out, l.id())
		}
	}
	slices.Sort(out)
	return out
}

// rolloutOf finds the share of the users that a strategy of Unleash takes, and its other conditions.
func rolloutOf(file *flagfile.File, rule *flagfile.Rule) (rest []*flagfile.Condition, rollout *flagfile.Condition) {
	if file.Source.Vendor != vendorUnleash || rule.If == nil {
		return nil, nil
	}
	if rule.If.Op == opRollout {
		return nil, rule.If
	}
	if rule.If.Op != "" || rule.If.Not != nil {
		return nil, nil
	}
	for i := range rule.If.All {
		if c := &rule.If.All[i]; c.Op == opRollout && rollout == nil {
			rollout = c
		} else {
			rest = append(rest, c)
		}
	}
	return rest, rollout
}

// onlyNeedsAttribute tells if a split of GrowthBook takes every user who has its attribute.
func onlyNeedsAttribute(s *flagfile.Split) bool {
	const lastPlace = 0.9999
	if s == nil || !strings.HasPrefix(s.Method, "fnv32a-") || s.Extra["contextualBandit"] != nil {
		return false
	}
	if n, ok := s.Extra[extraCoverage].(float64); s.Extra[extraCoverage] != nil && (!ok || n < 1) {
		return false
	}
	total := 0.0
	for _, b := range s.Buckets {
		if b.Variation == "" || b.Extra[extraRange] != nil || b.Extra[extraPassthrough] != nil {
			return false
		}
		total += b.Weight
	}
	return total > lastPlace
}

// hashed is the condition of having the attribute that a split of GrowthBook shares.
func (p *proof) hashed(s *flagfile.Split) int { return p.id("hashed " + cmp.Or(s.Attribute, "id")) }

// bySize puts the flags with few rules first: a big one can then use the work that they leave.
func (run *run) bySize(keys []string) []string {
	size := make(map[string]int, len(keys))
	for _, key := range keys {
		if def := run.en.File.Flags[key]; def != nil {
			size[key] = len(def.Targeting)
			for i := range def.Targeting {
				if c := def.Targeting[i].If; c != nil {
					size[key] += len(c.Values) + len(c.All) + len(c.Any)
				}
			}
		}
	}
	out := slices.Sorted(maps.Keys(size))
	slices.SortStableFunc(out, func(a, b string) int { return size[a] - size[b] })
	return out
}
