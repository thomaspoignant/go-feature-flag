package flagsmith

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
)

// Render implements vendors.Vendor.
func (Vendor) Render(file *flagfile.File) ([]byte, error) {
	env, err := render(file)
	if err != nil {
		return nil, err
	}
	return json.Marshal(env) // #nosec G117 -- the document has the client-side key of the environment, which is public
}

func render(file *flagfile.File) (*nativeEnvironment, error) {
	file, err := dialect{}.Resolve(file)
	if err != nil {
		return nil, err
	}
	apiKey := text(file.Extra, extraAPIKey)
	if apiKey == "" {
		return nil, fmt.Errorf("extra.%s is missing: it is part of the bucketing of the users", extraAPIKey)
	}
	updated := text(file.Extra, "updatedAt")
	if _, err := time.Parse(time.RFC3339, updated); err != nil {
		updated = "2020-01-01T00:00:00Z" // SDKs refuse a document without a valid date
	}
	env := &nativeEnvironment{
		ID: integer(file.Extra, "environmentId"), Name: environmentName(file), APIKey: apiKey, UpdatedAt: updated,
		FeatureStates: []*nativeState{}, IdentityOverrides: []nativeIdentity{},
		Project: &nativeProject{
			ID: integer(file.Extra, "projectId"), Name: file.Source.Project, HideDisabledFlags: flagged(file.Extra, extraHide),
			Organisation: &nativeOrganisation{
				ID: integer(file.Extra, "organisationId"), Name: text(file.Extra, "organisation"),
			},
			Segments: []*nativeSegment{},
		},
	}
	if v, ok := file.Extra[extraComposite].(bool); ok {
		env.CompositeKey = &v
	}
	segments, places := map[string]*nativeSegment{}, map[string]int{}
	for i, key := range segmentOrder(file) {
		places[key] = i
		s, err := renderSegment(key, file.Segments[key])
		if err != nil {
			return nil, fmt.Errorf("segment %q: %w", key, err)
		}
		segments[key] = s
		env.Project.Segments = append(env.Project.Segments, s)
	}
	ids := featureIDs(file)
	identities := map[string]*nativeIdentity{}
	for _, name := range flagOrder(file) {
		r := renderer{places: places, flag: file.Flags[name], feature: &nativeFeature{
			ID: ids[name], Name: name, Type: text(file.Flags[name].Extra, "type"),
		}}
		if flagged(r.flag.Extra, extraServerOnly) {
			env.Project.ServerOnlyIDs = append(env.Project.ServerOnlyIDs, ids[name])
		}
		fs, err := r.run(segments, identities, apiKey)
		if err != nil {
			return nil, fmt.Errorf("flag %q: %w", name, err)
		}
		env.FeatureStates = append(env.FeatureStates, fs)
	}
	known, _ := file.Extra[extraIdentityTraits].(map[string]any)
	for id, v := range known {
		if identities[id] == nil {
			identities[id] = newIdentity(apiKey, id)
		}
		traits, _ := v.(map[string]any)
		for _, key := range slices.Sorted(maps.Keys(traits)) {
			identities[id].Traits = append(identities[id].Traits, nativeTrait{Key: key, Value: nativeValue{v: traits[key]}})
		}
	}
	for _, id := range identityOrder(file, slices.Sorted(maps.Keys(identities))) {
		env.IdentityOverrides = append(env.IdentityOverrides, *identities[id])
	}
	return env, nil
}

// environmentName is the name that the conditions of the segments read.
func environmentName(file *flagfile.File) string {
	if name, ok := file.Extra[extraEnvironmentName].(string); ok {
		return name
	}
	return file.Source.Environment
}

// flagOrder gives the names of the flags in the order of the document: the ones of the list of the file, then the
// others by id.
func flagOrder(file *flagfile.File) []string {
	ids := featureIDs(file)
	return listed(file.Extra[extraFlagOrder], slices.SortedFunc(maps.Keys(file.Flags), func(a, b string) int {
		return cmp.Or(cmp.Compare(ids[a], ids[b]), strings.Compare(a, b))
	}))
}

