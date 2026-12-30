package growthbook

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
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors"
)

// Kinds of rules.
const (
	kindExperiment = "experiment"
	// kindGate is a blocking prerequisite: when it is not met, the flag has no value.
	kindGate = "gate"
)

// Fields of File.Extra: parts of the payload that are not feature flags, only read by some SDKs. They are sent as
// they are.
const (
	extraExperiments  = "experiments"
	extraInterleaving = "interleavings"
)

// Fields of Rule.Extra, Split.Extra and Bucket.Extra used by the SDKs for tracking and for the sticky buckets.
const (
	extraKey           = "key"
	extraName          = "name"
	extraPhase         = "phase"
	extraFallback      = "fallbackAttribute"
	extraNoSticky      = "disableStickyBucketing"
	extraBucketVersion = "bucketVersion"
	extraMinVersion    = "minBucketVersion"
)

// Import implements vendors.Vendor.
func (Vendor) Import(raw []byte) (*flagfile.File, []vendors.Warning, error) {
	p, err := parseNative(raw)
	if err != nil {
		return nil, nil, fmt.Errorf("invalid GrowthBook payload: %w", err)
	}
	im := &importer{file: &flagfile.File{
		FormatVersion: flagfile.CurrentVersion,
		Source:        flagfile.Source{Vendor: Name},
		Extra:         map[string]any{},
		Segments:      map[string]*flagfile.Segment{},
		Flags:         map[string]*flagfile.Flag{},
	}}
	for id, group := range p.SavedGroups {
		im.savedGroup(id, group)
	}
	im.bandits(p.Bandits)
	w := newWriter(im.file)
	if err := im.keepSegments(w, p); err != nil {
		return nil, nil, err
	}
	for name, section := range map[string]json.RawMessage{
		extraExperiments: p.Experiments, extraInterleaving: p.Interleaving,
	} {
		switch v := decode(section).(type) {
		case nil:
			continue
		case []any:
			if len(v) == 0 {
				continue
			}
		case map[string]any:
			if len(v) == 0 {
				continue
			}
		}
		im.file.Extra[name] = decode(section)
		if text, keep := textToKeep(section, false); keep {
			original, _ := im.file.Extra[extraOriginal].(map[string]any)
			if original == nil {
				original = map[string]any{}
				im.file.Extra[extraOriginal] = original
			}
			original[name] = text
		}
		im.warn(vendors.Warning{Message: fmt.Sprintf("%q are not feature flags: they are sent to the SDKs unchanged, and "+
			"are not evaluated by this service", name)})
	}
	for key, f := range p.Features {
		if f == nil {
			im.warn(vendors.Warning{Flag: key, Message: "the feature is null: the SDKs do not know it, it is not imported"})
			continue
		}
		if err := im.feature(w, key, f); err != nil {
			return nil, nil, fmt.Errorf("flag %q: %w", key, err)
		}
	}
	slices.SortFunc(im.warnings, func(a, b vendors.Warning) int {
		return strings.Compare(a.Segment+"\x00"+a.Flag+"\x00"+a.Message, b.Segment+"\x00"+b.Flag+"\x00"+b.Message)
	})
	return im.file, slices.Compact(im.warnings), nil
}

type importer struct {
	file     *flagfile.File
	warnings []vendors.Warning
}

func (im *importer) warn(w vendors.Warning) { im.warnings = append(im.warnings, w) }

// isObject and isList look at the first character, like the SDK.
func isObject(raw json.RawMessage) bool { return bytes.HasPrefix(bytes.TrimSpace(raw), []byte("{")) }
func isList(raw json.RawMessage) bool   { return bytes.HasPrefix(bytes.TrimSpace(raw), []byte("[")) }

