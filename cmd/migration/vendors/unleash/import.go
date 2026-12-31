package unleash

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors"
)

// VendorName is the name used in the configuration and in the flag files.
const VendorName = "unleash"

// extraFrom marks the variants that belong to the flag and not to the strategy.
const (
	extraFrom = "from"
	fromFlag  = "flag"
	// extraRolloutStickiness says that the variants have no stickiness of their own.
	extraRolloutStickiness = "stickinessMissing"
	extraParameters        = "parameters"
	extraWeightType        = "weightType"
	extraStickiness        = "stickiness"
	extraImpression        = "impressionData"
	weightVariable         = "variable"
	weightFix              = "fix"
)

// metadataFields are the fields that describe a flag without changing its answers.
var metadataFields = []string{"description", keyType, "project", "stale"} //nolint:gochecknoglobals

type importer struct {
	file     *flagfile.File
	warnings []vendors.Warning
	flag     string
	segment  string
	features map[string]*nativeFeature
	segments map[int]bool
}

func (im *importer) warnf(format string, args ...any) {
	w := vendors.Warning{Flag: im.flag, Segment: im.segment, Message: fmt.Sprintf(format, args...)}
	if !slices.Contains(im.warnings, w) {
		im.warnings = append(im.warnings, w)
	}
}

// Import converts the answer of GET /api/client/features.
func (Vendor) Import(raw []byte) (*flagfile.File, []vendors.Warning, error) {
	doc, err := parseDocument(raw)
	if err != nil {
		return nil, nil, err
	}
	im := &importer{
		file: &flagfile.File{
			FormatVersion: flagfile.CurrentVersion,
			Source:        flagfile.Source{Vendor: VendorName, ImportedAt: time.Now().UTC().Truncate(time.Second)},
			Flags:         make(map[string]*flagfile.Flag, len(doc.Features)),
		},
		features: make(map[string]*nativeFeature, len(doc.Features)),
		segments: make(map[int]bool, len(doc.Segments)),
	}
	if doc.Query != nil {
		im.file.Source.Environment = doc.Query.Environment
	}
	for i, r := range doc.Segments {
		if err := im.addSegment(r); err != nil {
			return nil, nil, fmt.Errorf("segment %d: %w", i, err)
		}
	}
	im.segment = ""
	extras := make(map[string]map[string]any, len(doc.Features))
	names := make([]string, 0, len(doc.Features))
	for i, r := range doc.Features {
		f := &nativeFeature{}
		extra, err := unmarshalObject(r, f, keyName, keyEnabled, "strategies", "variants", "dependencies")
		if err != nil {
			return nil, nil, fmt.Errorf("feature %d (%q): %w", i, f.Name, err)
		}
		im.flag = f.Name
		if f.Name == "" {
			im.warnf("feature %d has no name, it is ignored", i)
			continue
		}
		if im.features[f.Name] != nil {
			im.warnf("the flag is defined several times, the last definition is used as in the SDKs")
		} else {
			names = append(names, f.Name)
		}
		im.features[f.Name], extras[f.Name] = f, extra
	}
	for _, name := range names {
		im.flag = name
		flag, err := im.convertFlag(im.features[name], extras[name])
		if err != nil {
			return nil, nil, fmt.Errorf("feature %q: %w", name, err)
		}
		im.file.Flags[name] = flag
	}
	return im.file, im.warnings, nil
}

func (im *importer) addSegment(raw json.RawMessage) error {
	var s nativeSegment
	extra, err := unmarshalObject(raw, &s, "id", keyName, "constraints")
	if err != nil {
		return err
	}
	key := strconv.Itoa(s.ID)
	im.segment = key
	if im.segments[s.ID] {
		im.warnf("the segment is defined several times, the last definition is used as in the SDKs")
	}
	im.segments[s.ID] = true
	if im.file.Segments == nil {
		im.file.Segments = map[string]*flagfile.Segment{}
	}
	conditions, err := im.convertConstraints(s.Constraints)
	if err != nil {
		return err
	}
	if err := checkSegmentID(key); err != nil {
		im.warnf("%v. The SDKs based on Yggdrasil refuse the whole document", err)
		extra[extraNotSupported] = err.Error()
	}
	im.file.Segments[key] = &flagfile.Segment{
		Name: s.Name, Rules: []flagfile.SegmentRule{{If: allOf(conditions)}}, Extra: orNil(extra),
	}
	return nil
}

