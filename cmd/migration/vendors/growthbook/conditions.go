package growthbook

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
)

// conditionReader reads the conditions of GrowthBook, a language close to the queries of MongoDB. The order of the
// result is the one of the evaluation by the Go SDK.
type conditionReader struct {
	warn func(string)
	// odd is set, if not nil, when a part is not a valid condition: the order of the keys may then matter.
	odd *bool
}

func (r conditionReader) strange(message string) {
	if r.odd != nil {
		*r.odd = true
	}
	r.warn(message)
}

var errMalformed = errors.New("malformed condition")

func (r conditionReader) broken() flagfile.Condition {
	r.strange("a part of a condition is malformed: the condition fails for the users that reach it")
	return flagfile.Condition{Op: opInvalid}
}

func (r conditionReader) never(what string) flagfile.Condition {
	r.strange(what + " is invalid: it never matches")
	return flagfile.Condition{Op: opNever}
}

// Operators as they are written in the document.
const (
	operatorAnd         = "$and"
	operatorOr          = "$or"
	operatorNor         = "$nor"
	operatorNot         = "$not"
	operatorIn          = "$in"
	operatorNin         = "$nin"
	operatorIni         = "$ini"
	operatorNini        = "$nini"
	operatorAll         = "$all"
	operatorAlli        = "$alli"
	operatorElemMatch   = "$elemMatch"
	operatorSavedGroup  = "$savedGroup"
	operatorSavedGroups = "$savedGroups"
)

// logic lists the operators evaluated before the attributes.
var logic = []string{operatorAnd, operatorOr, operatorNor, operatorNot} //nolint:gochecknoglobals

// base reads a condition on several attributes.
func (r conditionReader) base(v any) flagfile.Condition {
	o, ok := v.(*orderedObject)
	if !ok {
		return r.broken()
	}
	object := o.values
	keys := slices.DeleteFunc(slices.Clone(logic), func(k string) bool { _, ok := object[k]; return !ok })
	for _, k := range slices.Sorted(maps.Keys(object)) {
		if !slices.Contains(logic, k) {
			keys = append(keys, k)
		}
	}
	out := make([]flagfile.Condition, 0, len(keys))
	for _, k := range keys {
		c, err := r.entry(k, object[k])
		if err != nil {
			c = r.broken()
		}
		out = append(out, c)
	}
	return group1(out)
}

// group1 avoids a list of one condition.
func group1(list []flagfile.Condition) flagfile.Condition {
	if len(list) == 1 {
		return list[0]
	}
	return flagfile.Condition{All: list}
}

func (r conditionReader) entry(key string, arg any) (flagfile.Condition, error) {
	switch key {
	case operatorAnd, operatorOr, operatorNor:
		list, ok := arg.([]any)
		if !ok {
			return flagfile.Condition{}, errMalformed
		}
		cs := make([]flagfile.Condition, len(list))
		for i, v := range list {
			cs[i] = r.base(v)
		}
		if key == operatorAnd {
			return group1(cs), nil
		}
		some := flagfile.Condition{Any: cs}
		if len(cs) == 0 {
			some = flagfile.Condition{} // true for everybody
		}
		if key == operatorNor {
			return flagfile.Condition{Not: &some}, nil
		}
		return some, nil
	case operatorNot:
		if _, ok := arg.(*orderedObject); !ok {
			return flagfile.Condition{}, errMalformed
		}
		c := r.base(arg)
		return flagfile.Condition{Not: &c}, nil
	case operatorSavedGroup:
		return r.savedGroup(arg), nil
	case operatorSavedGroups:
		return r.never(`"$savedGroups"`), nil
	}
	return r.value(arg, &key, false)
}

func (r conditionReader) savedGroup(arg any) flagfile.Condition {
	var reference map[string]any
	if o, ok := arg.(*orderedObject); ok {
		reference = o.values
	}
	id, ok := reference["id"].(string)
	if !ok {
		return r.never(`"$savedGroup"`)
	}
	out := flagfile.Condition{Op: opSavedGroup, Values: []any{id}}
	if key, present := reference["attributeKey"]; present {
		attribute, ok := key.(string)
		if !ok {
			return r.never(`"$savedGroup"`)
		}
		setAttribute(&out, attribute)
	}
	return out
}

