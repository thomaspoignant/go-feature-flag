package statsig

import (
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors"
)

// Statsig has separate names for gates, configs (dynamic configs and experiments), layers and autotunes: the same
// name can be used by a gate and by an experiment. The key of a flag starts with what it is, for example
// "gate:new_checkout", "config:button_color" or "layer:home_page".
const (
	prefixGate     = "gate:"
	prefixConfig   = "config:"
	prefixLayer    = "layer:"
	prefixAutotune = "autotune:"
)

// splitKey is the reverse: the prefix and the name.
func splitKey(key string) (prefix, name string) {
	kind, name, ok := strings.Cut(key, ":")
	if !ok {
		return "", key
	}
	return kind + ":", name
}

// Names of variations. A gate has "on" and "off", the others have "default" and one variation per rule.
const (
	variationOn      = "on"
	variationOff     = "off"
	variationDefault = "default"
)

// Operators of a Statsig condition that are needed in several places.
const (
	opGT             = "gt"
	opGTE            = "gte"
	opLT             = "lt"
	opLTE            = "lte"
	opEQ             = "eq"
	opNEQ            = "neq"
	opStrMatches     = "str_matches"
	opStrContainsAny = "str_contains_any"
	opBefore         = "before"
	opAfter          = "after"
	opOn             = "on" // the same day
)

// Texts of the values of a document.
const (
	jsonNull  = "null"
	jsonTrue  = "true"
	jsonFalse = "false"
)

// Operators that are not the ones of a Statsig condition.
const (
	opPassGate     = "pass_gate" // conditions of Statsig without operator
	opFailGate     = "fail_gate"
	opAny          = "any"
	opNone         = "none"
	opInSegment    = "in_segment_list"
	opNotInSegment = "not_in_segment_list"
	opHashedID     = "hashed_id" // the hashed id is in the list; only for the segments
	opGateOff      = "gate_off"  // fail_gate that is also true when the gate is not supported; only for autotunes
)

// Types of conditions: where the value to compare comes from. "user_field" is left out of the flag file.
const (
	kindPublic      = "public"
	kindUserField   = "user_field"
	kindIP          = "ip_based"
	kindUA          = "ua_based"
	kindEnvironment = "environment_field"
	kindTime        = "current_time"
	kindUserBucket  = "user_bucket"
	kindUnitID      = "unit_id"
	kindTargetApp   = "target_app"
)

// Bucketing methods.
const (
	// methodPercentage: SHA-256 of "flag salt.rule salt.id", modulo 10000. Weights are percentages.
	methodPercentage = "statsig-percentage"
	// methodUserBucket: SHA-256 of "salt.id", modulo 1000.
	methodUserBucket = "statsig-user-bucket"
	methodAutotune   = "statsig-autotune"
)

const (
	typeConfig = "dynamic_config"
	typeGate   = "feature_gate"
	// extraNotAList marks a condition whose document has one value where the operator needs a list.
	extraNotAList = "notAList"
	extraVersion  = "version"
	// extraDisabled marks a flag that is disabled in Statsig. The SDKs built on the shared core still evaluate the
	// rules of such a flag, so they keep receiving them. "disable: true" is another thing: off in every SDK.
	extraDisabled = "disabledInStatsig"
	// extraHidden has the autotunes that have the name of a config.
	extraHidden = "hiddenAutotunes"
	// ruleTargeting is the kind of the rule, and the rule id, for the users that an autotune does not target.
	ruleTargeting = "inlineTargetingRules"
	// maxDepth is how many levels of gates the Go SDK evaluates before it gives up.
	maxDepth = 100
)

//nolint:gochecknoglobals
var knownOperators = append([]string{
	opGT, opGTE, opLT, opLTE, "version_gt", "version_gte", "version_lt", "version_lte", "version_eq", "version_neq",
	opStrMatches, opEQ, opNEQ, opBefore, opAfter, opOn, opInSegment, opNotInSegment,
}, listOperators...)

type importer struct {
	file     *flagfile.File
	warnings []vendors.Warning
	warned   map[vendors.Warning]bool
	configs  map[string]bool
}

func (im *importer) warnf(flag, format string, args ...any) {
	if im.warned == nil {
		return // a part is read again
	}
	w := vendors.Warning{Flag: flag, Message: fmt.Sprintf(format, args...)}
	if !im.warned[w] {
		im.warned[w] = true
		im.warnings = append(im.warnings, w)
	}
}

