package prove

import (
	"cmp"
	"encoding/json"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
)

// This file has the few things about the operators of the vendors that explain why a rule cannot be reached: a user who
// is under 18 is not over 65, and a list that has all the values of another one hides it. What is not here is not
// explained, it is never supposed.

// comparison is what an operator does with the values of its condition. The condition is true when at least one of the
// values matches the one of the user. With negative, it is true when none does.
type comparison struct {
	// how is one of the constants below. Any other text is a comparison about which nothing more is known.
	how string
	// domain is the type of what is compared, for the comparisons of an order.
	domain   string
	negative bool
	// single tells that the value of the user is one value, compared as a whole. Some vendors look into lists.
	single bool
	fold   bool // upper and lower case are the same
	// needs tells that nobody matches without the attribute, even when the condition is negative.
	needs bool
	deep  bool // lists and objects are compared by their content
}

const (
	howEqual      = "="
	howStarts     = "starts"
	howEnds       = "ends"
	howContains   = "contains"
	howLess       = "<"
	howAtMost     = "<="
	howMore       = ">"
	howAtLeast    = ">="
	howDiffers    = "!="
	howModulo     = "modulo"
	howPercentage = "percentage"
	howAnswers    = "answers" // of another flag
	howHashed     = "hashed ="
	howInList     = "in list"
	howMatches    = "matches"
	howAllInList  = "all in list"
	howSet        = "set" // the user has the attribute

	domainNumber  = "number"
	domainVersion = "version"
	domainDate    = "date"

	vendorConfigCat    = "configcat"
	vendorFlagsmith    = "flagsmith"
	vendorFlipt        = "flipt"
	vendorGrowthBook   = "growthbook"
	vendorLaunchDarkly = "launchdarkly"
	vendorStatsig      = "statsig"
	vendorUnleash      = "unleash"
)

// Operators, fields and methods of the vendors, as the flag file writes them.
const (
	opFlagsmithSplit  = "PERCENTAGE_SPLIT"
	opHashedID        = "hashed_id"
	opInvalid         = "invalid"
	opRollout         = "rollout"
	methodRollout     = "unleash-rollout"
	methodVariant     = "unleash-variant"
	methodThreshold   = "flipt-threshold"
	stickinessDefault = "default"
	fieldEntityID     = "entityId"
	fieldUserID       = "userId"
	fieldKey          = "key"
	fieldEngine       = "engine"
	fieldTraits       = "traits"
	flagsmithGo       = "go" // the engine of the Go SDK
)

func text(how string) comparison    { return comparison{how: how, single: true} }
func without(how string) comparison { return comparison{how: how, single: true, negative: true} }
func ordered(domain, how string) comparison {
	return comparison{how: how, domain: domain, single: true}
}

