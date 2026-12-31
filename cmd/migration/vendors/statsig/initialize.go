package statsig

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"maps"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors"
)

// Browsers and mobile applications do not evaluate: they receive the answers of one user, with the names of the flags
// hashed. The answers must also list the gates that were read on the way ("secondary exposures").

type exposure struct {
	Gate      string `json:"gate"`
	GateValue string `json:"gateValue"`
	RuleID    string `json:"ruleID"`
}

type baseAnswer struct {
	Name               string     `json:"name"`
	RuleID             string     `json:"rule_id"`
	IDType             string     `json:"id_type,omitempty"`
	SecondaryExposures []exposure `json:"secondary_exposures"`
}

type gateAnswer struct {
	baseAnswer
	Value bool `json:"value"`
}

type configAnswer struct {
	baseAnswer
	Value              any       `json:"value"`
	Group              string    `json:"group"`
	IsDeviceBased      bool      `json:"is_device_based"`
	IsExperimentActive *bool     `json:"is_experiment_active,omitempty"`
	IsUserInExperiment *bool     `json:"is_user_in_experiment,omitempty"`
	ExplicitParameters *[]string `json:"explicit_parameters,omitempty"`
	GroupName          string    `json:"group_name,omitempty"`
}

type dynamicConfigAnswer struct {
	configAnswer
	IsInLayer *bool `json:"is_in_layer,omitempty"`
	Passed    bool  `json:"passed"`
}

type layerAnswer struct {
	configAnswer
	AllocatedExperimentName       string     `json:"allocated_experiment_name,omitempty"`
	UndelegatedSecondaryExposures []exposure `json:"undelegated_secondary_exposures"`
}

type replayAnswer struct {
	CanRecord        *bool                          `json:"can_record_session,omitempty"`
	Rate             *float64                       `json:"session_recording_rate,omitempty"`
	Blocked          *bool                          `json:"recording_blocked,omitempty"`
	PassesTargeting  *bool                          `json:"passes_session_recording_targeting,omitempty"`
	EventTriggers    map[string]replayTriggerAnswer `json:"session_recording_event_triggers,omitempty"`
	ExposureTriggers map[string]replayTriggerAnswer `json:"session_recording_exposure_triggers,omitempty"`
}

type replayTriggerAnswer struct {
	Values         *[]string `json:"values,omitempty"`
	PassesSampling *bool     `json:"passes_sampling,omitempty"`
}

type allAnswers struct {
	FeatureGates   map[string]gateAnswer          `json:"feature_gates"`
	DynamicConfigs map[string]dynamicConfigAnswer `json:"dynamic_configs"`
	LayerConfigs   map[string]layerAnswer         `json:"layer_configs"`
	SDKParams      map[string]string              `json:"sdkParams"`
	HasUpdates     bool                           `json:"has_updates"`
	Generator      string                         `json:"generator"`
	EvaluatedKeys  map[string]any                 `json:"evaluated_keys"`
	Time           int64                          `json:"time"`
	User           map[string]any                 `json:"user"`
	HashUsed       string                         `json:"hash_used"`
	replayAnswer
}

// result is the answer of a flag with what the clients want to know about it.
type result struct {
	value       any
	passed      bool
	failed      bool // an unsupported condition
	rule, group string
	idType      string
	experiment  *bool
	delegate    string
	// exposures before the delegation are in undelegated.
	exposures, undelegated []exposure
}

type evaluation struct {
	engine *engine.Engine
	file   *flagfile.File
	user   map[string]any
	hash   func(string) string
	done   map[string]*result
	odd    oddValues
}

// oddValues are the values that only the clients see like the Go SDK, a flag file has {} for them.
type oddValues struct {
	// Nulls has the values that are null, by the name of the flag and the index of the rule, or -1 for the default value.
	Nulls map[string]bool `json:"nulls"`
	// Layers has the default values of the layers whose type is wrong: they are still given to their experiments.
	Layers map[string]map[string]any `json:"layers"`
	// Types has the flags whose type is wrong.
	Types map[string]bool `json:"types"`
}