func setAttribute(c *flagfile.Condition, attribute string) {
	c.Attribute = attribute
	if attribute == "" {
		addExtra(c, extraEmptyAttribute, true)
	}
}

func addExtra(c *flagfile.Condition, name string, value any) {
	if c.Extra == nil {
		c.Extra = map[string]any{}
	}
	c.Extra[name] = value
}

// keepValue keeps the text of the value of a condition when the flag file loses a detail of it.
func keepValue(c *flagfile.Condition, v any) {
	if text := orderedText(v); text != orderedText(plain(unordered(v))) {
		addExtra(c, extraOriginal, text)
	}
}

// isOperators tells if every key is an operator. It is the case of {}, which always matches.
func isOperators(object map[string]any) bool {
	for k := range object {
		if !strings.HasPrefix(k, "$") {
			return false
		}
	}
	return true
}

// value reads a condition on the value of an attribute, or on an element when attribute is nil.
func (r conditionReader) value(v any, attribute *string, ignoreCase bool) (flagfile.Condition, error) {
	object, ok := v.(*orderedObject)
	if ok && isOperators(object.values) {
		return r.operators(object.values, attribute)
	}
	out := flagfile.Condition{Op: opIs, Values: []any{plain(unordered(v))}}
	keepValue(&out, v)
	if _, ok := v.(string); ok && ignoreCase {
		out.Op = opIsIgnoreCase
	}
	if attribute != nil {
		setAttribute(&out, *attribute)
	}
	return out, nil
}

func (r conditionReader) operators(object map[string]any, attribute *string) (flagfile.Condition, error) {
	out := make([]flagfile.Condition, 0, len(object))
	for _, op := range slices.Sorted(maps.Keys(object)) {
		c, err := r.operator(op, object[op], attribute)
		if err != nil {
			return c, err
		}
		out = append(out, c)
	}
	return group1(out), nil
}

//nolint:gocognit,gocyclo,cyclop,funlen // a flat list of operators
func (r conditionReader) operator(op string, arg any, attribute *string) (flagfile.Condition, error) {
	out := flagfile.Condition{Op: strings.TrimPrefix(op, "$")}
	if attribute != nil {
		setAttribute(&out, *attribute)
	}
	plainArg := plain(unordered(arg))
	text, isText := plainArg.(string)
	list, isList := arg.([]any)
	switch op {
	case "$eq", "$ne":
		if t := typeName(plainArg); t == "array" || t == "object" {
			r.warn(fmt.Sprintf("%q compares with a list or an object: they are never equal", op))
		}
		out.Values = []any{plainArg}
		keepValue(&out, arg)
	case "$lt", "$lte", "$gt", "$gte", "$veq", "$vne", "$vgt", "$vgte", "$vlt", "$vlte":
		out.Values = []any{plainArg}
		keepValue(&out, arg)
	case operatorIn, operatorNin, operatorIni, operatorNini:
		if !isList {
			return r.never(fmt.Sprintf("the list of %q", op)), nil
		}
		out.Values, _ = plainArg.([]any)
		keepValue(&out, arg)
	case "$exists":
		exists := plainArg != nil && plainArg != false && plainArg != 0.0 && plainArg != ""
		out.Values = []any{exists}
	case "$type":
		if !isText {
			return out, errMalformed
		}
		out.Values = []any{text}
	case "$inGroup", "$notInGroup":
		if !isText {
			return out, errMalformed
		}
		out.Values = []any{text}
	case "$regex", "$regexi":
		if !isText {
			return out, errMalformed
		}
		if _, err := compilePattern(out.Op, text); err != nil {
			r.warn("a regex is not supported by the Go SDK, nor by this service: it never matches. It may match in JS")
		}
		out.Values = []any{text}
	case "$size":
		c, err := r.value(arg, nil, false)
		if err != nil {
			return out, err
		}
		if out.All = conjuncts(c); len(out.All) == 0 {
			out.All = []flagfile.Condition{{}}
		}
	case operatorElemMatch:
		object, ok := arg.(*orderedObject)
		if !ok {
			return out, errMalformed
		}
		if !onElement(object.values) {
			out.All = conjuncts(r.base(object))
			return out, nil
		}
		c, err := r.operators(object.values, nil)
		if err != nil {
			return out, err
		}
		out.All = conjuncts(c)
	case operatorAll, operatorAlli:
		if !isList {
			return out, errMalformed
		}
		out.Op = opAll
		for _, v := range list {
			c, err := r.value(v, nil, op == operatorAlli)
			if err != nil {
				return out, err
			}
			out.All = append(out.All, c)
		}
	case operatorNot:
		c, err := r.value(arg, attribute, false)
		if err != nil {
			return out, err
		}
		return flagfile.Condition{Not: &c}, nil
	case operatorAnd, operatorOr, operatorNor, operatorSavedGroup:
		return r.never(fmt.Sprintf("%q on a value", op)), nil
	default:
		r.strange(fmt.Sprintf("the operator %q is unknown: the conditions that depend on it do not match", op))
		out.Op, out.Values = op, []any{plainArg}
		keepValue(&out, arg)
	}
	return out, nil
}

