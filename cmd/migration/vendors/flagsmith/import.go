package flagsmith

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/big"
	"slices"
	"strconv"
	"strings"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors"
)

// Kinds of rules. In Flagsmith an identity override always wins, then the segment override of lowest priority.
const (
	kindIdentity = "identity"
	kindSegment  = "segment"
)

// Operators of the targeting rules. The segments use the operators of Flagsmith.
const (
	opIdentifier = "identifier" // the identifier of the user is one of the values
	opSegment    = "segment"    // the user is in the segment
	opUnknown    = "unknown"    // an operator Flagsmith does not know either: never true
)

const methodSplit = "flagsmith"

// Keys of the "extra" maps.
const (
	extraAPIKey = "apiKey"
	extraID     = "id"
	extraKey    = "key"
	// The name that conditions read, when it is not source.environment: only for a document without a name, because the
	// import command then writes a label there.
	extraEnvironmentName = "environmentName"
	extraServerOnly      = "serverKeyOnly"
	extraExperiment      = "experiment"
	extraHide            = "hideDisabledFlags"
	extraComposite       = "useIdentityCompositeKeyForHashing"
	// The order in which SDKs list the flags and the segments of a user, when it is not the one of the ids.
	extraFlagOrder    = "flagOrder"
	extraSegmentOrder = "segmentOrder"
	// The order of the identities, when one of them can be read as a list by the Go and Node SDKs.
	extraIdentityOrder = "identityOrder"
	// The traits of the document, by identity. Only the Node.js SDK reads them: it adds the ones of the application.
	extraIdentityTraits = "identityTraits"
	// On a segment rule: its priority in Flagsmith is the one of the rule before. The Python core and the Go SDK then use
	// the first segment of the list, and the Node.js SDK the one of lowest id.
	extraSamePriority = "samePriority"
	// On a default rule without split: the id of the feature state, kept when a condition reads $.features.<name>.key.
	extraStateKey = "stateKey"
)

// fieldDecimals is in the variations: the whole number "value" is written with decimals, like 5.0.
const fieldDecimals = "decimals"

// Import implements vendors.Vendor.
func (Vendor) Import(raw []byte) (*flagfile.File, []vendors.Warning, error) {
	env, err := parseNative(raw)
	if err != nil {
		return nil, nil, fmt.Errorf("invalid Flagsmith environment document: %w", err)
	}
	im := &importer{env: env, file: &flagfile.File{
		FormatVersion: flagfile.CurrentVersion,
		Source:        flagfile.Source{Vendor: Name, Project: env.Project.Name, Environment: env.Name},
		Extra:         environmentExtra(env),
		Segments:      map[string]*flagfile.Segment{},
		Flags:         map[string]*flagfile.Flag{},
	}}
	if err := im.run(); err != nil {
		return nil, nil, fmt.Errorf("invalid Flagsmith environment document: %w", err)
	}
	for _, m := range malformed(raw) {
		im.warn("", "", m)
	}
	slices.SortStableFunc(im.warnings, func(a, b vendors.Warning) int {
		return cmp.Compare(a.Segment+a.Flag+a.Message, b.Segment+b.Flag+b.Message)
	})
	return im.file, im.warnings, nil
}

// environmentExtra keeps the settings of the environment and of its project.
func environmentExtra(env *nativeEnvironment) map[string]any {
	hide := env.Project.HideDisabledFlags
	if env.HideDisabledFlags != nil {
		hide = *env.HideDisabledFlags
	}
	extra := map[string]any{
		extraAPIKey: env.APIKey, "environmentId": float64(env.ID), "projectId": float64(env.Project.ID),
		"updatedAt": env.UpdatedAt, extraHide: hide,
	}
	if env.Name == "" {
		extra[extraEnvironmentName] = ""
	}
	if env.CompositeKey != nil {
		extra[extraComposite] = *env.CompositeKey
	}
	if o := env.Project.Organisation; o != nil {
		extra["organisationId"], extra["organisation"] = float64(o.ID), o.Name
	}
	return extra
}

type importer struct {
	env        *nativeEnvironment
	file       *flagfile.File
	warnings   []vendors.Warning
	usesTraits bool
	readsKeys  bool
}

// override is a feature state that replaces the one of the environment.
type override struct {
	state      *nativeState
	segment    *nativeSegment
	priority   float64
	identities []string
}