// comparisons has the operators of each vendor.
//
//nolint:gochecknoglobals // a constant table
var comparisons = map[string]map[string]comparison{
	vendorConfigCat: {
		"isOneOf": text(howEqual), "isNotOneOf": without(howEqual), "equals": text(howEqual), "notEquals": without(howEqual),
		"containsAnyOf": text(howContains), "notContainsAnyOf": without(howContains),
		"startsWithAnyOf": text(howStarts), "notStartsWithAnyOf": without(howStarts),
		"endsWithAnyOf": text(howEnds), "notEndsWithAnyOf": without(howEnds),
		"semverLess": ordered(domainVersion, howLess), "semverLessOrEquals": ordered(domainVersion, howAtMost),
		"semverGreater": ordered(domainVersion, howMore), "semverGreaterOrEquals": ordered(domainVersion, howAtLeast),
		"numberEquals": ordered(domainNumber, howEqual), "numberNotEquals": ordered(domainNumber, howDiffers),
		"numberLess": ordered(domainNumber, howLess), "numberLessOrEquals": ordered(domainNumber, howAtMost),
		"numberGreater": ordered(domainNumber, howMore), "numberGreaterOrEquals": ordered(domainNumber, howAtLeast),
		"dateBefore": ordered(domainDate, howLess), "dateAfter": ordered(domainDate, howMore),
		"isOneOfHashed": {how: howHashed}, "isNotOneOfHashed": {how: howHashed, negative: true},
		"equalsHashed": {how: howHashed}, "notEqualsHashed": {how: howHashed, negative: true},
		"arrayContainsAnyOf": {how: howInList}, "arrayNotContainsAnyOf": {how: howInList, negative: true},
		"startsWithAnyOfHashed": {how: "hashed starts"}, "notStartsWithAnyOfHashed": {how: "hashed starts", negative: true},
		"endsWithAnyOfHashed": {how: "hashed ends"}, "notEndsWithAnyOfHashed": {how: "hashed ends", negative: true},
		"arrayContainsAnyOfHashed":    {how: "hashed in list"},
		"arrayNotContainsAnyOfHashed": {how: "hashed in list", negative: true},
	},
	vendorFlagsmith: { // a user whose attribute is true is equal to every text
		"EQUAL": {how: "equal"}, "NOT_EQUAL": {how: "equal", negative: true},
		"CONTAINS": {how: "contains it"}, "NOT_CONTAINS": {how: "contains it", negative: true},
		"IS_SET": {how: howSet}, "IS_NOT_SET": {how: howSet, negative: true},
		"GREATER_THAN": {how: "more"}, "GREATER_THAN_INCLUSIVE": {how: "at least"}, "LESS_THAN": {how: "less"},
		"LESS_THAN_INCLUSIVE": {how: "at most"}, "REGEX": {how: howMatches}, "MODULO": {how: howModulo},
		opFlagsmithSplit: {how: howPercentage}, "IN": {how: "in a text"},
	},
	vendorFlipt: {
		"string.eq": text(howEqual), "string.neq": without(howEqual), "string.isoneof": text(howEqual),
		"string.isnotoneof": without(howEqual), "string.prefix": text(howStarts), "string.suffix": text(howEnds),
		"string.contains": text(howContains), "string.notcontains": without(howContains),
		"entityId.eq": text(howEqual), "entityId.neq": without(howEqual), "entityId.isoneof": text(howEqual),
		"entityId.isnotoneof": without(howEqual), "entityId.prefix": text(howStarts), "entityId.suffix": text(howEnds),
		"entityId.contains": text(howContains), "entityId.notcontains": without(howContains),
		"number.eq": ordered(domainNumber, howEqual), "number.neq": ordered(domainNumber, howDiffers),
		"number.isoneof":    ordered(domainNumber, howEqual),
		"number.isnotoneof": {how: howEqual, domain: domainNumber, single: true, negative: true},
		"number.lt":         ordered(domainNumber, howLess), "number.lte": ordered(domainNumber, howAtMost),
		"number.gt": ordered(domainNumber, howMore), "number.gte": ordered(domainNumber, howAtLeast),
		"datetime.eq": ordered(domainDate, howEqual), "datetime.neq": ordered(domainDate, howDiffers),
		"datetime.lt": ordered(domainDate, howLess), "datetime.lte": ordered(domainDate, howAtMost),
		"datetime.gt": ordered(domainDate, howMore), "datetime.gte": ordered(domainDate, howAtLeast),
		"boolean.true": text(howEqual), "boolean.false": text(howEqual),
		"number.present": {how: howSet}, "number.notpresent": {how: howSet, negative: true},
		"boolean.present": {how: howSet}, "boolean.notpresent": {how: howSet, negative: true},
		"datetime.present": {how: howSet}, "datetime.notpresent": {how: howSet, negative: true},
	},
	vendorGrowthBook: {
		"is": {how: howEqual, single: true, deep: true}, "eq": text(howEqual), "ne": without(howEqual),
		"in": {how: howEqual}, "nin": {how: howEqual, negative: true},
		"ini": {how: "in, any case"}, "nini": {how: "in, any case", negative: true},
		"lt": ordered(domainNumber, howLess), "lte": ordered(domainNumber, howAtMost),
		"gt": ordered(domainNumber, howMore), "gte": ordered(domainNumber, howAtLeast),
		"veq": ordered(domainVersion, howEqual), "vlt": ordered(domainVersion, howLess),
		"vlte": ordered(domainVersion, howAtMost), "vgt": ordered(domainVersion, howMore),
		"vgte": ordered(domainVersion, howAtLeast), "exists": {how: howSet},
	},
	vendorLaunchDarkly: { // an attribute can be a list, and one of its elements is enough
		"in": {how: howEqual}, "startsWith": {how: howStarts}, "endsWith": {how: howEnds}, "contains": {how: howContains},
		"matches": {how: howMatches}, fieldKey: text(howEqual), "otherKey": {how: "other key"},
		"lessThan":           {how: howLess, domain: domainNumber},
		"lessThanOrEqual":    {how: howAtMost, domain: domainNumber},
		"greaterThan":        {how: howMore, domain: domainNumber},
		"greaterThanOrEqual": {how: howAtLeast, domain: domainNumber},
		"before":             {how: howLess, domain: domainDate}, "after": {how: howMore, domain: domainDate},
		"semVerEqual": {how: howEqual, domain: domainVersion}, "semVerLessThan": {how: howLess, domain: domainVersion},
		"semVerGreaterThan": {how: howMore, domain: domainVersion},
	},
	vendorStatsig: {
		"any": {how: howEqual, single: true, fold: true}, "none": {how: howEqual, single: true, fold: true, negative: true},
		"any_case_sensitive": text(howEqual), "none_case_sensitive": without(howEqual),
		"str_starts_with_any": {how: howStarts, single: true, fold: true},
		"str_ends_with_any":   {how: howEnds, single: true, fold: true},
		"str_contains_any":    {how: howContains, single: true, fold: true},
		"str_contains_none":   {how: howContains, single: true, fold: true, negative: true},
		"array_contains_any":  {how: howInList}, "array_contains_none": {how: howInList, negative: true},
		"array_contains_all": {how: howAllInList}, "not_array_contains_all": {how: howAllInList, negative: true},
		"lt": ordered(domainNumber, howLess), "lte": ordered(domainNumber, howAtMost),
		"gt": ordered(domainNumber, howMore), "gte": ordered(domainNumber, howAtLeast),
		"version_lt": ordered(domainVersion, howLess), "version_lte": ordered(domainVersion, howAtMost),
		"version_gt": ordered(domainVersion, howMore), "version_gte": ordered(domainVersion, howAtLeast),
		"version_eq": ordered(domainVersion, howEqual), "version_neq": ordered(domainVersion, howDiffers),
	},
	vendorUnleash: {
		"IN": text(howEqual), "NOT_IN": without(howEqual), "userWithId": text(howEqual),
		"STR_CONTAINS": text(howContains), "STR_STARTS_WITH": text(howStarts), "STR_ENDS_WITH": text(howEnds),
		"NUM_EQ": ordered(domainNumber, howEqual), "NUM_LT": ordered(domainNumber, howLess),
		"NUM_LTE": ordered(domainNumber, howAtMost), "NUM_GT": ordered(domainNumber, howMore),
		"NUM_GTE":     ordered(domainNumber, howAtLeast),
		"DATE_BEFORE": ordered(domainDate, howLess), "DATE_AFTER": ordered(domainDate, howMore),
		"SEMVER_EQ": ordered(domainVersion, howEqual), "SEMVER_LT": ordered(domainVersion, howLess),
		"SEMVER_LTE": ordered(domainVersion, howAtMost), "SEMVER_GT": ordered(domainVersion, howMore),
		"SEMVER_GTE": ordered(domainVersion, howAtLeast),
	},
}

