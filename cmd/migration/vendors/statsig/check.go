package statsig

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
)

// This file refuses what the official SDKs do not read alike, and what is probably a mistake, like the name of a gate
// that does not exist. What Statsig itself wrote is accepted as long as it is not edited, see extraSeal. Some checks
// depend on the rest of the file: they give a word, that the seal has too.
const (
	wordMissing = "missing" // the gate, the config or the id list does not exist
	wordLoop    = "loop"    // the flag depends on itself
	wordAlone   = "alone"   // a date condition that users without a date match in one SDK only
)

const extraNewLayers = "useNewLayerEval"

func newDocument(file *flagfile.File) *document {
	d := &document{file: file, loop: map[string]int{}}
	d.findLoops()
	return d
}

// uses lists the flags that a flag depends on.
func uses(f *flagfile.Flag) []string {
	if f == nil {
		return nil
	}
	var out []string
	for i := range f.Targeting {
		r := &f.Targeting[i]
		if r.Flag != "" {
			out = append(out, r.Flag)
		}
		for _, c := range conditionsOf(r.If) {
			if c.Op == opPassGate || c.Op == opFailGate || c.Op == opGateOff {
				if name, ok := first(c.Values).(string); ok {
					out = append(out, prefixGate+name)
				}
			}
		}
	}
	return out
}

// findLoops gives the same number to the flags that depend on each other: the algorithm of Tarjan.
func (d *document) findLoops() {
	index, low := map[string]int{}, map[string]int{}
	var stack []string
	var visit func(key string)
	visit = func(key string) {
		index[key] = len(index) + 1
		low[key] = index[key]
		stack = append(stack, key)
		for _, next := range uses(d.file.Flags[key]) {
			if index[next] == 0 {
				visit(next)
				low[key] = min(low[key], low[next])
			} else if d.loop[next] == 0 { // still in the stack
				low[key] = min(low[key], index[next])
			}
		}
		if low[key] != index[key] {
			return
		}
		at := slices.Index(stack, key)
		for _, k := range stack[at:] {
			d.loop[k] = index[key]
		}
		stack = stack[:at]
	}
	for _, key := range slices.Sorted(maps.Keys(d.file.Flags)) {
		if index[key] == 0 {
			visit(key)
		}
	}
}

// reference checks a flag used by another one.
func (d *document) reference(from, to string) (string, error) {
	switch {
	case d.file.Flags[to] == nil:
		return wordMissing, fmt.Errorf("the flag %q does not exist", to)
	case from == to || d.loop[from] == d.loop[to]:
		return wordLoop, fmt.Errorf("the flag %q depends on this one", to)
	}
	return "", nil
}

// otherSDKs are the fields around the flags that change the answers of some SDKs, and that the Go SDK ignores.
//
//nolint:gochecknoglobals
var otherSDKs = []string{"default_environment", fieldOverrides, "overrides"}

func otherSDKsText(extra map[string]any, name string) json.RawMessage {
	v := extra[extraHidden]
	if name != extraHidden {
		unknown, _ := extra[extraFields].(map[string]any)
		v = unknown[name]
	}
	text, err := json.Marshal(v)
	if s := string(text); err != nil || s == jsonNull || s == `""` || s == "{}" {
		return nil
	}
	return text
}

const sealDocumentKey = "document"

func sealOfDocument(extra map[string]any) map[string]any {
	seals, _ := extra[extraSeal].(map[string]any)
	return map[string]any{extraOriginal: extra[extraOriginal], extraSeal: seals[sealDocumentKey]}
}

// sealDocument seals what is around the flags, and each field of otherSDKs.
func sealDocument(extra *map[string]any, written json.RawMessage) {
	seals := map[string]any{}
	if (*extra)[extraOriginal] != nil {
		seals[sealDocumentKey] = sealOf(*extra, written, "", "")
	}
	for _, name := range append([]string{extraHidden}, otherSDKs...) {
		if text := otherSDKsText(*extra, name); text != nil {
			seals[name] = sealOf(nil, text, name, "")
		}
	}
	if len(seals) > 0 {
		set(extra, extraSeal, seals)
	}
}

func checkOtherSDKs(extra map[string]any) error {
	seals, _ := extra[extraSeal].(map[string]any)
	for _, name := range append([]string{extraHidden}, otherSDKs...) {
		if text := otherSDKsText(extra, name); text != nil && seals[name] != sealOf(nil, text, name, "") {
			return fmt.Errorf("extra: %q was edited, and only some SDKs read it: remove it", name)
		}
	}
	return nil
}

func specProblem(f *flagfile.Flag) error {
	_, served := everybody(f)
	switch {
	case f.Extra[extraNewLayers] == true:
		return fmt.Errorf("only some SDKs read the extra field %q: remove it", extraNewLayers)
	case f.Extra[extraDisabled] == true && (len(f.Targeting) > 0 || served):
		return fmt.Errorf(`it was disabled in Statsig, and some SDKs still serve its rules: write "disable: true" to `+
			`switch it off in every SDK, or remove the extra field %q to enable it`, extraDisabled)
	}
	return versionProblem(f)
}