func (im *importer) warn(flag, segment, message string) {
	im.warnings = append(im.warnings, vendors.Warning{Flag: flag, Segment: segment, Message: message})
}

func (im *importer) run() error {
	segments := map[string][]override{}
	im.sameSegments()
	for _, s := range im.env.Project.Segments {
		key := strconv.Itoa(s.ID)
		im.file.Segments[key] = im.segment(key, s)
		for _, fs := range s.States {
			o := override{state: fs, segment: s, priority: math.Inf(1)}
			if fs.Segment != nil {
				o.priority = 0
				if fs.Segment.Priority != nil {
					o.priority = *fs.Segment.Priority
				}
			}
			segments[fs.Feature.Name] = append(segments[fs.Feature.Name], o)
		}
	}
	identities := im.identities()
	states := map[string]*nativeState{}
	for _, fs := range im.env.FeatureStates {
		if states[fs.Feature.Name] != nil {
			im.warn(fs.Feature.Name, "", "defined twice: like in Flagsmith, the last definition is used")
		}
		states[fs.Feature.Name] = fs
	}
	for name, fs := range states {
		list := segments[name]
		slices.SortStableFunc(list, func(a, b override) int { return cmp.Compare(a.priority, b.priority) })
		f, err := im.flag(name, fs, append(identities[name], list...))
		if err != nil {
			return fmt.Errorf("feature %q: %w", name, err)
		}
		im.file.Flags[name] = f
	}
	for _, id := range im.env.Project.ServerOnlyIDs {
		for _, f := range im.file.Flags {
			if f.Extra[extraID] == float64(id) {
				f.Extra[extraServerOnly] = true
			}
		}
	}
	im.keepOrder()
	im.environmentWarnings()
	im.cycles()
	return nil
}

// sameSegments keeps the last definition of the segments having the same id, at the place of the first one.
func (im *importer) sameSegments() {
	places := map[int]int{}
	var list []*nativeSegment
	for _, s := range im.env.Project.Segments {
		i, ok := places[s.ID]
		if !ok {
			places[s.ID] = len(list)
			list = append(list, s)
			continue
		}
		im.warn("", strconv.Itoa(s.ID), "defined twice: like in Flagsmith, the last definition is used")
		list[i] = s
	}
	im.env.Project.Segments = list
}

// keepOrder remembers the order of the document.
func (im *importer) keepOrder() {
	var flags []string
	segments := make([]string, 0, len(im.env.Project.Segments))
	seen := map[string]bool{}
	for _, fs := range im.env.FeatureStates {
		if !seen[fs.Feature.Name] {
			seen[fs.Feature.Name] = true
			flags = append(flags, fs.Feature.Name)
		}
	}
	for _, s := range im.env.Project.Segments {
		segments = append(segments, strconv.Itoa(s.ID))
	}
	if !slices.Equal(flags, flagOrder(im.file)) {
		im.file.Extra[extraFlagOrder] = anyStrings(flags)
	}
	if !slices.Equal(segments, segmentOrder(im.file)) {
		im.file.Extra[extraSegmentOrder] = anyStrings(segments)
	}
}

func (im *importer) environmentWarnings() {
	if im.usesTraits {
		im.warn("", "", "segments read traits. Flagsmith remembers the traits of each identity; this service does not "+
			"store users. SDKs in local evaluation always send them, nothing changes. SDKs in remote evaluation must "+
			"send every trait used by a segment with each request: one sent only once before, or set from the dashboard "+
			"or another application, is seen as missing")
	}
	if im.env.CompositeKey != nil && !*im.env.CompositeKey {
		im.warn("", "", "use_identity_composite_key_for_hashing is off: the self-hosted server of Flagsmith may bucket "+
			"remote users on its internal database id, which is not in the document. Remote answers of percentage "+
			"splits and multivariate options are computed from the identifier and can differ")
	}
	if im.env.AllowClientTraits != nil && !*im.env.AllowClientTraits {
		im.warn("", "", "allow_client_traits is off: this setting is not applied, traits sent with a client key are used")
	}
	if o := im.env.Project.Organisation; o != nil && o.StopServingFlags {
		im.warn("", "", "stop_serving_flags is on: this setting is not applied, flags are served")
	}
}

