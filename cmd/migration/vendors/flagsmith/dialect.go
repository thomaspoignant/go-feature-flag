package flagsmith

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
)

// Fields of the evaluation context. Without an identifier, the flags of the environment are evaluated.
const (
	contextIdentifier = "identifier"
	contextTraits     = "traits"
	// contextKey replaces the key used to bucket the user, "<environment key>_<identifier>" by default.
	contextKey = "key"
	// contextEngine says whose answers are wanted. The evaluators of Flagsmith do not agree on everything: by default
	// the answers are those of its Python core, which its server runs for every SDK in remote evaluation. EngineGo asks
	// for those of the Go SDK in local evaluation.
	contextEngine = "engine"
	EngineGo      = "go"
)

// Operators of Flagsmith.
const (
	opEqual          = "EQUAL"
	opNotEqual       = "NOT_EQUAL"
	opGreater        = "GREATER_THAN"
	opGreaterOrEqual = "GREATER_THAN_INCLUSIVE"
	opLess           = "LESS_THAN"
	opLessOrEqual    = "LESS_THAN_INCLUSIVE"
	opContains       = "CONTAINS"
	opNotContains    = "NOT_CONTAINS"
	opRegex          = "REGEX"
	opModulo         = "MODULO"
	opIn             = "IN"
	opIsSet          = "IS_SET"
	opIsNotSet       = "IS_NOT_SET"
	opPercentage     = "PERCENTAGE_SPLIT"
)

const semverSuffix = ":semver"

type dialect struct{}

var _ engine.Dialect = dialect{}

// state is the evaluation context, and what is already known while a flag is evaluated.
type state struct {
	goSDK       bool
	hasIdentity bool
	identifier  string
	key         string
	traits      map[string]any

	segments map[string]bool
	// What follows is used by the conditions reading the answer of another flag.
	flags     map[string]*engine.Answer
	resolving []string
	opened    map[string]int
	circular  map[string]bool
	cuts      int
}

// Prepare implements engine.Dialect.
func (dialect) Prepare(ctx map[string]any) (any, error) {
	st := &state{goSDK: ctx[contextEngine] == EngineGo}
	switch id := ctx[contextIdentifier].(type) {
	case nil:
	case string:
		st.hasIdentity, st.identifier = true, id
	default:
		return nil, fmt.Errorf("the identifier must be a text")
	}
	st.key, _ = ctx[contextKey].(string)
	if st.hasIdentity {
		st.traits, _ = ctx[contextTraits].(map[string]any)
	}
	return st, nil
}

func (st *state) identityKey(file *flagfile.File) string {
	if st.key == "" {
		st.key = text(file.Extra, extraAPIKey) + "_" + st.identifier
	}
	return st.key
}

// CheckRequirement implements engine.Dialect.
func (dialect) CheckRequirement(*engine.Eval, *flagfile.Requirement) (bool, error) {
	return false, errors.New("requires does not exist in Flagsmith")
}

// CompileSplit implements engine.Dialect. The last bucket takes the users who are in no other.
func (dialect) CompileSplit(s *flagfile.Split, _ engine.Scope) (engine.Splitter, error) {
	if s.Method != methodSplit || len(s.Buckets) == 0 {
		return nil, fmt.Errorf("a split needs the method %q and buckets", methodSplit)
	}
	options, control := s.Buckets[:len(s.Buckets)-1], s.Buckets[len(s.Buckets)-1].Variation
	return func(e *engine.Eval) (engine.Outcome, bool, error) {
		st := e.Prepared.(*state) //nolint:forcetypeassert // set by Prepare
		if !st.hasIdentity {
			return engine.Outcome{Variation: control}, true, nil
		}
		place, limit := percentage(s.Salt, st.identityKey(e.Engine.File)), 0.0
		for i := range options {
			start := limit
			limit += options[i].Weight
			// On the limit itself, the Go SDK gives the option and the Python core the next one.
			if st.goSDK && place <= limit || !st.goSDK && start <= place && place < limit {
				return engine.Outcome{Variation: options[i].Variation}, true, nil
			}
		}
		return engine.Outcome{Variation: control}, true, nil
	}, nil
}