// Import implements vendors.Vendor.
func (Vendor) Import(raw []byte) (*flagfile.File, []vendors.Warning, error) {
	d, err := parseNative(raw)
	if err != nil {
		return nil, nil, fmt.Errorf("invalid Statsig document: %w", err)
	}
	im := &importer{
		file: &flagfile.File{
			FormatVersion: flagfile.CurrentVersion, Source: flagfile.Source{Vendor: Name},
			Extra: toExtra(d.nativeSettings), Segments: map[string]*flagfile.Segment{}, Flags: map[string]*flagfile.Flag{},
		},
		warned: map[vendors.Warning]bool{}, configs: map[string]bool{},
	}
	keepUnknown(&im.file.Extra, fieldsOf(d.text), knownTop)
	im.lists(d)
	for i := range d.DynamicConfigs {
		im.configs[d.DynamicConfigs[i].Name] = true
	}
	for _, group := range []struct {
		prefix string
		specs  []nativeSpec
	}{{prefixGate, d.FeatureGates}, {prefixConfig, d.DynamicConfigs}, {prefixLayer, d.LayerConfigs}} {
		for i := range group.specs {
			s, key := &group.specs[i], group.prefix+group.specs[i].Name
			if im.file.Flags[key] != nil {
				im.warnf(key, "defined several times, only the last definition counts, like in the SDKs. The others are not "+
					"kept: an SDK that refused the whole document because of them now reads it")
			}
			im.file.Flags[key] = im.spec(key, s)
		}
	}
	for name := range d.CMABConfigs {
		key := prefixAutotune + name
		c := d.CMABConfigs[name]
		if im.configs[name] {
			im.hide(name, &c)
			continue
		}
		im.file.Flags[key] = im.autotune(key, &c)
	}
	im.depth()
	if err := im.keepDocument(d); err != nil {
		return nil, nil, err
	}
	im.sdks(d)
	slices.SortFunc(im.warnings, func(a, b vendors.Warning) int {
		return strings.Compare(a.Flag+a.Segment+a.Message, b.Flag+b.Segment+b.Message)
	})
	return im.file, im.warnings, nil
}

// lists imports the id lists. Their ids are hashed by Statsig, nobody can read them back.
func (im *importer) lists(d *nativeSpecs) {
	for name := range d.IDLists {
		if _, ok := d.IDListContents[name]; !ok {
			im.warnings = append(im.warnings, vendors.Warning{
				Segment: name, Message: "the content of this id list is missing, nobody is in it",
			})
		}
	}
	for name, ids := range d.IDListContents {
		values, wrong := make([]any, 0, len(ids)), 0
		for _, id := range ids {
			if isHashedID(id) {
				values = append(values, id)
			} else {
				wrong++
			}
		}
		if wrong > 0 {
			im.warnings = append(im.warnings, vendors.Warning{Segment: name, Message: fmt.Sprintf(
				"%d ids of this list are not hashed ids: they are left out, no user could match them", wrong)})
		}
		im.file.Segments[name] = &flagfile.Segment{
			Rules: []flagfile.SegmentRule{{If: &flagfile.Condition{Op: opHashedID, Values: values}}},
		}
	}
}

// variations names the values of a flag.
type variations struct{ f *flagfile.Flag }

// add returns the name given to the value. Equal values with the same name share a variation.
func (v variations) add(name string, value any) string { return v.name(name, value, true) }

func (v variations) name(name string, value any, share bool) string {
	candidate := name
	for i := 2; ; i++ {
		old, exists := v.f.Variations[candidate]
		if !exists {
			v.f.Variations[candidate] = value
			v.f.VariationOrder = append(v.f.VariationOrder, candidate)
			return candidate
		}
		if share && candidate != variationDefault && reflect.DeepEqual(old, value) {
			return candidate
		}
		candidate = fmt.Sprintf("%s (%d)", name, i)
	}
}

// hide keeps an autotune that has the name of a config: the Go SDK only sees the config, others see the autotune.
func (im *importer) hide(name string, c *nativeCMAB) {
	v, err := flagfile.DecodeValue(c.text)
	if err != nil {
		return
	}
	if im.file.Extra == nil {
		im.file.Extra = map[string]any{}
	}
	hidden, _ := im.file.Extra[extraHidden].(map[string]any)
	if hidden == nil {
		hidden = map[string]any{}
		im.file.Extra[extraHidden] = hidden
	}
	hidden[name] = v
	im.differf(prefixConfig+name, "an autotune has the same name. The Go SDK only sees the config, the shared core "+
		"only sees the autotune, which is kept in the extra field %q of the file", extraHidden)
}