func oddValuesOf(file *flagfile.File) oddValues {
	out := oddValues{map[string]bool{}, map[string]map[string]any{}, map[string]bool{}}
	d := newDocument(file)
	for key, f := range file.Flags {
		raw, err := d.flag(key, f)
		if err != nil || isGate(key) {
			continue // Render already refuses the file
		}
		var spec struct {
			DefaultValue json.RawMessage `json:"defaultValue"`
			Rules        []nativeRule    `json:"rules"`
			Groups       []nativeGroup   `json:"groups"`
		}
		lenient(raw, &spec)
		prefix, name := splitKey(key)
		empty := prefix != prefixAutotune && !strings.EqualFold(typeOf(raw), typeConfig)
		out.Types[key] = empty
		if empty && prefix == prefixLayer {
			out.Layers[name] = object(spec.DefaultValue)
		}
		values := map[int]json.RawMessage{-1: spec.DefaultValue}
		for i, r := range spec.Rules {
			values[i] = r.ReturnValue
		}
		if prefix == prefixAutotune {
			for i, g := range spec.Groups {
				values[i] = g.ParameterValues
			}
		}
		for i, v := range values {
			if empty || string(v) == jsonNull {
				out.Nulls[valueKey(key, i)] = true
			}
		}
	}
	return out
}

func valueKey(flag string, i int) string { return strconv.Itoa(i) + " " + flag }

// null forgets a value that is null for the Go SDK.
func (ev *evaluation) null(r *result, flag string, i int) {
	if ev.odd.Nulls[valueKey(flag, i)] {
		r.value = nil
	}
}

func hasher(algorithm string) (string, func(string) string) {
	switch algorithm {
	case "none":
		return algorithm, func(name string) string { return name }
	case "djb2":
		return algorithm, djb2
	}
	return "sha256", func(name string) string {
		sum := sha256.Sum256([]byte(name))
		return base64.StdEncoding.EncodeToString(sum[:])
	}
}

func djb2(name string) string {
	var h int32
	for _, c := range name {
		h = h<<5 - h + c
	}
	return strconv.FormatUint(uint64(uint32(h)), 10) // #nosec G115 -- the SDKs do the same conversion
}

func initializeResponse(s *vendors.Snapshot, user map[string]any, key, algorithm string) *allAnswers {
	file := s.Engine.File
	if ids, _ := user[fieldCustomIDs].(map[string]any); text(user, fieldUserID) == "" && len(ids) == 0 {
		return &allAnswers{User: map[string]any{fieldUserID: "", fieldCustomIDs: nil}} // what the Go SDK answers
	}
	algorithm, hash := hasher(algorithm)
	var settings nativeSettings
	_ = fromExtra(file.Extra, &settings) // Render already read it
	app, ok := settings.HashedSDKKeysToAppIDs[djb2(key)]
	if !ok {
		app = settings.SDKKeysToAppIDs[key]
	}
	entities, filtered := settings.HashedSDKKeysToEntities[djb2(key)]

	seen := maps.Clone(user)
	seen[appKey] = app // even an empty one: a client key does not have the app of the environment
	ev := &evaluation{engine: s.Engine, file: file, user: seen, hash: hash, done: map[string]*result{}}
	_ = json.Unmarshal(s.Cached("statsig-odd-values", func() []byte {
		data, _ := json.Marshal(oddValuesOf(file))
		return data
	}), &ev.odd)
	shown := maps.Clone(user)
	delete(shown, "privateAttributes")
	out := &allAnswers{
		FeatureGates: map[string]gateAnswer{}, DynamicConfigs: map[string]dynamicConfigAnswer{},
		LayerConfigs: map[string]layerAnswer{}, SDKParams: map[string]string{}, HasUpdates: true,
		Generator: "go-feature-flag", Time: s.Revision, User: shown, HashUsed: algorithm,
		EvaluatedKeys: map[string]any{fieldUserID: text(user, fieldUserID), fieldCustomIDs: user[fieldCustomIDs]},
	}
	for flag, def := range file.Flags {
		apps, _ := def.Extra["targetAppIDs"].([]any)
		if app != "" && !slices.Contains(apps, any(app)) {
			continue
		}
		prefix, name := splitKey(flag)
		switch prefix {
		case prefixGate:
			entity := text(def.Extra, "entity")
			if (filtered && !slices.Contains(entities.Gates, name)) ||
				strings.EqualFold(entity, "segment") || strings.EqualFold(entity, "holdout") {
				continue
			}
			r := ev.eval(flag)
			out.FeatureGates[hash(name)] = gateAnswer{ev.base(name, r), r.value == true}
		case prefixConfig, prefixAutotune:
			if filtered && !slices.Contains(entities.Configs, name) {
				continue
			}
			out.DynamicConfigs[hash(name)] = ev.config(flag, name, &settings)
		case prefixLayer:
			out.LayerConfigs[hash(name)] = ev.layer(flag, name)
		}
	}
	out.replayAnswer = replay(settings.SessionReplayInfo, out.FeatureGates, hash)
	return out
}