// recordsProblem checks what an autotune learned.
func recordsProblem(f *flagfile.Flag) error {
	if f.DefaultRule == nil || f.DefaultRule.Split == nil {
		return nil
	}
	for _, b := range f.DefaultRule.Split.Buckets {
		stats, _ := b.Extra["stats"].(map[string]any)
		if err := countProblem(stats, "records", math.MaxInt32); err != nil {
			return err
		}
	}
	return nil
}

func versionProblem(f *flagfile.Flag) error {
	return countProblem(f.Extra, extraVersion, math.MaxUint32)
}

// countProblem checks a number of the extra fields: the shared core refuses the whole document when it cannot read one.
func countProblem(extra map[string]any, name string, most float64) error {
	data, err := json.Marshal(extra[name])
	if err != nil {
		return err
	}
	var n *float64
	if err = json.Unmarshal(data, &n); err != nil || n != nil && (*n < 0 || *n > most || *n != math.Trunc(*n)) {
		return fmt.Errorf("the extra field %q must be a whole number from 0 to %.0f", name, most)
	}
	return nil
}

func (d *document) autotuneProblem(key string, f *flagfile.Flag) (string, error) {
	_, name := splitKey(key)
	if d.file.Flags[prefixConfig+name] != nil {
		return "", errors.New("a config has the same name: some SDKs serve one, some SDKs the other")
	}
	for _, gate := range uses(f) {
		if word, err := d.reference(key, gate); err != nil {
			return word, err
		}
	}
	if err := recordsProblem(f); err != nil {
		return "", err
	}
	return "", versionProblem(f)
}

func (d *document) ruleProblem(key string, r *flagfile.Rule) (string, error) {
	if r.Flag != "" {
		if word, err := d.reference(key, r.Flag); err != nil {
			return word, err
		}
	}
	if r.Split != nil && (r.Split.Buckets[0].Weight < 0 || r.Split.Buckets[0].Weight > 100) {
		return "", fmt.Errorf("the weight %v is not between 0 and 100", r.Split.Buckets[0].Weight)
	}
	return "", countProblem(r.Extra, "samplingRate", math.MaxInt32)
}

// conditionProblem checks one of the conditions of a rule. all has the others too.
func (d *document) conditionProblem(key string, c *flagfile.Condition, all []*flagfile.Condition) (string, error) {
	value := first(c.Values)
	name, isText := value.(string)
	switch c.Op {
	case opPassGate, opFailGate:
		if !isText {
			return "", fmt.Errorf("%q needs the name of a gate", c.Op)
		}
		return d.reference(key, prefixGate+name)
	case opInSegment, opNotInSegment:
		if !isText || c.Kind != kindUnitID {
			return "", fmt.Errorf("%q needs the name of a segment, and contextKind: %q", c.Op, kindUnitID)
		}
		if d.file.Segments[name] == nil {
			return wordMissing, fmt.Errorf("the segment %q does not exist", name)
		}
	case opBefore:
		if c.Kind != kindTime && !slices.ContainsFunc(all, func(x *flagfile.Condition) bool {
			return x.Op == opAfter && x.Kind == c.Kind && x.Attribute == c.Attribute
		}) {
			return wordAlone, fmt.Errorf(`the Go SDK finds that a user without %q is "before" any date, others do not: add `+
				`{op: after, attribute: %s, values: [100000000000]} to the same "all"`, c.Attribute, c.Attribute)
		}
	}
	if err := sourceProblem(c); err != nil {
		return "", err
	}
	if c.Kind == kindTime || c.Kind == kindUserBucket {
		return "", valuesProblem(c)
	}
	if c.Op == opStrMatches {
		return "", regexProblem(c, all)
	}
	if isPresent(c) && slices.ContainsFunc(all, func(x *flagfile.Condition) bool {
		return x.Op == opStrMatches && sameSource(x, c)
	}) {
		return "", nil
	}
	return "", valuesProblem(c)
}

//nolint:gochecknoglobals
var (
	// otherNames has the fields of a user by the names that some SDKs accept, in lower case.
	otherNames = map[string]string{
		snakeUserID: fieldUserID, snakeAppVersion: fieldAppVersion, snakeUserAgent: fieldUserAgent,
		snakeIPAddress: fieldIP, lowerIPAddress: fieldIP, fieldIP: fieldIP, fieldEmail: fieldEmail, fieldLocale: fieldLocale,
		fieldCountry: fieldCountry, "userid": fieldUserID, "useragent": fieldUserAgent, "appversion": fieldAppVersion,
	}
	agentFields = []string{
		"os_name", "osname", "os_version", "osversion", "browser_name", "browsername", "browser_version", "browserversion",
	}
	versionText = regexp.MustCompile(`^\d{1,9}(\.\d{1,9})*(-.*)?$`)
)

