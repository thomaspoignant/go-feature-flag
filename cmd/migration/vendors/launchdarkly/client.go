package launchdarkly

import (
	"bytes"
	"encoding/json"
	"errors"
	"maps"
	"runtime"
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
	version int64
	values  map[string][]byte // by variation: `"value":...,"variation":...`
	// browser and mobile tell which SDKs may see the flag.
	browser, mobile bool
	trackEvents     bool
	debugUntil      []byte
}

// clientSet is every flag of a snapshot, in the order of their keys.
type clientSet struct {
	list  []clientFlag
	byKey map[string]*clientFlag
}

func clientFlags(s *vendors.Snapshot) *clientSet {
	all := snapshotItems(s)[kindFlags]
	set, _ := s.Derived("client-flags", func() any {
		file := s.Engine.File
		out := make([]clientFlag, 0, len(file.Flags))
		for _, key := range slices.Sorted(maps.Keys(file.Flags)) {
			def := file.Flags[key]
			f := clientFlag{
				key: key, def: def, quoted: append(quote(key), ':'), values: map[string][]byte{},
				version:     itemVersion(all[key]),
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
		byKey := make(map[string]*clientFlag, len(out))
		for i := range out {
			byKey[out[i].key] = &out[i]
		}
		return &clientSet{out, byKey}
	}).(*clientSet)
	return set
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

// answers are the evaluated flags of a context. The document has them all, by key.
type answers struct {
	list     []evaluated
	document []byte
}

// evaluator evaluates flags for a context.
type evaluator struct {
	audience
	flags   *clientSet
	context *context
	eval    *engine.Eval
}

func newEvaluator(s *vendors.Snapshot, a audience) (*evaluator, error) {
	ctx, err := parseContext(a.context)
	if err != nil {
		return nil, err
	}
	e := &engine.Eval{Engine: s.Engine, Context: a.context, Prepared: ctx, Now: time.Now()}
	return &evaluator{audience: a, flags: clientFlags(s), context: ctx, eval: e}, nil
}

func (a audience) sees(f *clientFlag) bool {
	return f != nil && (a.mobile && f.mobile || !a.mobile && f.browser)
}

func (e *evaluator) append(b []byte, f *clientFlag) []byte {
	e.context.required = e.context.required[:0]
	answer, _ := e.eval.Flag(f.key) // the error is in the answer
	return f.encode(b, answer, e.context.required, e.reasons)
}

// evaluating limits how many contexts are evaluated at once. After a change every stream of the client-side SDKs needs
// it, and the results of thousands of them would fill the memory while they share the same processors.
var evaluating = make(chan struct{}, runtime.GOMAXPROCS(0)) //nolint:gochecknoglobals

// evaluateAll gives the answer of each flag that the SDK may see. The others are never mentioned.
func evaluateAll(s *vendors.Snapshot, a audience) (*answers, error) {
	e, err := newEvaluator(s, a)
	if err != nil {
		return nil, err
	}
	evaluating <- struct{}{}
	defer func() { <-evaluating }()
	type part struct {
		flag       *clientFlag
		start, end int
	}
	parts := make([]part, 0, len(e.flags.list))
	doc := append(make([]byte, 0, 1024), '{')
	for i := range e.flags.list {
		f := &e.flags.list[i]
		if !a.sees(f) {
			continue
		}
		if len(parts) > 0 {
			doc = append(doc, ',')
		}
		doc = append(doc, f.quoted...)
		start := len(doc)
		doc = e.append(doc, f)
		parts = append(parts, part{f, start, len(doc)})
	}
	doc = append(doc, '}')
	out := &answers{list: make([]evaluated, 0, len(parts)), document: doc}
	for _, p := range parts {
		out.list = append(out.list, evaluated{p.flag, doc[p.start:p.end:p.end]})
	}
	return out, nil
}

// maxPatches is the number of changed answers above which everything is sent again.
const maxPatches = 20

// changedAnswers gives the answers that are not the same since the previous snapshot. complete is false when the SDK
// would not take them one by one, because a flag is gone or because its version did not grow: an answer can change
// without the flag, when a segment is edited for example.
func changedAnswers(previous, current *vendors.Snapshot, a audience) (list []evaluated, complete bool, err error) {
	keys := affectedFlags(previous, current)
	before, err := newEvaluator(previous, a)
	if err != nil {
		return nil, false, err
	}
	after, err := newEvaluator(current, a)
	if err != nil {
		return nil, false, err
	}
	for _, key := range keys {
		was, is := before.flags.byKey[key], after.flags.byKey[key]
		switch {
		case !a.sees(was) && !a.sees(is):
			continue
		case !a.sees(is):
			return nil, false, nil
		}
		answer := after.append(nil, is)
		if a.sees(was) {
			if bytes.Equal(before.append(nil, was), answer) {
				continue
			}
			if is.version <= was.version {
				return nil, false, nil
			}
		}
		if len(list) == maxPatches {
			return nil, false, nil
		}
		list = append(list, evaluated{is, answer})
	}
	return list, true, nil
}

func (f *clientFlag) encode(b []byte, a engine.Answer, required []string, reasons bool) []byte {
	b = append(b, '{')
	if value, ok := f.values[a.Variation]; ok && a.Variation != "" {
		b = append(b, value...)
	} else {
		b = append(b, `"value":null`...)
	}
	version := strconv.FormatInt(f.version, 10)
	b = append(b, `,"version":`+version+`,"flagVersion":`+version...)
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

// clientTransfer is the same in the second version of the protocol. basis is the state the SDK told us, if any.
func clientTransfer(s *vendors.Snapshot, a *answers, basis string) *batch {
	state := digest(a.document)
	if basis == state {
		return newBatch([]message{intent(s, intentNone)})
	}
	return newBatch(clientObjects(s, a.list, intentFull, state))
}

func clientObjects(s *vendors.Snapshot, list []evaluated, code, state string) []message {
	out := make([]message, 0, len(list)+2)
	out = append(out, intent(s, code))
	for _, e := range list {
		out = append(out, putObject("flag-eval", e.flag.key, e.flag.version, e.json))
	}
	return append(out, transferred(state, s))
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
	keepLast(data, ctx)
	return ctx, err
}

// keepLast removes from a user in the format before contexts what LaunchDarkly ignores when an attribute is both at the
// top and in "custom": the last one of the text wins.
func keepLast(data []byte, ctx map[string]any) {
	custom, ok := ctx["custom"].(map[string]any)
	if _, isContext := ctx[attrKind]; isContext || !ok {
		return
	}
	last := lastPlaces(data)
	for _, k := range userAttributes {
		inside, twice := custom[k]
		switch {
		case !twice || ctx[k] == nil:
		case last[k] > last["custom"]:
			delete(custom, k)
		default:
			delete(ctx, k)
			if inside == nil {
				delete(custom, k)
			}
		}
	}
}

// lastPlaces gives the order of the fields of a JSON object.
func lastPlaces(data []byte) map[string]int {
	out := map[string]int{}
	decoder := json.NewDecoder(bytes.NewReader(data))
	if _, err := decoder.Token(); err != nil {
		return out
	}
	for place := 1; decoder.More(); place++ {
		name, err := decoder.Token()
		var value json.RawMessage
		if err != nil || decoder.Decode(&value) != nil {
			return out
		}
		if k, ok := name.(string); ok {
			out[k] = place
		}
	}
	return out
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