func orNil(m map[string]any) map[string]any {
	if len(m) == 0 {
		return nil
	}
	return m
}

func allOf(conditions []flagfile.Condition) *flagfile.Condition {
	switch len(conditions) {
	case 0:
		return nil
	case 1:
		return &conditions[0]
	}
	return &flagfile.Condition{All: conditions}
}

func (im *importer) convertFlag(f *nativeFeature, extra map[string]any) (*flagfile.Flag, error) {
	flag := &flagfile.Flag{
		Variations: map[string]any{
			variationDisabled: map[string]any{keyEnabled: false},
			variationEnabled:  map[string]any{keyEnabled: true},
		},
		Disable:      !f.Enabled,
		OffVariation: flagfile.Ptr(variationDisabled),
		Extra:        extra,
	}
	im.dropInvalid(flagFields, extra)
	for _, k := range metadataFields {
		if v, ok := extra[k]; ok {
			if flag.Metadata == nil {
				flag.Metadata = map[string]any{}
			}
			flag.Metadata[k] = v
			delete(extra, k)
		}
	}
	if on, isBool := extra[extraImpression].(bool); isBool && !on {
		delete(extra, extraImpression)
	}
	flag.Extra = orNil(extra)
	im.convertDependencies(flag, f)

	var own *flagfile.Split
	if len(f.Variants) > 0 {
		stickiness := f.Variants[0].Stickiness
		if stickiness == "" {
			stickiness = stickinessDefault
		}
		own = im.convertVariants(flag, f.Variants, stickiness, f.Name)
		own.Extra = map[string]any{extraFrom: fromFlag}
	}
	serve := func(r *flagfile.Rule, split *flagfile.Split) {
		if split == nil {
			split = own
		}
		if split == nil {
			r.Variation = flagfile.Ptr(variationEnabled)
			return
		}
		r.Split = split
	}
	if len(f.Strategies) == 0 {
		flag.DefaultRule = &flagfile.Rule{}
		serve(flag.DefaultRule, nil)
		return flag, nil
	}
	unused := own != nil
	for i, raw := range f.Strategies {
		rule, split, err := im.convertStrategy(flag, raw)
		if err != nil {
			return nil, fmt.Errorf("strategy %d: %w", i, err)
		}
		unused = unused && split != nil
		serve(rule, split)
		flag.Targeting = append(flag.Targeting, *rule)
	}
	if unused {
		im.warnf("every strategy has its own variants: the variants of the flag itself are never used, they are dropped")
	}
	flag.DefaultRule = &flagfile.Rule{Variation: flagfile.Ptr(variationDisabled)}
	return flag, nil
}

func (im *importer) convertDependencies(flag *flagfile.Flag, f *nativeFeature) {
	for _, d := range f.Dependencies {
		r := flagfile.Requirement{Flag: d.Feature, Variations: d.Variants}
		if d.Enabled != nil && !*d.Enabled {
			r.Extra = map[string]any{extraEnabled: false}
			if len(d.Variants) > 0 {
				im.warnf("it needs %q to be off, and also has variants of it, which only Yggdrasil looks at: they are dropped",
					d.Feature)
				r.Variations = nil
			}
		}
		flag.Requires = append(flag.Requires, r)
		parent := im.features[d.Feature]
		switch {
		case parent == nil:
			im.warnf("it depends on %q, which is not in this environment: the flag is always off", d.Feature)
		case len(parent.Dependencies) > 0:
			im.warnf("it depends on %q, which has a dependency too: the flag is always off", d.Feature)
		case r.Extra == nil && len(d.Variants) > 0 && len(parent.Variants) > 0:
			im.warnf("it depends on variants of %q, which has variants outside of its strategies: the Go SDK does not "+
				"check them, the other SDKs and this service do", d.Feature)
		case r.Extra == nil && len(d.Variants) > 0 && slices.ContainsFunc(parent.Strategies, withoutVariants):
			im.warnf("it depends on variants of %q, which can be on without any variant: the flag is then on in the Go "+
				"SDK, Yggdrasil and this service, but off in the Node.js SDK", d.Feature)
		}
	}
}

