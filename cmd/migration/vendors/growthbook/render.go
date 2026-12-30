package growthbook

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
)

// Render implements vendors.Vendor. There is no "dateUpdated": the JS SDK would ignore a change with the same date, and
// the Go SDK a change with an older one. The sections are present even when empty, or the SDKs would keep the previous
// ones.
func (Vendor) Render(file *flagfile.File) ([]byte, error) {
	w := newWriter(file)
	p := map[string]any{}
	features, groups, bandits := map[string]any{}, map[string]any{}, map[string]any{}
	p["features"], p["savedGroups"], p["contextualBandits"] = features, groups, bandits
	for _, name := range []string{extraExperiments, extraInterleaving} {
		if v, ok := file.Extra[name]; ok {
			texts, _ := file.Extra[extraOriginal].(map[string]any)
			p[name] = restore(v, texts[name], false)
		}
	}
	for id, s := range file.Segments {
		out, name := groups, id
		if s.Extra[extraType] == groupBandit {
			if out, name = bandits, s.Name; bandits[name] != nil {
				return nil, fmt.Errorf("segment %q: another contextual bandit is named %q", id, name)
			}
		}
		v, err := w.renderSegment(s)
		if err == nil {
			v, err = w.restoreSegment(s, v)
		}
		if err != nil {
			return nil, fmt.Errorf("segment %q: %w", id, err)
		}
		out[name] = v
	}
	for key, f := range file.Flags {
		v, err := w.renderFlag(key, f)
		if err != nil {
			return nil, fmt.Errorf("flag %q: %w", key, err)
		}
		if v != nil {
			features[key] = v
		}
	}
	return json.Marshal(p)
}

func (w writer) restoreSegment(s *flagfile.Segment, written any) (any, error) {
	return restoreText(written, s.Extra[extraOriginal], func(text json.RawMessage) (any, error) {
		im := &importer{file: &flagfile.File{Segments: map[string]*flagfile.Segment{}}}
		if s.Extra[extraType] != groupBandit {
			im.savedGroup("", text)
			return w.renderSegment(im.file.Segments[""])
		}
		definitions, err := json.Marshal(map[string]json.RawMessage{s.Name: text})
		if err != nil {
			return nil, err
		}
		im.bandits(definitions)
		other := findBandit(im.file, s.Name)
		if other == nil {
			return nil, errors.New("not a contextual bandit")
		}
		// The contexts have their own text.
		if len(other.Rules) == len(s.Rules) {
			im.keepContexts(w, other, text)
		}
		return w.renderSegment(other)
	})
}

func (w writer) renderSegment(s *flagfile.Segment) (any, error) {
	kind, _ := s.Extra[extraType].(string)
	switch kind {
	case groupBandit:
		return w.renderBandit(s)
	case groupValues, groupList:
		c, err := listCondition(s)
		if err != nil {
			return nil, err
		}
		values := c.Values
		if values == nil {
			values = []any{}
		}
		if kind == groupValues {
			return restore(values, c.Extra[extraOriginal], false), nil
		}
		out := map[string]any{"type": groupList, "values": restore(values, c.Extra[extraOriginal], false)}
		if attributePath(c) != nil {
			out["attributeKey"] = c.Attribute
		}
		return out, nil
	case "", groupCondition:
		out := map[string]any{"type": groupCondition}
		if len(s.Rules) > 0 {
			v, err := w.renderBase([]flagfile.Condition{segmentCondition(s)})
			if err != nil {
				return nil, err
			}
			out["condition"] = v
		}
		return out, nil
	case groupRemote:
		out := map[string]any{"type": groupRemote}
		for _, name := range []string{extraAttribute, extraValuesFrom} {
			if v, ok := s.Extra[name]; ok {
				out[name] = v
			}
		}
		return out, nil
	}
	name, ok := strings.CutPrefix(kind, groupUnknownStart)
	if !ok {
		return nil, fmt.Errorf("unknown type %q", kind)
	}
	return map[string]any{"type": name}, nil
}