// fact is a condition on an attribute whose operator is known.
type fact struct {
	comparison
	about      string // the attribute
	values     []any
	keys       []string        // the values, as JSON texts
	impossible bool            // nobody matches
	null       bool            // a user without the attribute can match
	answers    map[string]bool // of the flag that it reads: what the condition is for each one
	order      [][]float64     // the values, when they are ordered. nil when one of them is not simple.

	keyed           map[string]struct{} // see keySet
	simple, legible truth               // see texts and readable
}

// factOf reads a condition. where is the segment that has it, if any.
func factOf(vendor string, c *flagfile.Condition, where string) *fact {
	how, ok := comparisons[vendor][c.Op]
	if !ok || c.Split != nil || len(c.All) > 0 {
		return nil
	}
	f := &fact{comparison: how, about: c.Kind + "\x00" + c.Attribute, values: c.Values}
	f.negative = f.negative != c.Negate
	switch vendor {
	case vendorConfigCat:
		f.needs = true
		if strings.HasPrefix(f.how, "hashed") { // the same text has another hash elsewhere
			f.about += "\x00" + where
		}
	case vendorFlagsmith:
		f.needs = true
		f.null = f.how == howPercentage // it can use the identity instead
	case vendorFlipt:
		f.needs = true
		kind, op, _ := strings.Cut(c.Op, ".")
		f.about = kind + "\x00" + c.Attribute
		if kind == fieldEntityID {
			f.about = kind
		}
		if strings.HasSuffix(op, "oneof") {
			f.values = listIn(c.Values)
		}
		if kind == "boolean" && f.how == howEqual {
			f.values = []any{op}
		}
	case vendorGrowthBook:
		f = growthBookFact(f)
	case vendorLaunchDarkly:
		f.about = launchDarklyAttribute(c)
		if strings.HasSuffix(f.about, "\x00key") && c.Op == "in" { // it is always one text
			f.single = true
		}
		f.impossible = !f.negative &&
			!slices.ContainsFunc(f.values, func(v any) bool { return comparableByLaunchDarkly(f, c, v) })
	case vendorStatsig:
		if c.Extra["notAList"] != nil {
			if strings.HasSuffix(f.how, howInList) {
				return nil // it is not the same as an empty list
			}
			f.values = nil
		}
		f.impossible = !readableByStatsig(f)
	case vendorUnleash:
		if c.Op == "userWithId" {
			f.about = "\x00userId"
		}
		if f.fold = c.Extra["caseInsensitive"] == true; f.fold && f.how == howEqual {
			return nil
		}
	}
	if f == nil {
		return nil
	}
	f.prepare(vendor)
	return f
}

