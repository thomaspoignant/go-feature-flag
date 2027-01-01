package statsig

import (
	"bytes"
	"encoding/json"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
)

// sdks warns about what the official SDKs do not all read in the same way. They receive the same document as before
// and keep their answers. The answers of this service follow the Go SDK.
func (im *importer) sdks(d *nativeSpecs) {
	im.document(d)
	for prefix, specs := range map[string][]nativeSpec{
		prefixGate: d.FeatureGates, prefixConfig: d.DynamicConfigs, prefixLayer: d.LayerConfigs,
	} {
		for i := range specs {
			key, s := prefix+specs[i].Name, &specs[i]
			im.specWarnings(key, s)
			for j := range s.Rules {
				im.ruleWarnings(key, &s.Rules[j])
				for k := range s.Rules[j].Conditions {
					im.conditionWarnings(key, &s.Rules[j].Conditions[k])
				}
			}
		}
	}
	for name, c := range d.CMABConfigs {
		im.refused("the autotune "+name, c.text, fieldDefaultValue, "enabled", "salt", "idType", "sampleRate",
			"higherIsBetter", "groups")
		im.fields(prefixAutotune+name, "the autotune", c.part, knownAutotune)
		values := []json.RawMessage{c.DefaultValue}
		for _, g := range c.Groups {
			values = append(values, g.ParameterValues)
		}
		if slices.ContainsFunc(values, notAnObject) {
			im.differf(prefixAutotune+name, "a value is not an object: the Go SDK serves an empty one, others serve the value")
		}
	}
}

func notAnObject(v json.RawMessage) bool { return !bytes.HasPrefix(bytes.TrimSpace(v), []byte("{")) }

func (im *importer) document(d *nativeSpecs) {
	im.fields("", "the document", d.part, knownTop)
	im.refused("the document", d.text, "feature_gates", "dynamic_configs", "layer_configs", "layers")
	all := fieldsOf(d.text)
	for _, one := range []struct{ field, format string }{
		{"default_environment", "%q gives an environment to the users that have none, and the Go SDK ignores it"},
		{"param_stores", "%q has parameter stores, which do not exist in the Go SDK and in this service"},
		{"overrides", "%q makes some SDKs evaluate another flag for some users, and the Go SDK ignores it"},
	} {
		if v := string(all[one.field]); v != "" && v != jsonNull && v != `""` && v != "{}" {
			im.differf("", one.format, one.field)
		}
	}
	for name, rule := range fieldsOf(all[fieldOverrides]) {
		im.refused("the override rule "+name, rule, "conditions", "id", "idType", "name", "passPercentage", "returnValue")
	}
}

// fields warns about the fields of an object that not all SDKs can read.
func (im *importer) fields(key, where string, p part, known string) {
	if string(bytes.TrimSpace(p.text)) == jsonNull {
		im.differf("", "a null value, %s%s: the Go SDK reads an empty one, and others can refuse the whole document", where,
			of(key))
	}
	for _, name := range p.wrong {
		if name == "" {
			im.differf("", "%s is not an object%s: the Go SDK refuses the whole document, others can read the rest", where,
				of(key))
			continue
		}
		im.differf("", "the field %q of %s%s has a type that the Go SDK cannot read, it refuses the whole document. Others "+
			"can read it, and this service reads the rest", name, where, of(key))
	}
	for _, name := range slices.Sorted(maps.Keys(fieldsOf(p.text))) {
		if !strings.Contains(known, " "+name+" ") && strings.Contains(known, " "+strings.ToLower(name)+" ") &&
			!slices.Contains(statsigFields, name) {
			im.differf(key, "only the Go SDK reads the field %q of %s, others are case-sensitive", name, where)
		}
	}
}

func of(key string) string {
	if key == "" {
		return ""
	}
	return " of " + key
}

// fieldDefaultValue is the value of a flag when no rule matches.
const fieldDefaultValue = "defaultValue"