// segmentOrder does the same with the keys of the segments.
func segmentOrder(file *flagfile.File) []string {
	return listed(file.Extra[extraSegmentOrder], slices.SortedFunc(maps.Keys(file.Segments), func(a, b string) int {
		x, _ := strconv.Atoi(a) // the keys that are not numbers are refused later
		y, _ := strconv.Atoi(b)
		return cmp.Or(cmp.Compare(x, y), strings.Compare(a, b))
	}))
}

// isList tells if the Go and Node SDKs can read an identifier as several: they put the ones having the same override in
// one text, with commas or as a JSON list, and the first text with the user wins.
func isList(id any) bool {
	s, _ := id.(string)
	return strings.HasPrefix(strings.TrimSpace(s), "[") || strings.Contains(s, ",")
}

// identityOrder keeps the order of the identities when it changes the answers of these SDKs: the one of the list of the
// file, then the one of the rules.
func identityOrder(file *flagfile.File, ids []string) []string {
	if !slices.ContainsFunc(ids, func(id string) bool { return isList(id) }) {
		return ids
	}
	var order []any
	seen := map[any]bool{}
	add := func(list []any) {
		for _, id := range list {
			if _, ok := id.(string); ok && !seen[id] {
				seen[id], order = true, append(order, id)
			}
		}
	}
	kept, _ := file.Extra[extraIdentityOrder].([]any)
	add(kept)
	for _, name := range flagOrder(file) {
		for _, r := range file.Flags[name].Targeting {
			if targetsIdentities(&r) {
				add(r.If.Values)
			}
		}
	}
	return listed(order, ids)
}

// listed puts the names of a list first.
func listed(list any, names []string) []string {
	first, _ := list.([]any)
	if len(first) == 0 {
		return names
	}
	rank := make(map[string]int, len(first))
	for i, v := range first {
		if name, ok := v.(string); ok {
			rank[name] = i - len(first)
		}
	}
	slices.SortStableFunc(names, func(a, b string) int { return cmp.Compare(rank[a], rank[b]) })
	return names
}

// featureIDs gives an id to the flags added by hand: the SDKs see a feature without one as unknown.
func featureIDs(file *flagfile.File) map[string]int {
	out, highest := make(map[string]int, len(file.Flags)), 0
	for name, f := range file.Flags {
		out[name] = integer(f.Extra, extraID)
		highest = max(highest, out[name])
	}
	used := map[int]bool{}
	for _, name := range slices.Sorted(maps.Keys(file.Flags)) {
		if out[name] <= 0 || used[out[name]] {
			highest++
			out[name] = highest
		}
		used[out[name]] = true
	}
	return out
}

func newIdentity(apiKey, id string) *nativeIdentity {
	return &nativeIdentity{
		Identifier: id, Environment: apiKey, Composite: apiKey + "_" + id, Traits: []nativeTrait{},
		CreatedDate: "2020-01-01T00:00:00Z", UUID: uuid("identity", apiKey, id), Features: []*nativeState{},
	}
}

type renderer struct {
	// places gives the place of each segment in the document.
	places  map[string]int
	flag    *flagfile.Flag
	feature *nativeFeature
}

func (r *renderer) run(
	segments map[string]*nativeSegment, identities map[string]*nativeIdentity, apiKey string,
) (*nativeState, error) {
	f := r.flag
	if len(f.Requires) > 0 {
		return nil, errors.New("requires does not exist in Flagsmith, use a segment that reads the other flag")
	}
	if f.DefaultRule == nil || f.DefaultRule.If != nil {
		return nil, errors.New("a default rule without condition is needed")
	}
	fs, err := r.state(f.DefaultRule)
	if err != nil {
		return nil, fmt.Errorf("default rule: %w", err)
	}
	priority, before := 0.0, ""
	for i := range f.Targeting {
		rule := &f.Targeting[i]
		o, err := r.state(rule)
		if err != nil {
			return nil, fmt.Errorf("rule %d: %w", i+1, err)
		}
		values, err := conditionValues(rule.If)
		if err != nil {
			return nil, fmt.Errorf("rule %d: %w", i+1, err)
		}
		if rule.If.Op == opSegment {
			s := segments[values[0]]
			if s == nil || len(values) != 1 {
				return nil, fmt.Errorf("rule %d: one existing segment is needed", i+1)
			}
			// The same priority as the rule before only gives the order of the file when their segments have this order.
			if before != "" && (!flagged(rule.Extra, extraSamePriority) || r.places[before] > r.places[values[0]]) {
				priority++
			}
			before = values[0]
			o.Segment = &nativeFeatureSegment{Priority: flagfile.Ptr(priority)}
			s.States = append(s.States, o)
			continue
		}
		if before != "" || len(o.Options) > 0 {
			return nil, fmt.Errorf("rule %d: identities come before segments and get one variation", i+1)
		}
		for _, id := range values {
			if identities[id] == nil {
				identities[id] = newIdentity(apiKey, id)
			}
			copied := *o
			copied.UUID = uuid("state", r.feature.Name, "identity", id)
			identities[id].Features = append(identities[id].Features, &copied)
		}
	}
	return fs, nil
}

