package launchdarkly

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
)

// Render implements vendors.Vendor.
func (Vendor) Render(file *flagfile.File) ([]byte, error) { return document(file, nil, 0) }

// RenderNext implements vendors.NextRenderer. SDKs ignore a change whose version is not higher than the one they have,
// even when the service restarted in between: the versions of the edited flags follow the time of the file.
func (Vendor) RenderNext(file *flagfile.File, previous []byte) ([]byte, error) {
	var minimum float64
	if !file.ModifiedAt.IsZero() {
		minimum = float64(file.ModifiedAt.Unix())
	}
	return document(file, readItems(previous), minimum)
}

// document renders a file. served is what the SDKs have until now, and minimum the lowest version of what changed.
func document(file *flagfile.File, served items, minimum float64) ([]byte, error) {
	d, err := render(file)
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	out.WriteString(`{"flags":`)
	err = writeItems(&out, d.Flags, served[kindFlags], minimum, func(f *nativeFlag) *float64 { return &f.Version })
	if err != nil {
		return nil, err
	}
	out.WriteString(`,"segments":`)
	version := func(s *nativeSegment) *float64 { return &s.Version }
	err = writeItems(&out, d.Segments, served[kindSegments], minimum, version)
	out.WriteByte('}')
	return bytes.Clone(out.Bytes()), err
}

func writeItems[T any](
	out *bytes.Buffer, list map[string]*T, served map[string][]byte, minimum float64, version func(*T) *float64,
) error {
	separator := byte('{')
	for _, key := range slices.Sorted(maps.Keys(list)) {
		item, v := list[key], version(list[key])
		old := served[key]
		*v = max(*v, minimum)
		wanted := *v
		if old != nil {
			*v = float64(itemVersion(old))
		}
		data, err := json.Marshal(item)
		if err == nil && old != nil && !bytes.Equal(data, old) {
			*v = max(wanted, *v+1)
			data, err = json.Marshal(item)
		}
		if err != nil {
			return fmt.Errorf("%q: %w", key, err)
		}
		out.WriteByte(separator)
		out.Write(quote(key))
		out.WriteByte(':')
		out.Write(data)
		separator = ','
	}
	if len(list) == 0 {
		out.WriteByte('{')
	}
	out.WriteByte('}')
	return nil
}

func render(file *flagfile.File) (*nativeData, error) {
	file, err := (&dialect{}).Resolve(file)
	if err != nil {
		return nil, err
	}
	d := &nativeData{Flags: map[string]*nativeFlag{}, Segments: map[string]*nativeSegment{}}
	for key, f := range file.Flags {
		n, err := renderFlag(file, key, f)
		if err != nil {
			return nil, fmt.Errorf("flag %q: %w", key, err)
		}
		d.Flags[key] = n
	}
	for key, s := range file.Segments {
		n, err := renderSegment(key, s)
		if err != nil {
			return nil, fmt.Errorf("segment %q: %w", key, err)
		}
		d.Segments[key] = n
	}
	return d, nil
}

// order lists the variations by index. A file written by hand can leave variationOrder out.
func order(f *flagfile.Flag) []string {
	if f == nil {
		return nil
	}
	if len(f.VariationOrder) > 0 {
		return f.VariationOrder
	}
	names := make([]string, 0, len(f.Variations))
	for n := range f.Variations {
		names = append(names, n)
	}
	slices.Sort(names)
	return names
}

func index(f *flagfile.Flag, name string) (float64, error) {
	if i := slices.Index(order(f), name); i >= 0 {
		return float64(i), nil
	}
	if rest, ok := strings.CutPrefix(name, invalidPrefix); ok {
		if i, err := strconv.Atoi(rest); err == nil {
			if i >= 0 && i < len(order(f)) {
				return 0, fmt.Errorf("%q now points to a variation that exists, use its name: %q", name, order(f)[i])
			}
			return float64(i), nil
		}
	}
	return 0, fmt.Errorf("variation %q does not exist", name)
}