// onElement tells if "$elemMatch" tests the element itself, and not its fields.
func onElement(object map[string]any) bool {
	if !isOperators(object) {
		return false
	}
	for _, op := range []string{operatorOr, operatorNor, operatorAnd, operatorSavedGroup} {
		if _, ok := object[op]; ok {
			return false
		}
	}
	return true
}

// writer writes the conditions of a file back.
type writer struct {
	file *flagfile.File
	// broken are the segments with an invalid part.
	broken map[string]bool
}

func newWriter(file *flagfile.File) writer {
	w := writer{file: file, broken: map[string]bool{}}
	// A segment can use another one: go on until nothing changes.
	for changed := true; changed; {
		changed = false
		for id, s := range file.Segments {
			if s != nil && !w.broken[id] && slices.ContainsFunc(s.Rules, func(r flagfile.SegmentRule) bool {
				return r.If != nil && w.mayBreak(*r.If)
			}) {
				w.broken[id], changed = true, true
			}
		}
	}
	return w
}

// renderBase writes a condition on several attributes: all the conditions of the list must match.
// It refuses what an editor could write but GrowthBook does not have.
func (w writer) renderBase(list []flagfile.Condition) (map[string]any, error) {
	if len(list) > 1 && slices.ContainsFunc(list, w.mayBreak) {
		// Where the evaluation stops matters, so the order must be kept.
		all := make([]any, len(list))
		for i := range list {
			v, err := w.renderBase(list[i : i+1])
			if err != nil {
				return nil, err
			}
			all[i] = v
		}
		return map[string]any{operatorAnd: all}, nil
	}
	out := map[string]any{}
	var others []any
	for _, c := range list {
		entry, err := w.renderEntry(c)
		if err != nil {
			return nil, err
		}
		if !merge(out, entry) {
			others = append(others, entry)
		}
	}
	if len(others) == 0 {
		return out, nil
	}
	if merge(out, map[string]any{operatorAnd: others}) {
		return out, nil
	}
	return map[string]any{operatorAnd: append([]any{out}, others...)}, nil
}

// merge adds the entries of a condition to another one, if they have nothing in common.
func merge(out, entry map[string]any) bool {
	for k, v := range entry {
		if existing, ok := out[k]; ok && (strings.HasPrefix(k, "$") || !separate(existing, v)) {
			return false
		}
	}
	for k, v := range entry {
		if existing, ok := out[k].(map[string]any); ok {
			v = maps.Clone(v.(map[string]any))      //nolint:forcetypeassert,errcheck // checked by separate
			maps.Copy(v.(map[string]any), existing) //nolint:forcetypeassert,errcheck // checked by separate
		}
		out[k] = v
	}
	return true
}

// separate tells if both are lists of operators, without a common one.
func separate(a, b any) bool {
	x, ok1 := a.(map[string]any)
	y, ok2 := b.(map[string]any)
	if !ok1 || !ok2 || !isOperators(x) || !isOperators(y) {
		return false
	}
	for k := range x {
		if _, ok := y[k]; ok {
			return false
		}
	}
	return true
}

