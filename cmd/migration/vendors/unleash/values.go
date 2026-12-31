package unleash

import (
	"math"
	"math/big"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/Masterminds/semver/v3"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/engine"
)

// The SDKs do not accept the same numbers, dates and versions. For the Go SDK a constraint on a value that it cannot
// read is false, even inverted; for the others it is only false before the inversion. Each value is read here in the
// three ways, and the answer is the one of at least two of the SDKs. This is the Go SDK, except when it is alone.

// matcher compares the value of a user. ok is false when the SDK cannot read it.
type matcher func(e *engine.Eval, u user) (match, ok bool)

// readers makes a matcher per SDK, nil when it cannot read the value of the constraint.
type readers struct{ golang, node, yggdrasil matcher }

// vote returns nil when the Go SDK cannot read the value of the constraint: it is then never met. The result is not
// inverted yet, as for the other constraints.
func (r readers) vote(negate bool) check {
	if r.golang == nil {
		return nil
	}
	return func(e *engine.Eval, u user) bool {
		votes := 0
		if match, ok := r.golang(e, u); ok && match != negate {
			votes++
		}
		if r.node != nil {
			if match, ok := r.node(e, u); (ok && match) != negate {
				votes++
			}
		} else if negate {
			votes++
		}
		// An SDK based on Yggdrasil turns the flag off when it cannot read the value of the constraint.
		if r.yggdrasil != nil {
			if match, ok := r.yggdrasil(e, u); (ok && match) != negate {
				votes++
			}
		}
		return (votes > 1) != negate
	}
}

// onField reads the value of a constraint and the ones of the users in the same way.
func onField[T any](field, value string, read func(string) (T, bool), compare func(got, want T) bool) matcher {
	want, ok := read(value)
	if !ok {
		return nil
	}
	return func(_ *engine.Eval, u user) (bool, bool) {
		v, ok := u[field]
		if !ok {
			return false, false
		}
		got, ok := read(v)
		return ok && compare(got, want), ok
	}
}

func compileNumber(op, field, value string, negate bool) check {
	compare := func(got, want float64) bool {
		switch {
		case got < want:
			return ordered(op, -1)
		case got > want:
			return ordered(op, 1)
		}
		return ordered(op, 0)
	}
	return readers{
		golang: onField(field, value, goNumber, func(got, want *big.Float) bool { return ordered(op, got.Cmp(want)) }),
		node:   onField(field, value, nodeNumber, compare),
		yggdrasil: onField(field, value, rustNumber, func(got, want float64) bool {
			if op == opNumEq {
				return math.Abs(got-want) < 0x1p-52
			}
			return compare(got, want)
		}),
	}.vote(negate)
}

func goNumber(s string) (*big.Float, bool) {
	f, _, err := big.ParseFloat(s, 10, 0, big.ToNearestEven)
	return f, err == nil
}

var (
	decimalNumber = regexp.MustCompile(`^[+-]?(\d+\.?\d*|\.\d+)([eE][+-]?\d+)?$`)
	rustInfinity  = regexp.MustCompile(`^(?i)[+-]?inf(inity)?$`)
	nodeInteger   = regexp.MustCompile(`^0([xX][\da-fA-F]+|[oO][0-7]+|[bB][01]+)$`)
)

func rustNumber(s string) (float64, bool) {
	if !decimalNumber.MatchString(s) && !rustInfinity.MatchString(s) {
		return 0, false
	}
	f, _ := strconv.ParseFloat(s, 64) // it is an infinity when the number is too big
	return f, true
}

func nodeNumber(s string) (float64, bool) {
	s = nodeTrim(s)
	switch {
	case s == "":
		return 0, true
	case nodeInteger.MatchString(s):
		i, _ := new(big.Int).SetString(s, 0)
		f, _ := new(big.Float).SetInt(i).Float64()
		return f, true
	case decimalNumber.MatchString(s), strings.TrimLeft(s, "+-") == "Infinity" && len(s) < 10:
		return rustNumber(s)
	}
	return 0, false
}