func (im *importer) savedGroup(id string, raw json.RawMessage) {
	warn := func(message string) { im.warn(vendors.Warning{Segment: id, Message: message}) }
	out := &flagfile.Segment{}
	im.file.Segments[id] = out
	list := func(kind string, values any, attribute *string) {
		in := flagfile.Condition{Op: "in"}
		in.Values, _ = plain(unordered(values)).([]any)
		keepValue(&in, values)
		if attribute != nil {
			setAttribute(&in, *attribute)
		}
		out.Extra = map[string]any{extraType: kind}
		out.Rules = []flagfile.SegmentRule{{If: &in}}
	}
	if isList(raw) {
		list(groupValues, read(raw), nil)
		return
	}
	// Without rule, it is a group that contains nobody, whatever the operator.
	out.Extra = map[string]any{extraType: groupCondition}
	var entry map[string]json.RawMessage
	if json.Unmarshal(raw, &entry) != nil || entry == nil {
		warn("the saved group is invalid: no condition using it matches")
		return
	}
	kind, _ := decode(entry["type"]).(string)
	switch kind {
	case groupList:
		if !isList(entry["values"]) {
			warn("the values are invalid: no condition using this saved group matches")
			return
		}
		attribute, ok := decode(entry["attributeKey"]).(string)
		if !ok {
			warn("the attribute is missing: only \"$inGroup\" and \"$notInGroup\" can use this saved group")
			list(groupList, read(entry["values"]), nil)
			return
		}
		list(groupList, read(entry["values"]), &attribute)
	case groupCondition:
		if !isObject(entry["condition"]) {
			warn("the condition is invalid: no condition using this saved group matches")
			return
		}
		c := conditionReader{warn: warn}.base(read(entry["condition"]))
		out.Rules = []flagfile.SegmentRule{{If: &c}}
	case groupRemote:
		out.Extra[extraType] = groupRemote
		if v, ok := decode(entry["attributeKey"]).(string); ok {
			out.Extra[extraAttribute] = v
		}
		if v, ok := decode(entry["valuesFrom"]).(string); ok {
			out.Extra[extraValuesFrom] = v
		}
		warn("remote saved group: the application gives its members to the SDK. This service only knows the attribute " +
			remoteIDs)
	default:
		out.Extra[extraType] = groupUnknownStart + kind
		warn(fmt.Sprintf("saved group of type %q: the SDK does not support it, its content is not imported", kind))
	}
}

// bandits imports the contextual bandits as segments. A definition that JS sees as false is like a missing one.
func (im *importer) bandits(raw json.RawMessage) {
	var definitions map[string]json.RawMessage
	if len(raw) == 0 || json.Unmarshal(raw, &definitions) != nil {
		return
	}
	for _, name := range slices.Sorted(maps.Keys(definitions)) {
		raw := definitions[name]
		if !isObject(raw) {
			switch v := decode(raw); v {
			case nil, false, 0.0, "":
				continue
			}
		}
		key := banditKeyPrefix + name
		for im.file.Segments[key] != nil {
			key += "'"
		}
		warn := func(message string) { im.warn(vendors.Warning{Segment: key, Message: message}) }
		out := &flagfile.Segment{Name: name, Extra: map[string]any{extraType: groupBandit}}
		im.file.Segments[key] = out
		var definition struct {
			Version  json.RawMessage `json:"banditVersion"`
			Contexts json.RawMessage `json:"contexts"`
		}
		if json.Unmarshal(raw, &definition) != nil {
			warn("the contextual bandit is invalid: the weights of the experiment are used")
			continue
		}
		if v, ok := wholeNumber(definition.Version); ok {
			out.Extra[extraVersion] = v
		}
		var contexts []json.RawMessage
		if json.Unmarshal(definition.Contexts, &contexts) != nil {
			continue
		}
		for _, c := range contexts {
			out.Rules = append(out.Rules, leaf(c, warn))
		}
	}
}

// unusableLeaf tells if a context has weights that do not suit the experiment.
func (im *importer) unusableLeaf(name string, variations int) bool {
	s := im.file.Segments[banditKeyPrefix+name]
	return s != nil && slices.ContainsFunc(s.Rules, func(r flagfile.SegmentRule) bool {
		list, _ := r.Extra[extraWeights].([]any)
		weights := make([]float64, len(list))
		for i, w := range list {
			weights[i], _ = w.(float64)
		}
		return list != nil && !validWeights(weights, variations)
	})
}

func wholeNumber(raw json.RawMessage) (float64, bool) {
	var i *int
	if len(raw) == 0 || json.Unmarshal(raw, &i) != nil || i == nil {
		return 0, false
	}
	return float64(*i), true
}

