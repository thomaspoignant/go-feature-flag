package statsig

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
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
	// ruleTargeting is the kind of the rule, and the rule id, for the users that an autotune does not target.
	ruleTargeting = "inlineTargetingRules"
	// maxDepth is how many levels of gates the Go SDK evaluates before it gives up.
	maxDepth = 100
)

//nolint:gochecknoglobals
var knownOperators = append([]string{
	"gt", "gte", "lt", "lte", "version_gt", "version_gte", "version_lt", "version_lte", "version_eq", "version_neq",
	"str_matches", "eq", "neq", "before", "after", "on", opInSegment, opNotInSegment,
}, listOperators...)

type importer struct {
	file     *flagfile.File
	warnings []vendors.Warning
	warned   map[vendors.Warning]bool
	configs  map[string]bool
}

func (im *importer) warnf(flag, format string, args ...any) {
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
	unknown, rounded := unknownFields(raw)
	for _, f := range unknown {
		im.warnf("", "the field %q of the document is not known by the Go SDK and is not kept", f)
	}
	if rounded {
		im.warnf("", "a condition compares with a whole number above 2^53, it is rounded like in the Go and JavaScript SDKs")
	}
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
				im.warnf(key, "defined several times, only the last definition counts, like in the SDKs")
			}
			im.file.Flags[key] = im.spec(key, s, group.prefix == prefixGate)
		}
	}
	for name := range d.CMABConfigs {
		key := prefixAutotune + name
		if im.configs[name] {
			im.warnf(key, "not imported: a config has the same name and the SDKs only see the config")
			continue
		}
		c := d.CMABConfigs[name]
		im.file.Flags[key] = im.autotune(key, &c)
	}
	im.depth()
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
		values := make([]any, len(ids))
		for i, id := range ids {
			values[i] = id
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

func (im *importer) spec(key string, s *nativeSpec, gate bool) *flagfile.Flag {
	f := &flagfile.Flag{
		Variations: map[string]any{}, Disable: !s.Enabled, Extra: toExtra(s.nativeSpecSettings),
	}
	vs := variations{f}
	if s.UseNewLayerEval != nil && *s.UseNewLayerEval {
		im.warnf(key, `it has "useNewLayerEval": the SDKs built on the shared core mix the values of several rules, and `+
			"keep doing it with this service. The Go SDK does not, and the own answers of this service follow it")
	}
	off, on := "", ""
	value := func(raw []byte) map[string]any {
		if !strings.EqualFold(s.Type, typeConfig) {
			im.warnf(key, "the type is %q instead of %q: the SDKs always give an empty value", s.Type, typeConfig)
			return map[string]any{}
		}
		if v := bytes.TrimSpace(raw); len(v) > 0 && v[0] != '{' {
			im.warnf(key, "a value is not an object: the Go SDK serves an empty one, and so does this service")
		}
		return object(raw)
	}
	if gate {
		on, off = vs.add(variationOn, true), vs.add(variationOff, false)
	} else {
		off = vs.add(variationDefault, value(s.DefaultValue))
	}
	f.OffVariation = &off
	f.DefaultRule = &flagfile.Rule{Variation: &off}
	for i := range s.Rules {
		r := &s.Rules[i]
		variation := on
		if !gate {
			name := r.ID
			for _, n := range []string{r.Name, r.GroupName} {
				if n != "" {
					name = n
				}
			}
			variation = vs.add(name, value(r.ReturnValue))
		}
		if r.Salt == nil {
			r.Salt = &r.ID // what the SDKs do
		} else if *r.Salt == "" && r.ID != "" {
			r.Salt, r.EmptySalt = &r.ID, true
			im.warnf(key, "a rule has an empty salt: the Go SDK replaces it by the id of the rule, and so does this service, "+
				"but SDKs in other languages do not. Each SDK keeps its answers")
		}
		if r.IDType == "" && r.PassPercentage > 0 && r.PassPercentage < 100 {
			im.differf(key, "without a type of id, the Go SDK reads the user id and the shared core reads nothing")
		}
		rule := flagfile.Rule{
			Name: r.Name, If: im.conditions(key, r.Conditions), OnMiss: flagfile.OnMissOff,
			Split: &flagfile.Split{
				Method: methodPercentage, Attribute: r.IDType, Salt: *r.Salt,
				Buckets: []flagfile.Bucket{{Variation: variation, Weight: r.PassPercentage}},
			},
			Extra: toExtra(r.nativeRuleSettings),
		}
		if r.ConfigDelegate != "" {
			if gate {
				im.warnf(key, "a rule of a gate serves the config %q: this is not supported and ignored", r.ConfigDelegate)
			} else {
				rule.Flag = prefixConfig + r.ConfigDelegate
			}
		}
		f.Targeting = append(f.Targeting, rule)
	}
	return f
}

func (im *importer) conditions(key string, list []nativeCondition) *flagfile.Condition {
	var all []flagfile.Condition
	for i := range list {
		if c := im.condition(key, &list[i]); c != nil {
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
func (im *importer) condition(key string, c *nativeCondition) *flagfile.Condition {
	kind := lowerKnown(c.Type, kindPublic, opPassGate, opFailGate, kindUserField, kindIP, kindUA, kindEnvironment,
		kindTime, kindUserBucket, kindUnitID, kindTargetApp)
	out := &flagfile.Condition{Op: lowerKnown(c.Operator, knownOperators...), Kind: kind}
	if kind != c.Type || out.Op != c.Operator {
		im.warnf(key, "the condition %q %q is written in lower case, which only matters for the SDKs that do not "+
			"accept another case", c.Type, c.Operator)
	}
	if c.TargetValue != nil {
		out.Values = []any{c.TargetValue}
	}
	if slices.Contains(listOperators, out.Op) {
		if list, ok := c.TargetValue.([]any); ok {
			out.Values = list
		} else {
			out.Extra = map[string]any{extraNotAList: true}
		}
	}
	switch kind {
	case kindPublic:
		return nil
	case opPassGate, opFailGate:
		out.Op, out.Kind, out.Extra = kind, "", nil
		if c.TargetValue != nil {
			out.Values = []any{c.TargetValue}
		}
		return out
	case kindUserField:
		out.Kind, out.Attribute = "", c.Field
	case kindIP, kindUA:
		out.Attribute = c.Field
		im.warnf(key, "a condition reads the country of the IP address or the browser. SDKs that evaluate locally keep "+
			"their own table; the answers of this service use the tables of the Go SDK (uap-go, ip3country-go), and can "+
			"differ from an SDK in another language when the attribute is not given")
	case kindEnvironment:
		out.Attribute = c.Field
	case kindUnitID:
		out.Attribute = c.IDType
	case kindUserBucket:
		if salt, ok := c.AdditionalValues["salt"]; ok {
			out.Split = &flagfile.Split{Method: methodUserBucket, Attribute: c.IDType, Salt: fmt.Sprintf("%s", salt)}
			if _, isText := salt.(string); !isText {
				im.warnf(key, "the salt of a user_bucket condition is not a text, each SDK writes it in its own way")
			}
		} else {
			out.Attribute = c.IDType // read by the SDKs that accept it
			im.warnf(key, "a user_bucket condition has no salt, SDKs do not agree on what it means")
		}
	case kindTime, kindTargetApp:
	default:
		out.Attribute = c.Field
		im.warnf(key, "the condition type %q is not supported by the Go SDK: it answers false, or an empty value, and so "+
			"does this service. SDKs that support it are not covered", c.Type)
		if out.Op == "" {
			out.Op = "unknown" // the condition must exist to be refused
		}
		return out
	}
	im.operator(key, c, out)
	im.coreCondition(key, kind, out.Op, c)
	return out
}

func (im *importer) operator(key string, c *nativeCondition, out *flagfile.Condition) {
	if !slices.Contains(knownOperators, out.Op) {
		im.warnf(key, "the operator %q is not supported by the Go SDK: it answers false, or an empty value, and so does "+
			"this service", c.Operator)
		if out.Op == "" {
			out.Op = "unknown"
		}
		return
	}
	switch out.Op {
	case "str_matches":
		im.warnf(key, "regular expressions follow the syntax of Go; SDKs in other languages have their own, before and "+
			"after the migration")
	}
	if out.Kind == kindUserBucket && (out.Op == opAny || out.Op == opNone) {
		for _, v := range out.Values {
			if n, ok := v.(float64); !ok || n != float64(int64(n)) {
				im.warnf(key, "a user_bucket condition has the bucket %v, which is not an integer", v)
			}
		}
	}
}

func (im *importer) autotune(key string, c *nativeCMAB) *flagfile.Flag {
	f := &flagfile.Flag{
		Variations: map[string]any{}, Disable: !c.Enabled || len(c.Groups) == 0, Extra: toExtra(c.nativeSpecSettings),
	}
	vs := variations{f}
	f.OffVariation = flagfile.Ptr(vs.add(variationDefault, object(c.DefaultValue)))
	values := []json.RawMessage{c.DefaultValue}
	for _, g := range c.Groups {
		values = append(values, g.ParameterValues)
	}
	if slices.ContainsFunc(values, func(v json.RawMessage) bool {
		return len(bytes.TrimSpace(v)) > 0 && bytes.TrimSpace(v)[0] != '{'
	}) {
		im.warnf(key, "a value is not an object: the Go SDK serves an empty one, and so does this service")
	}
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
	for key := range im.file.Flags {
		walk(key)
	}
}