func conditionValues(c *flagfile.Condition) ([]string, error) {
	if c == nil || (c.Op != opSegment && c.Op != opIdentifier) || c.Negate || len(c.Values) == 0 {
		return nil, fmt.Errorf("rules of Flagsmith only target with %q or %q, put the conditions in a segment", opSegment,
			opIdentifier)
	}
	out := make([]string, len(c.Values))
	for i, v := range c.Values {
		s, ok := v.(string)
		if !ok {
			return nil, fmt.Errorf("value %v is not a text, add quotes", v)
		}
		out[i] = s
	}
	return out, nil
}

func (r *renderer) variation(name string) (enabled bool, value nativeValue, err error) {
	v, ok := r.flag.Variations[name].(map[string]any)
	if !ok {
		return false, value, fmt.Errorf(`variation %q must exist and have the fields "enabled" and "value"`, name)
	}
	enabled, ok = v[fieldEnabled].(bool)
	if !ok {
		return false, value, fmt.Errorf(`"enabled" of variation %q must be true or false`, name)
	}
	return enabled, valueOf(v), nil
}

// valueOf reads the value of a variation.
func valueOf(v map[string]any) nativeValue {
	return nativeValue{v: v[fieldValue], decimals: flagged(v, fieldDecimals)}
}

// stateKey identifies a feature state: the bucketing of its options starts from it.
func stateKey(feature string, rule *flagfile.Rule) string {
	if rule.Split != nil {
		return rule.Split.Salt
	}
	if key := text(rule.Extra, extraStateKey); key != "" {
		return key
	}
	variation := ""
	if rule.Variation != nil {
		variation = *rule.Variation
	}
	return uuid("state", feature, variation)
}

func (r *renderer) state(rule *flagfile.Rule) (*nativeState, error) {
	fs := &nativeState{Feature: r.feature, Options: []nativeOption{}}
	if v := rule.Extra[extraExperiment]; v != nil {
		e, err := checkExperiment(v)
		if err != nil {
			return nil, err
		}
		fs.Metadata = map[string]any{extraExperiment: e}
	}
	var err error
	if rule.OnMiss != "" {
		return nil, errors.New("onMiss does not exist in Flagsmith")
	}
	if rule.Split == nil {
		if rule.Variation == nil {
			return nil, errors.New("a variation is needed")
		}
		r.identify(fs, stateKey(r.feature.Name, rule))
		fs.Enabled, fs.Value, err = r.variation(*rule.Variation)
		return fs, err
	}
	if rule.Split.Method != methodSplit || len(rule.Split.Buckets) == 0 || rule.Split.Salt == "" {
		return nil, fmt.Errorf("a split needs the method %q, a salt and buckets", methodSplit)
	}
	r.identify(fs, rule.Split.Salt)
	buckets := rule.Split.Buckets
	if fs.Enabled, fs.Value, err = r.variation(buckets[len(buckets)-1].Variation); err != nil {
		return nil, err
	}
	for i, b := range buckets[:len(buckets)-1] {
		enabled, value, err := r.variation(b.Variation)
		if err != nil {
			return nil, err
		}
		if enabled != fs.Enabled {
			return nil, errors.New("all the variations of a split must be enabled, or all disabled")
		}
		var key *string
		if k, ok := b.Extra[extraKey].(string); ok {
			key = &k
		}
		fs.Options = append(fs.Options, nativeOption{
			ID: flagfile.Ptr(i + 1), Weight: weight(b.Weight), UUID: uuid("option", r.feature.Name, rule.Split.Salt,
				strconv.Itoa(i)),
			Option: &nativeOptionValue{ID: i + 1, Value: value, Key: key},
		})
	}
	return fs, nil
}