// CompileOp implements engine.Dialect.
func (dialect) CompileOp(c *flagfile.Condition, scope engine.Scope) (engine.Matcher, error) {
	if c.Negate || c.Split != nil {
		return nil, fmt.Errorf("condition %q: negate and split do not exist in Flagsmith", c.Op)
	}
	targeting := c.Op == opSegment || c.Op == opIdentifier
	if targeting != (scope.Segment == "") {
		return nil, fmt.Errorf("flags are targeted with %q or %q, and segments with the operators of Flagsmith, not %q",
			opSegment, opIdentifier, c.Op)
	}
	if targeting {
		return compileTargeting(c, scope)
	}
	if len(c.Values) > 1 {
		return nil, fmt.Errorf("condition %q: only one value is possible", c.Op)
	}
	l := &leaf{op: c.Op, property: c.Attribute, segment: scope.Segment}
	if len(c.Values) == 1 {
		s, ok := c.Values[0].(string)
		if !ok {
			return nil, fmt.Errorf("condition %q: the value %v is not a text, add quotes", c.Op, c.Values[0])
		}
		l.value, l.hasValue = s, true
	}
	if !l.hasValue && needsValue(c.Op) {
		return nil, errNoValue(c.Op)
	}
	l.prepare()
	return func(e *engine.Eval) (bool, error) {
		st := e.Prepared.(*state) //nolint:forcetypeassert // set by Prepare
		if st.goSDK {
			return l.matchGo(e, st), nil
		}
		return l.matchServer(e, st), nil
	}, nil
}

//nolint:gocognit // the matcher shares what was compiled; its order is the one of Flagsmith
func compileTargeting(c *flagfile.Condition, scope engine.Scope) (engine.Matcher, error) {
	values, err := conditionValues(c)
	if err != nil {
		return nil, err
	}
	// When the segments of a flag read other flags, Flagsmith goes through all of them to find the circular references.
	var all []string
	dependent := false
	for _, r := range scope.File.Flags[scope.Flag].Targeting {
		if r.If == nil || r.If.Op != opSegment {
			continue
		}
		for _, v := range r.If.Values {
			key, _ := v.(string)
			if s := scope.File.Segments[key]; s != nil {
				all = append(all, key)
				dependent = dependent || len(flagsRead(s)) > 0
			}
		}
	}
	if !dependent {
		all = nil
	}
	if c.Op == opIdentifier {
		goHas := setOf(func() []string { return goList(strings.Join(values, ",")) })
		return func(e *engine.Eval) (bool, error) {
			st := e.Prepared.(*state) //nolint:forcetypeassert // set by Prepare
			for _, key := range all {
				st.inSegment(e, key)
			}
			if st.goSDK { // it joins the identifiers with commas, so one having a comma is read as several
				return st.hasIdentity && goHas(st.identifier), nil
			}
			return st.hasIdentity && slices.Contains(values, st.identifier), nil
		}, nil
	}
	free := make([]bool, len(values))
	for i, key := range values {
		s := scope.File.Segments[key]
		if s == nil {
			return nil, fmt.Errorf("the segment %q does not exist", key)
		}
		free[i] = worksWithoutIdentity(s)
	}
	return func(e *engine.Eval) (bool, error) {
		st := e.Prepared.(*state) //nolint:forcetypeassert // set by Prepare
		for _, key := range all {
			st.inSegment(e, key)
		}
		for i, key := range values {
			if (st.hasIdentity || free[i]) && st.inSegment(e, key) {
				return true, nil
			}
		}
		return false, nil
	}, nil
}

// inSegment tells if the user is in the segment. A segment that depends on itself, through the answer of flags,
// matches nobody.
func (st *state) inSegment(e *engine.Eval, key string) bool {
	if in, ok := st.segments[key]; ok {
		return in
	}
	if first, ok := st.opened[key]; ok {
		st.cut(first)
		return false
	}
	if st.segments == nil {
		st.segments, st.opened = map[string]bool{}, map[string]int{}
	}
	cuts := st.cuts
	st.opened[key] = len(st.resolving)
	in, err := e.Segment(key)
	delete(st.opened, key)
	if st.cuts != cuts || err != nil {
		return false
	}
	st.segments[key] = in
	return in
}