// rolloutFact reads a rollout of Unleash on an attribute: who is in the first 30% is also in the first 50%.
func rolloutFact(c *flagfile.Condition) (*fact, bool) {
	if c.Op != opRollout || c.Split == nil || c.Split.Method != methodRollout || len(c.Split.Buckets) == 0 {
		return nil, false
	}
	switch c.Split.Attribute {
	case "", stickinessDefault, "random":
		return nil, false // the place can be drawn again at each evaluation
	}
	limit := c.Split.Buckets[0].Weight
	return &fact{
		comparison: ordered(domainNumber, howAtMost), about: "place\x00" + c.Split.Salt + "\x00" + c.Split.Attribute,
		values: []any{limit}, keys: []string{formatNumber(limit)}, order: [][]float64{{limit}},
	}, true
}

// statsigBuckets is how many places a condition of Statsig on the bucket of a user can compare, from 0.
const statsigBuckets = 1000

// bucketFact reads a condition of Statsig on the bucket of a user.
func bucketFact(c *flagfile.Condition) (*fact, bool) {
	how := comparisons[vendorStatsig][c.Op]
	if c.Kind != "user_bucket" || c.Split == nil || how.domain != domainNumber || len(c.Values) == 0 {
		return nil, false
	}
	limit, ok := c.Values[0].(float64)
	return &fact{
		comparison: how, about: "place\x00" + c.Split.Salt + "\x00" + c.Split.Attribute,
		values: []any{limit}, keys: []string{formatNumber(limit)}, order: [][]float64{{limit}},
	}, ok
}

// ofBuckets tells if some buckets match, and if some do not.
func (f *fact) ofBuckets() results {
	var out results
	for n := range statsigBuckets {
		match := isOrdered(f.how, cmp.Compare(float64(n), f.order[0][0]))
		out.yes, out.no = out.yes || match, out.no || !match
	}
	return out
}

// readableByStatsig tells if the value of a condition can be compared: a text that is not a number is never less than
// anything.
func readableByStatsig(f *fact) bool {
	switch {
	case len(f.values) == 0 && (f.how == howAllInList || f.how == howInList && f.negative):
		return true // every list has all of nothing, and none of it
	case len(f.values) == 0:
		return f.domain == "" && f.negative && !strings.HasSuffix(f.how, howInList)
	case strings.HasSuffix(f.how, howInList):
		return true
	case f.domain == "":
		return f.negative || slices.ContainsFunc(f.values, func(v any) bool { return v != nil })
	}
	s, isText := f.values[0].(string)
	if f.domain == domainVersion {
		return isText && statsigVersion.MatchString(s)
	}
	_, isNumber := f.values[0].(float64)
	return isNumber || isText && likeNumber.MatchString(s)
}

// listIn reads a list written in a text.
func listIn(values []any) []any {
	var out []any
	if len(values) == 1 {
		if s, ok := values[0].(string); ok && json.Unmarshal([]byte(s), &out) == nil && len(out) > 0 {
			return out
		}
	}
	return values
}

