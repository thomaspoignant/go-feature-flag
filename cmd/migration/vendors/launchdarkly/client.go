package launchdarkly

import (
	"bytes"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors"
)

// clientFlag is what evaluating a flag for the SDKs of browsers and phones needs, prepared once per snapshot.
type clientFlag struct {
	key     string
	quoted  []byte // `"key":`
	def     *flagfile.Flag
	version string
	values  map[string][]byte // by variation: `"value":...,"variation":...`
	// browser and mobile tell which SDKs may see the flag.
	browser, mobile bool
	trackEvents     bool
	debugUntil      []byte
}

func clientFlags(s *vendors.Snapshot) []clientFlag {
	all := snapshotItems(s)[kindFlags]
	list, _ := s.Derived("client-flags", func() any {
		file := s.Engine.File
		out := make([]clientFlag, 0, len(file.Flags))
		for _, key := range slices.Sorted(maps.Keys(file.Flags)) {
			def := file.Flags[key]
			f := clientFlag{
				key: key, def: def, quoted: append(quote(key), ':'), values: map[string][]byte{},
				version:     strconv.FormatInt(itemVersion(all[key]), 10),
				trackEvents: flagged(def.Extra, "trackEvents"),
			}
			f.browser, f.mobile = flagged(def.Extra, "clientSide"), true
			if a, ok := def.Extra["clientSideAvailability"].(map[string]any); ok {
				f.browser, f.mobile = flagged(a, "usingEnvironmentId"), flagged(a, "usingMobileKey")
			}
			if until := optional(def.Extra, "debugEventsUntilDate"); until != nil {
				f.debugUntil = []byte(strconv.FormatFloat(*until, 'f', -1, 64))
			}
			for i, name := range order(def) {
				value, err := json.Marshal(sameForm(def.Variations[name], def.Extra))
				if err != nil {
					continue // impossible: it was read from JSON or YAML
				}
				f.values[name] = slices.Concat([]byte(`"value":`), value, []byte(`,"variation":`+strconv.Itoa(i)))
			}
			out = append(out, f)
		}
		return out
	}).([]clientFlag)
	return list
}

// audience is who receives evaluated flags.
type audience struct {
	mobile  bool
	reasons bool // the application asked for the reasons
	context map[string]any
}

// evaluated is the answer of one flag, as a JSON object.
type evaluated struct {
	flag *clientFlag
	json []byte
}

// evaluateAll gives the answer of each flag that the SDK may see. The others are never mentioned.
func evaluateAll(s *vendors.Snapshot, a audience) ([]evaluated, error) {
	ctx, err := parseContext(a.context)
	if err != nil {
		return nil, err
	}
	e := &engine.Eval{Engine: s.Engine, Context: a.context, Prepared: ctx, Now: time.Now()}
	flags := clientFlags(s)
	out := make([]evaluated, 0, len(flags))
	for i := range flags {
		f := &flags[i]
		if (a.mobile && !f.mobile) || (!a.mobile && !f.browser) {
			continue
		}
		ctx.required = ctx.required[:0]
		answer, _ := e.Flag(f.key) // the error is in the answer
		out = append(out, evaluated{f, f.encode(answer, ctx.required, a.reasons)})
	}
	return out, nil
}

func (f *clientFlag) encode(a engine.Answer, required []string, reasons bool) []byte {
	b := make([]byte, 0, 128)
	b = append(b, '{')
	if value, ok := f.values[a.Variation]; ok && a.Variation != "" {
		b = append(b, value...)
	} else {
		b = append(b, `"value":null`...)
	}
	b = append(b, `,"version":`+f.version+`,"flagVersion":`+f.version...)
	// The events of an experiment always carry the reason.
	experiment := a.InExperiment
	switch a.Reason {
	case engine.ReasonRule:
		experiment = experiment || flagged(f.def.Targeting[a.Rule].Extra, "trackEvents")
	case engine.ReasonDefault:
		experiment = experiment || flagged(f.def.Extra, "trackEventsFallthrough")
	}
	b = append(b, `,"trackEvents":`+strconv.FormatBool(f.trackEvents || experiment)...)
	if experiment {
		b = append(b, `,"trackReason":true`...)
	}
	if reasons || experiment {
		reason, err := json.Marshal(f.reason(a))
		if err == nil {
			b = append(append(b, `,"reason":`...), reason...)
		}
	}
	if f.debugUntil != nil {
		b = append(append(b, `,"debugEventsUntilDate":`...), f.debugUntil...)
	}
	for i, key := range required {
		if i == 0 {
			b = append(b, `,"prerequisites":[`...)
		} else {
			b = append(b, ',')
		}
		b = append(b, quote(key)...)
		if i == len(required)-1 {
			b = append(b, ']')
		}
	}
	return append(b, '}')
}