func withoutVariants(strategy json.RawMessage) bool {
	var s struct {
		Variants []json.RawMessage `json:"variants"`
	}
	return json.Unmarshal(strategy, &s) == nil && len(s.Variants) == 0
}

func payloadValue(p *nativePayload) map[string]any {
	if p == nil || *p == (nativePayload{}) {
		return nil
	}
	return map[string]any{keyType: p.Type, "value": p.Value}
}

// addVariation registers a variant and returns the name of its variation. Strategies can have variants with the same
// name and other payloads.
func addVariation(flag *flagfile.Flag, v *nativeVariant) string {
	variant := map[string]any{keyName: v.Name}
	if p := payloadValue(v.Payload); p != nil {
		variant["payload"] = p
	}
	value := map[string]any{keyEnabled: true, "variant": variant}
	for i := 1; ; i++ {
		name := v.Name
		if i > 1 {
			name = fmt.Sprintf("%s (%d)", v.Name, i)
		}
		current, exists := flag.Variations[name]
		if !exists {
			flag.Variations[name] = value
			return name
		}
		if reflect.DeepEqual(current, value) {
			return name
		}
	}
}

func (im *importer) convertVariants(
	flag *flagfile.Flag, variants []nativeVariant, stickiness, salt string,
) *flagfile.Split {
	s := &flagfile.Split{Method: methodVariant, Attribute: stickiness, Salt: salt}
	total := 0
	for i := range variants {
		v := &variants[i]
		weight := v.Weight
		if weight < 0 || weight > 1<<20 {
			im.warnf("variant %q has the weight %d, replaced by 0", v.Name, weight)
			weight = 0
		}
		total += weight
		b := flagfile.Bucket{Variation: addVariation(flag, v), Weight: float64(weight), Extra: map[string]any{}}
		switch v.WeightType {
		case "":
		case weightVariable, weightFix:
			b.Extra[extraWeightType] = v.WeightType
		default:
			im.warnf("variant %q has the unknown weightType %q, it is dropped", v.Name, v.WeightType)
		}
		if i > 0 && v.Stickiness != variants[0].Stickiness {
			b.Extra[extraStickiness] = v.Stickiness
		}
		if p := payloadValue(v.Payload); p != nil {
			if err := checkPayloadType(p[keyType]); err != nil {
				im.warnf("variant %q: %v. The SDKs based on Yggdrasil refuse the whole document", v.Name, err)
				b.Extra[extraNotSupported] = err.Error()
			}
		}
		if len(v.Overrides) > 0 {
			list := make([]any, 0, len(v.Overrides))
			for _, o := range v.Overrides {
				values := anys(o.Values)
				if values == nil {
					values = []any{}
				}
				list = append(list, map[string]any{"contextName": o.ContextName, "values": values})
			}
			b.Extra[extraOverrides] = list
		}
		b.Extra = orNil(b.Extra)
		s.Buckets = append(s.Buckets, b)
	}
	if total == 0 {
		im.warnf("the variants have no weight: users get the flag without a variant")
	}
	if stickiness == stickinessRandom {
		im.warnf("the variant is drawn at random at each evaluation (stickiness \"random\"): it cannot be compared")
	}
	return s
}

// parameters reads the parameters of a strategy and remembers the ones already used.
type parameters struct {
	im   *importer
	all  map[string]any
	used map[string]bool
}