func (im *importer) spec(key string, s *nativeSpec) *flagfile.Flag {
	f := &flagfile.Flag{
		Variations: map[string]any{}, Extra: toExtra(s.nativeSpecSettings),
	}
	vs := variations{f}
	off := ""
	if isGate(key) {
		vs.add(variationOn, true)
		off = vs.add(variationOff, false)
	} else {
		off = vs.add(variationDefault, specValue(s.Type, s.DefaultValue))
	}
	f.OffVariation = &off
	f.DefaultRule = &flagfile.Rule{Variation: &off}
	if !s.Enabled {
		set(&f.Extra, extraDisabled, true)
	}
	keepUnknown(&f.Extra, fieldsOf(s.text), knownSpec)
	readBuckets(s.Rules)
	for i := range s.Rules {
		f.Targeting = append(f.Targeting, im.rule(key, s.Type, f, &s.Rules[i]))
	}
	return f
}

// readBuckets follows how the Go SDK reads the lists of buckets of a flag when it starts. It stops at the first one
// that is empty or not a list, and does not know the names in capital letters. The others are compared as texts:
// "335.5" is then never the bucket 335.
func readBuckets(rules []nativeRule) {
	stopped := false
	for i := range rules {
		for j := range rules[i].Conditions {
			c := &rules[i].Conditions[j]
			c.noBuckets = true
			if stopped || c.Type != kindUserBucket || c.Operator != opAny && c.Operator != opNone {
				continue
			}
			list, _ := c.TargetValue.([]any)
			stopped = len(list) == 0
			c.noBuckets = stopped
		}
	}
}

func isGate(key string) bool { return strings.HasPrefix(key, prefixGate) }

// specValue gives the value of a config or a layer for the Go SDK, which is empty for another type.
func specValue(kind string, raw json.RawMessage) map[string]any {
	if !strings.EqualFold(kind, typeConfig) {
		return map[string]any{}
	}
	return object(raw)
}

// rule imports a rule and the value that it gives, which becomes a variation of the flag.
func (im *importer) rule(key, kind string, f *flagfile.Flag, r *nativeRule) flagfile.Rule {
	variation := variationOn
	if !isGate(key) {
		name := r.ID
		for _, n := range []string{r.Name, r.GroupName} {
			if n != "" {
				name = n
			}
		}
		variation = variations{f}.add(name, specValue(kind, r.ReturnValue))
	}
	salt := r.ID // what the Go SDK does without a salt
	if r.Salt != nil && *r.Salt != "" {
		salt = *r.Salt
	}
	rule := flagfile.Rule{
		Name: r.Name, If: im.conditions(r.Conditions), OnMiss: flagfile.OnMissOff,
		Split: &flagfile.Split{
			Method: methodPercentage, Attribute: r.IDType, Salt: salt,
			Buckets: []flagfile.Bucket{{Variation: variation, Weight: r.PassPercentage}},
		},
		Extra: toExtra(r.nativeRuleSettings),
	}
	if r.ConfigDelegate != "" && !isGate(key) {
		rule.Flag = prefixConfig + r.ConfigDelegate
	}
	keepUnknown(&rule.Extra, fieldsOf(r.text), knownRule)
	return rule
}

func (im *importer) conditions(list []nativeCondition) *flagfile.Condition {
	var all []flagfile.Condition
	for i := range list {
		if c := im.condition(&list[i]); c != nil {
			all = append(all, *c)
		}
	}
	switch len(all) {
	case 0:
		return nil
	case 1:
		return &all[0]
	}
	return &flagfile.Condition{All: all}
}

// condition returns nil for a condition that is always true.
func (im *importer) condition(c *nativeCondition) *flagfile.Condition {
	kind := lowerKnown(c.Type, kindPublic, opPassGate, opFailGate, kindUserField, kindIP, kindUA, kindEnvironment,
		kindTime, kindUserBucket, kindUnitID, kindTargetApp)
	out := &flagfile.Condition{Op: lowerKnown(string(c.Operator), knownOperators...), Kind: kind}
	if c.TargetValue != nil {
		out.Values = []any{c.TargetValue}
	}
	if slices.Contains(listOperators, out.Op) {
		if list, ok := c.TargetValue.([]any); ok {
			out.Values = list
			if c.noBuckets && kind == kindUserBucket && onlyNumbers(list) {
				out.Values = slices.DeleteFunc(slices.Clone(list), func(v any) bool {
					n, _ := asNumber(v)
					return asString(v) != strconv.FormatInt(int64(n), 10)
				})
			}
		} else {
			out.Extra = map[string]any{extraNotAList: true}
		}
	}
	out.Attribute = string(c.Field)
	switch kind {
	case kindPublic:
		return nil
	case opPassGate, opFailGate:
		out.Op, out.Kind, out.Extra, out.Attribute = kind, "", nil, ""
		if c.TargetValue != nil {
			out.Values = []any{c.TargetValue}
		}
	case kindUserField:
		out.Kind = ""
	case kindUnitID:
		out.Attribute = c.IDType
	case kindUserBucket:
		out.Attribute = c.IDType
		if salt, ok := c.AdditionalValues["salt"]; ok {
			out.Attribute = ""
			out.Split = &flagfile.Split{Method: methodUserBucket, Attribute: c.IDType, Salt: fmt.Sprintf("%s", salt)}
		}
	case kindTime, kindTargetApp:
		out.Attribute = ""
	case kindIP, kindUA, kindEnvironment:
	case "":
		out.Kind = "unknown" // else it would be a user_field
	}
	if out.Op == "" {
		out.Op = "unknown" // the condition must exist to be refused
	}
	keepUnknown(&out.Extra, fieldsOf(c.text), knownCondition)
	return out
}

