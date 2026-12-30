package flipt

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
)

// Types of constraints.
const (
	typeString   = "string"
	typeNumber   = "number"
	typeBool     = "boolean"
	typeDatetime = "datetime"
	typeEntity   = "entityId"
)

// Operators of the constraints.
const (
	opEqual          = "eq"
	opNotEqual       = "neq"
	opLess           = "lt"
	opLessOrEqual    = "lte"
	opGreater        = "gt"
	opGreaterOrEqual = "gte"
	opEmpty          = "empty"
	opNotEmpty       = "notempty"
	opTrue           = "true"
	opFalse          = "false"
	opPresent        = "present"
	opNotPresent     = "notpresent"
	opPrefix         = "prefix"
	opSuffix         = "suffix"
	opContains       = "contains"
	opNotContains    = "notcontains"
	opOneOf          = "isoneof"
	opNotOneOf       = "isnotoneof"
)

const (
	typeSuffix    = "_CONSTRAINT_COMPARISON_TYPE"
	nativeUnknown = "UNKNOWN" + typeSuffix
)

//nolint:gochecknoglobals
var (
	nativeTypes = map[string]string{
		typeString: "STRING" + typeSuffix, typeNumber: "NUMBER" + typeSuffix, typeBool: "BOOLEAN" + typeSuffix,
		typeDatetime: "DATETIME" + typeSuffix, typeEntity: "ENTITY_ID" + typeSuffix,
	}
	texted = []string{opEqual, opNotEqual, opEmpty, opNotEmpty, opPrefix, opSuffix, opContains, opNotContains,
		opOneOf, opNotOneOf}
	compared  = []string{opEqual, opNotEqual, opLess, opLessOrEqual, opGreater, opGreaterOrEqual, opPresent, opNotPresent}
	operators = map[string][]string{
		typeString: texted, typeEntity: texted, typeNumber: append(slices.Clone(compared), opOneOf, opNotOneOf),
		typeBool: {opTrue, opFalse, opPresent, opNotPresent}, typeDatetime: compared,
	}
	knownTypes = []string{typeString, typeNumber, typeBool, typeDatetime, typeEntity}
	timestamp  = regexp.MustCompile(
		`^(\d{4})-(\d\d)-(\d\d)[Tt ](\d\d):(\d\d):(\d\d)(?:\.\d+)?(?:[Zz]|([+\-−])(\d\d):(\d\d))$`)
)

func constraintType(native string) string {
	for short, n := range nativeTypes {
		if n == native {
			return short
		}
	}
	return strings.ReplaceAll(native, ".", "_")
}

func nativeType(short string) string {
	if n, ok := nativeTypes[short]; ok {
		return n
	}
	return short
}

// checkConstraint lists what the operator must know about a constraint.
func checkConstraint(c *flagfile.Condition) []string {
	kind, operator, _ := strings.Cut(c.Op, ".")
	known, ok := operators[kind]
	switch {
	case kind == nativeUnknown:
		return []string{fmt.Sprintf("the type of a constraint is lost, so the segment does not match when it is evaluated. "+
			"The snapshots of Flipt 1.38 do this to the constraints on the entity id: the SDKs that evaluate locally keep "+
			"the same answers, but the evaluation API of Flipt used the constraint. Write %s.%s in the file if your SDKs "+
			"call this API", typeEntity, operator)}
	case !ok:
		return []string{fmt.Sprintf("unknown type of constraint %q: it stops the evaluation of the segment", kind)}
	case !slices.Contains(known, operator):
		return []string{fmt.Sprintf("the operator %q does not exist for the type %q: it matches nobody", operator, kind)}
	case kind == typeNumber && operator == opNotOneOf:
		return []string{"isnotoneof on numbers: it matches the numbers that are not in the list, like in the SDKs that " +
			"evaluate locally. The server of Flipt 1.38 did the opposite; check the version you leave if SDKs call its API"}
	}
	return nil
}

func readInt(s string) (int64, bool) {
	n, err := strconv.ParseInt(s, 10, 32)
	return n, err == nil
}

func readFloat(s string) (float64, error) {
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0, fmt.Errorf("parsing number from %q", s)
	}
	return f, nil
}

func readTime(s string) (time.Time, error) {
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	if t, err := time.Parse(time.DateOnly, s); err == nil {
		return t, nil
	}
	return time.Time{}, fmt.Errorf("parsing datetime from %q", s)
}

// readTimestamp reads a date with a time and a zone, in seconds: the fraction is dropped, and a leap second is the one
// before.
func readTimestamp(s string) (int64, bool) {
	m := timestamp.FindStringSubmatch(s)
	if m == nil {
		return 0, false
	}
	n := make([]int, len(m))
	for i := range m {
		n[i], _ = strconv.Atoi(m[i]) // only digits, or a part that is not a number
	}
	second := min(n[6], 59)
	if n[4] > 23 || n[5] > 59 || n[6] > 60 || n[8] > 23 || n[9] > 59 {
		return 0, false
	}
	t := time.Date(n[1], time.Month(n[2]), n[3], n[4], n[5], second, 0, time.UTC)
	if t.Month() != time.Month(n[2]) || t.Day() != n[3] {
		return 0, false
	}
	offset := int64(n[8]*3600 + n[9]*60)
	if m[7] == "+" {
		offset = -offset
	}
	return t.Unix() + offset, true
}

// texts reads a list like encoding/json does: null is an empty list.
func texts(s string) ([]string, bool) {
	var list []string
	return list, json.Unmarshal([]byte(s), &list) == nil
}

func floats(s string) ([]float64, bool) {
	var list []float64
	return list, json.Unmarshal([]byte(s), &list) == nil
}

// strict reads a list, refusing null and anything that is not of the type T.
func strict[T any](s string) ([]T, bool) {
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	var list []any
	if !utf8.ValidString(s) || dec.Decode(&list) != nil || list == nil {
		return nil, false
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, false
	}
	out := make([]T, len(list))
	for i, v := range list {
		var ok bool
		if out[i], ok = v.(T); !ok {
			return nil, false
		}
	}
	return out, true
}

// strictTexts refuses the lists with an escaped character, like the engine of Flipt.
func strictTexts(s string) ([]string, bool) {
	if strings.Contains(s, `\`) {
		return nil, false
	}
	return strict[string](s)
}

func strictInts(s string) ([]int64, bool) {
	list, ok := strict[json.Number](s)
	out := make([]int64, len(list))
	for i, n := range list {
		v, valid := readInt(n.String())
		if !valid || n == "-0" { // -0 is read as a number with decimals
			return nil, false
		}
		out[i] = v
	}
	return out, ok
}