// sourceProblem checks where the value to compare comes from.
func sourceProblem(c *flagfile.Condition) error {
	lower := strings.ToLower(c.Attribute)
	switch c.Kind {
	case kindTime, kindTargetApp:
		return nil
	case kindUserBucket:
		if c.Split == nil {
			return fmt.Errorf("%q needs a split, with the method %q, an attribute and a salt", kindUserBucket,
				methodUserBucket)
		}
		return nil
	case "", kindUserField, kindIP, kindUA, kindEnvironment, kindUnitID:
	default:
		return fmt.Errorf("the contextKind %q does not exist in Statsig", c.Kind)
	}
	if c.Attribute == "" {
		return errors.New("the attribute is missing")
	}
	switch usual := otherNames[lower]; {
	case c.Kind == kindEnvironment && c.Attribute != lower:
		return fmt.Errorf("write the environment field %q in lower case, not all SDKs find it", c.Attribute)
	case c.Kind == kindIP && c.Attribute != fieldCountry:
		return fmt.Errorf("%q only gives the country", kindIP)
	case c.Kind == kindUA && !slices.Contains(agentFields, lower):
		return fmt.Errorf("%q only gives %s", kindUA, strings.Join(agentFields, ", "))
	case (c.Kind == "" || c.Kind == kindUserField) && usual != "" && usual != c.Attribute:
		return fmt.Errorf("write the attribute %q instead of %q, not all SDKs read it in the same place", usual, c.Attribute)
	}
	return nil
}

// missingProblem refuses the text that the older Node SDK finds when there is no value.
func missingProblem(c *flagfile.Condition) error {
	if c.Op != opAny && c.Op != opNone && !strings.HasSuffix(c.Op, "_case_sensitive") {
		return nil
	}
	missing := "undefined"
	if c.Kind == kindTargetApp || c.Kind == kindUA || c.Kind == kindIP {
		missing = jsonNull
	}
	for _, v := range c.Values {
		if s, _ := v.(string); strings.EqualFold(s, missing) {
			return fmt.Errorf("the text %q in a list also means no value at all in the older Node SDK: remove it", s)
		}
	}
	return nil
}

// valuesProblem checks the operator and its values.
func valuesProblem(c *flagfile.Condition) error {
	switch c.Kind {
	case kindTime:
		if c.Op != opBefore && c.Op != opAfter && c.Op != opOn {
			return fmt.Errorf("the current time can only be %q, %q or %q a date", opBefore, opAfter, opOn)
		}
	case kindUserBucket:
		return bucketProblem(c)
	}
	if err := missingProblem(c); err != nil {
		return err
	}
	if slices.Contains(listOperators, c.Op) {
		return listProblem(c)
	}
	value := first(c.Values)
	text, isText := value.(string)
	n, isNumber := value.(float64)
	switch c.Op {
	case opInSegment, opNotInSegment:
	case opGT, opGTE, opLT, opLTE:
		if !isNumber {
			return fmt.Errorf("%q needs a number", c.Op)
		}
	case opBefore, opAfter, opOn:
		if !isNumber || math.Abs(n) < firstMillisecond || n != math.Trunc(n) {
			return fmt.Errorf("%q needs a date in milliseconds, like 1767225600000", c.Op)
		}
	case opEQ, opNEQ:
		_, err := strconv.ParseFloat(text, 64)
		if !isNumber && (!isText || text == "" || err == nil || text == jsonTrue || text == jsonFalse) {
			return fmt.Errorf("%q needs a number, or a text that is not a number; use %q for the others", c.Op, opAny)
		}
	default:
		if !strings.HasPrefix(c.Op, "version_") || !slices.Contains(knownOperators, c.Op) {
			return fmt.Errorf("the operator %q does not exist in Statsig", c.Op)
		}
		if !versionText.MatchString(text) {
			return fmt.Errorf(`%q needs a version between quotes, like "1.2.3"`, c.Op)
		}
	}
	return nil
}

func bucketProblem(c *flagfile.Condition) error {
	switch c.Op {
	case opAny, opNone:
		if c.Extra[extraNotAList] != nil {
			return listProblem(c)
		}
	case opGT, opGTE, opLT, opLTE:
		if len(c.Values) == 0 {
			return fmt.Errorf("%q needs a number", c.Op)
		}
	default:
		return fmt.Errorf("a bucket cannot be compared with %q", c.Op)
	}
	for _, v := range c.Values {
		if n, ok := v.(float64); !ok || n != math.Trunc(n) {
			return fmt.Errorf("the bucket %v is not a whole number", v)
		}
	}
	return nil
}

func listProblem(c *flagfile.Condition) error {
	if c.Extra[extraNotAList] != nil {
		return fmt.Errorf("remove the extra field %q: %q needs a list", extraNotAList, c.Op)
	}
	for _, v := range c.Values {
		if s, ok := v.(string); !ok || s == "" {
			return fmt.Errorf("the value %v of a list must be a text that is not empty, add quotes", v)
		}
	}
	return nil
}