// identities groups the identities having the same override of a feature. Their order does not matter: an identity
// is in one group only.
func (im *importer) identities() map[string][]override {
	last := map[string]int{}
	for i, id := range im.env.IdentityOverrides {
		if _, ok := last[id.Identifier]; ok {
			im.warn("", "", fmt.Sprintf("the identity %q is overridden twice: the last one is used", id.Identifier))
		}
		last[id.Identifier] = i
	}
	out := map[string][]override{}
	groups, known := map[string]int{}, map[string]any{}
	var order []any
	for i, id := range im.env.IdentityOverrides {
		if last[id.Identifier] != i {
			continue
		}
		if len(id.Traits) > 0 || len(id.Features) == 0 {
			traits := map[string]any{}
			for _, t := range id.Traits {
				traits[t.Key] = t.Value.v
			}
			known[id.Identifier] = traits
		}
		order = append(order, id.Identifier)
		seen := map[string]bool{}
		for _, fs := range id.Features {
			name := fs.Feature.Name
			if seen[name] {
				continue // the first one wins
			}
			seen[name] = true
			if len(fs.Options) > 0 {
				im.warn(name, "", "an identity override has multivariate options: like in Flagsmith, they are ignored")
			}
			value, err := json.Marshal([]any{name, fs.Enabled, fs.Value, fs.experiment()})
			if err != nil {
				value = []byte(name + strconv.Itoa(i))
			}
			if g, ok := groups[string(value)]; ok {
				out[name][g].identities = append(out[name][g].identities, id.Identifier)
				continue
			}
			groups[string(value)] = len(out[name])
			out[name] = append(out[name], override{state: fs, identities: []string{id.Identifier}})
		}
	}
	if len(known) > 0 {
		im.file.Extra[extraIdentityTraits] = known
	}
	if slices.ContainsFunc(order, isList) {
		im.file.Extra[extraIdentityOrder] = order
	}
	return out
}

func (im *importer) flag(name string, fs *nativeState, overrides []override) (*flagfile.Flag, error) {
	f := &flagfile.Flag{
		Variations: map[string]any{}, Extra: map[string]any{extraID: float64(fs.Feature.ID), "type": fs.Feature.Type},
	}
	base := "default"
	if len(fs.Options) > 0 {
		base = "control"
	}
	def, err := im.serve(name, f, base, "", fs)
	if err != nil {
		return nil, err
	}
	f.DefaultRule = &def
	if key := fs.hashKey(); im.readsKeys && def.Split == nil && key != "" {
		if def.Extra == nil {
			def.Extra = map[string]any{}
		}
		def.Extra[extraStateKey] = key
	}
	same := samePriority(overrides)
	for i, o := range overrides {
		if id := o.state.Feature.ID; id != fs.Feature.ID {
			im.warn(name, "", fmt.Sprintf("malformed document: the feature has two ids, %d is used and not %d", fs.Feature.ID,
				id))
		}
		var r flagfile.Rule
		if o.segment == nil {
			r, err = im.serve(name, f, fmt.Sprintf("override-%d", i+1), "", &nativeState{
				Feature: o.state.Feature, Enabled: o.state.Enabled, Value: o.state.Value, Metadata: o.state.Metadata,
			})
			r.Kind, r.If = kindIdentity, &flagfile.Condition{Op: opIdentifier, Values: anyStrings(o.identities)}
		} else {
			key := strconv.Itoa(o.segment.ID)
			r, err = im.serve(name, f, "segment-"+key, "segment-"+key+"-", o.state)
			r.Kind, r.Name = kindSegment, o.segment.Name
			r.If = &flagfile.Condition{Op: opSegment, Values: []any{key}}
			if same[i] && err == nil {
				if r.Extra == nil {
					r.Extra = map[string]any{}
				}
				r.Extra[extraSamePriority] = true
			}
		}
		if err != nil {
			return nil, err
		}
		f.Targeting = append(f.Targeting, r)
	}
	return f, nil
}

// samePriority finds the overrides having the priority of the one before, when the order of their ids is not the one of
// the document.
func samePriority(list []override) []bool {
	out := make([]bool, len(list))
	for start := 0; start < len(list); {
		end, sorted := start+1, true
		for ; end < len(list) && list[start].segment != nil && list[end].priority == list[start].priority; end++ {
			sorted = sorted && list[end-1].segment.ID <= list[end].segment.ID
		}
		for i := start + 1; i < end && !sorted; i++ {
			out[i] = true
		}
		start = end
	}
	return out
}