// growthBookFact finds what is compared from the type of the values: they are never converted.
func growthBookFact(f *fact) *fact {
	if f.how == howSet {
		f.negative = slices.Contains(f.values, any(false))
		return f
	}
	for _, v := range f.values {
		switch v.(type) {
		case string:
			if f.domain == domainNumber {
				f.domain, f.how = "", "texts "+f.how
			}
		case float64, int:
			if f.how == howEqual && f.single {
				f.domain = domainNumber
			}
		default:
			if kind := reflect.TypeOf(v); f.how == howEqual && f.single && !f.negative && !f.deep && kind != nil &&
				(kind.Kind() == reflect.Map || kind.Kind() == reflect.Slice) {
				f.impossible = true // two objects are never the same one
			}
			f.domain, f.how, f.single = "", "values "+f.how, false
			f.null = slices.Contains(f.keysOf(), "null")
			return f
		}
	}
	return f
}

func launchDarklyAttribute(c *flagfile.Condition) string {
	kind, attribute := cmp.Or(c.Kind, "user"), c.Attribute
	if c.Op == fieldKey {
		attribute = fieldKey
	}
	// With a kind, the attribute is a path. Without, it is only a name, even when it starts with "/".
	if plain, ok := strings.CutPrefix(attribute, "/"); ok && c.Kind != "" {
		if attribute = plain; strings.ContainsAny(plain, "/~") {
			attribute = "path\x00" + plain
		}
	}
	return kind + "\x00" + attribute
}

// comparableByLaunchDarkly tells if a value can match somebody: the types must be the ones of the operator.
func comparableByLaunchDarkly(f *fact, c *flagfile.Condition, v any) bool {
	_, isText := v.(string)
	_, isNumber := v.(float64)
	_, isBool := v.(bool)
	switch {
	case f.domain == domainNumber:
		return isNumber
	case f.domain == domainDate:
		return isNumber || isText
	case f.domain == domainVersion:
		return isText
	case c.Attribute == "anonymous" && c.Op == "in":
		return isBool
	}
	return true
}

// The values that every SDK reads in the same way.
var (
	simpleNumber   = regexp.MustCompile(`^-?(0|[1-9]\d{0,9})(\.\d{0,4}[1-9])?$`)
	simpleInteger  = regexp.MustCompile(`^(0|-?[1-9]\d{0,8})$`)
	simpleVersion  = regexp.MustCompile(`^(0|[1-9]\d{0,5})\.(0|[1-9]\d{0,5})\.(0|[1-9]\d{0,5})$`)
	likeNumber     = regexp.MustCompile(`(?i)\d|nan|inf`)
	likeVersion    = regexp.MustCompile(`^\s*\d+\.\d+\.\d+`)
	statsigVersion = regexp.MustCompile(`^[+-]?\d+(\.[+-]?\d+)*(-|$)`)
	simpleText     = regexp.MustCompile(`^[!-~]([ -~]*[!-~])?$`)
)

func (f *fact) prepare(vendor string) {
	for i, v := range f.values {
		if s, ok := v.(string); ok && f.fold {
			if i == 0 {
				f.values = slices.Clone(f.values)
			}
			f.values[i] = strings.ToLower(s)
		}
	}
	f.keys = f.keysOf()
	if f.domain == "" {
		return
	}
	for _, v := range f.values {
		n := inOrder(vendor, f.domain, v)
		if n == nil {
			f.order = nil
			return
		}
		f.order = append(f.order, n)
	}
}

func (f *fact) keysOf() []string {
	out := make([]string, 0, len(f.values))
	for i, v := range f.values {
		data, err := json.Marshal(v)
		if err != nil {
			data = []byte(strconv.Itoa(i) + "?") // equal to nothing
		}
		out = append(out, string(data))
	}
	return out
}

// inOrder reads a value whose place in the order is the same for every SDK.
func inOrder(vendor, domain string, v any) []float64 {
	s, isText := v.(string)
	if n, ok := v.(float64); ok {
		s = strconv.FormatFloat(n, 'f', -1, 64)
	} else if n, ok := v.(int); ok {
		s = strconv.Itoa(n)
	}
	switch domain {
	case domainNumber:
		simple := simpleNumber
		if vendor == vendorFlipt {
			simple = simpleInteger
		}
		if n, err := strconv.ParseFloat(s, 64); err == nil && simple.MatchString(s) {
			return []float64{n}
		}
	case domainDate:
		if t, err := time.Parse(time.RFC3339, s); isText && err == nil && t.Nanosecond() == 0 {
			return []float64{float64(t.UnixMilli())}
		}
		if n, ok := v.(float64); ok && vendor == vendorConfigCat {
			return []float64{n}
		}
	case domainVersion:
		if m := simpleVersion.FindStringSubmatch(s); isText && m != nil {
			out := make([]float64, 0, len(m)-1)
			for _, part := range m[1:] {
				n, _ := strconv.ParseFloat(part, 64) // only digits
				out = append(out, n)
			}
			return out
		}
	}
	return nil
}