// nodeTrim removes what JavaScript calls spaces.
func nodeTrim(s string) string {
	return strings.TrimFunc(s, func(r rune) bool { return r == 0xFEFF || r != 0x85 && unicode.IsSpace(r) })
}

func compileSemver(op, field, value string, negate bool) check {
	compare := func(got, want *semver.Version) bool { return ordered(op, got.Compare(want)) }
	strict := onField(field, value, strictVersion, compare)
	return readers{golang: strict, node: onField(field, value, nodeVersion, compare), yggdrasil: strict}.vote(negate)
}

func strictVersion(s string) (*semver.Version, bool) {
	v, err := semver.StrictNewVersion(s)
	return v, err == nil
}

func nodeVersion(s string) (*semver.Version, bool) {
	if strings.HasPrefix(s, "v") {
		return nil, false
	}
	v, ok := strictVersion(strings.TrimPrefix(nodeTrim(s), "v"))
	return v, ok && max(v.Major(), v.Minor(), v.Patch()) < 1<<53
}

func compileDate(op, field, value string, negate bool) check {
	return readers{
		golang: onDate(op, value, goDate, func(u user) (string, bool, bool) {
			v := u.value(field)
			return v, v == "", true
		}),
		// The Node.js SDK does not look at the name of the field.
		node: onDate(op, value, nodeDate, func(u user) (string, bool, bool) {
			v := u.value(fieldCurrentTime)
			return v, v == "", true
		}),
		yggdrasil: onDate(op, value, rustDate, func(u user) (string, bool, bool) {
			v, ok := u[field]
			return v, !ok && field == fieldCurrentTime, ok
		}),
	}.vote(negate)
}

// onDate is like onField. valueOf returns the value of the user, or that it is the current time, or that there is none.
func onDate(
	op, value string, read func(string) (time.Time, bool), valueOf func(user) (value string, now, ok bool),
) matcher {
	want, ok := read(value)
	if !ok {
		return nil
	}
	return func(e *engine.Eval, u user) (bool, bool) {
		v, now, ok := valueOf(u)
		got := e.Now
		if !now {
			if !ok {
				return false, false
			}
			if got, ok = read(v); !ok {
				return false, false
			}
		}
		return ordered(op, got.Compare(want)), true
	}
}

func goDate(s string) (time.Time, bool) {
	t, err := time.Parse(time.RFC3339, s)
	return t, err == nil
}

var (
	rustDateTime = regexp.MustCompile(`^\s*(\d{1,4}|[+-]\d+)\s*-\s*(\d{1,2})\s*-\s*(\d{1,2})(?:[Tt]\s*|\s+)` +
		`(\d{1,2})\s*:\s*(\d{1,2})\s*:\s*(\d{1,2})(?:\.(\d+))?\s*(?:([zZ]|(?i:utc))|([+\-−])(\d\d)[:\s]*(\d\d))\s*$`)
	nodeDateTime = regexp.MustCompile(`^\s*([+-]\d{6}|\d{4})(?:\s*[-/]\s*(\d{1,2})(?:\s*[-/]\s*(\d{1,2}))?)?` +
		`(?:(?:[Tt]|\s+)(\d{1,2}):\s*(\d{1,2})(?::\s*(\d{1,2})(?:\.(\d+))?)?` +
		`(?:\s*([zZ]|(?i:utc))|\s*([+-])(\d\d):?(\d\d))?)?\s*$`)
	// gluedUTC is not read by Node.js, but it is after a fraction of a second.
	gluedUTC = regexp.MustCompile(`:\d+(?i:utc)`)
	// strictTime is what Node.js wants after a T.
	strictTime = regexp.MustCompile(`^\S+-\d\d-\d\d[Tt]\d\d:\d\d(:\d\d(\.\d+)?)?([zZ]|[+-]\d\d:?\d\d)?$`)
)