// add registers a variation: in Flagsmith an answer is a state and a value.
func (im *importer) add(flag string, f *flagfile.Flag, name string, enabled bool, value nativeValue) string {
	switch value.v.(type) {
	case map[string]any, []any:
		im.warn(flag, "", "malformed document: a value is an object or a list, the order of its keys is not kept")
	}
	if n, ok := value.v.(json.Number); ok {
		if i, ok := new(big.Int).SetString(n.String(), 10); !ok || !i.IsInt64() && !i.IsUint64() {
			im.warn(flag, "", fmt.Sprintf("the value %s needs more than 64 bits: only a flag file in JSON keeps its "+
				"last digits, one in YAML loses them", n))
		}
	}
	unique := name
	for i := 2; ; i++ {
		if _, ok := f.Variations[unique]; !ok {
			break
		}
		unique = fmt.Sprintf("%s-%d", name, i)
	}
	state := map[string]any{fieldEnabled: enabled, fieldValue: value.v}
	if value.decimals {
		state[fieldDecimals] = true
	}
	f.Variations[unique] = state
	f.VariationOrder = append(f.VariationOrder, unique)
	return unique
}

func (im *importer) serve(
	flag string, f *flagfile.Flag, name, prefix string, fs *nativeState,
) (flagfile.Rule, error) {
	r := flagfile.Rule{}
	if e := fs.experiment(); e != nil {
		r.Extra = map[string]any{extraExperiment: completeExperiment(e)}
	}
	control := im.add(flag, f, name, fs.Enabled, fs.Value)
	if len(fs.Options) == 0 {
		r.Variation = &control
		return r, nil
	}
	split := &flagfile.Split{Method: methodSplit, Salt: fs.hashKey()}
	if split.Salt == "" {
		return r, errors.New("a multivariate feature state has no id")
	}
	options := sortOptions(fs.Options)
	switch fs.ID.v.(type) {
	case nil, float64, json.Number:
	default:
		im.warn(flag, "", "malformed document: a django_id is not a number, the SDKs do not agree on the split")
	}
	if fs.ID.decimals || fs.ID.v == 0.0 {
		im.warn(flag, "", "malformed document: a django_id is 0 or has decimals, the SDKs do not agree on the split")
	}
	total := 0.0
	for i, o := range options {
		option := "option-" + strconv.Itoa(i+1)
		b := flagfile.Bucket{Weight: float64(o.Weight)}
		if key := o.Option.Key; key != nil {
			b.Extra = map[string]any{extraKey: *key}
			if *key != "" {
				option = *key
			}
		}
		b.Variation = im.add(flag, f, prefix+option, fs.Enabled, o.Option.Value)
		split.Buckets = append(split.Buckets, b)
		total += float64(o.Weight)
		if o.ID != nil && *o.ID == 0 {
			im.warn(flag, "", "malformed document: an option has the id 0, the SDKs do not agree on its place")
		}
		if o.Weight < 0 || o.Weight > 100 {
			im.warn(flag, "", fmt.Sprintf("malformed document: a percentage of %v is not between 0 and 100", float64(o.Weight)))
		}
	}
	if total > 100 {
		im.warn(flag, "", "the options add up to more than 100%: like in Flagsmith, the last ones get fewer users")
	}
	split.Buckets = append(split.Buckets, flagfile.Bucket{
		Variation: control, Weight: math.Max(0, math.Round((100-total)*1e6)/1e6),
	})
	r.Split = split
	return r, nil
}

// sortOptions puts the options in the order Flagsmith goes through them: by id, or by UUID read as a number. The ones
// without id are the last ones, like in the Go SDK; the others refuse the document.
func sortOptions(list []nativeOption) []nativeOption {
	type ranked struct {
		nativeOption
		rank *big.Int
	}
	all := make([]ranked, len(list))
	for i, o := range list {
		all[i] = ranked{o, new(big.Int)}
		if o.ID != nil && *o.ID != 0 {
			all[i].rank.SetInt64(int64(*o.ID))
			continue
		}
		digits := strings.ReplaceAll(o.UUID, "-", "")
		if digits == "" || !isHex(digits) {
			all[i].rank.SetInt64(math.MaxInt64)
			continue
		}
		all[i].rank.SetString(digits, 16)
	}
	slices.SortStableFunc(all, func(a, b ranked) int { return a.rank.Cmp(b.rank) })
	out := make([]nativeOption, len(all))
	for i := range all {
		out[i] = all[i].nativeOption
	}
	return out
}

