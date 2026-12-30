package configcat

import "slices"

// Conditions that are not a comparison of an attribute.
const (
	opAlways       = "always"         // true; for the rules without conditions
	opInvalid      = "invalid"        // breaks the evaluation of the flag, like in ConfigCat
	opInSegment    = "isInSegment"    // Values holds the key of the segment
	opNotInSegment = "isNotInSegment" // same
	opFlagEquals   = "flagEquals"     // Attribute is the key of the other flag, Values its expected value
	opFlagDiffers  = "flagNotEquals"  // same
	opUnknown      = "unknown:"       // followed by the number of the comparator; breaks the flag too
)

// methodPercentage is the bucketing of ConfigCat: SHA-1 of the flag key and the attribute, on 100.
const methodPercentage = "configcat-percentage"

// operandType is the kind of value a comparator reads.
type operandType int

const (
	operandList operandType = iota
	operandText
	operandNumber
)

type operator struct {
	name    string
	operand operandType
	build   func(o operands) test
	negate  bool
}

// operators lists the comparators by number.
var operators = []operator{ //nolint:gochecknoglobals
	0:  {"isOneOf", operandList, oneOf, false},
	1:  {"isNotOneOf", operandList, oneOf, true},
	2:  {"containsAnyOf", operandList, containsAnyOf, false},
	3:  {"notContainsAnyOf", operandList, containsAnyOf, true},
	4:  {"semverIsOneOf", operandList, versionOneOf, false},
	5:  {"semverIsNotOneOf", operandList, versionOneOf, true},
	6:  {"semverLess", operandText, versionIs(-1), false},
	7:  {"semverLessOrEquals", operandText, versionIs(-1, 0), false},
	8:  {"semverGreater", operandText, versionIs(1), false},
	9:  {"semverGreaterOrEquals", operandText, versionIs(1, 0), false},
	10: {"numberEquals", operandNumber, numberIs(func(a, b float64) bool { return a == b }), false},
	11: {"numberNotEquals", operandNumber, numberIs(func(a, b float64) bool { return a != b }), false},
	12: {"numberLess", operandNumber, numberIs(func(a, b float64) bool { return a < b }), false},
	13: {"numberLessOrEquals", operandNumber, numberIs(func(a, b float64) bool { return a <= b }), false},
	14: {"numberGreater", operandNumber, numberIs(func(a, b float64) bool { return a > b }), false},
	15: {"numberGreaterOrEquals", operandNumber, numberIs(func(a, b float64) bool { return a >= b }), false},
	16: {"isOneOfHashed", operandList, oneOfHashed, false},
	17: {"isNotOneOfHashed", operandList, oneOfHashed, true},
	18: {"dateBefore", operandNumber, numberIs(func(a, b float64) bool { return a < b }), false},
	19: {"dateAfter", operandNumber, numberIs(func(a, b float64) bool { return a > b }), false},
	20: {"equalsHashed", operandText, equalsHashed, false},
	21: {"notEqualsHashed", operandText, equalsHashed, true},
	22: {"startsWithAnyOfHashed", operandList, sliceHashed(true), false},
	23: {"notStartsWithAnyOfHashed", operandList, sliceHashed(true), true},
	24: {"endsWithAnyOfHashed", operandList, sliceHashed(false), false},
	25: {"notEndsWithAnyOfHashed", operandList, sliceHashed(false), true},
	26: {"arrayContainsAnyOfHashed", operandList, arrayHashed, false},
	27: {"arrayNotContainsAnyOfHashed", operandList, arrayHashed, true},
	28: {"equals", operandText, equals, false},
	29: {"notEquals", operandText, equals, true},
	30: {"startsWithAnyOf", operandList, startsWithAnyOf, false},
	31: {"notStartsWithAnyOf", operandList, startsWithAnyOf, true},
	32: {"endsWithAnyOf", operandList, endsWithAnyOf, false},
	33: {"notEndsWithAnyOf", operandList, endsWithAnyOf, true},
	34: {"arrayContainsAnyOf", operandList, arrayContains, false},
	35: {"arrayNotContainsAnyOf", operandList, arrayContains, true},
}

func operatorNumber(name string) int {
	return slices.IndexFunc(operators, func(o operator) bool { return o.name == name })
}