// get returns a parameter as a text. The Unleash server only sends texts.
func (p *parameters) get(name string) (string, bool) {
	p.used[name] = true
	v, exists := p.all[name]
	if !exists || v == nil {
		return "", false
	}
	s, ok := text(v)
	if !ok {
		p.im.warnf("the parameter %q is not a text, it is ignored", name)
		return "", false
	}
	if _, isText := v.(string); !isText && (name == paramGroupID || name == "stickiness") {
		p.im.warnf("the parameter %q is not a text, SDKs disagree on what to do: it is used as a text", name)
	}
	return s, true
}

func (p *parameters) rest() map[string]any {
	out := map[string]any{}
	for k, v := range p.all {
		if p.used[k] || v == nil {
			continue
		}
		if s, ok := text(v); ok {
			out[k] = s
		} else {
			p.im.warnf("the parameter %q is not a text, it is dropped", k)
		}
	}
	return orNil(out)
}

func (im *importer) convertStrategy(
	flag *flagfile.Flag, raw json.RawMessage,
) (*flagfile.Rule, *flagfile.Split, error) {
	var st nativeStrategy
	extra, err := unmarshalObject(
		raw, &st, "id", keyName, "title", "constraints", "parameters", "segments", "variants")
	if err != nil {
		return nil, nil, err
	}
	if st.Name == "" {
		return nil, nil, errors.New("the strategy has no name")
	}
	im.dropInvalid(strategyFields, extra)
	if off, _ := extra["disabled"].(bool); off {
		im.warnf("a strategy is marked as disabled, the SDKs do not look at it: the strategy is used")
	}
	rule := &flagfile.Rule{Kind: st.Name, Extra: extra}
	if st.Title != nil {
		rule.Name = *st.Title
	}
	var conditions []flagfile.Condition
	if len(st.Segments) > 0 {
		ids := make([]any, 0, len(st.Segments))
		for _, id := range st.Segments {
			ids = append(ids, strconv.Itoa(id))
			if !im.segments[id] {
				im.warnf("segment %d does not exist: the flag is off for the users who reach this strategy", id)
			}
		}
		c := flagfile.Condition{Op: condSegment, Values: ids}
		if err := checkSupported(&c, im.file); err != nil {
			c.Extra = map[string]any{extraNotSupported: err.Error()}
		}
		conditions = append(conditions, c)
	}
	constraints, err := im.convertConstraints(st.Constraints)
	if err != nil {
		return nil, nil, err
	}
	conditions = append(conditions, constraints...)
	params := &parameters{im: im, all: st.Parameters, used: map[string]bool{}}
	if c := im.convertCheck(st.Name, params); c != nil {
		if c.Op == condCustom {
			// A strategy unknown to the SDK is skipped before its segments are looked for.
			conditions = slices.Insert(conditions, 0, *c)
		} else {
			conditions = append(conditions, *c)
		}
	}
	rule.If = allOf(conditions)

	var split *flagfile.Split
	if len(st.Variants) > 0 {
		split = im.strategyVariants(flag, &st, params)
	}
	if rest := params.rest(); rest != nil {
		rule.Extra[extraParameters] = rest
	}
	rule.Extra = orNil(rule.Extra)
	return rule, split, nil
}

func (im *importer) strategyVariants(
	flag *flagfile.Flag, st *nativeStrategy, params *parameters,
) *flagfile.Split {
	extra := map[string]any{}
	groupID, ok := params.get(paramGroupID)
	if !ok {
		im.warnf("a strategy has variants but no groupId: the flag is off in the Go SDK, the other SDKs and this " +
			"service use the name of the flag")
		extra[extraFlagSalt] = true
	}
	stickiness := st.Variants[0].Stickiness
	if stickiness == "" {
		// Not marked as used: it stays a parameter of the strategies that do not use it.
		stickiness, _ = text(st.Parameters["stickiness"])
		if stickiness == "" {
			stickiness = stickinessDefault
		}
		if stickiness != stickinessDefault {
			im.warnf("the variants of a strategy have no stickiness: the Go SDK uses \"default\", the other SDKs and "+
				"this service use the one of the strategy, %q", stickiness)
		}
		extra[extraRolloutStickiness] = true
	}
	split := im.convertVariants(flag, st.Variants, stickiness, groupID)
	split.Extra = orNil(extra)
	return split
}