func (w writer) renderBandit(s *flagfile.Segment) (any, error) {
	contexts := make([]any, 0, len(s.Rules))
	for i := range s.Rules {
		c, err := w.renderContext(&s.Rules[i])
		if err == nil {
			c, err = restoreText(c, s.Rules[i].Extra[extraOriginal], func(text json.RawMessage) (any, error) {
				other := leaf(text, func(string) {})
				return w.renderContext(&other)
			})
		}
		if err != nil {
			return nil, fmt.Errorf("rule %d: %w", i+1, err)
		}
		contexts = append(contexts, c)
	}
	out := map[string]any{"contexts": contexts}
	if v, ok := s.Extra[extraVersion]; ok {
		out[extraVersion] = v
	}
	return out, nil
}

func (w writer) renderContext(r *flagfile.SegmentRule) (any, error) {
	if r.Exclude {
		return nil, errors.New(`"exclude" does not exist in a contextual bandit`)
	}
	out := map[string]any{}
	if r.If != nil {
		v, err := w.renderBase([]flagfile.Condition{*r.If})
		if err != nil {
			return nil, err
		}
		out["condition"] = v
	}
	for _, name := range []string{extraLeaf, extraWeights} {
		if v, ok := r.Extra[name]; ok {
			out[name] = v
		}
	}
	return out, nil
}

// renderFlag gives nil when the flag must not be sent.
func (w writer) renderFlag(key string, f *flagfile.Flag) (*nativeFeature, error) {
	if len(f.Requires) > 0 {
		return nil, errRequires
	}
	out := &nativeFeature{}
	var err error
	if f.Metadata != nil {
		if out.Metadata, err = json.Marshal(f.Metadata); err != nil {
			return nil, err
		}
	}
	if f.OffVariation != nil {
		if out.Default, err = value(f, *f.OffVariation); err != nil {
			return nil, err
		}
	}
	if f.Disable {
		// GrowthBook does not send a disabled feature. The SDKs then use the default value of the application.
		if f.OffVariation == nil {
			return nil, nil //nolint:nilnil // documented above
		}
		return out, nil
	}
	if out.Rules, err = w.renderRules(key, f, f.Targeting); err != nil {
		return nil, err
	}
	for i := range out.Rules {
		if err := w.restoreRule(key, &out.Rules[i]); err != nil {
			return nil, fmt.Errorf("rule %d: %w", i+1, err)
		}
	}
	switch r := f.DefaultRule; {
	case r == nil:
	case r.If != nil:
		return nil, errors.New("the default rule cannot have a condition")
	case r.Split != nil:
		last, err := w.renderRule(key, f, r)
		if err != nil {
			return nil, fmt.Errorf("default rule: %w", err)
		}
		out.Rules = append(out.Rules, *last)
	case r.Variation != nil:
		if out.Default, err = value(f, *r.Variation); err != nil {
			return nil, err
		}
	default:
		out.Default = nil
	}
	return out, nil
}

// renderRules does not use the original texts of the rules.
func (w writer) renderRules(key string, f *flagfile.Flag, rules []flagfile.Rule) ([]nativeRule, error) {
	out := make([]nativeRule, 0, len(rules))
	for i := range rules {
		r, err := w.renderRule(key, f, &rules[i])
		if err != nil {
			return nil, fmt.Errorf("rule %d: %w", i+1, err)
		}
		r.original = rules[i].Extra[extraOriginal]
		out = append(out, *r)
	}
	return foldGates(out), nil
}

// foldGates puts the gates back in the rule that follows them. The answers are the same with separate rules, but the
// SDKs would evaluate a prerequisite several times: applications see it with tracking and sticky buckets.
func foldGates(rules []nativeRule) []nativeRule {
	var out []nativeRule
	for i := len(rules) - 1; i >= 0; i-- {
		if len(out) == 0 || !foldGate(&rules[i], &out[len(out)-1]) {
			out = append(out, rules[i])
		}
	}
	slices.Reverse(out)
	return out
}

