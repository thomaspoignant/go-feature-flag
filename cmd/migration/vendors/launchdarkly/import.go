package launchdarkly

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strconv"
	"strings"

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

// extraExponents marks the flags and segments whose numbers of more than 64 bits are written with an exponent.
const extraExponents = "exponents"

// extraVersion is the version of a flag or a segment.
const extraVersion = "version"

// extraDigits has the original text of the numbers of a condition that a float64 cannot hold.
const extraDigits = "digits"

// invalidPrefix marks a reference to a variation that does not exist. The flag then fails like in LaunchDarkly.
const invalidPrefix = "invalid:"

// Import implements vendors.Vendor.
func (Vendor) Import(raw []byte) (*flagfile.File, []vendors.Warning, error) {
	raw, err := exactFields(raw)
	if err != nil {
		return nil, nil, fmt.Errorf("invalid LaunchDarkly document: %w", err)
	}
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
	all := readItems(raw)
	for key, f := range im.file.Flags {
		im.numbers(vendors.Warning{Flag: key}, all[kindFlags][key], f.Extra)
		im.incomplete(vendors.Warning{Flag: key}, all[kindFlags][key], reflect.TypeFor[nativeFlag]())
	}
	for key, s := range im.file.Segments {
		im.numbers(vendors.Warning{Segment: key}, all[kindSegments][key], s.Extra)
		im.incomplete(vendors.Warning{Segment: key}, all[kindSegments][key], reflect.TypeFor[nativeSegment]())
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

// incomplete warns about what LaunchDarkly always sends and is not there. This service always sends complete
// definitions, so the SDKs that could not start with the original document, or gave another answer than the Go one,
// now work.
func (im *importer) incomplete(w vendors.Warning, item []byte, t reflect.Type) {
	const maxShown = 5
	var paths []string
	missingFields(item, t, "", func(path string) { paths = append(paths, path) })
	if len(paths) == 0 {
		return
	}
	if n := len(paths) - maxShown; n > 0 {
		paths = append(paths[:maxShown], fmt.Sprintf("and %d more", n))
	}
	w.Message = "the definition is incomplete, " + strings.Join(paths, ", ") + " missing: this service completes it " +
		"like the Go SDK, but some other SDKs answer differently with the original definition, or cannot start"
	im.warnings = append(im.warnings, w)
}

// numbers remembers how the big numbers of a definition are written, and warns about what cannot be kept.
func (im *importer) numbers(w vendors.Warning, item []byte, extra map[string]any) {
	warn := func(message string) {
		w.Message = message
		im.warnings = append(im.warnings, w)
	}
	digits := false
	eachNumber(item, func(text string) {
		if hugeInteger(text) {
			digits = true
		} else if n, err := strconv.ParseFloat(text, 64); err == nil && math.Abs(n) >= 1<<63 {
			extra[extraExponents] = true
		}
	})
	if !digits {
		return
	}
	// Measured with the SDKs for Go, Python, Ruby, Node, Java, .NET, PHP and Rust.
	warn("it contains a whole number that does not fit in a signed 64-bit integer. Each SDK of LaunchDarkly still gets " +
		"its digits, and reads it as it did: the Go one gives another number, the Python and Ruby ones give every digit, " +
		"the other ones round it. The client-side and OpenFeature answers of this service have every digit")
	members(item, func(name string, values []byte) bool {
		if name != "variations" {
			return true
		}
		same := false
		eachNumber(values, func(text string) {
			value, err := flagfile.DecodeValue([]byte(text))
			_, kept := value.(json.Number)
			same = same || err == nil && hugeInteger(text) && !kept
		})
		if same && flagged(extra, extraExponents) {
			warn("whole numbers of more than 64 bits are written both with all their digits and with an exponent: the " +
				"SDKs will receive them all with an exponent")
		}
		return false
	})
}

// hugeInteger tells if a number is written with all its digits and does not fit in 64 bits.
func hugeInteger(text string) bool {
	if text == "" || strings.ContainsAny(text, ".eE") {
		return false
	}
	n, err := strconv.ParseFloat(text, 64)
	return err == nil && math.Abs(n) >= 1<<63
}

func (im *importer) warn(flag, message string) {
	im.warnings = append(im.warnings, vendors.Warning{Flag: flag, Message: message})
}

func (im *importer) flag(key string, n *nativeFlag) *flagfile.Flag {
	f := &flagfile.Flag{
		Variations:     make(map[string]any, len(n.Variations)),
		VariationOrder: im.names[key],
		Disable:        !n.On,
		Extra:          map[string]any{"salt": n.Salt, extraVersion: n.Version},
	}
	for i, v := range n.Variations {
		f.Variations[f.VariationOrder[i]] = v
	}
	if n.OffVariation != nil {
		f.OffVariation = flagfile.Ptr(im.name(key, *n.OffVariation))
	} else if f.Disable {
		f.Extra[flagfile.ExtraOffIsDefault] = true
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
	if ignoredTargets(n) {
		im.warn(key, "targets has two lists for the same variation: the Go SDK of LaunchDarkly only reads the first one, "+
			"its Rust SDK reads both; this service follows the Go SDK and the other lists are not kept")
	}
	if slices.ContainsFunc(n.ContextTargets, func(t nativeTarget) bool {
		return isUser(t.ContextKind) && len(t.Values) > 0
	}) {
		im.warn(key, "a list of users is in contextTargets: the Go SDK of LaunchDarkly reads it and its other SDKs "+
			"ignore it; this service follows the Go SDK")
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
	if n.Key != key {
		f.Extra["key"] = n.Key
		im.warn(key, fmt.Sprintf("its definition has another key, %q, that the SDKs use to place users; it is kept", n.Key))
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
			im.warn(key, "a rule serves nothing: LaunchDarkly returns an error, and so do we")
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

// ignoredTargets tells if targets has a second list for a variation that contextTargets refers to: the Go SDK only
// reads the first one.
func ignoredTargets(n *nativeFlag) bool {
	first := map[int]bool{}
	for _, t := range n.Targets {
		if first[int(t.Variation)] && len(t.Values) > 0 && len(n.ContextTargets) > 0 {
			return true
		}
		first[int(t.Variation)] = true
	}
	return false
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
		leaf := flagfile.Condition{Op: op, Kind: n.ContextKind, Attribute: n.Attribute, Negate: n.Negate}
		leaf.Values, leaf.Extra = splitDigits(n.Values)
		c.All = append(c.All, leaf)
	}
	return c
}

// splitDigits separates the numbers, as this service and the Go SDK read them, and the original digits of those that
// are not exact. SDKs like the Python one compare every digit.
func splitDigits(list clauseValues) ([]any, map[string]any) {
	var texts []any
	values := make([]any, len(list))
	for i, v := range list {
		values[i] = flagfile.Rounded(v)
		if n, ok := v.(json.Number); ok {
			texts = append(texts, n.String())
		}
	}
	if texts == nil {
		return values, nil
	}
	return values, map[string]any{extraDigits: texts}
}

func (im *importer) segment(key string, n *nativeSegment) *flagfile.Segment {
	s := &flagfile.Segment{Extra: map[string]any{"salt": n.Salt, extraVersion: n.Version}}
	if n.Key != key {
		s.Extra["key"] = n.Key
	}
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
			rule.If = &flagfile.Condition{Op: opMissingKind}
			if n.UnboundedContextKind != nil {
				rule.If.Kind = *n.UnboundedContextKind
			}
			s.Extra["generation"] = *n.Generation
		}
		if n.UnboundedContextKind != nil {
			// The Ruby SDK does not read an empty text like a missing one.
			s.Extra["unboundedContextKind"] = *n.UnboundedContextKind
		}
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