func leaf(raw json.RawMessage, warn func(string)) flagfile.SegmentRule {
	var c struct {
		Leaf      json.RawMessage `json:"leafId"`
		Condition json.RawMessage `json:"condition"`
		Weights   json.RawMessage `json:"weights"`
	}
	out := flagfile.SegmentRule{Extra: map[string]any{}}
	if json.Unmarshal(raw, &c) != nil {
		warn("a context is invalid: the users reaching it use the weights of the experiment")
		out.If = &flagfile.Condition{Op: opInvalid}
		return out
	}
	if v := read(c.Condition); v != nil {
		condition := conditionReader{warn: warn}.base(v)
		out.If = &condition
	}
	if v, ok := wholeNumber(c.Leaf); ok {
		out.Extra[extraLeaf] = v
	}
	var weights []float64
	if len(c.Weights) > 0 && json.Unmarshal(c.Weights, &weights) == nil {
		list := make([]any, len(weights))
		for i, w := range weights {
			list[i] = w
		}
		out.Extra[extraWeights] = list
	}
	if out.Extra[extraLeaf] == nil || out.Extra[extraWeights] == nil {
		warn("a context has no valid leafId or weights: its users use the weights of the experiment")
	}
	return out
}

// featureReader collects the variations of a flag while its rules are read.
type featureReader struct {
	*importer
	key   string
	flag  *flagfile.Flag
	names map[string][]string
	// odd is set when the last rule has a condition that JS may read in another way.
	odd bool
}

func (im *importer) featureReader(key string) *featureReader {
	return &featureReader{importer: im, key: key, names: map[string][]string{}, flag: &flagfile.Flag{
		Variations: map[string]any{},
	}}
}

func (im *importer) feature(w writer, key string, n *nativeFeature) error {
	f := im.featureReader(key)
	im.file.Flags[key] = f.flag
	if metadata, ok := decode(n.Metadata).(map[string]any); ok && len(metadata) > 0 {
		f.flag.Metadata = metadata
	}
	base := f.variation(n.Default, nil)
	f.flag.DefaultRule = &flagfile.Rule{Variation: &base}
	for i := range n.Rules {
		start := len(f.flag.Targeting)
		f.rule(i, &n.Rules[i])
		if err := f.keepRule(w, f.flag.Targeting[start:], n.Rules[i].text); err != nil {
			return fmt.Errorf("rule %d: %w", i+1, err)
		}
	}
	return nil
}

// variation gives the name of a value. Two buckets of a split need two names even for the same value: used contains
// the names that cannot be given again.
func (f *featureReader) variation(raw json.RawMessage, used []string) string {
	value := unordered(read(raw))
	id, keep := textToKeep(raw, true)
	for _, name := range f.names[id] {
		if !slices.Contains(used, name) {
			return name
		}
	}
	base := id
	switch v := value.(type) {
	case string:
		base = v
		if v == "" || len(v) > 40 {
			base = "text"
		}
	case []any, map[string]any:
		base = "json"
	}
	name := base
	for i := 2; ; i++ {
		if _, taken := f.flag.Variations[name]; !taken {
			break
		}
		name = base + "-" + strconv.Itoa(i)
	}
	f.flag.Variations[name] = value
	f.names[id] = append(f.names[id], name)
	if keep {
		if f.flag.Extra == nil {
			f.flag.Extra = map[string]any{extraOriginal: map[string]any{}}
		}
		f.flag.Extra[extraOriginal].(map[string]any)[name] = id //nolint:forcetypeassert,errcheck // set above
	}
	return name
}