// mayBreak tells if the condition contains an invalid part.
func (w writer) mayBreak(c flagfile.Condition) bool {
	if c.Op == opSavedGroup && len(c.Values) == 1 {
		id, _ := c.Values[0].(string)
		return w.broken[id]
	}
	return c.Op == opInvalid || c.Not != nil && w.mayBreak(*c.Not) ||
		slices.ContainsFunc(c.All, w.mayBreak) || slices.ContainsFunc(c.Any, w.mayBreak)
}

func (w writer) renderEntry(c flagfile.Condition) (map[string]any, error) {
	switch {
	case c.Op != "":
		return w.renderLeaf(c)
	case c.Not != nil && len(c.Not.Any) > 0 && c.Not.Op == "":
		list, err := w.renderList(c.Not.Any)
		return map[string]any{operatorNor: list}, err
	case c.Not != nil:
		v, err := w.renderBase([]flagfile.Condition{*c.Not})
		return map[string]any{operatorNot: v}, err
	case len(c.Any) > 0:
		list, err := w.renderList(c.Any)
		return map[string]any{operatorOr: list}, err
	}
	return w.renderBase(c.All)
}

func (w writer) renderList(list []flagfile.Condition) ([]any, error) {
	out := make([]any, len(list))
	for i := range list {
		v, err := w.renderBase(list[i : i+1])
		if err != nil {
			return nil, err
		}
		out[i] = v
	}
	return out, nil
}

func (w writer) renderLeaf(c flagfile.Condition) (map[string]any, error) {
	switch c.Op {
	case opInvalid:
		return map[string]any{operatorNot: nil}, nil
	case opNever:
		return map[string]any{operatorNor: []any{map[string]any{}}}, nil
	case opSavedGroup:
		id, err := oneText(&c)
		if err != nil {
			return nil, err
		}
		reference := map[string]any{"id": id}
		if attributePath(&c) != nil {
			reference["attributeKey"] = c.Attribute
		}
		return map[string]any{operatorSavedGroup: reference}, nil
	case opPrerequisite, opInRange:
		return nil, fmt.Errorf(`operator %q: GrowthBook only has it at the first level of a rule, in "all"`, c.Op)
	}
	if attributePath(&c) == nil {
		return nil, fmt.Errorf("operator %q: the attribute is missing", c.Op)
	}
	if slices.Contains([]string{
		operatorAnd, operatorOr, operatorNor, operatorNot, operatorSavedGroup, operatorSavedGroups,
	}, c.Attribute) {
		return nil, fmt.Errorf("an attribute cannot be named %q", c.Attribute)
	}
	v, err := w.renderOperator(c)
	return map[string]any{c.Attribute: v}, err
}

// renderValue writes a condition on an element.
func (w writer) renderValue(c flagfile.Condition) (any, error) {
	switch {
	case c.Op == opNever:
		return map[string]any{operatorIn: nil}, nil
	case c.Op != "":
		if attributePath(&c) != nil {
			return nil, fmt.Errorf("operator %q: only the element itself can be tested here, not its attributes", c.Op)
		}
		return w.renderOperator(c)
	case c.Not != nil:
		v, err := w.renderValue(*c.Not)
		return map[string]any{operatorNot: v}, err
	case len(c.Any) > 0:
		return nil, errors.New(`"any" cannot be used on an element`)
	}
	out, never := map[string]any{}, false
	for _, child := range c.All {
		v, err := w.renderValue(child)
		if err != nil {
			return nil, err
		}
		if len(c.All) == 1 {
			return v, nil
		}
		switch {
		case child.Op == opNever && never:
			continue
		case child.Op == opNever:
			// Its own key, not to hide a real list.
			never = true
			for _, op := range []string{operatorIn, operatorNin, operatorIni, operatorNini} {
				if !slices.ContainsFunc(c.All, func(o flagfile.Condition) bool { return "$"+o.Op == op }) {
					v = map[string]any{op: nil}
					break
				}
			}
		case child.Op == opAll && !slices.ContainsFunc(child.All, comparesText):
			// Both operators do the same thing.
			if _, used := out[operatorAll]; used {
				v = map[string]any{operatorAlli: v.(map[string]any)[operatorAll]} //nolint:forcetypeassert,errcheck // see renderAll
			}
		}
		if !separate(out, v) {
			return nil, errors.New("these conditions on an element cannot be written together")
		}
		maps.Copy(out, v.(map[string]any)) //nolint:forcetypeassert,errcheck // checked by separate
	}
	return out, nil
}