// convertCheck converts what the strategy itself checks. It is nil when everybody matches.
func (im *importer) convertCheck(strategy string, params *parameters) *flagfile.Condition {
	list := func(op, parameter string) *flagfile.Condition {
		value, _ := params.get(parameter)
		c := &flagfile.Condition{Op: op}
		if value == "" {
			im.warnf("the strategy %q has an empty list: it matches nobody", strategy)
			return c
		}
		for v := range strings.SplitSeq(value, ",") {
			if op != condHosts { // the Go SDK does not ignore the spaces around hosts, so they are kept
				v = strings.TrimSpace(v)
			}
			c.Values = append(c.Values, v)
		}
		return c
	}
	switch strategy {
	case strategyAll:
		return nil
	case strategyUsers:
		return list(condUsers, "userIds")
	case strategyRemote:
		c := list(condAddresses, "IPs")
		if slices.ContainsFunc(c.Values, func(v any) bool {
			s, _ := v.(string)
			return strings.Contains(s, ":") && strings.Contains(s, "/")
		}) {
			im.warnf("the strategy \"remoteAddress\" has a range of IPv6 addresses: it matches in the Go SDK, Yggdrasil " +
				"and this service, but the Node.js SDK only knows IPv4 ranges")
		}
		return c
	case strategyHost:
		im.warnf("the strategy \"applicationHostname\" depends on the machine: server SDKs use theirs, browser SDKs " +
			"get the answer for the machine of this service")
		return list(condHosts, "hostNames")
	case strategyRandom:
		im.warnf("the strategy \"gradualRolloutRandom\" draws at each evaluation: it cannot be compared")
		s := &flagfile.Split{Method: methodRandom}
		im.setPercentage(s, params, paramPercentage)
		return &flagfile.Condition{Op: condRollout, Split: s}
	case strategyGrUser, strategyGrSess:
		s := &flagfile.Split{Method: methodRollout, Attribute: fieldUserID}
		if strategy == strategyGrSess {
			s.Attribute = fieldSessionID
		}
		im.setPercentage(s, params, paramPercentage)
		var ok bool
		if s.Salt, ok = params.get(paramGroupID); !ok {
			im.warnf("the strategy %q has no groupId: it matches nobody", strategy)
			if s.Extra == nil {
				s.Extra = map[string]any{}
			}
			s.Extra[extraNoGroupID] = true
		}
		return &flagfile.Condition{Op: condRollout, Split: s}
	case strategyFlex:
		return im.convertFlexible(params)
	}
	im.warnf("the strategy %q is not known by this service: applications that implement it keep using it, it is off "+
		"for browser SDKs", strategy)
	c := &flagfile.Condition{Op: condCustom}
	c.Extra = params.rest()
	for k := range params.all {
		params.used[k] = true
	}
	return c
}

func (im *importer) convertFlexible(params *parameters) *flagfile.Condition {
	s := &flagfile.Split{Method: methodRollout}
	s.Attribute, _ = params.get("stickiness")
	if s.Attribute == "" {
		im.warnf("a flexibleRollout strategy has no stickiness, \"default\" is used")
		s.Attribute = stickinessDefault
	}
	if s.Attribute == stickinessRandom {
		im.warnf("a rollout draws at each evaluation (stickiness \"random\"): it cannot be compared")
	}
	var ok bool
	if s.Salt, ok = params.get(paramGroupID); !ok {
		im.warnf("a flexibleRollout strategy has no groupId: an empty one is used, as in the Go and Node.js SDKs; " +
			"Yggdrasil uses the name of the flag")
		s.Extra = map[string]any{extraFlagSalt: true}
	}
	im.setPercentage(s, params, "rollout")
	return &flagfile.Condition{Op: condRollout, Split: s}
}