func renderFlag(file *flagfile.File, key string, f *flagfile.Flag) (*nativeFlag, error) {
	n := &nativeFlag{
		Key: definedKey(key, f.Extra), On: !f.Disable, Salt: text(f.Extra, "salt"), Version: number(f.Extra, extraVersion, 1),
		ClientSide: flagged(f.Extra, "clientSide"), TrackEvents: flagged(f.Extra, "trackEvents"),
		TrackEventsFallthrough: flagged(f.Extra, "trackEventsFallthrough"),
		ExcludeFromSummaries:   flagged(f.Extra, "excludeFromSummaries"),
		Targets:                []nativeTarget{}, ContextTargets: []nativeTarget{},
		Rules: []nativeRule{}, Prerequisites: []nativePrereq{}, Variations: []any{},
	}
	n.ClientSideAvailability, _ = f.Extra["clientSideAvailability"].(map[string]any)
	n.DebugEventsUntilDate = optional(f.Extra, "debugEventsUntilDate")
	n.SamplingRatio = optional(f.Extra, "samplingRatio")
	if m, ok := f.Extra["migration"].(map[string]any); ok {
		n.Migration = map[string]float64{}
		for k := range m {
			n.Migration[k] = number(m, k, 0)
		}
	}
	for _, name := range order(f) {
		v, ok := f.Variations[name]
		if !ok {
			return nil, fmt.Errorf("variationOrder contains %q, which is not a variation", name)
		}
		n.Variations = append(n.Variations, sameForm(v, f.Extra))
	}
	if len(n.Variations) != len(f.Variations) {
		return nil, fmt.Errorf("variationOrder must contain the %d variations", len(f.Variations))
	}
	if f.OffVariation != nil {
		i, err := index(f, *f.OffVariation)
		if err != nil {
			return nil, err
		}
		n.OffVariation = &i
	}
	for _, r := range f.Requires {
		if len(r.Variations) != 1 {
			return nil, fmt.Errorf("requirement on %q: LaunchDarkly needs exactly one variation", r.Flag)
		}
		i, err := index(file.Flags[r.Flag], r.Variations[0])
		if err != nil {
			return nil, fmt.Errorf("requirement on %q: %w", r.Flag, err)
		}
		n.Prerequisites = append(n.Prerequisites, nativePrereq{Key: r.Flag, Variation: i})
	}
	if err := renderRules(n, f); err != nil {
		return nil, err
	}
	if f.DefaultRule != nil {
		serve, err := renderServe(f, f.DefaultRule)
		if err != nil {
			return nil, fmt.Errorf("default rule: %w", err)
		}
		n.Fallthrough = serve
	}
	return n, nil
}

func renderRules(n *nativeFlag, f *flagfile.Flag) error {
	var targets []nativeTarget
	for i := range f.Targeting {
		r := &f.Targeting[i]
		serve, err := renderServe(f, r)
		if err != nil {
			return fmt.Errorf("rule %d: %w", i+1, err)
		}
		if r.Kind == kindTarget {
			if len(n.Rules) > 0 {
				return fmt.Errorf("rule %d: targets must come before the other rules", i+1)
			}
			if !keysOnly(r.If, opKey) || serve.Variation == nil {
				return fmt.Errorf("rule %d: a target needs a %q condition and a variation", i+1, opKey)
			}
			values, err := stringValues(r.If.Values)
			if err != nil {
				return fmt.Errorf("rule %d: %w", i+1, err)
			}
			targets = append(targets, nativeTarget{ContextKind: r.If.Kind, Values: values, Variation: *serve.Variation})
			continue
		}
		c, err := renderClauses(r.If, f.Extra)
		if err != nil {
			return fmt.Errorf("rule %d: %w", i+1, err)
		}
		n.Rules = append(n.Rules, nativeRule{
			nativeServe: serve, ID: r.Name, Clauses: c, TrackEvents: flagged(r.Extra, "trackEvents"),
		})
	}
	renderTargets(n, targets)
	return nil
}

// renderTargets fills "targets" for the SDKs that only know users, and "contextTargets" when other kinds are used. A
// "user" entry of contextTargets has no values: it refers to the first entry of targets having the same variation.
func renderTargets(n *nativeFlag, targets []nativeTarget) {
	if !slices.ContainsFunc(targets, func(t nativeTarget) bool { return !isUser(t.ContextKind) }) {
		n.Targets = append(n.Targets, targets...)
		return
	}
	first := map[int]int{}      // variation -> position in n.Targets
	taken := map[string]bool{}  // users that already have a variation
	otherKind := map[int]bool{} // variations whose list is followed by one of another kind
	for _, t := range targets {
		if !isUser(t.ContextKind) {
			n.ContextTargets = append(n.ContextTargets, t)
			for v := range first {
				otherKind[v] = true
			}
			continue
		}
		left := slices.DeleteFunc(slices.Clone(t.Values), func(u string) bool { return taken[u] })
		for _, u := range left {
			taken[u] = true
		}
		variation := int(t.Variation)
		at, again := first[variation]
		ref := nativeTarget{ContextKind: userKind, Values: []string{}, Variation: t.Variation}
		switch {
		case !again:
			first[variation] = len(n.Targets)
			n.Targets = append(n.Targets, t)
			n.ContextTargets = append(n.ContextTargets, ref)
		case len(left) == 0:
		case !otherKind[variation]:
			n.Targets[at].Values = slices.Concat(n.Targets[at].Values, left)
		default:
			// The format has no place for this list. Only the Go SDK reads it here, the others ignore it.
			ref.Values = left
			n.ContextTargets = append(n.ContextTargets, ref)
		}
	}
}

