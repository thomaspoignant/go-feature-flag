package statsig

import (
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
)

// The official SDKs do not all give the same answers. The Go SDK has its own evaluation, and this service
// follows it. The SDKs built on the shared core (statsig-node-core, statsig-python-core, ...) read /v2, and the
// legacy ones for Node and Python read /v1. They differ in the cases below, with the documents of Statsig too:
// they keep their own answers after the migration. The import warns because an application that moves from one
// of them to the answers of this service can see a change. Each case comes from comparing the SDKs, one
// condition at a time.

// firstMillisecond is where the core reads a time in milliseconds, below it the Go SDK reads seconds.
const firstMillisecond = 5e9

func (im *importer) differf(key, format string, args ...any) {
	im.warnf(key, "SDKs do not agree: "+format+". This service follows the Go SDK, and each SDK keeps its answers",
		args...)
}

// coreCondition warns about a condition that the core does not understand like the Go SDK.
func (im *importer) coreCondition(key, kind, op string, c *nativeCondition) {
	name := string(c.Field)
	field := strings.ToLower(name)
	switch {
	case (kind == kindUnitID || kind == kindUserBucket) && c.IDType == "":
		im.differf(key, "without a type of id, the Go SDK reads the user id. Others read nothing, but the legacy Node "+
			"and Python SDKs read the user id when the field is missing or null")
	case kind == kindEnvironment && name != field:
		im.differf(key, "the shared core and the legacy Python SDK do not find the environment field %q written in lower "+
			"case by the user", c.Field)
	case kind == kindUserField && slices.Contains([]string{snakeUserID, snakeAppVersion, snakeUserAgent}, field):
		im.differf(key, "for the field %q, other SDKs can read a custom attribute before the field of the user", c.Field)
	case kind == kindUserField && (field == lowerIPAddress || field == snakeIPAddress):
		im.differf(key, "the shared core does not know that the field %q is the IP address", c.Field)
	}
	im.coreOperator(key, kind, op, c)
	// What only depends on the users is said once for the document.
	switch {
	case strings.HasPrefix(op, "version_"):
		im.differf("", "a version given as a number, or with a part that is not a number, never matches in the Go SDK, and "+
			"can match in the shared core")
	case op == opStrMatches:
		im.differf("", "an attribute given as a number never matches a regular expression in the Go SDK, and can match in "+
			"the shared core")
	case kind == kindUserField && (op == opBefore || op == opAfter || op == opOn):
		im.differf("", "the Go SDK ignores the milliseconds of the attributes that are dates, the shared core does not, and "+
			"they do not separate seconds from milliseconds at the same point")
	}
}

func (im *importer) coreOperator(key, kind, op string, c *nativeCondition) {
	switch op {
	case opGT, opGTE, opLT, opLTE:
		if kind == kindTime {
			im.differf(key, "%q compares the current time in seconds in the Go SDK, and in milliseconds in the others", op)
		}
	case opBefore, opAfter, opOn:
		im.coreTime(key, kind, op, c.TargetValue)
	case opInSegment, opNotInSegment:
		if kind == kindUserField {
			im.differf(key, "for a user without the attribute %q, an id list makes the Go SDK give up on the whole flag; "+
				"others answer that the user is not in the list", c.Field)
		}
	case opStrMatches:
		pattern, isText := c.TargetValue.(string)
		if _, err := regexp.Compile(pattern); !isText || err != nil || pattern == "" {
			im.differf(key, "a regular expression that is empty, or that Go cannot read, does not match the same texts")
			return
		}
		one := &flagfile.Condition{Op: op, Kind: kind, Attribute: string(c.Field), Values: []any{pattern}}
		if err := regexProblem(one, nil); err != nil && err.Error() != "" {
			im.differf(key, "%s", err)
		}
	case opEQ, opNEQ:
		if kind == kindUserBucket || kind == kindTime {
			im.differf(key, "%q: a bucket, or the current time, is never equal to a number in the Go SDK, it can be in the "+
				"shared core", op)
		}
		if s, ok := c.TargetValue.(string); ok {
			if _, err := strconv.ParseFloat(s, 64); err == nil || s == "true" || s == jsonFalse {
				im.differf(key, "%q compared to an attribute that is not a text is only equal for the shared core", s)
			}
		} else if _, isNumber := c.TargetValue.(float64); !isNumber {
			im.differf(key, "%q with a value that is neither a text nor a number", op)
		}
	}
	if list, ok := c.TargetValue.([]any); ok && slices.Contains(listOperators, op) && kind != kindUserBucket {
		if slices.Contains(list, nil) {
			im.differf(key, "a list has a null, which the shared core reads as the text \"null\"")
		}
		if slices.Contains(list, any("")) {
			im.differf(key, "a list has an empty text, which other SDKs also find in a missing attribute")
		}
	}
}

func (im *importer) coreTime(key, kind, op string, target any) {
	n, isNumber := target.(float64)
	if s, ok := target.(string); ok {
		if v, err := strconv.ParseInt(s, 10, 64); err == nil {
			n, isNumber = float64(v), true
		} else if _, err := time.Parse(time.RFC3339, s); err != nil {
			im.differf(key, "the date %q cannot be read by the Go SDK, which uses the year 1", s)
			return
		}
	} else if !isNumber {
		im.differf(key, "a date is missing, the Go SDK uses the year 1")
		return
	}
	if isNumber && math.Abs(n) < firstMillisecond {
		im.differf(key, "the time %.0f is in seconds for the Go SDK, and in milliseconds for the shared core", n)
	}
	switch {
	case op == opOn:
		im.differf(key, `"on" uses the days of the time zone of the host in the Go SDK, and the days of UTC in the `+
			"shared core")
	case op == opBefore && kind != kindTime:
		im.differf(key, `a user without the attribute, or with one that is not a date, is always "before" a date in the Go `+
			"SDK, and never in the others")
	}
}