func (im *importer) setPercentage(s *flagfile.Split, params *parameters, name string) {
	raw, ok := params.get(name)
	if !ok {
		im.warnf("the parameter %q is missing: the strategy matches nobody", name)
		return
	}
	f, err := strconv.ParseFloat(raw, 64)
	switch {
	case err != nil, math.IsNaN(f):
		im.warnf("the parameter %q is %q, not a number: the strategy matches nobody", name, raw)
		if s.Extra == nil {
			s.Extra = map[string]any{}
		}
		s.Extra[extraInvalid] = raw
		return
	case math.IsInf(f, 0): // YAML and JSON cannot write it
		f = math.Copysign(100, f)
	}
	if text := strconv.FormatFloat(f, 'f', -1, 64); text != raw || !usualPercentage(f) {
		if s.Extra == nil {
			s.Extra = map[string]any{}
		}
		s.Extra[extraWritten] = raw
	}
	if f > 100 {
		im.warnf("the percentage is %q: the SDKs based on Yggdrasil turn the flag off", raw)
	}
	if f != math.Trunc(f) {
		im.warnf("the percentage %q is not an integer: the SDKs based on Yggdrasil turn the strategy off", raw)
	}
	s.Buckets = []flagfile.Bucket{{Weight: f}}
}

func (im *importer) convertConstraints(list []nativeConstraint) ([]flagfile.Condition, error) {
	out := make([]flagfile.Condition, 0, len(list))
	for i := range list {
		c := &list[i]
		if !isConstraint(c.Operator) {
			// The Unleash server only accepts its own operators. This one has another meaning in the flag file.
			return nil, fmt.Errorf("the operator %q does not exist", c.Operator)
		}
		cond := flagfile.Condition{Op: c.Operator, Attribute: c.ContextName, Negate: c.Inverted}
		extra := map[string]any{}
		if c.CaseInsensitive {
			extra[extraCaseInsensitive] = true
		}
		if listOperator(c.Operator) {
			cond.Values = anys(c.Values)
			if c.Value != "" {
				extra["value"] = c.Value
			}
		} else {
			cond.Values = []any{c.Value}
			if len(c.Values) > 0 {
				extra["values"] = anys(c.Values)
			}
		}
		cond.Extra = orNil(extra)
		im.checkConstraint(c, &cond)
		if err := checkSupported(&cond, im.file); err != nil {
			extra[extraNotSupported] = err.Error()
			cond.Extra = extra
		}
		out = append(out, cond)
	}
	return out, nil
}

// checkConstraint warns about what the official SDKs do not all evaluate the same way.
func (im *importer) checkConstraint(c *nativeConstraint, cond *flagfile.Condition) {
	where := fmt.Sprintf("constraint %s on %q", c.Operator, c.ContextName)
	switch c.Operator {
	case opRegex, opSemverGte, opSemverLte, opInCIDR:
		im.warnf("%s: the Go SDK 5.1.0 does not know this operator and skips the strategy, browser SDKs get the "+
			"answer of the recent SDKs", where)
	}
	if listOperator(c.Operator) {
		if len(c.Values) == 0 && checkSupported(cond, im.file) != nil {
			im.warnf("%s: it has no value; the flag is always off in the SDKs based on Yggdrasil", where)
		}
		if slices.Contains(c.Values, "") {
			im.warnf("%s: it has an empty value, which also matches a user without value in the Go SDK only", where)
		}
		return
	}
	if ck, err := compileConstraint(cond, []string{c.Value}); err != nil || ck == nil {
		im.warnf("%s: unknown operator or invalid value %q, the strategy matches nobody", where, c.Value)
		return
	}
	if strings.HasPrefix(c.Operator, "DATE_") && c.ContextName != fieldCurrentTime {
		im.warnf("%s: a user without value is compared with the current time, as in the Go SDK; the "+
			"Node.js SDK does it for every user", where)
	}
	if c.Inverted && c.Operator != opRegex {
		im.warnf("%s, inverted: for a user without a valid value the Go SDK answers no, the other SDKs and this "+
			"service answer yes", where)
	}
}