func renderServe(f *flagfile.Flag, r *flagfile.Rule) (nativeServe, error) {
	if r.OnMiss != "" {
		return nativeServe{}, fmt.Errorf("onMiss does not exist in LaunchDarkly")
	}
	if r.Split == nil {
		if r.Variation == nil {
			return nativeServe{Rollout: &nativeRollout{Variations: []nativeWeight{}}}, nil
		}
		i, err := index(f, *r.Variation)
		return nativeServe{Variation: &i}, err
	}
	out := &nativeRollout{
		ContextKind: r.Split.Kind, BucketBy: r.Split.Attribute, Variations: make([]nativeWeight, 0, len(r.Split.Buckets)),
	}
	switch r.Split.Method {
	case methodRollout:
	case methodExperiment:
		out.Kind = "experiment"
	default:
		return nativeServe{}, fmt.Errorf("unknown bucketing method %q", r.Split.Method)
	}
	if r.Split.Seed != nil {
		out.Seed = flagfile.Ptr(float64(*r.Split.Seed))
	}
	for _, b := range r.Split.Buckets {
		i, err := index(f, b.Variation)
		if err != nil {
			return nativeServe{}, err
		}
		out.Variations = append(out.Variations, nativeWeight{
			Variation: i, Weight: b.Weight, Untracked: flagged(b.Extra, "untracked"),
		})
	}
	return nativeServe{Rollout: out}, nil
}

func renderClauses(c *flagfile.Condition, extra map[string]any) ([]nativeClause, error) {
	out := []nativeClause{}
	if c == nil {
		return out, nil
	}
	list := c.All
	if c.Op != "" {
		list = []flagfile.Condition{*c}
	}
	if len(c.Any) > 0 || c.Not != nil {
		return nil, fmt.Errorf(`LaunchDarkly rules only support a list of conditions in "all"`)
	}
	for _, leaf := range list {
		switch leaf.Op {
		case "", opKey, opOtherKey, opMissingKind, opRollout:
			return nil, fmt.Errorf("condition %q cannot be used here", leaf.Op)
		}
		values, _ := sameForm(withDigits(leaf), extra).([]any)
		if values == nil {
			values = []any{}
		}
		out = append(out, nativeClause{
			ContextKind: leaf.Kind, Attribute: leaf.Attribute, Op: leaf.Op, Values: values, Negate: leaf.Negate,
		})
	}
	return out, nil
}

func renderSegment(key string, s *flagfile.Segment) (*nativeSegment, error) {
	n := &nativeSegment{
		Key: definedKey(key, s.Extra), Salt: text(s.Extra, "salt"), Version: number(s.Extra, extraVersion, 1),
		Included: []string{}, Excluded: []string{}, Rules: []nativeSegmentRule{},
	}
	for i := range s.Rules {
		if err := renderSegmentRule(n, s, &s.Rules[i]); err != nil {
			return nil, fmt.Errorf("rule %d: %w", i+1, err)
		}
	}
	return n, nil
}

func renderSegmentRule(n *nativeSegment, s *flagfile.Segment, r *flagfile.SegmentRule) error {
	if r.Kind == "" {
		return renderSegmentTargeting(n, r, s.Extra)
	}
	if r.Kind == kindUnbounded {
		if !r.Exclude {
			return fmt.Errorf("%q needs \"exclude: true\": this service does not know the members", r.Kind)
		}
		if r.If != nil && r.If.Op != opMissingKind {
			return fmt.Errorf("%q cannot have another condition than %q", r.Kind, opMissingKind)
		}
		n.Unbounded = true
		if kind, ok := s.Extra["unboundedContextKind"].(string); ok {
			n.UnboundedContextKind = &kind
		}
		n.Generation = optional(s.Extra, "generation")
		return nil
	}
	if len(n.Rules) > 0 {
		return fmt.Errorf("%q must come before the other rules", r.Kind)
	}
	op := opKey
	if r.Kind == kindIncludedContexts || r.Kind == kindExcludedContexts {
		op = opOtherKey
	}
	if !keysOnly(r.If, op) || (op == opKey && r.If.Kind != "") {
		// SDKs only receive the values of these lists: they would not see the rest of the condition.
		return fmt.Errorf("%q is a list of keys and needs the condition %q alone: remove \"kind\" from the rule to use "+
			"another condition", r.Kind, op)
	}
	values, err := stringValues(r.If.Values)
	if err != nil {
		return err
	}
	// LaunchDarkly always reads these four lists in this order.
	switch {
	case r.Kind == kindIncluded && !r.Exclude && len(n.IncludedContexts)+len(n.Excluded)+len(n.ExcludedContexts) == 0:
		n.Included = append(n.Included, values...)
	case r.Kind == kindIncludedContexts && !r.Exclude && len(n.Excluded)+len(n.ExcludedContexts) == 0:
		n.IncludedContexts = append(n.IncludedContexts, nativeSegmentTarget{ContextKind: r.If.Kind, Values: values})
	case r.Kind == kindExcluded && r.Exclude && len(n.ExcludedContexts) == 0:
		n.Excluded = append(n.Excluded, values...)
	case r.Kind == kindExcludedContexts && r.Exclude:
		n.ExcludedContexts = append(n.ExcludedContexts, nativeSegmentTarget{ContextKind: r.If.Kind, Values: values})
	default:
		return fmt.Errorf("%q is not at its place, the order is %s, %s, %s, %s",
			r.Kind, kindIncluded, kindIncludedContexts, kindExcluded, kindExcludedContexts)
	}
	return nil
}

