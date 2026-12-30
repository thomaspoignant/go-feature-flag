package launchdarkly

import (
	"errors"
	"fmt"
	"slices"
	"strconv"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors"
)

// Kinds of rules that LaunchDarkly keeps apart from its targeting rules.
const (
	kindTarget           = "target"
	kindIncluded         = "included"
	kindExcluded         = "excluded"
	kindIncludedContexts = "includedContexts"
	kindExcludedContexts = "excludedContexts"
	kindUnbounded        = "unbounded"
)

// Operators added to the ones of LaunchDarkly.
const (
	opKey          = "key"          // the key of the context is one of the values
	opOtherKey     = "otherKey"     // same, but never true for a context that has only the kind "user"
	opMissingKind  = "missingKind"  // the context has no such kind
	opRollout      = "rollout"      // the context is within a percentage
	opSegmentMatch = "segmentMatch" // the context is in one of the segments
)

// Bucketing methods.
const (
	methodRollout    = "launchdarkly-rollout"
	methodExperiment = "launchdarkly-experiment"
)

// invalidPrefix marks a reference to a variation that does not exist. The flag then fails like in LaunchDarkly.
const invalidPrefix = "invalid:"

// Import implements vendors.Vendor.
func (Vendor) Import(raw []byte) (*flagfile.File, []vendors.Warning, error) {
	d, err := parseNative(raw)
	if err != nil {
		return nil, nil, fmt.Errorf("invalid LaunchDarkly document: %w", err)
	}
	if d.Flags == nil {
		return nil, nil, errors.New(`invalid LaunchDarkly document: no "flags"`)
	}
	im := importer{file: &flagfile.File{
		FormatVersion: flagfile.CurrentVersion,
		Source:        flagfile.Source{Vendor: Name},
		Segments:      map[string]*flagfile.Segment{},
		Flags:         map[string]*flagfile.Flag{},
	}, names: map[string][]string{}}
	for key, f := range d.Flags {
		if f != nil && !f.Deleted {
			im.names[key] = variationNames(f.Variations)
		}
	}
	for key, s := range d.Segments {
		if s != nil && !s.Deleted {
			im.file.Segments[key] = im.segment(key, s)
		}
	}
	for key, f := range d.Flags {
		if f != nil && !f.Deleted {
			im.file.Flags[key] = im.flag(key, f)
		}
	}
	slices.SortFunc(im.warnings, func(a, b vendors.Warning) int {
		return compareStrings(a.Segment+a.Flag+a.Message, b.Segment+b.Flag+b.Message)
	})
	return im.file, im.warnings, nil
}

type importer struct {
	file     *flagfile.File
	names    map[string][]string
	warnings []vendors.Warning
}

func compareStrings(a, b string) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// variationNames gives readable names: the value itself when it is a boolean or a short string, else its position.
func variationNames(values []any) []string {
	names, used := make([]string, len(values)), map[string]bool{}
	for i, v := range values {
		name := ""
		switch t := v.(type) {
		case bool:
			name = strconv.FormatBool(t)
		case string:
			if readable(t) {
				name = t
			}
		}
		if name == "" || used[name] {
			name = "variation-" + strconv.Itoa(i)
		}
		for used[name] {
			name += "-bis"
		}
		used[name], names[i] = true, name
	}
	return names
}

func readable(s string) bool {
	for _, c := range s {
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && c != '-' && c != '_' && c != '.' {
			return false
		}
	}
	return s != "" && len(s) <= 40
}

func (im *importer) name(flag string, index float64) string {
	i := int(index)
	if names := im.names[flag]; i >= 0 && i < len(names) {
		return names[i]
	}
	return invalidPrefix + strconv.Itoa(i)
}

func (im *importer) flag(key string, n *nativeFlag) *flagfile.Flag {
	f := &flagfile.Flag{
		Variations:     make(map[string]any, len(n.Variations)),
		VariationOrder: im.names[key],
		Disable:        !n.On,
		Extra:          map[string]any{"salt": n.Salt, "version": n.Version},
	}
	for i, v := range n.Variations {
		f.Variations[f.VariationOrder[i]] = v
	}
	if n.OffVariation != nil {
		f.OffVariation = flagfile.Ptr(im.name(key, *n.OffVariation))
	}
	for _, p := range n.Prerequisites {
		f.Requires = append(f.Requires, flagfile.Requirement{
			Flag: p.Key, Variations: []string{im.name(p.Key, p.Variation)},
		})
	}
	for _, t := range effectiveTargets(n) {
		f.Targeting = append(f.Targeting, flagfile.Rule{
			Kind: kindTarget, Variation: flagfile.Ptr(im.name(key, t.Variation)),
			If: &flagfile.Condition{Op: opKey, Kind: t.ContextKind, Values: anyStrings(t.Values)},
		})
	}
	for i := range n.Rules {
		r := im.serve(key, n.Rules[i].nativeServe)
		r.Name, r.If = n.Rules[i].ID, clauses(n.Rules[i].Clauses)
		if n.Rules[i].TrackEvents {
			r.Extra = map[string]any{"trackEvents": true}
		}
		f.Targeting = append(f.Targeting, r)
	}
	f.DefaultRule = flagfile.Ptr(im.serve(key, n.Fallthrough))
	im.extra(key, f, n)
	return f
}