// statsigFields are the fields that have capital letters.
//
//nolint:gochecknoglobals
var statsigFields = []string{
	fieldDefaultValue, "idType", "explicitParameters", "isActive", "hasSharedParams", "targetAppIDs",
	"forwardAllExposures", "useNewLayerEval", "sampleRate", "higherIsBetter", "targetingGateName",
	"groupName", "passPercentage", "returnValue", "configDelegate", "isExperimentGroup", "samplingRate",
	"isControlGroup", "targetValue", "additionalValues",
}

// rounded tells if a value has a whole number that a float64 cannot hold.
func rounded(raw json.RawMessage) bool {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	for {
		t, err := dec.Token()
		if err != nil {
			return false
		}
		if n, ok := t.(json.Number); ok {
			if i, err := strconv.ParseInt(n.String(), 10, 64); err == nil && int64(float64(i)) != i {
				return true
			}
		}
	}
}

// needed warns about the fields that the core needs: it skips the whole flag without one of them.
func (im *importer) needed(key, where string, text json.RawMessage, names ...string) {
	all := fieldsOf(text)
	if all == nil {
		return
	}
	for _, name := range names {
		if v := string(all[name]); v == "" || v == jsonNull && name != fieldDefaultValue && name != "returnValue" {
			im.differf(key, "%s has no %q: the Go SDK uses a default value, the shared core skips the whole flag and others "+
				"have another default value", where, name)
		}
	}
}

// refused warns about the fields that make other SDKs refuse the whole document when they are missing.
func (im *importer) refused(where string, text json.RawMessage, names ...string) {
	all := fieldsOf(text)
	if all == nil {
		return
	}
	for _, name := range names {
		if v := string(all[name]); v == "" || v == jsonNull && name != fieldDefaultValue {
			im.differf("", "%s has no %q: the Go SDK uses a default value, and others refuse the whole document", where, name)
		}
	}
}

func (im *importer) specWarnings(key string, s *nativeSpec) {
	gate := isGate(key)
	im.fields(key, "the flag", s.part, knownSpec)
	im.refused("the flag"+of(key), s.text, "rules")
	im.needed(key, "the flag", s.text, "type", "salt", fieldDefaultValue, "enabled", "idType", "entity")
	if s.UseNewLayerEval != nil && *s.UseNewLayerEval {
		im.differf(key, `it has "useNewLayerEval": the shared core mixes the values of several rules, the Go SDK does not`)
	}
	if !s.Enabled && len(s.Rules) > 0 {
		im.differf(key, "it is disabled in Statsig and has rules: the shared core still serves them, others do not, and "+
			"the extra field %q keeps that. Write \"disable: true\" to switch it off in every SDK", extraDisabled)
	}
	if gate {
		if string(s.DefaultValue) == jsonTrue {
			im.differf(key, "the default value of the gate is true: the shared core serves it, the Go SDK always gives false")
		}
		return
	}
	switch values := notAnObject(s.DefaultValue) || slices.ContainsFunc(s.Rules, func(r nativeRule) bool {
		return notAnObject(r.ReturnValue)
	}); {
	case !strings.EqualFold(s.Type, typeConfig):
		im.differf(key, "the type is %q instead of %q: the Go SDK always gives an empty value, others give the values",
			s.Type, typeConfig)
	case values:
		im.differf(key, "a value is not an object: the Go SDK serves an empty one, others serve the value")
	}
}

func (im *importer) ruleWarnings(key string, r *nativeRule) {
	im.fields(key, "a rule", r.part, knownRule)
	im.refused("a rule"+of(key), r.text, "conditions")
	im.needed(key, "a rule", r.text, "name", "id", "passPercentage", "returnValue", "idType")
	if r.Salt != nil && *r.Salt == "" && r.ID != "" && r.PassPercentage > 0 && r.PassPercentage < 100 {
		im.differf(key, "a rule has an empty salt: the Go SDK replaces it by the id of the rule, others do not")
	}
	if r.IDType == "" && r.PassPercentage > 0 && r.PassPercentage < 100 {
		im.differf(key, "without a type of id, the Go SDK reads the user id. Others read nothing, but the legacy Node "+
			"and Python SDKs read the user id when the field is missing or null")
	}
	if customID(r.IDType) && r.PassPercentage > 0 && r.PassPercentage < 100 {
		im.otherCase()
	}
	if !isGate(key) {
		return
	}
	if string(r.ReturnValue) == jsonFalse {
		im.differf(key, "a rule of the gate gives false: the shared core serves it, the Go SDK gives true")
	}
	if r.ConfigDelegate != "" {
		im.warnf(key, "a rule of a gate serves the config %q: this is not supported and ignored", r.ConfigDelegate)
	}
}