func (st *state) cut(first int) {
	for _, name := range st.resolving[first:] {
		st.circular[name] = true
	}
	st.cuts++
}

// answer evaluates another flag. It is nil when the flag does not exist or depends on itself.
func (st *state) answer(e *engine.Eval, name string) *engine.Answer {
	if a, ok := st.flags[name]; ok {
		return a
	}
	if st.flags == nil {
		st.flags, st.circular = map[string]*engine.Answer{}, map[string]bool{}
	}
	if len(st.resolving) == 0 {
		st.resolving = []string{e.FlagKey}
		defer func() { st.resolving = nil }()
	}
	if first := slices.Index(st.resolving, name); first >= 0 {
		st.cut(first)
		return nil
	}
	if !e.HasFlag(name) {
		return nil
	}
	st.resolving = append(st.resolving, name)
	a, err := e.Flag(name)
	st.resolving = st.resolving[:len(st.resolving)-1]
	if err != nil || st.circular[name] {
		return nil
	}
	st.flags[name] = &a
	return &a
}

// lookup reads a path. The answer is nil when there is nothing there, or something else than a text, a number or
// a boolean.
func (st *state) lookup(e *engine.Eval, p *path) any {
	names, file := p.names, e.Engine.File
	var v any
	switch st.field(names[0]) {
	case "environment":
		switch st.field(names[1]) {
		case fieldKey:
			v = text(file.Extra, extraAPIKey)
		case fieldName:
			v = file.Source.Environment
		}
		names = names[2:]
	case "identity":
		if !st.hasIdentity {
			return nil
		}
		switch st.field(names[1]) {
		case contextIdentifier:
			v = st.identifier
		case fieldKey:
			v = st.identityKey(file)
		case contextTraits:
			v = st.traits
		}
		names = names[2:]
	case "features":
		if len(names) < 3 {
			return nil
		}
		v = st.featureField(file, names[1], st.field(names[2]))
		if st.goSDK {
			v = flagfile.Rounded(v)
		}
		names = st.fields(names[3:])
	case rootFlags:
		// The Go SDK reads no deeper, and wants the exact name.
		if len(names) < 3 || st.goSDK && (len(names) > 3 || names[0] != rootFlags) {
			return nil
		}
		if a := st.answer(e, names[1]); a != nil {
			v = st.flagField(file, names[1], names[2], *a)
		}
		names = names[3:]
	}
	for _, name := range names {
		object, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = object[name]
	}
	switch v.(type) {
	case string, bool, float64, int, json.Number:
		return v
	}
	return nil
}

const rootFlags = "flags"

// field gives the name of a field of the evaluation context: the Go SDK accepts it with any case.
func (st *state) field(name string) string {
	if st.goSDK {
		return strings.ToLower(name)
	}
	return name
}

func (st *state) fields(names []string) []string {
	out := make([]string, len(names))
	for i, name := range names {
		out[i] = st.field(name)
	}
	return out
}

// Fields of the metadata of a feature.
const (
	fieldMetadata = "metadata"
	fieldID       = "id"
)

// featureField reads the default state of a feature.
func (st *state) featureField(file *flagfile.File, name, field string) any {
	f := file.Flags[name]
	if f == nil || f.DefaultRule == nil {
		return nil
	}
	switch field {
	case fieldEnabled:
		return defaultState(f)[field]
	case fieldValue:
		return st.value(defaultState(f))
	case fieldName:
		return name
	case fieldKey:
		return stateKey(name, f.DefaultRule)
	case fieldMetadata:
		return st.metadata(file, name, f.DefaultRule)
	}
	return nil
}

// Names at the end of a path like $.features.<name>.enabled. The first two are also the fields of a variation.
const (
	fieldValue   = "value"
	fieldEnabled = "enabled"
	fieldName    = "name"
	fieldKey     = "key"
)

// value reads the value of a state. For the Python core, 5.0 is not a whole number.
func (st *state) value(v map[string]any) any {
	if f, ok := v[fieldValue].(float64); ok && v[fieldDecimals] == true && !st.goSDK {
		data, err := json.Marshal(nativeValue{v: f, decimals: true})
		if err == nil {
			return json.Number(data)
		}
	}
	return v[fieldValue]
}