//nolint:funlen // the parts of a rule, in the order of the evaluation
func (f *featureReader) rule(index int, n *nativeRule) {
	warn := func(message string) {
		f.warn(vendors.Warning{Flag: f.key, Message: fmt.Sprintf("rule %d: %s", index+1, message)})
	}
	f.odd = false
	reader := conditionReader{warn: warn, odd: &f.odd}
	var before []flagfile.Condition
	for _, p := range n.Parents {
		parent := flagfile.Condition{Op: opPrerequisite, Attribute: p.ID}
		if v := read(p.Condition); v != nil {
			parent.All = conjuncts(reader.base(v))
		}
		if p.Gate {
			f.flag.Targeting = append(f.flag.Targeting, flagfile.Rule{
				Name: n.ID, Kind: kindGate, If: together(append(slices.Clone(before), flagfile.Condition{Not: &parent})),
			})
		}
		before = append(before, parent)
	}
	gates := len(n.Parents) > 0 && n.Parents[len(n.Parents)-1].Gate
	never := func(why string) {
		warn(why)
		if !gates {
			// The prerequisites are still evaluated: a circular reference is an error. Without any, the rule is only
			// there to send it back to the SDKs.
			f.flag.Targeting = append(f.flag.Targeting, flagfile.Rule{
				Name: n.ID, If: together(append(before, flagfile.Condition{Op: opNever})),
			})
		}
	}
	variations := n.Variations
	if n.Contextual != nil {
		if variations != nil && n.Force == nil {
			warn("it has two lists of variations: the one of the SDKs without contextual bandits is only sent back to them")
		}
		variations = n.Contextual
	}
	switch {
	case n.Force != nil:
	case len(variations) == 0 && n.Contextual == nil:
		if !gates {
			never("it has no value to serve: the SDKs ignore it")
		}
		return
	case len(variations) < 2:
		never("an experiment needs two variations: the SDKs ignore it")
		return
	}
	if n.Version < 0 || n.Version > 2 {
		if n.Force == nil || n.Coverage != nil || n.Range != nil {
			never(fmt.Sprintf("the hash version %d does not exist: the SDKs ignore the rule", n.Version))
			return
		}
	}
	conditions := before
	for _, filter := range n.Filters {
		if filter.Version < 0 || filter.Version > 2 {
			never(fmt.Sprintf("the hash version %d of a filter does not exist: the SDKs ignore the rule", filter.Version))
			return
		}
		conditions = append(conditions, filterCondition(filter))
	}
	if n.Filters != nil && len(n.Filters) == 0 && n.Namespace != nil && n.Force == nil {
		warn("with an empty list of filters the JS SDK ignores the namespace, the Go SDK and this service do not")
	}
	if n.Ranges != nil && len(n.Ranges) == 0 && n.Force == nil {
		warn("with an empty list of ranges the JS SDK includes nobody, the Go SDK and this service use the weights")
	}
	if n.Tracks != nil {
		warn("\"tracks\" only exists in the answers of the remote evaluation: it is sent to the SDKs unchanged")
	}
	if n.Fallback != "" && !n.NoSticky {
		warn("the fallback attribute is only used with sticky buckets, by the SDKs that have them. This service does not")
	}
	if n.Force == nil && n.MinBucketVersion > n.BucketVersion && !n.NoSticky {
		warn("minBucketVersion is greater than bucketVersion: with sticky buckets, the SDKs serve a new user only once")
	}
	out := flagfile.Rule{Name: n.ID}
	if n.Force != nil {
		f.force(&out, n)
	} else {
		if n.Namespace != nil && len(n.Filters) == 0 {
			conditions = append(conditions, filterCondition(nativeFilter{
				Attribute: n.Attribute, Seed: flagfile.Ptr(namespacePrefix + n.Namespace.id), Version: 1,
				Ranges: [][2]float64{{n.Namespace.start, n.Namespace.end}},
			}))
		}
		f.experiment(&out, n, variations, warn)
	}
	if v := read(n.Condition); v != nil {
		conditions = append(conditions, conjuncts(reader.base(v))...)
	}
	out.If = together(conditions)
	f.flag.Targeting = append(f.flag.Targeting, out)
}

// namespacePrefix is added by the SDKs to the name of a namespace, which is then the seed of the first hash version.
const namespacePrefix = "__"

func filterCondition(n nativeFilter) flagfile.Condition {
	method := methodV2
	if n.Version == 1 {
		method = methodV1
	}
	out := flagfile.Condition{Op: opInRange, Split: &flagfile.Split{Method: method, Attribute: n.Attribute}}
	if n.Seed != nil {
		out.Split.Salt = *n.Seed
	} else {
		out.Split.Extra = map[string]any{extraNoSeed: true}
	}
	for _, r := range n.Ranges {
		out.Values = append(out.Values, pair(r))
	}
	return out
}

func pair(r [2]float64) any { return []any{r[0], r[1]} }

// conjuncts gives the conditions that must all match.
func conjuncts(c flagfile.Condition) []flagfile.Condition {
	if c.Op != "" || c.Not != nil || len(c.Any) > 0 {
		return []flagfile.Condition{c}
	}
	return c.All
}

func together(list []flagfile.Condition) *flagfile.Condition {
	switch len(list) {
	case 0:
		return nil
	case 1:
		return &list[0]
	}
	return &flagfile.Condition{All: slices.Clone(list)}
}