func (w writer) renderOperator(c flagfile.Condition) (any, error) {
	name := "$" + c.Op
	switch c.Op {
	case opInvalid, opPrerequisite, opInRange, opSavedGroup:
		return nil, fmt.Errorf("operator %q cannot be used on an element", c.Op)
	case opIs, opIsIgnoreCase:
		v, err := one(&c)
		if err != nil {
			return nil, err
		}
		if object, ok := v.(map[string]any); ok && isOperators(object) {
			return nil, fmt.Errorf("operator %q: GrowthBook reads this object as a list of operators", c.Op)
		}
		if c.Op == opIsIgnoreCase {
			return nil, fmt.Errorf("operator %q can only be used directly inside %q", c.Op, opAll)
		}
		return restore(v, c.Extra[extraOriginal], false), nil
	case opIn, opNin, opIni, opNini:
		values := c.Values
		if values == nil {
			values = []any{}
		}
		return map[string]any{name: restore(values, c.Extra[extraOriginal], false)}, nil
	case opSize:
		v, err := w.renderValue(flagfile.Condition{All: c.All})
		return map[string]any{name: v}, err
	case opElemMatch:
		return w.renderElemMatch(c)
	case opAll:
		return w.renderAll(c)
	}
	v, err := one(&c)
	if strings.HasPrefix(c.Op, "$") {
		name = c.Op
	}
	return map[string]any{name: restore(v, c.Extra[extraOriginal], false)}, err
}

func (w writer) renderElemMatch(c flagfile.Condition) (any, error) {
	if slices.ContainsFunc(c.All, testsElement) {
		v, err := w.renderValue(flagfile.Condition{All: c.All})
		if err != nil {
			return nil, err
		}
		object, ok := v.(map[string]any)
		if !ok {
			object = map[string]any{"$eq": v}
			text, _ := v.(json.RawMessage)
			if _, list := v.([]any); list || isList(text) || isObject(text) {
				return nil, errors.New("an element cannot be compared with a list or an object")
			}
		} else if !onElement(object) {
			return nil, errors.New("an element cannot be compared with an object")
		}
		return map[string]any{operatorElemMatch: object}, nil
	}
	object, err := w.renderBase(c.All)
	if err != nil {
		return nil, err
	}
	if len(object) > 0 && onElement(object) {
		// "$not" alone would test the element itself.
		object = map[string]any{operatorAnd: []any{object}}
	}
	return map[string]any{operatorElemMatch: object}, nil
}

// testsElement tells if a condition has a part without attribute.
func testsElement(c flagfile.Condition) bool {
	switch c.Op {
	case "":
		return c.Not != nil && testsElement(*c.Not) ||
			slices.ContainsFunc(c.All, testsElement) || slices.ContainsFunc(c.Any, testsElement)
	case opSavedGroup, opNever, opInvalid:
		return false
	}
	return attributePath(&c) == nil
}

func comparesText(c flagfile.Condition) bool {
	if c.Op != opIs && c.Op != opIsIgnoreCase || len(c.Values) != 1 {
		return false
	}
	_, isText := c.Values[0].(string)
	return isText
}

func (w writer) renderAll(c flagfile.Condition) (any, error) {
	list := make([]any, len(c.All))
	name := operatorAll
	exact := false
	for i, child := range c.All {
		if child.Op == opIsIgnoreCase {
			name = operatorAlli
			child.Op = opIs
		} else if child.Op == opIs && len(child.Values) == 1 {
			_, isText := child.Values[0].(string)
			exact = exact || isText
		}
		var err error
		if list[i], err = w.renderValue(child); err != nil {
			return nil, err
		}
	}
	if exact && name == operatorAlli {
		return nil, fmt.Errorf("%q and %q cannot be used in the same list", opIs, opIsIgnoreCase)
	}
	return map[string]any{name: list}, nil
}