func (im *importer) conditionWarnings(key string, c *nativeCondition) {
	im.fields(key, "a condition", c.part, knownCondition)
	im.refused("a condition"+of(key), c.text, "type", "idType")
	kind := lowerKnown(c.Type, kindPublic, opPassGate, opFailGate, kindUserField, kindIP, kindUA, kindEnvironment,
		kindTime, kindUserBucket, kindUnitID, kindTargetApp)
	op := lowerKnown(string(c.Operator), knownOperators...)
	if kind != c.Type || op != string(c.Operator) {
		im.differf(key, "the condition %q %q is not in lower case, some SDKs do not know it", c.Type, c.Operator)
	}
	switch kind {
	case kindPublic, opPassGate, opFailGate:
		return
	case kindUserField, kindEnvironment, kindUnitID, kindTime, kindTargetApp:
	case kindIP, kindUA:
		im.warnf(key, "a condition reads the country of the IP address or the browser. SDKs that evaluate locally keep "+
			"their own table; the answers of this service use the tables of the Go SDK (uap-go, ip3country-go), and can "+
			"differ from an SDK in another language when the attribute is not given")
	case kindUserBucket:
		if salt, ok := c.AdditionalValues["salt"]; !ok {
			im.differf(key, "a user_bucket condition has no salt")
		} else if _, isText := salt.(string); !isText {
			im.differf(key, "the salt of a user_bucket condition is not a text, each SDK writes it in its own way")
		}
	default:
		im.differf(key, "the condition type %q is not supported by the Go SDK, which answers false, or an empty value",
			c.Type)
		return
	}
	switch {
	case !slices.Contains(knownOperators, op):
		im.differf(key, "the operator %q is not supported by the Go SDK, which answers false, or an empty value", c.Operator)
		return
	case op == opStrMatches:
		im.warnf(key, "regular expressions follow the syntax of Go; SDKs in other languages have their own, before and "+
			"after the migration")
	}
	if list, ok := c.TargetValue.([]any); ok && kind == kindUserBucket && (op == opAny || op == opNone) {
		for _, v := range list {
			if n, ok := v.(float64); ok && !c.noBuckets && n != math.Trunc(n) {
				im.differf(key, "a user_bucket condition has the bucket %v, which is not an integer: the Go and the legacy "+
					"Python SDKs read %.0f, others never find it", v, math.Trunc(n))
			} else if !ok || n != math.Trunc(n) {
				im.warnf(key, "a user_bucket condition has the bucket %v, which is not an integer", v)
			}
		}
	}
	if rounded(fieldsOf(c.text)["targetValue"]) {
		im.differf(key, "a condition compares with a whole number above 2^53: the Go and JavaScript SDKs round it")
	}
	im.coreCondition(key, kind, op, c)
	im.legacyCondition(key, kind, op, c)
}