// keysOnly tells if a condition is a plain list of keys.
func keysOnly(c *flagfile.Condition, op string) bool {
	return c != nil && c.Op == op && c.Attribute == "" && !c.Negate && c.Split == nil && c.Not == nil &&
		len(c.All)+len(c.Any) == 0
}

func renderSegmentTargeting(n *nativeSegment, r *flagfile.SegmentRule, extra map[string]any) error {
	if r.Exclude {
		return fmt.Errorf("only %q and %q can exclude", kindExcluded, kindExcludedContexts)
	}
	out, cond := nativeSegmentRule{ID: r.Name}, r.If
	if cond != nil && len(cond.All) > 0 {
		if last := cond.All[len(cond.All)-1]; last.Op == opRollout {
			if last.Split == nil || len(last.Split.Buckets) != 1 {
				return fmt.Errorf("a rollout needs one bucket")
			}
			out.Weight = flagfile.Ptr(last.Split.Buckets[0].Weight)
			out.BucketBy, out.RolloutContextKind = last.Split.Attribute, last.Split.Kind
			cond = &flagfile.Condition{All: cond.All[:len(cond.All)-1]}
		}
	}
	var err error
	out.Clauses, err = renderClauses(cond, extra)
	n.Rules = append(n.Rules, out)
	return err
}

func stringValues(list []any) ([]string, error) {
	out := make([]string, len(list))
	for i, v := range list {
		s, ok := v.(string)
		if !ok {
			return nil, fmt.Errorf("value %v is not a string, add quotes", v)
		}
		out[i] = s
	}
	return out, nil
}

// sameForm writes a value with the numbers in the form they had in the original document. The Go SDK misreads whole
// numbers of more than 64 bits written with all their digits, but not the ones written like 3e19; the other SDKs may
// give an integer in the first case and a decimal number in the second one.
func sameForm(v any, extra map[string]any) any {
	if !flagged(extra, extraExponents) {
		return v
	}
	return withExponents(v)
}

func withExponents(v any) any {
	switch t := v.(type) {
	case float64:
		if math.Abs(t) >= 1<<63 {
			return json.RawMessage(strconv.FormatFloat(t, 'e', -1, 64))
		}
	case []any:
		out := make([]any, len(t))
		for i, e := range t {
			out[i] = withExponents(e)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, e := range t {
			out[k] = withExponents(e)
		}
		return out
	}
	return v
}

// withDigits puts back the original digits of the numbers that are still in the condition.
func withDigits(c flagfile.Condition) []any {
	texts, _ := c.Extra[extraDigits].([]any)
	if len(texts) == 0 {
		return c.Values
	}
	values, left := slices.Clone(c.Values), slices.Clone(texts)
	for i, v := range values {
		at := slices.IndexFunc(left, func(t any) bool {
			text, _ := t.(string)
			n, err := strconv.ParseFloat(text, 64)
			return err == nil && n == v && json.Valid([]byte(text))
		})
		if at >= 0 {
			text, _ := left[at].(string)
			values[i] = json.Number(text)
			left = slices.Delete(left, at, at+1) // two numbers can be rounded to the same one
		}
	}
	return values
}

// definedKey is the key written in a definition. It can differ from the key used to find it, and the SDKs then use it
// to place users in a percentage and to notice circular references.
func definedKey(key string, extra map[string]any) string {
	if k, ok := extra["key"].(string); ok {
		return k
	}
	return key
}

//nolint:unparam // like flagged, optional and number
func text(m map[string]any, key string) string {
	s, _ := m[key].(string)
	return s
}

func flagged(m map[string]any, key string) bool {
	b, _ := m[key].(bool)
	return b
}

func optional(m map[string]any, key string) *float64 {
	switch v := m[key].(type) {
	case float64:
		return &v
	case int:
		return flagfile.Ptr(float64(v))
	}
	return nil
}

func number(m map[string]any, key string, missing float64) float64 {
	if v := optional(m, key); v != nil {
		return *v
	}
	return missing
}