func (f *fact) values0() (string, bool) {
	if len(f.values) == 0 {
		return "", false
	}
	s, ok := f.values[0].(string)
	return s, ok
}

// never tells if nobody can match the condition.
func (f *fact) never(vendor string) bool {
	if f.how == howSet || f.impossible {
		return f.impossible
	}
	if f.how == howModulo || f.how == howPercentage {
		v, ok := f.values0()
		list, count := strings.Split(v, "|"), 1
		if f.how == howModulo {
			count = 2 // the divisor and the remainder
		}
		return ok && (len(list) != count ||
			slices.ContainsFunc(list, func(part string) bool { return !likeNumber.MatchString(part) }))
	}
	if len(f.values) == 0 {
		return !f.negative && f.how != howAllInList && vendor != vendorFlagsmith && vendor != vendorFlipt
	}
	if v, ok := f.values0(); ok && vendor == vendorConfigCat && f.domain == domainVersion && !likeVersion.MatchString(v) {
		return true // it is never read
	}
	// Every text has the empty one. These vendors do not match either without a text.
	return f.negative && (vendor == vendorConfigCat || vendor == vendorFlipt) && slices.Contains(f.values, any("")) &&
		(f.how == howContains || f.how == howStarts || f.how == howEnds)
}

// relation tells what the value of a user that matches a says about b, without their "negative".
func relation(a, b *fact) (implies, excludes bool) {
	if a.how == howSet || b.how == howSet {
		return b.how == howSet && !a.null, false
	}
	if len(a.values) == 0 {
		return false, false
	}
	if a.domain != b.domain {
		return false, false
	}
	if a.domain != "" {
		if len(a.keys) == 1 && slices.Equal(a.keys, b.keys) { // whatever its place in the order is
			return inTheOrder(a.at(0), b.at(0))
		}
		if a.order == nil || b.order == nil {
			return a.how == b.how && a.within(b), false
		}
		return inTheOrder(a, b)
	}
	if a.how == howAllInList && b.how == howAllInList {
		return b.within(a), false
	}
	if a.how == b.how && a.fold == b.fold && a.within(b) {
		return true, false
	}
	if a.how != howEqual || !a.single || a.fold && !b.fold {
		return false, false
	}
	return textRelation(a, b)
}

// textRelation compares each value of a list of texts with another condition.
func textRelation(a, b *fact) (implies, excludes bool) {
	all, none := true, true
	compare := b.comparer()
	if compare == nil || !a.texts() || !b.readable() {
		return false, false
	}
	for _, v := range a.values {
		s, _ := v.(string)
		if b.fold {
			s = strings.ToLower(s)
		}
		match := compare(s)
		if all, none = all && match, none && !match; !all && !none {
			break
		}
	}
	return all, none
}

// at is the same comparison with a value at another place.
func (f *fact) at(n float64) *fact {
	out := *f
	out.order = [][]float64{{n}}
	return &out
}

func (f *fact) within(b *fact) bool {
	values := b.keySet()
	for _, k := range f.keys {
		if _, ok := values[k]; !ok {
			return false
		}
	}
	return true
}

// comparer compares a text of a user. It is nil when the comparison is not one of texts.
func (f *fact) comparer() func(s string) bool {
	var compare func(s, part string) bool
	switch f.how {
	case howEqual:
		list := map[string]struct{}{}
		for _, v := range f.values {
			if s, ok := v.(string); ok {
				list[s] = struct{}{}
			}
		}
		return func(s string) bool {
			_, ok := list[s]
			return ok
		}
	case howStarts:
		compare = strings.HasPrefix
	case howEnds:
		compare = strings.HasSuffix
	case howContains:
		compare = strings.Contains
	default:
		return nil
	}
	return func(s string) bool {
		return slices.ContainsFunc(f.values, func(v any) bool {
			part, _ := v.(string)
			return compare(s, part)
		})
	}
}