func foldGate(gate, next *nativeRule) bool {
	last := len(gate.Parents) - 1
	if last < 0 || !gate.Parents[last].Gate || gate.original != nil || gate.ID != next.ID || len(next.Parents) <= last {
		return false
	}
	for i, p := range gate.Parents {
		if p.ID != next.Parents[i].ID || !bytes.Equal(p.Condition, next.Parents[i].Condition) {
			return false
		}
	}
	next.Parents[last].Gate = true
	return true
}

func value(f *flagfile.Flag, name string) (json.RawMessage, error) {
	v, ok := f.Variations[name]
	if !ok {
		return nil, fmt.Errorf("variation %q does not exist", name)
	}
	texts, _ := f.Extra[extraOriginal].(map[string]any)
	return json.Marshal(restore(v, texts[name], true))
}

func (w writer) renderRule(key string, f *flagfile.Flag, r *flagfile.Rule) (*nativeRule, error) {
	if r.OnMiss != "" || r.Flag != "" {
		return nil, errors.New(`"onMiss" and "flag" do not exist in GrowthBook`)
	}
	out := &nativeRule{ID: r.Name}
	var conditions []flagfile.Condition
	if r.If != nil {
		conditions = conjuncts(*r.If)
	}
	if err := w.renderParents(out, r, &conditions); err != nil {
		return nil, err
	}
	if gate := len(out.Parents) > 0 && out.Parents[len(out.Parents)-1].Gate; gate {
		return out, nil
	}
	var filters []flagfile.Condition
	conditions = slices.DeleteFunc(slices.Clone(conditions), func(c flagfile.Condition) bool {
		if c.Op == opInRange {
			filters = append(filters, c)
		}
		return c.Op == opInRange
	})
	if len(conditions) > 0 {
		v, err := w.renderBase(conditions)
		if err != nil {
			return nil, err
		}
		if out.Condition, err = json.Marshal(v); err != nil {
			return nil, err
		}
	}
	if err := renderServed(out, key, f, r); err != nil {
		return nil, err
	}
	return out, renderFilters(out, filters)
}

// renderParents takes the prerequisites out of the conditions.
func (w writer) renderParents(out *nativeRule, r *flagfile.Rule, conditions *[]flagfile.Condition) error {
	var rest []flagfile.Condition
	list := *conditions
	for i, c := range list {
		gate := false
		if c.Op == "" && c.Not != nil && c.Not.Op == opPrerequisite {
			if gate = i == len(list)-1 && len(rest) == 0 && r.Variation == nil && r.Split == nil; !gate {
				return fmt.Errorf(`operator %q: "not" is only possible in the last condition of a rule that serves nothing`,
					opPrerequisite)
			}
			c = *c.Not
		}
		if c.Op != opPrerequisite {
			rest = append(rest, c)
			continue
		}
		parent := nativeParent{ID: c.Attribute, Gate: gate}
		v, err := w.renderBase(c.All)
		if err != nil {
			return err
		}
		if parent.Condition, err = json.Marshal(v); err != nil {
			return err
		}
		out.Parents = append(out.Parents, parent)
	}
	*conditions = rest
	return nil
}

func renderFilters(out *nativeRule, list []flagfile.Condition) error {
	filters := make([]nativeFilter, 0, len(list))
	for _, c := range list {
		// The compilation checks everything.
		if _, err := compileInRange(&c); err != nil {
			return err
		}
		filter := nativeFilter{Attribute: c.Split.Attribute, Version: version(c.Split), Ranges: [][2]float64{}}
		if c.Split.Salt != "" || c.Split.Extra[extraNoSeed] != true {
			filter.Seed = &c.Split.Salt
		}
		for _, v := range c.Values {
			r, err := spanOf(v)
			if err != nil {
				return err
			}
			filter.Ranges = append(filter.Ranges, [2]float64{r.from, r.to})
		}
		filters = append(filters, filter)
	}
	if len(filters) == 1 && len(out.Variations)+len(out.Contextual) > 0 {
		// Written as a namespace when it is one: older SDKs do not know the filters.
		f := filters[0]
		id, ok := "", false
		if f.Seed != nil {
			id, ok = strings.CutPrefix(*f.Seed, namespacePrefix)
		}
		if ok && f.Version == 1 && f.Attribute == out.Attribute && len(f.Ranges) == 1 {
			out.Namespace = &nativeNamespace{id, f.Ranges[0][0], f.Ranges[0][1]}
			return nil
		}
	}
	out.Filters = filters
	return nil
}