func (im *importer) segment(key string, n *nativeSegment) *flagfile.Segment {
	s := &flagfile.Segment{Name: n.Name}
	if len(n.Rules) == 0 {
		return s // without a rule nobody is in the segment
	}
	list := make([]flagfile.Condition, len(n.Rules))
	for i := range n.Rules {
		list[i] = im.rule(key, &n.Rules[i])
	}
	cond := flagfile.Condition{All: list}
	if len(list) == 1 {
		cond = list[0]
	}
	s.Rules = []flagfile.SegmentRule{{If: &cond}}
	return s
}

// rule converts a rule: its type applies to its conditions, then to its sub-rules, and both must be true.
func (im *importer) rule(segment string, n *nativeRule) flagfile.Condition {
	conditions := make([]flagfile.Condition, 0, len(n.Conditions))
	rules := make([]flagfile.Condition, 0, len(n.Rules))
	for _, c := range n.Conditions {
		conditions = append(conditions, im.condition(segment, c))
	}
	for i := range n.Rules {
		rules = append(rules, im.rule(segment, &n.Rules[i]))
	}
	both := slices.Concat(conditions, rules)
	if len(both) == 0 {
		return flagfile.Condition{}
	}
	switch n.Type {
	case "ALL":
		return flagfile.Condition{All: both}
	case ruleAny:
		if len(conditions) > 0 && len(rules) > 0 {
			return flagfile.Condition{All: []flagfile.Condition{{Any: conditions}, {Any: rules}}}
		}
		return flagfile.Condition{Any: both}
	case "NONE":
	default:
		im.warn("", segment, fmt.Sprintf("malformed document: unknown type of rule %q, read as NONE like in the Go SDK. "+
			"The rule fails in Python and matches nobody in Node.js", n.Type))
	}
	return flagfile.Condition{Not: &flagfile.Condition{Any: both}}
}

func (im *importer) condition(segment string, n nativeCondition) flagfile.Condition {
	c := flagfile.Condition{Op: n.Operator, Attribute: n.Property}
	if c.Op == "" {
		c.Op = opUnknown
	}
	switch v := n.Value.(type) {
	case nil:
		if needsValue(c.Op) {
			c.Values = []any{""}
			im.warn("", segment, fmt.Sprintf("malformed document: a condition %q has no value, so some SDKs fail for every "+
				"flag; here the value is an empty text", c.Op))
		}
	case string:
		c.Values = []any{v}
	default:
		data, err := json.Marshal(v)
		if err != nil {
			data = nil
		}
		c.Values = []any{string(data)}
		im.warn("", segment, fmt.Sprintf("malformed document: the value %s of a condition is not a text; it is read "+
			"as one, but the SDKs do not agree", data))
	}
	if lower := strings.ToLower(c.Attribute); strings.HasPrefix(lower, "$.") && strings.Contains(lower, "key") &&
		(strings.Contains(lower, "features") || strings.ContainsAny(lower, "*?") || strings.Contains(lower, "..")) {
		im.readsKeys = true
	}
	for _, problem := range checkCondition(&c) {
		im.warn("", segment, problem)
	}
	if c.Op != opPercentage || c.Attribute != "" {
		p := parsePath(c.Attribute, false)
		if p == nil || p.names[0] == "identity" && p.names[1] == contextTraits {
			im.usesTraits = true
		}
	}
	return c
}

// cycles warns about the features that depend on each other through conditions on $.flags.
func (im *importer) cycles() {
	reads := map[string][]string{}
	for name, f := range im.file.Flags {
		for _, r := range f.Targeting {
			if r.Kind == kindSegment {
				reads[name] = append(reads[name], flagsRead(im.file.Segments[r.If.Values[0].(string)])...)
			}
		}
	}
	for start := range reads {
		seen, todo := map[string]bool{}, slices.Clone(reads[start])
		for len(todo) > 0 {
			next := todo[len(todo)-1]
			todo = todo[:len(todo)-1]
			if next == start {
				im.warn(start, "", "this feature depends on itself through conditions on $.flags. Flagsmith gives up on the "+
					"segments involved, in a way that depends on their order: the remote answer can differ. Remove the loop")
				break
			}
			if !seen[next] {
				seen[next] = true
				todo = append(todo, reads[next]...)
			}
		}
	}
}

func anyStrings(list []string) []any {
	out := make([]any, len(list))
	for i, s := range list {
		out[i] = s
	}
	return out
}