// inTheOrder compares two parts of an ordered line, at each of their limits and between them.
func inTheOrder(a, b *fact) (implies, excludes bool) {
	if len(a.order) == 1 && len(b.order) == 1 { // most of them have one value
		return inTheOrderOfTwo(a, b)
	}
	limits := make([][]float64, 0, len(a.order)+len(b.order))
	limits = append(append(limits, a.order...), b.order...)
	slices.SortFunc(limits, slices.Compare)
	limits = slices.CompactFunc(limits, slices.Equal)
	implies, excludes = true, a.single && b.single
	inA, inB := a.ordered(limits), b.ordered(limits)
	for i := range 2*len(limits) + 1 { // odd numbers are the limits
		if inA(i) {
			has := inB(i)
			if implies, excludes = implies && has, excludes && !has; !implies && !excludes {
				break
			}
		}
	}
	return implies, excludes
}

// inTheOrderOfTwo is inTheOrder for conditions with one value.
func inTheOrderOfTwo(a, b *fact) (implies, excludes bool) {
	limitA, limitB, last := 1, 1, 2
	if c := slices.Compare(a.order[0], b.order[0]); c < 0 {
		limitB, last = 3, 4
	} else if c > 0 {
		limitA, last = 3, 4
	}
	implies, excludes = true, a.single && b.single
	for i := range last + 1 {
		if isOrdered(a.how, cmp.Compare(i, limitA)) {
			has := isOrdered(b.how, cmp.Compare(i, limitB))
			implies, excludes = implies && has, excludes && !has
		}
	}
	return implies, excludes
}

// ordered tells if a condition is true at a place of the line, when at least one of its values must match.
func (f *fact) ordered(limits [][]float64) func(place int) bool {
	least, most := 2*len(limits)+1, -1
	places := make([]int, 0, 4) //nolint:mnd // most of them have one value
	for _, limit := range f.order {
		j, _ := slices.BinarySearchFunc(limits, limit, slices.Compare)
		least, most = min(least, 2*j+1), max(most, 2*j+1)
		if f.how == howEqual {
			places = append(places, 2*j+1)
		}
	}
	slices.Sort(places)
	return func(place int) bool {
		switch f.how {
		case howEqual:
			_, ok := slices.BinarySearch(places, place)
			return ok
		case howLess, howAtMost:
			return isOrdered(f.how, cmp.Compare(place, most))
		case howMore, howAtLeast:
			return isOrdered(f.how, cmp.Compare(place, least))
		}
		return len(f.order) > 0 && (least != most || place != least) // different from one of them
	}
}

func isOrdered(how string, c int) bool {
	switch how {
	case howLess:
		return c < 0
	case howAtMost:
		return c <= 0
	case howMore:
		return c > 0
	case howAtLeast:
		return c >= 0
	case howDiffers:
		return c != 0
	}
	return c == 0
}

// follows tells what a condition says about another one, when it is true or false.
func (f *fact) follows(value bool, other *fact) (known, result bool) {
	return f.followsWith(value, other, relation)
}

func (f *fact) followsWith(
	value bool, other *fact, relation func(a, b *fact) (implies, excludes bool),
) (known, result bool) {
	if f.about != other.about {
		return false, false
	}
	if f.how == howAnswers {
		return f.sameAnswers(value, other)
	}
	switch {
	case !value && f.negative:
		return f.how == howSet && other.how == howSet, !other.negative
	case value && f.negative && other.how == howSet && f.needs:
		return true, f.how == howSet && other.negative || f.how != howSet && !other.negative
	case value && f.negative && f.how == howSet && other.negative && other.needs:
		return true, false
	case value && !f.negative: // a value matches
		implies, excludes := relation(f, other)
		if implies {
			return true, !other.negative
		}
		return excludes && !other.negative, false
	case value: // no value matches
		if implies, _ := relation(other, f); implies {
			// Another comparison can need a type that this one does not.
			return !other.negative || f.how == other.how && f.domain == other.domain, other.negative
		}
	case !f.negative:
		if implies, _ := relation(other, f); implies && !other.negative {
			return true, false
		}
	}
	return false, false
}

// sameAnswers compares two conditions on the answer of the same flag.
func (f *fact) sameAnswers(value bool, other *fact) (known, result bool) {
	first := true
	for answer, match := range f.answers {
		if match != value {
			continue
		}
		r, ok := other.answers[answer]
		if !ok || !first && r != result {
			return false, false
		}
		first, result = false, r
	}
	return !first, result
}