func version(s *flagfile.Split) int {
	if s.Method == methodV2 {
		return 2
	}
	return 1
}

func renderServed(out *nativeRule, key string, f *flagfile.Flag, r *flagfile.Rule) error {
	force := func(name string) error {
		var err error
		out.Force, err = value(f, name)
		return err
	}
	switch {
	case r.Split == nil && r.Variation == nil:
		// The default value of the application.
		out.Force = json.RawMessage("null")
		return nil
	case r.Split == nil:
		return force(*r.Variation)
	}
	s := r.Split
	c, err := newDialect().compileSplit(s, engine.Scope{Flag: key})
	if err != nil {
		return err
	}
	seed := key
	out.Attribute, out.Version = s.Attribute, version(s)
	if s.Extra[extraDefaultHash] == true && out.Version == 1 {
		out.Version = 0
	}
	out.Fallback, _ = s.Extra[extraFallback].(string)
	out.NoSticky = s.Extra[extraNoSticky] == true
	out.BucketVersion = whole(s.Extra[extraBucketVersion])
	out.MinBucketVersion = whole(s.Extra[extraMinVersion])
	if c.served == 1 {
		if r.Kind == kindExperiment || len(s.Buckets) > 1 || s.Buckets[0].Extra[extraPassthrough] != nil {
			return errors.New("an experiment needs two variations")
		}
		if s.Salt != seed {
			out.Seed = s.Salt
		}
		if c.fixed {
			out.Range = &[2]float64{c.spans[0].from, c.spans[0].to}
		} else {
			out.Coverage = &c.spans[0].to
		}
		return force(s.Buckets[0].Variation)
	}
	out.Key, _ = r.Extra[extraKey].(string)
	out.Name, _ = r.Extra[extraName].(string)
	out.Phase, _ = r.Extra[extraPhase].(string)
	if out.Key != "" {
		seed = out.Key
	}
	if s.Salt != seed {
		out.Seed = s.Salt
	}
	return renderExperiment(out, f, s, c)
}

func whole(v any) int {
	n, _ := plain(v).(float64)
	return int(n)
}

func renderExperiment(out *nativeRule, f *flagfile.Flag, s *flagfile.Split, c *split) error {
	if v, ok := s.Extra[extraCoverage]; ok {
		coverage, _ := plain(v).(float64)
		out.Coverage = &coverage
	}
	var variations []json.RawMessage
	meta, hasMeta := make([]nativeMeta, c.served), false
	for i, b := range s.Buckets {
		if c.fixed {
			out.Ranges = append(out.Ranges, [2]float64{c.spans[i].from, c.spans[i].to})
		} else {
			out.Weights = append(out.Weights, b.Weight)
		}
		if i >= c.served {
			continue
		}
		v, err := value(f, b.Variation)
		if err != nil {
			return err
		}
		variations = append(variations, v)
		meta[i].Key, _ = b.Extra[extraKey].(string)
		meta[i].Name, _ = b.Extra[extraName].(string)
		meta[i].Passthrough = b.Extra[extraPassthrough] == true
		hasMeta = hasMeta || meta[i] != nativeMeta{}
	}
	if hasMeta {
		out.Meta = meta
	}
	out.Bandit, _ = s.Extra[extraBandit].(string)
	if s.Extra[extraContextual] == true {
		out.Contextual = variations
	} else {
		out.Variations = variations
	}
	return nil
}
