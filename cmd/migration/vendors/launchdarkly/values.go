package launchdarkly

import (
	"regexp"
	"strconv"
	"strings"
	"time"
)

// datePattern is stricter than time.RFC3339 on some points (nothing optional) and looser on others: the hour can have
// one digit, and whatever follows "Z" is ignored.
var datePattern = regexp.MustCompile(
	`^(\d{4})-(\d\d)-(\d\d)[tT](\d\d?):(\d\d):(\d\d)(?:\.(\d{1,9}))?(?:[zZ]|([+-])(\d\d):(\d\d)(?:$|[^\x01-\x7f]))`)

func asTime(v any) (time.Time, bool) {
	if ms, ok := asNumber(v); ok {
		return time.Unix(0, int64(ms)*int64(time.Millisecond)).UTC(), true
	}
	s, ok := v.(string)
	if !ok {
		return time.Time{}, false
	}
	m := datePattern.FindStringSubmatch(s)
	if m == nil {
		return time.Time{}, false
	}
	n := func(i int) int {
		v, _ := strconv.Atoi(m[i]) // only digits, or empty
		return v
	}
	month, day, hour, minute, second := n(2), n(3), n(4), n(5), n(6)
	if month < 1 || month > 12 || day < 1 || day > 31 || hour > 23 || minute > 59 || second > 60 || n(10) > 59 {
		return time.Time{}, false
	}
	nanos, _ := strconv.Atoi((m[7] + "000000000")[:9])
	t := time.Date(n(1), time.Month(month), day, hour, minute, second, nanos, time.UTC)
	offset := time.Duration(n(9))*time.Hour + time.Duration(n(10))*time.Minute
	if m[8] == "+" {
		offset = -offset
	}
	return t.Add(offset), true
}

// version is a semantic version; minor and patch are optional.
type version struct {
	numbers    [3]int
	prerelease []string
}

var versionPattern = regexp.MustCompile(`^(0|[1-9]\d*)(?:\.(0|[1-9]\d*)(?:\.(0|[1-9]\d*))?)?` +
	`(?:-((?:0|[1-9]\d*|\d*[a-zA-Z-][0-9a-zA-Z-]*)(?:\.(?:0|[1-9]\d*|\d*[a-zA-Z-][0-9a-zA-Z-]*))*))?` +
	`(?:\+[0-9a-zA-Z-]+(?:\.[0-9a-zA-Z-]+)*)?$`)

func asVersion(v any) (version, bool) {
	s, ok := v.(string)
	if !ok {
		return version{}, false
	}
	m := versionPattern.FindStringSubmatch(s)
	if m == nil {
		return version{}, false
	}
	var out version
	for i := range out.numbers {
		out.numbers[i] = wrappingInt(m[i+1])
	}
	if m[4] != "" {
		out.prerelease = strings.Split(m[4], ".")
	}
	return out, true
}

// wrappingInt overflows silently, like the official evaluator does with absurdly long numbers.
func wrappingInt(s string) int {
	n := 0
	for i := range len(s) {
		n = n*10 + int(s[i]-'0')
	}
	return n
}

func (v version) compare(o version) int {
	for i := range v.numbers {
		if d := compareInts(v.numbers[i], o.numbers[i]); d != 0 {
			return d
		}
	}
	switch {
	case len(v.prerelease) == 0 && len(o.prerelease) == 0:
		return 0
	case len(v.prerelease) == 0:
		return 1
	case len(o.prerelease) == 0:
		return -1
	}
	for i := 0; i < len(v.prerelease) && i < len(o.prerelease); i++ {
		if d := compareIdentifiers(v.prerelease[i], o.prerelease[i]); d != 0 {
			return d
		}
	}
	return compareInts(len(v.prerelease), len(o.prerelease))
}

func compareIdentifiers(a, b string) int {
	numA, numB := digits(a), digits(b)
	switch {
	case numA && numB:
		return compareInts(wrappingInt(a), wrappingInt(b))
	case numA:
		return -1
	case numB:
		return 1
	}
	return compareStrings(a, b)
}

func digits(s string) bool { return strings.Trim(s, "0123456789") == "" }

func compareInts(a, b int) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}