func (ev *evaluation) base(name string, r *result) baseAnswer {
	return baseAnswer{Name: ev.hash(name), RuleID: r.rule, IDType: r.idType, SecondaryExposures: r.exposures}
}

func flagOf(def *flagfile.Flag, name string) *bool {
	v, _ := def.Extra[name].(bool)
	return &v
}

// parameters gives nil when Statsig did not write any list.
func parameters(def *flagfile.Flag) []string {
	list, ok := def.Extra["explicitParameters"].([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(list))
	for _, v := range list {
		if s, ok := v.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func (ev *evaluation) config(flag, name string, settings *nativeSettings) dynamicConfigAnswer {
	r, def := ev.eval(flag), ev.file.Flags[flag]
	out := dynamicConfigAnswer{configAnswer: configAnswer{baseAnswer: ev.base(name, r), Value: r.value}}
	if prefix, _ := splitKey(flag); prefix == prefixAutotune {
		return out
	}
	out.Group, out.GroupName, out.Passed = r.rule, r.group, r.passed
	out.IsDeviceBased = strings.EqualFold(text(def.Extra, "idType"), "stableid")
	if !strings.EqualFold(text(def.Extra, "entity"), "experiment") {
		return out
	}
	yes := true
	out.IsUserInExperiment = flagfile.Ptr(r.experiment != nil && *r.experiment)
	out.IsExperimentActive = flagOf(def, "isActive")
	if !*flagOf(def, "hasSharedParams") {
		return out
	}
	out.IsInLayer, out.ExplicitParameters = &yes, flagfile.Ptr(parameters(def))
	for _, layer := range slices.Sorted(maps.Keys(settings.Layers)) {
		if !slices.Contains(settings.Layers[layer], name) {
			continue
		}
		if l := ev.file.Flags[prefixLayer+layer]; l != nil && l.OffVariation != nil {
			merged := map[string]any{}
			maps.Copy(merged, ev.odd.Layers[layer])
			for _, v := range []any{l.Variations[*l.OffVariation], r.value} {
				if m, ok := v.(map[string]any); ok {
					maps.Copy(merged, m)
				}
			}
			out.Value = merged
		}
	}
	return out
}

func (ev *evaluation) layer(flag, name string) layerAnswer {
	r, def := ev.eval(flag), ev.file.Flags[flag]
	out := layerAnswer{
		configAnswer: configAnswer{
			baseAnswer: ev.base(name, r), Value: r.value, Group: r.rule,
			ExplicitParameters: flagfile.Ptr(append([]string{}, parameters(def)...)),
			IsDeviceBased:      strings.EqualFold(text(def.Extra, "idType"), "stableid"),
		},
		UndelegatedSecondaryExposures: r.undelegated,
	}
	if r.delegate == "" {
		return out
	}
	d, experiment := ev.eval(prefixConfig+r.delegate), ev.file.Flags[prefixConfig+r.delegate]
	out.AllocatedExperimentName = ev.hash(r.delegate)
	out.IsUserInExperiment = flagfile.Ptr(d.experiment != nil && *d.experiment)
	if experiment == nil {
		return out
	}
	out.IsExperimentActive = flagOf(experiment, "isActive")
	out.GroupName = d.group
	if p := parameters(experiment); len(p) > 0 {
		out.ExplicitParameters = &p
	}
	return out
}

// eval gives the answer of a flag with its exposures. The answer comes from the engine; the exposures from the
// conditions of the rules up to the matching one.
func (ev *evaluation) eval(flag string) *result {
	if r := ev.done[flag]; r != nil {
		return r
	}
	r := &result{exposures: []exposure{}, undelegated: []exposure{}}
	ev.done[flag] = r // stops the cycles, which are errors anyway
	def := ev.file.Flags[flag]
	if def == nil {
		return r
	}
	prefix, _ := splitKey(flag)
	a := ev.engine.Evaluate(flag, ev.user)
	r.value, r.idType = a.Value, text(def.Extra, "idType")
	if prefix == prefixAutotune {
		ev.autotune(r, flag, def, &a)
		return r
	}
	ev.null(r, flag, -1)
	last := len(def.Targeting) - 1
	switch a.Reason {
	case engine.ReasonError:
		r.failed, r.idType, last = true, "", a.ErrorRule
	case engine.ReasonOff:
		r.rule, last = "disabled", -1
	case engine.ReasonDefault:
		r.rule = ruleDefault
		if _, ok := everybody(def); ok {
			if r.passed = def.OffVariation != nil && a.Variation != *def.OffVariation; r.passed {
				r.value = a.Value
			}
		}
	case engine.ReasonRule:
		last = a.Rule
		ev.matched(r, flag, def, &a)
	}
	for i := range last + 1 {
		found, failed := ev.exposed(&def.Targeting[i])
		if failed && r.failed && i == last {
			r.exposures, r.undelegated = found, nil
			return r
		}
		r.exposures = unique(append(r.exposures, found...))
	}
	r.undelegated = r.exposures
	if ev.odd.Types[flag] {
		r.undelegated, r.experiment = nil, nil // the Go SDK does not tell them
	}
	if a.Delegate == nil && !r.failed || last < 0 {
		return r
	}
	// The rule serves another flag.
	key := def.Targeting[last].Flag
	inner := *ev.eval(key)
	_, inner.delegate = splitKey(key)
	inner.undelegated = r.exposures
	inner.exposures = unique(append(slices.Clone(r.exposures), inner.exposures...))
	*r = inner
	return r
}

// matched gives the answer of the rule that serves a user.
func (ev *evaluation) matched(r *result, flag string, def *flagfile.Flag, a *engine.Answer) {
	rule := &def.Targeting[a.Rule]
	r.rule, r.group = text(rule.Extra, "id"), text(rule.Extra, "groupName")
	if v, ok := rule.Extra["isExperimentGroup"].(bool); ok {
		r.experiment = &v
	}
	// Out of the percentage of the rule, the default value is served.
	gate := strings.HasPrefix(flag, prefixGate)
	r.passed = def.OffVariation != nil && a.Variation != *def.OffVariation || rule.Split == nil && !gate
	if r.value = a.Value; r.passed {
		ev.null(r, flag, a.Rule)
	} else {
		ev.null(r, flag, -1)
	}
}

// exposed lists the gates read by a rule. failed is true when the SDKs do not support one of its conditions.
func (ev *evaluation) exposed(rule *flagfile.Rule) (list []exposure, failed bool) {
	list = []exposure{}
	if rule.If == nil {
		return list, false
	}
	conditions := rule.If.All
	if rule.If.Op != "" {
		conditions = []flagfile.Condition{*rule.If}
	}
	for i := range conditions {
		c := &conditions[i]
		if c.Op != opPassGate && c.Op != opFailGate {
			failed = failed || ev.unsupported(c)
			continue
		}
		if len(c.Values) == 0 {
			continue
		}
		name, ok := c.Values[0].(string)
		if !ok {
			continue
		}
		gate := ev.eval(prefixGate + name)
		if gate.failed {
			failed = true
			continue
		}
		list = append(list, gate.exposures...)
		if !strings.HasPrefix(name, "segment:") {
			list = append(list, exposure{ev.hash(name), strconv.FormatBool(gate.value == true), gate.rule})
		}
	}
	return list, failed
}

func (ev *evaluation) unsupported(c *flagfile.Condition) bool {
	get, err := source(c, engine.Scope{File: ev.file})
	if err != nil || get == nil {
		return true
	}
	if c.Op == opInSegment || c.Op == opNotInSegment {
		if first(c.Values) == nil {
			return true
		}
		u, err := parseUser(ev.user)
		return err != nil || get(&engine.Eval{Prepared: u}) == nil // the only failure that depends on the user
	}
	return compileOperator(c.Op, c.Values, c.Extra[extraNotAList] == nil) == nil
}

func (ev *evaluation) autotune(r *result, flag string, def *flagfile.Flag, a *engine.Answer) {
	r.exposures = nil
	ev.null(r, flag, -1)
	if def.DefaultRule != nil && def.DefaultRule.Split != nil {
		r.idType = def.DefaultRule.Split.Attribute
	}
	if a.Reason == engine.ReasonOff {
		r.rule = "prestart"
		return
	}
	if len(def.Targeting) > 0 && def.Targeting[0].If != nil && len(def.Targeting[0].If.Values) > 0 {
		name, _ := def.Targeting[0].If.Values[0].(string)
		gate := ev.eval(prefixGate + name)
		// The SDK does not hash the name here.
		r.exposures = []exposure{{name, strconv.FormatBool(gate.value == true), gate.rule}}
	}
	if a.Reason == engine.ReasonRule {
		r.rule = ruleTargeting
		return
	}
	if a.Reason != engine.ReasonDefault || def.DefaultRule == nil || def.DefaultRule.Split == nil {
		return
	}
	for i, b := range def.DefaultRule.Split.Buckets {
		if b.Variation == a.Variation {
			r.value = a.Value
			ev.null(r, flag, i)
			r.rule = text(b.Extra, "id")
			if a.InExperiment {
				r.rule += ":explore"
			}
			return
		}
	}
}

func replay(info *nativeReplay, gates map[string]gateAnswer, hash func(string) string) replayAnswer {
	if info == nil {
		return replayAnswer{}
	}
	sampled := func(rate float64) bool { return rand.Float64() <= rate } // #nosec G404 -- like the SDKs
	record := info.RecordingBlocked == nil || !*info.RecordingBlocked
	out := replayAnswer{Blocked: info.RecordingBlocked, Rate: info.SamplingRate, CanRecord: &record}
	if info.SamplingRate != nil && !sampled(*info.SamplingRate) {
		record = false
	}
	if info.TargetingGate != nil {
		out.PassesTargeting = flagfile.Ptr(gates[hash(*info.TargetingGate)].Value)
		record = record && *out.PassesTargeting
	}
	triggers := func(all map[string]nativeReplayTrigger, name func(string) string) map[string]replayTriggerAnswer {
		if all == nil {
			return nil
		}
		answers := make(map[string]replayTriggerAnswer, len(all))
		for k, t := range all {
			a := replayTriggerAnswer{Values: t.Values}
			if t.SamplingRate != nil {
				a.PassesSampling = flagfile.Ptr(sampled(*t.SamplingRate))
			}
			answers[name(k)] = a
		}
		return answers
	}
	out.EventTriggers = triggers(info.EventTriggers, func(name string) string { return name })
	out.ExposureTriggers = triggers(info.ExposureTriggers, hash)
	return out
}

func unique(list []exposure) []exposure {
	out := make([]exposure, 0, len(list))
	seen := make(map[exposure]bool, len(list))
	for _, e := range list {
		if !seen[e] {
			seen[e] = true
			out = append(out, e)
		}
	}
	return out
}