// metadata is what the evaluators know about a feature. The Go SDK has its own names.
func (st *state) metadata(file *flagfile.File, name string, rule *flagfile.Rule) map[string]any {
	id := integer(file.Flags[name].Extra, extraID)
	if id == 0 {
		id = featureIDs(file)[name]
	}
	experiment, _ := rule.Extra[extraExperiment].(map[string]any)
	if !st.goSDK {
		return map[string]any{fieldID: id, extraExperiment: experiment}
	}
	out := map[string]any{"feature_id": id, "featureid": id}
	if experiment != nil {
		in, label := flagged(experiment, fieldInExperiment), text(experiment, fieldName)
		out[extraExperiment] = map[string]any{
			fieldID: integer(experiment, fieldID), fieldName: label, fieldInExperiment: in, "inexperiment": in,
		}
	}
	return out
}

// defaultState is what the environment gives when nothing is chosen for a user.
func defaultState(f *flagfile.Flag) map[string]any {
	if f.DefaultRule == nil {
		return nil
	}
	variation := ""
	if s := f.DefaultRule.Split; s != nil && len(s.Buckets) > 0 {
		variation = s.Buckets[len(s.Buckets)-1].Variation
	} else if f.DefaultRule.Variation != nil {
		variation = *f.DefaultRule.Variation
	}
	v, _ := f.Variations[variation].(map[string]any)
	return v
}

func (st *state) flagField(file *flagfile.File, name, field string, a engine.Answer) any {
	v, _ := a.Value.(map[string]any)
	switch field {
	case fieldValue:
		return st.value(v)
	case fieldEnabled:
		return v[field]
	case fieldName:
		return name
	case "reason":
		reason, _ := st.describe(file, name, a)
		return reason
	case "variant":
		if _, variant := st.describe(file, name, a); variant != "" {
			return variant
		}
	case fieldMetadata:
		if st.goSDK {
			return nil
		}
		rule := file.Flags[name].DefaultRule
		if a.Reason == engine.ReasonRule {
			rule = &file.Flags[name].Targeting[a.Rule]
		}
		if targetsIdentities(rule) {
			rule = &flagfile.Rule{} // the evaluators do not keep the experiment of an identity override
		}
		return st.metadata(file, name, rule)
	}
	return nil
}

// Finish implements engine.Finisher. The Go SDK reads every number in 64 bits, and makes a text of the value of an
// identity override.
func (dialect) Finish(e *engine.Eval, a engine.Answer) engine.Answer {
	st, _ := e.Prepared.(*state)
	v, ok := a.Value.(map[string]any)
	if st == nil || !st.goSDK || !ok {
		return a
	}
	value := flagfile.Rounded(v[fieldValue])
	if a.Reason == engine.ReasonRule && targetsIdentities(&e.FlagDef(e.FlagKey).Targeting[a.Rule]) {
		value = goOverride(value)
	}
	a.Value = map[string]any{fieldEnabled: v[fieldEnabled], fieldValue: value}
	return a
}

func targetsIdentities(rule *flagfile.Rule) bool {
	return rule.Kind == kindIdentity || rule.If != nil && rule.If.Op == opIdentifier
}

// goOverride is what the Go SDK makes of the value of an identity override: always a text, empty without a value.
func goOverride(v any) string {
	if v == nil {
		return ""
	}
	return fmt.Sprint(v)
}