func (f *featureReader) force(out *flagfile.Rule, n *nativeRule) {
	name := f.variation(n.Force, nil)
	if n.Range == nil && n.Coverage == nil {
		out.Variation = &name
		return
	}
	b := flagfile.Bucket{Variation: name}
	if n.Range != nil {
		b.Extra = map[string]any{extraRange: pair(*n.Range)}
	} else {
		b.Weight = *n.Coverage
	}
	out.Split = f.split(n, f.key)
	out.Split.Buckets = []flagfile.Bucket{b}
}

// split gives everything but the buckets. seed is used when the rule has none.
func (f *featureReader) split(n *nativeRule, seed string) *flagfile.Split {
	out := &flagfile.Split{Method: methodV1, Attribute: n.Attribute, Salt: n.Seed}
	if n.Seed == "" {
		out.Salt = seed
	}
	extra := map[string]any{}
	switch n.Version {
	case 0:
		extra[extraDefaultHash] = true
	case 2:
		out.Method = methodV2
	}
	if n.Fallback != "" {
		extra[extraFallback] = n.Fallback
	}
	if n.NoSticky {
		extra[extraNoSticky] = true
	}
	if n.BucketVersion != 0 {
		extra[extraBucketVersion] = float64(n.BucketVersion)
	}
	if n.MinBucketVersion != 0 {
		extra[extraMinVersion] = float64(n.MinBucketVersion)
	}
	if len(extra) > 0 {
		out.Extra = extra
	}
	return out
}

func (f *featureReader) experiment(out *flagfile.Rule, n *nativeRule, variations []json.RawMessage, warn func(string)) {
	out.Kind = kindExperiment
	for name, v := range map[string]string{extraKey: n.Key, extraName: n.Name, extraPhase: n.Phase} {
		if v != "" {
			if out.Extra == nil {
				out.Extra = map[string]any{}
			}
			out.Extra[name] = v
		}
	}
	seed := n.Key
	if seed == "" {
		seed = f.key
	}
	s := f.split(n, seed)
	out.Split = s
	set := func(name string, value any) {
		if s.Extra == nil {
			s.Extra = map[string]any{}
		}
		s.Extra[name] = value
	}
	if n.Coverage != nil && len(n.Ranges) == 0 && *n.Coverage < 1 {
		set(extraCoverage, math.Max(0, *n.Coverage))
	}
	if n.Contextual != nil {
		set(extraContextual, true)
	}
	if n.Bandit != "" {
		set(extraBandit, n.Bandit)
		if f.unusableLeaf(n.Bandit, len(variations)) {
			warn("a context of the contextual bandit has not one valid weight per variation: like the Go SDK, its users " +
				"get the weights of the experiment, the JS SDK uses equal weights")
		}
	}
	weights := n.Weights
	if len(n.Ranges) == 0 && !validWeights(weights, len(variations)) {
		if len(weights) > 0 {
			warn("the weights are invalid: like the Go SDK, the variations get equal weights")
		}
		weights = make([]float64, len(variations))
		for i := range weights {
			weights[i] = 1 / float64(len(variations))
		}
	}
	switch {
	case len(n.Meta) > len(variations):
		warn("\"meta\" describes variations that do not exist: they are only sent back to the SDKs")
	case len(n.Meta) > 0 && len(n.Meta) < len(variations):
		warn("some variations have no \"meta\", which makes the JS SDK fail")
	}
	var used []string
	for i := range max(len(variations), len(n.Ranges)) {
		var b flagfile.Bucket
		extra := map[string]any{}
		if i < len(variations) {
			b.Variation = f.variation(variations[i], used)
			used = append(used, b.Variation)
			if i < len(n.Meta) {
				m := n.Meta[i]
				for name, v := range map[string]string{extraKey: m.Key, extraName: m.Name} {
					if v != "" {
						extra[name] = v
					}
				}
				if m.Passthrough {
					extra[extraPassthrough] = true
				}
			}
		}
		switch {
		case i < len(n.Ranges):
			extra[extraRange] = pair(n.Ranges[i])
		case len(n.Ranges) == 0:
			b.Weight = weights[i]
		}
		if len(extra) > 0 {
			b.Extra = extra
		}
		s.Buckets = append(s.Buckets, b)
	}
}