// legacyCondition warns about the older SDKs for Node (statsig-node) and Python (statsig), which read /v1 with their
// own evaluation. Each case was found by comparing them with the Go SDK. One more is not said, because it concerns
// every condition on an attribute: Python skips an empty attribute and reads the private one with the same name.
func (im *importer) legacyCondition(key, kind, op string, c *nativeCondition) {
	text, isText := c.TargetValue.(string)
	list, isList := c.TargetValue.([]any)
	im.legacyList(key, kind, op, c)
	switch op {
	case opBefore, opAfter, opOn:
		if _, err := strconv.ParseFloat(text, 64); isText && err != nil {
			im.differf(key, "the legacy Python SDK fails on the date %q, because it is a text", text)
		}
	case opEQ, opNEQ:
		if _, isNumber := c.TargetValue.(float64); isNumber && kind == kindUserField {
			im.differf("", "an attribute that is a text, like \"42\", is never equal to a number in the Go SDK, it can be "+
				"in the legacy Node SDK and in the shared core")
		}
	case opGT, opGTE, opLT, opLTE:
		if _, isBool := c.TargetValue.(bool); isBool || isList {
			im.differf(key, "%q needs a number and has %v: it never matches in the Go SDK, and can in the legacy Node and "+
				"Python SDKs", op, c.TargetValue)
		}
		if kind == kindUserField {
			im.differf("", "a boolean and an empty text are numbers for the legacy Node and Python SDKs, not for the Go SDK, "+
				"and the legacy Python SDK fails on the whole flag when the attribute is another text")
		}
	}
	if strings.HasPrefix(op, "version_") && !isText {
		im.differf(key, "the version %v is not a text: it never matches in the Go SDK, and can in the legacy Python SDK",
			c.TargetValue)
	}
	if strings.Contains(op, "array_contains") {
		im.differf("", "an array of the user that has a null, a number or a boolean does not give the same answer in the "+
			"legacy Python SDK")
	}
	if strings.Contains(op, "array_contains") && slices.ContainsFunc(list, func(v any) bool {
		_, ok := v.(string)
		return !ok
	}) {
		im.differf(key, "a list has a value that is not a text, which the legacy Python SDK compares in another way")
	}
	if kind == kindEnvironment || (kind == kindUnitID || kind == kindUserBucket) && customID(c.IDType) {
		im.otherCase()
	}
}

// legacyList warns about the operators that need a list.
func (im *importer) legacyList(key, kind, op string, c *nativeCondition) {
	if !slices.Contains(listOperators, op) {
		return
	}
	list, isList := c.TargetValue.([]any)
	if !isList {
		im.differf(key, "%q needs a list and has one value, which the Go SDK never finds. The legacy Python SDK reads the "+
			"letters of a text", op)
	}
	if kind == kindUserBucket && (op == opAny || op == opNone) {
		// These SDKs read the buckets as numbers when they load the document.
		const refuse = "%s refuses the whole document because the buckets of %q are not a list of numbers: it serves the " +
			"default values of the application for all the flags"
		if !readByPython(c.TargetValue) {
			im.differf(key, refuse, "the legacy Python SDK", op)
		}
		if isList && !c.noBuckets && len(list) > 0 && !onlyNumbers(list) {
			im.warnf(key, refuse, "the Go SDK", op)
		}
		return
	}
	if slices.ContainsFunc(list, func(v any) bool { _, ok := v.([]any); return ok }) {
		im.differf(key, "a list has a list, which only the shared core and the legacy Python SDK find in an attribute that "+
			"is a list")
	}
}

// readByPython tells if the legacy Python SDK finds whole numbers in a list, or in the letters of a text.
func readByPython(target any) bool {
	digits := func(s string) bool { return strings.Trim(s, "0123456789") == "" }
	if text, ok := target.(string); ok {
		return digits(text)
	}
	list, ok := target.([]any)
	return ok && !slices.ContainsFunc(list, func(v any) bool {
		text, isText := v.(string)
		return isText && (text == "" || !digits(text)) || !isText && !isPlain(v)
	})
}

// isPlain is true for a number or a boolean.
func isPlain(v any) bool {
	switch v.(type) {
	case bool, float64:
		return true
	}
	return false
}

func customID(kind string) bool { return kind != "" && !strings.EqualFold(kind, "userid") }

func (im *importer) otherCase() {
	im.differf("", "the legacy Node SDK finds an id or an environment that the user has with other capital letters, the "+
		"Go SDK only does it for lower case")
}