// describe gives the reason and the variant Flagsmith sends with an answer.
func (st *state) describe(file *flagfile.File, name string, a engine.Answer) (reason, variant string) {
	f := file.Flags[name]
	if f == nil {
		return "", ""
	}
	rule := f.DefaultRule
	if a.Reason == engine.ReasonRule {
		rule = &f.Targeting[a.Rule]
	}
	if s := rule.Split; s != nil && len(s.Buckets) > 1 && st.hasIdentity {
		variant = "control"
		for _, b := range s.Buckets[:len(s.Buckets)-1] {
			if b.Variation != a.Variation {
				continue
			}
			share := pythonFloat(b.Weight)
			if st.goSDK {
				share = fmt.Sprintf("%g", b.Weight)
			}
			return "SPLIT; weight=" + share, text(b.Extra, extraKey)
		}
	}
	if a.Reason == engine.ReasonRule {
		if targetsIdentities(rule) {
			return "TARGETING_MATCH; segment=identity_overrides", variant
		}
		if s := file.Segments[rule.If.Values[0].(string)]; s != nil { //nolint:forcetypeassert // checked by CompileOp
			return "TARGETING_MATCH; segment=" + s.Name, variant
		}
	}
	for i := range f.Targeting {
		c := f.Targeting[i].If
		if c.Op == opIdentifier {
			// The Python core only knows the overrides of the identity being evaluated.
			if st.goSDK && st.hasIdentity {
				return "DEFAULT", variant
			}
			continue
		}
		s := file.Segments[c.Values[0].(string)] //nolint:forcetypeassert // checked by CompileOp
		if st.hasIdentity || s != nil && worksWithoutIdentity(s) {
			return "DEFAULT", variant
		}
	}
	return "STATIC", variant
}

// leaf is a condition of a segment.
type leaf struct {
	op, property, value, segment string
	hasValue                     bool

	serverPath, goPath   *path
	serverRegex, goRegex *regexp.Regexp
	// serverHas and goHas look for a text in the list of the value. The list is read once: some are long.
	serverHas, goHas func(s string) bool
}

// setOf reads a list when somebody first looks for something in it.
func setOf(read func() []string) func(s string) bool {
	set := sync.OnceValue(func() map[string]struct{} {
		list := read()
		out := make(map[string]struct{}, len(list))
		for _, s := range list {
			out[s] = struct{}{}
		}
		return out
	})
	return func(s string) bool {
		_, ok := set()[s]
		return ok
	}
}

func (l *leaf) prepare() {
	l.serverPath, l.goPath = parsePath(l.property, false), parsePath(l.property, true)
	if l.op == opIn {
		l.serverHas = setOf(func() []string { return serverList(l.value) })
		l.goHas = setOf(func() []string { return goList(l.value) })
	}
	if l.op == opRegex {
		// An invalid expression matches nothing; the import has warned about it.
		l.serverRegex, _ = serverRegex(l.value)
		l.goRegex, _ = regexp.Compile(l.value)
	}
}

// checkCondition lists what the operator must know about a condition.
func checkCondition(c *flagfile.Condition) []string {
	var out []string
	add := func(format string, args ...any) { out = append(out, fmt.Sprintf(format, args...)) }
	text := ""
	if len(c.Values) > 0 {
		text, _ = c.Values[0].(string)
	}
	switch c.Op {
	case opRegex:
		if _, err := serverRegex(text); err != nil {
			add("the regular expression %q is invalid, or uses something Go cannot do (look-around, back references): it "+
				"matches nobody in remote evaluation", text)
		} else if strings.Contains(text, `\b`) || strings.Contains(text, `\B`) {
			add(`the regular expression %q uses \b: next to letters like é the remote answer can differ`, text)
		}
	case opModulo:
		if d, _, ok := modulo(text, readFloat); ok && d == 0 {
			add("the condition MODULO %q divides by zero: Flagsmith fails, here it matches nobody", text)
		}
	case opEqual, opNotEqual, opGreater, opGreaterOrEqual, opLess, opLessOrEqual, opContains, opNotContains, opIn,
		opIsSet, opIsNotSet, opPercentage:
	default:
		add("unknown operator %q: like in Flagsmith the condition is never true", c.Op)
	}
	if !strings.HasPrefix(c.Attribute, "$.") {
		return out
	}
	for _, goSDK := range []bool{false, true} {
		p, st := parsePath(c.Attribute, goSDK), &state{goSDK: goSDK}
		if p == nil {
			if strings.ContainsAny(c.Attribute, "[*?") || strings.Contains(c.Attribute, "..") {
				add("the path %q is not supported: it is read as the name of a trait", c.Attribute)
				break
			}
			continue
		}
		root, field := st.field(p.names[0]), ""
		if len(p.names) > 2 {
			field = st.field(p.names[2])
		}
		// The SDKs in local evaluation get the same path, but the order of the segments and of the options is ours.
		if root == "segments" || root == "targetedfeaturenames" || root == "features" &&
			slices.Contains([]string{"variants", "priority"}, field) { //nolint:goconst // not a field of the document
			add("the path %q is not supported: it is seen as missing", c.Attribute)
			break
		}
	}
	return out
}