// identify writes the key of a state: a number is the id of Flagsmith, anything else is the UUID.
func (r *renderer) identify(fs *nativeState, key string) {
	fs.UUID = key
	if id, err := strconv.Atoi(key); err == nil && id > 0 && strconv.Itoa(id) == key {
		fs.ID.v, fs.UUID = id, uuid("state", r.feature.Name, key)
	}
}

func renderSegment(key string, s *flagfile.Segment) (*nativeSegment, error) {
	id, err := strconv.Atoi(key)
	if err != nil || strconv.Itoa(id) != key {
		return nil, errors.New("the key of a segment is its Flagsmith id and must be a number, use the name to describe it")
	}
	n := &nativeSegment{ID: id, Name: s.Name, Rules: []nativeRule{}, States: []*nativeState{}}
	for i := range s.Rules {
		if s.Rules[i].Exclude {
			return nil, errors.New("exclude does not exist in Flagsmith")
		}
		r, err := renderRule(s.Rules[i].If)
		if err != nil {
			return nil, err
		}
		n.Rules = append(n.Rules, r)
	}
	if len(n.Rules) > 1 { // one matching rule is enough in the flag file, Flagsmith wants all of them
		n.Rules = []nativeRule{{Type: ruleAny, Rules: n.Rules, Conditions: []nativeCondition{}}}
	}
	return n, nil
}

// ruleAny is the type of a rule that needs one of its conditions.
const ruleAny = "ANY"

func renderRule(c *flagfile.Condition) (nativeRule, error) {
	switch {
	case c == nil:
		return listRule("ALL", nil)
	case c.Op != "":
		return listRule("ALL", []flagfile.Condition{*c})
	case c.Not != nil && c.Not.Op == "" && c.Not.Not == nil && len(c.Not.All) == 0 && len(c.Not.Any) > 0:
		return listRule("NONE", c.Not.Any)
	case c.Not != nil:
		return listRule("NONE", []flagfile.Condition{*c.Not})
	case len(c.All) > 0:
		return listRule("ALL", c.All)
	}
	return listRule(ruleAny, c.Any)
}

func listRule(kind string, list []flagfile.Condition) (nativeRule, error) {
	out := nativeRule{Type: kind, Rules: []nativeRule{}, Conditions: []nativeCondition{}}
	leaves := 0
	for i := range list {
		if list[i].Op != "" {
			leaves++
		}
	}
	// Flagsmith wants one condition AND one sub-rule of an ANY rule to be true: use only one of the two lists.
	nested := kind == ruleAny && leaves < len(list)
	for i := range list {
		c := &list[i]
		if c.Op == "" || nested {
			r, err := renderRule(c)
			if err != nil {
				return out, err
			}
			out.Rules = append(out.Rules, r)
			continue
		}
		if c.Negate || c.Split != nil || c.Op == opSegment || c.Op == opIdentifier || len(c.Values) > 1 {
			return out, fmt.Errorf("the condition %q cannot be used in a segment", c.Op)
		}
		if len(c.Values) == 0 && needsValue(c.Op) {
			return out, errNoValue(c.Op)
		}
		n := nativeCondition{Operator: c.Op, Property: c.Attribute}
		if len(c.Values) == 1 {
			v, ok := c.Values[0].(string)
			if !ok {
				return out, fmt.Errorf("value %v is not a text, add quotes", c.Values[0])
			}
			n.Value = v
		}
		out.Conditions = append(out.Conditions, n)
	}
	return out, nil
}

func text(m map[string]any, key string) string {
	s, _ := m[key].(string)
	return s
}

func flagged(m map[string]any, key string) bool {
	b, _ := m[key].(bool)
	return b
}

func integer(m map[string]any, key string) int {
	switch v := m[key].(type) {
	case float64:
		return int(v)
	case int:
		return v
	}
	return 0
}