func (im *importer) extra(key string, f *flagfile.Flag, n *nativeFlag) {
	set := func(name string, v any, defined bool) {
		if defined {
			f.Extra[name] = v
		}
	}
	set("clientSideAvailability", n.ClientSideAvailability, n.ClientSideAvailability != nil)
	set("clientSide", true, n.ClientSide)
	set("trackEvents", true, n.TrackEvents)
	set("trackEventsFallthrough", true, n.TrackEventsFallthrough)
	set("excludeFromSummaries", true, n.ExcludeFromSummaries)
	if n.DebugEventsUntilDate != nil {
		f.Extra["debugEventsUntilDate"] = *n.DebugEventsUntilDate
	}
	if n.SamplingRatio != nil {
		f.Extra["samplingRatio"] = *n.SamplingRatio
	}
	if n.Migration != nil {
		m := map[string]any{}
		for k, v := range n.Migration {
			m[k] = v
		}
		f.Extra["migration"] = m
	}
	for _, r := range f.Targeting {
		if r.Kind != kindTarget && r.Split != nil && len(r.Split.Buckets) == 0 {
			im.warnings = append(im.warnings, vendors.Warning{
				Flag: key, Message: "a rule serves nothing: LaunchDarkly returns an error, and so do we",
			})
		}
	}
}

// effectiveTargets resolves the two lists of LaunchDarkly: when contextTargets is present it decides the order, and
// its "user" entries without values stand for the entry of targets that has the same variation.
func effectiveTargets(n *nativeFlag) []nativeTarget {
	if len(n.ContextTargets) == 0 {
		return n.Targets
	}
	out := make([]nativeTarget, 0, len(n.ContextTargets))
	for _, t := range n.ContextTargets {
		if isUser(t.ContextKind) && len(t.Values) == 0 {
			for _, u := range n.Targets {
				if int(u.Variation) == int(t.Variation) {
					t.Values, t.ContextKind = u.Values, u.ContextKind
					break
				}
			}
		}
		out = append(out, t)
	}
	return out
}

func isUser(kind string) bool { return kind == "" || kind == userKind }

func (im *importer) serve(flag string, s nativeServe) flagfile.Rule {
	if s.Variation != nil {
		return flagfile.Rule{Variation: flagfile.Ptr(im.name(flag, *s.Variation))}
	}
	split := &flagfile.Split{Method: methodRollout}
	if s.Rollout != nil {
		if s.Rollout.Kind == "experiment" {
			split.Method = methodExperiment
		}
		split.Kind, split.Attribute = s.Rollout.ContextKind, s.Rollout.BucketBy
		if s.Rollout.Seed != nil {
			split.Seed = flagfile.Ptr(int64(*s.Rollout.Seed))
		}
		for _, w := range s.Rollout.Variations {
			b := flagfile.Bucket{Variation: im.name(flag, w.Variation), Weight: float64(int(w.Weight))}
			if w.Untracked {
				b.Extra = map[string]any{"untracked": true}
			}
			split.Buckets = append(split.Buckets, b)
		}
	}
	return flagfile.Rule{Split: split}
}

func clauses(list []nativeClause) *flagfile.Condition {
	if len(list) == 0 {
		return nil
	}
	c := &flagfile.Condition{All: make([]flagfile.Condition, 0, len(list))}
	for _, n := range list {
		op := n.Op
		if op == "" {
			op = "unknown" // like any unknown operator, it never matches
		}
		c.All = append(c.All, flagfile.Condition{
			Op: op, Kind: n.ContextKind, Attribute: n.Attribute, Values: n.Values, Negate: n.Negate,
		})
	}
	return c
}

func (im *importer) segment(key string, n *nativeSegment) *flagfile.Segment {
	s := &flagfile.Segment{Extra: map[string]any{"salt": n.Salt, "version": n.Version}}
	list := func(kind, op, contextKind string, values []string, exclude bool) {
		s.Rules = append(s.Rules, flagfile.SegmentRule{
			Kind: kind, Exclude: exclude,
			If: &flagfile.Condition{Op: op, Kind: contextKind, Values: anyStrings(values)},
		})
	}
	if n.Unbounded {
		im.warnings = append(im.warnings, vendors.Warning{Segment: key, Message: "big segment: its members are not in the " +
			"document sent to SDKs. Server SDKs keep reading them from their own store; evaluations made by this service " +
			"see only its rules"})
		rule := flagfile.SegmentRule{Kind: kindUnbounded, Exclude: true}
		if n.Generation != nil {
			rule.If = &flagfile.Condition{Op: opMissingKind, Kind: n.UnboundedContextKind}
			s.Extra["generation"] = *n.Generation
		}
		s.Extra["unboundedContextKind"] = n.UnboundedContextKind
		s.Rules = append(s.Rules, rule)
	} else {
		if len(n.Included) > 0 {
			list(kindIncluded, opKey, "", n.Included, false)
		}
		for _, t := range n.IncludedContexts {
			list(kindIncludedContexts, opOtherKey, t.ContextKind, t.Values, false)
		}
		if len(n.Excluded) > 0 {
			list(kindExcluded, opKey, "", n.Excluded, true)
		}
		for _, t := range n.ExcludedContexts {
			list(kindExcludedContexts, opOtherKey, t.ContextKind, t.Values, true)
		}
	}
	for _, r := range n.Rules {
		c := clauses(r.Clauses)
		if r.Weight != nil {
			if c == nil {
				c = &flagfile.Condition{}
			}
			c.All = append(c.All, flagfile.Condition{Op: opRollout, Split: &flagfile.Split{
				Method: methodRollout, Kind: r.RolloutContextKind, Attribute: r.BucketBy,
				Buckets: []flagfile.Bucket{{Weight: float64(int(*r.Weight))}},
			}})
		}
		s.Rules = append(s.Rules, flagfile.SegmentRule{Name: r.ID, If: c})
	}
	return s
}

func anyStrings(list []string) []any {
	out := make([]any, len(list))
	for i, s := range list {
		out[i] = s
	}
	return out
}