// modulo reads "divisor|remainder".
func modulo(s string, read func(string) (float64, bool)) (divisor, remainder float64, ok bool) {
	a, b, found := strings.Cut(s, "|")
	if !found || strings.Contains(b, "|") {
		return 0, 0, false
	}
	divisor, ok = read(a)
	if !ok {
		return 0, 0, false
	}
	remainder, ok = read(b)
	return divisor, remainder, ok
}

func ordered[T int | int64 | float64](op string, a, b T) bool {
	switch op {
	case opEqual:
		return a == b
	case opNotEqual:
		return a != b
	case opGreater:
		return a > b
	case opGreaterOrEqual:
		return a >= b
	case opLess:
		return a < b
	case opLessOrEqual:
		return a <= b
	}
	return false
}

// --- Python core

func (l *leaf) matchServer(e *engine.Eval, st *state) bool {
	if l.op == opPercentage && l.property == "" {
		return st.hasIdentity && l.within(st.identityKey(e.Engine.File))
	}
	raw := st.traits[l.property]
	if raw == nil && l.serverPath != nil {
		raw = st.lookup(e, l.serverPath)
	}
	v := serverValue(raw)
	switch l.op {
	case opIsSet:
		return v.kind != kindNone
	case opIsNotSet:
		return v.kind == kindNone
	}
	if v.kind == kindNone {
		return false
	}
	switch l.op {
	case opPercentage:
		return l.within(v.String())
	case opIn:
		// A number with decimals, or a boolean, is never equal to a text.
		return l.hasValue && (v.kind == kindInt || v.kind == kindText) && l.serverHas(v.String())
	case opNotContains:
		return v.kind == kindText && !strings.Contains(v.s, l.textValue())
	case opRegex:
		return l.serverRegex != nil && l.serverRegex.MatchString(v.String())
	case opModulo:
		return l.serverModulo(v)
	}
	return l.serverCompare(v)
}

// needsValue tells if the Python core fails for every flag when a condition has no value.
func needsValue(op string) bool { return op == opIn || op == opPercentage }

func errNoValue(op string) error {
	return fmt.Errorf("condition %q: values is missing, Flagsmith would fail for every flag; give one text", op)
}

func (l *leaf) within(id string) bool {
	limit, ok := readFloat(l.value)
	return ok && percentage(l.segment, id) <= limit
}

func (l *leaf) textValue() string {
	if !l.hasValue {
		return "None"
	}
	return l.value
}

func serverList(s string) []string {
	if strings.HasPrefix(s, "[") {
		var list []any
		dec := json.NewDecoder(strings.NewReader(withoutConstants(s)))
		dec.UseNumber()
		if dec.Decode(&list) == nil && !hasMore(dec) {
			out := make([]string, len(list))
			for i, v := range list {
				out[i] = pythonText(v)
			}
			return out
		}
	}
	return strings.Split(s, ",")
}

func hasMore(dec *json.Decoder) bool {
	_, err := dec.Token()
	return !errors.Is(err, io.EOF)
}

// pythonConstants finds the numbers that Python accepts in JSON and Go does not, and the texts to skip them there.
var pythonConstants = regexp.MustCompile(`"(?:[^"\\]|\\.)*"|NaN|-?Infinity`) //nolint:gochecknoglobals

// withoutConstants writes them as texts.
func withoutConstants(s string) string {
	return pythonConstants.ReplaceAllStringFunc(s, func(m string) string {
		if text, ok := map[string]string{"NaN": `"nan"`, "Infinity": `"inf"`, "-Infinity": `"-inf"`}[m]; ok {
			return text
		}
		return m
	})
}