type nativeReason struct {
	Kind            string `json:"kind"`
	RuleIndex       *int   `json:"ruleIndex,omitempty"`
	RuleID          string `json:"ruleId,omitempty"`
	PrerequisiteKey string `json:"prerequisiteKey,omitempty"`
	InExperiment    bool   `json:"inExperiment,omitempty"`
	ErrorKind       string `json:"errorKind,omitempty"`
}

func (f *clientFlag) reason(a engine.Answer) nativeReason {
	r := nativeReason{InExperiment: a.InExperiment}
	switch a.Reason {
	case engine.ReasonOff:
		r.Kind = "OFF"
	case engine.ReasonDefault:
		r.Kind = "FALLTHROUGH"
	case engine.ReasonRequirement:
		r.Kind, r.PrerequisiteKey = "PREREQUISITE_FAILED", a.Requirement
	case engine.ReasonRule:
		if a.RuleKind == kindTarget {
			r.Kind = "TARGET_MATCH"
			break
		}
		r.Kind, r.RuleID = "RULE_MATCH", a.RuleName
		r.RuleIndex = flagfile.Ptr(a.Rule)
		for _, t := range f.def.Targeting[:a.Rule] {
			if t.Kind == kindTarget {
				*r.RuleIndex--
			}
		}
	default:
		r.Kind, r.ErrorKind = "ERROR", "MALFORMED_FLAG"
	}
	return r
}

// clientDocument is the object sent to the SDKs, by flag key.
func clientDocument(list []evaluated) []byte {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, e := range list {
		if i > 0 {
			b.WriteByte(',')
		}
		b.Write(e.flag.quoted)
		b.Write(e.json)
	}
	b.WriteByte('}')
	return b.Bytes()
}

// clientTransfer is the same in the second version of the protocol. basis is the state the SDK told us, if any.
func clientTransfer(s *vendors.Snapshot, list []evaluated, basis string) *batch {
	state := digest(clientDocument(list))
	if basis == state {
		return newBatch([]message{intent(s, intentNone)})
	}
	out := make([]message, 0, len(list)+2)
	out = append(out, intent(s, intentFull))
	for _, e := range list {
		version, _ := strconv.ParseInt(e.flag.version, 10, 64)
		out = append(out, putObject("flag-eval", e.flag.key, version, e.json))
	}
	return newBatch(append(out, transferred(state, s)))
}

// readContext reads the context sent by an SDK.
func readContext(data []byte) (map[string]any, error) {
	var ctx map[string]any
	if err := json.Unmarshal(data, &ctx); err != nil {
		return nil, err
	}
	if ctx == nil {
		return nil, errors.New("the context is not an object")
	}
	_, err := parseContext(ctx)
	return ctx, err
}

// fullKey identifies a context, with the kind of each of its parts. It is what the application signs in secure mode.
func fullKey(ctx *context) string {
	if ctx.onlyUser() {
		key, _ := ctx.key(userKind)
		return key
	}
	escape := strings.NewReplacer("%", "%25", ":", "%3A")
	parts := make([]string, 0, len(ctx.kinds))
	for _, kind := range slices.Sorted(slices.Values(ctx.kinds)) {
		key, _ := ctx.key(kind)
		parts = append(parts, kind+":"+escape.Replace(key))
	}
	return strings.Join(parts, ":")
}