func (im *importer) autotune(key string, c *nativeCMAB) *flagfile.Flag {
	f := &flagfile.Flag{
		Variations: map[string]any{}, Extra: toExtra(c.nativeSpecSettings),
	}
	if !c.Enabled || len(c.Groups) == 0 {
		set(&f.Extra, extraDisabled, true)
	}
	vs := variations{f}
	f.OffVariation = flagfile.Ptr(vs.add(variationDefault, object(c.DefaultValue)))
	if c.Enabled && len(c.Groups) == 0 {
		im.warnf(key, "it has no group: it is imported as disabled, which gives the same answers")
	}
	if c.TargetingGateName != nil && *c.TargetingGateName != "" {
		f.Targeting = []flagfile.Rule{{
			Kind: ruleTargeting, If: &flagfile.Condition{Op: opGateOff, Values: []any{*c.TargetingGateName}},
			Variation: f.OffVariation,
		}}
	}
	split := &flagfile.Split{Method: methodAutotune, Attribute: c.IDType, Salt: c.Salt, Extra: toExtra(autotuneSettings{
		SampleRate: c.SampleRate, HigherIsBetter: c.HigherIsBetter, Trained: c.Config != nil,
	})}
	for _, g := range c.Groups {
		extra := autotuneGroup{ID: g.ID, GroupName: g.Name}
		if stats, ok := c.Config[g.ID]; ok {
			extra.Stats = &stats
		}
		split.Buckets = append(split.Buckets, flagfile.Bucket{
			Variation: vs.name(g.Name, object(g.ParameterValues), false), Extra: toExtra(extra),
		})
	}
	keepUnknown(&f.Extra, fieldsOf(c.text), knownAutotune)
	if len(split.Buckets) == 0 {
		return f
	}
	f.DefaultRule = &flagfile.Rule{Split: split}
	delete(f.Extra, "salt") // both are in the split
	delete(f.Extra, "idType")
	if c.Config != nil {
		im.warnf(key, "an autotune gives random answers to the users that explore, in Statsig too, and its scores are "+
			"frozen: they were computed by Statsig from the events of the users")
	}
	return f
}

// depth warns about chains of gates longer than what the Go SDK accepts, and about the ones that never end.
//
//nolint:gocognit // one recursive walk
func (im *importer) depth() {
	depths := map[string]int{}
	var walk func(key string) int
	walk = func(key string) int {
		f := im.file.Flags[key]
		if f == nil {
			return 0
		}
		if d, ok := depths[key]; ok {
			return d // -1 while the flag is being visited
		}
		depths[key] = -1
		longest := 0
		visit := func(k string) {
			switch d := walk(k); {
			case d < 0:
				im.warnf(key, "it depends on itself through %q: the SDKs answer false, or an empty value", k)
			case d+1 > longest:
				longest = d + 1
			}
		}
		for i := range f.Targeting {
			r := &f.Targeting[i]
			if r.If != nil {
				for _, c := range append([]flagfile.Condition{*r.If}, r.If.All...) {
					if (c.Op == opPassGate || c.Op == opFailGate) && len(c.Values) > 0 {
						if name, ok := c.Values[0].(string); ok {
							visit(prefixGate + name)
						}
					}
				}
			}
			if r.Flag != "" {
				visit(r.Flag)
			}
		}
		depths[key] = longest
		if longest >= maxDepth {
			im.warnf(key, "more than %d levels of gates: the Go SDK gives up, this service answers", maxDepth)
		}
		return longest
	}
	for _, key := range slices.Sorted(maps.Keys(im.file.Flags)) { // the same warnings at each import
		walk(key)
	}
}