func (l *leaf) serverModulo(v value) bool {
	var f float64
	switch v.kind {
	case kindBool:
		if v.b {
			f = 1
		}
	case kindInt:
		f, _ = v.i.Float64()
	case kindFloat:
		f = v.f
	default:
		return false
	}
	divisor, remainder, ok := modulo(l.value, readFloat)
	if !ok || divisor == 0 {
		return false
	}
	rest := math.Mod(f, divisor)
	if rest != 0 && (rest < 0) != (divisor < 0) {
		rest += divisor // the sign of the remainder is the one of the divisor
	}
	return rest == remainder
}

func (l *leaf) serverCompare(v value) bool {
	switch v.kind {
	case kindBool:
		other := l.value != "False" && l.value != "false"
		return ordered(l.op, bit(v.b), bit(other))
	case kindInt:
		other, ok := readInt(l.value)
		return ok && ordered(l.op, v.i.Cmp(other), 0)
	case kindFloat:
		other, ok := readFloat(l.value)
		return ok && ordered(l.op, v.f, other)
	}
	if condition, ok := strings.CutSuffix(l.value, semverSuffix); ok {
		return compareVersions(l.op, v.s, condition, false)
	}
	if l.op == opContains {
		return strings.Contains(v.s, l.textValue())
	}
	return ordered(l.op, strings.Compare(v.s, l.textValue()), 0)
}

func compareVersions(op, trait, condition string, goSDK bool) bool {
	a, okA := readVersion(trait, goSDK)
	b, okB := readVersion(condition, goSDK)
	return okA && okB && ordered(op, a.compare(b), 0)
}

func bit(b bool) int {
	if b {
		return 1
	}
	return 0
}

// --- Go SDK

func (l *leaf) matchGo(e *engine.Eval, st *state) bool {
	var raw any
	if l.goPath != nil {
		raw = st.lookup(e, l.goPath)
	}
	if raw == nil && l.property != "" {
		raw = st.traits[l.property]
	}
	if l.op == opPercentage {
		limit, err := strconv.ParseFloat(l.value, 64)
		switch {
		case err != nil || raw == nil && !st.hasIdentity:
			return false
		case raw == nil: // also when the property is set but missing
			return percentage(l.segment, st.identityKey(e.Engine.File)) <= limit
		}
		return percentage(l.segment, goText(raw)) <= limit
	}
	if l.op == opIsNotSet {
		return raw == nil
	}
	if raw == nil {
		return false
	}
	trait := goText(raw)
	switch l.op {
	case opIsSet:
		return true
	case opIn:
		return l.goHas(trait)
	case opRegex:
		return l.goRegex != nil && l.goRegex.MatchString(trait)
	case opContains:
		return strings.Contains(trait, l.value)
	case opNotContains:
		return !strings.Contains(trait, l.value)
	case opModulo:
		divisor, remainder, ok := modulo(l.value, goFloat)
		f, okTrait := goFloat(trait)
		return ok && okTrait && math.Mod(f, divisor) == remainder
	}
	return goCompare(l.op, trait, l.value)
}

func goFloat(s string) (float64, bool) {
	f, err := strconv.ParseFloat(s, 64)
	return f, err == nil
}

func goCompare(op, trait, condition string) bool {
	if version, ok := strings.CutSuffix(condition, semverSuffix); ok {
		return compareVersions(op, trait, version, true)
	}
	if a, err := strconv.ParseBool(trait); err == nil {
		if b, err := strconv.ParseBool(condition); err == nil {
			return op == opEqual && a == b || op == opNotEqual && a != b
		}
	}
	if a, err := strconv.ParseInt(trait, 10, 64); err == nil {
		if b, err := strconv.ParseInt(condition, 10, 64); err == nil {
			return ordered(op, a, b)
		}
	}
	if a, ok := goFloat(trait); ok {
		if b, ok := goFloat(condition); ok {
			return ordered(op, a, b)
		}
	}
	return ordered(op, strings.Compare(trait, condition), 0)
}

func goList(list string) []string {
	var values []string
	if json.Unmarshal([]byte(list), &values) == nil {
		return values
	}
	return strings.Split(list, ",")
}

func goText(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case bool:
		return strconv.FormatBool(t)
	case float64:
		return plain(t)
	}
	return fmt.Sprint(v)
}