func rustDate(s string) (time.Time, bool) {
	p := rustDateTime.FindStringSubmatch(s)
	if p == nil {
		return time.Time{}, false
	}
	t, rolled := dateOf(p, time.UTC)
	return t, !rolled && inRange(p, 23, 60) && atoi(p[10]) < 24 && atoi(p[11]) < 60
}

// nodeDate reads the formats close to the one of the standard. new Date accepts many others: "May 6, 2031", "1".
func nodeDate(s string) (time.Time, bool) {
	p := nodeDateTime.FindStringSubmatch(s)
	hasT := strings.ContainsAny(strings.TrimSuffix(strings.ToLower(s), "utc"), "t")
	if p == nil || gluedUTC.MatchString(s) || hasT && !strictTime.MatchString(s) {
		return time.Time{}, false
	}
	zone, offsets := time.UTC, 24
	if hasT {
		offsets = 23
	}
	_, rolled := dateOf(p, zone)
	if p[4] != "" || strings.Contains(s, "/") || rolled {
		zone = time.Local //nolint:gosmopolitan // as Node.js does
	}
	t, _ := dateOf(p, zone)
	midnight := p[4] == "24" && atoi(p[5])+atoi(p[6])+atoi(p[7]) == 0
	return t.Truncate(time.Millisecond), (inRange(p, 23, 59) || midnight && inRange(p, 24, 59)) &&
		atoi(p[10]) <= offsets && atoi(p[11]) < 60
}

func inRange(p []string, hours, seconds int) bool {
	in := func(s string, from, to int) bool { return s == "" || atoi(s) >= from && atoi(s) <= to }
	return in(p[2], 1, 12) && in(p[3], 1, 31) && in(p[4], 0, hours) && in(p[5], 0, 59) && in(p[6], 0, seconds)
}

// dateOf uses the groups of rustDateTime and nodeDateTime. rolled is true for a day like February 30.
func dateOf(p []string, zone *time.Location) (t time.Time, rolled bool) {
	if p[8] != "" {
		zone = time.UTC
	}
	if p[9] != "" {
		offset := atoi(p[10])*3600 + atoi(p[11])*60
		if p[9] != "+" {
			offset = -offset
		}
		zone = time.FixedZone("", offset)
	}
	nanos := atoi((p[7] + "000000000")[:9])
	month, day := max(atoi(p[2]), 1), max(atoi(p[3]), 1)
	rolled = time.Date(atoi(p[1]), time.Month(month), day, 0, 0, 0, 0, time.UTC).Day() != day
	return time.Date(atoi(p[1]), time.Month(month), day, atoi(p[4]), atoi(p[5]), atoi(p[6]), nanos, zone), rolled
}

func atoi(s string) int {
	i, _ := strconv.Atoi(s)
	return i
}

// lower is the one of JavaScript and Rust: strings.ToLower does not know the two letters that need more than a table.
func lower(s string) string {
	if !strings.ContainsAny(s, "İΣ") {
		return strings.ToLower(s)
	}
	letters := []rune(s)
	var out strings.Builder
	for i, r := range letters {
		switch {
		case r == 'İ':
			out.WriteString("i\u0307")
		case r == 'Σ' && besideLetter(letters[:i], true) && !besideLetter(letters[i+1:], false):
			out.WriteRune('ς')
		default:
			out.WriteRune(unicode.ToLower(r))
		}
	}
	return out.String()
}

// besideLetter tells if the last letter, or the first one, has upper and lower cases.
func besideLetter(letters []rune, last bool) bool {
	for i := range letters {
		r := letters[i]
		if last {
			r = letters[len(letters)-1-i]
		}
		if !unicode.In(r, unicode.Mn, unicode.Me, unicode.Cf, unicode.Lm, unicode.Sk) && !strings.ContainsRune("'.:·’", r) {
			return unicode.IsUpper(r) || unicode.IsLower(r) || unicode.IsTitle(r)
		}
	}
	return false
}
