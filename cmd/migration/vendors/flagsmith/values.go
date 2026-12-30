package flagsmith

import (
	"crypto/md5" // #nosec G501 -- the bucketing of Flagsmith, not a protection
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"math/bits"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

// percentage gives the place of a user between 0 (included) and 100 (excluded).
func percentage(ids ...string) float64 {
	text := strings.Join(ids, ",")
	for repeated := text; ; repeated += "," + text {
		sum := md5.Sum([]byte(repeated)) // #nosec G401 -- see the import
		var hi, lo uint64
		for i := range 8 {
			hi, lo = hi<<8|uint64(sum[i]), lo<<8|uint64(sum[i+8])
		}
		if n := bits.Rem64(hi, lo, 9999); n < 9998 {
			return float64(n) / 9998 * 100
		}
		// Exactly 100: Flagsmith hashes again, with every id repeated once more.
	}
}

// uuid gives a stable identifier to what Flagsmith identifies and the flag file does not.
func uuid(parts ...string) string {
	sum := md5.Sum([]byte(strings.Join(parts, "\x00"))) // #nosec G401 -- see the import
	sum[6], sum[8] = sum[6]&0x0f|0x40, sum[8]&0x3f|0x80
	h := hex.EncodeToString(sum[:])
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

// plain writes a number without exponent, like the Go SDK.
func plain(f float64) string { return strconv.FormatFloat(f, 'f', -1, 64) }

type valueKind int

const (
	kindNone valueKind = iota
	kindBool
	kindInt
	kindFloat
	kindText
)

// value is a trait as the Python core of Flagsmith types it. The type of the trait decides how the text of a
// condition is read.
type value struct {
	kind valueKind
	b    bool
	i    *big.Int
	f    float64
	s    string
}

//nolint:gochecknoglobals
var (
	intText   = regexp.MustCompile(`^-?[0-9]+$`)
	floatText = regexp.MustCompile(`^-?[0-9]+\.[0-9]+$`)
	pyInt     = regexp.MustCompile(`^[+-]?[0-9]+(_[0-9]+)*$`)
	pyFloat   = regexp.MustCompile(`^[+-]?([0-9]+(_[0-9]+)*(\.([0-9]+(_[0-9]+)*)?)?|\.[0-9]+(_[0-9]+)*)` +
		`([eE][+-]?[0-9]+(_[0-9]+)*)?$`)
	pySpecial = regexp.MustCompile(`^(?i)[+-]?(inf|infinity|nan)$`)
)

// maxDigits is the longest integer Python accepts to read.
const maxDigits = 4300

// serverValue types a trait. A text that looks like a number becomes one.
func serverValue(v any) value {
	switch t := v.(type) {
	case nil:
		return value{}
	case bool:
		return value{kind: kindBool, b: t}
	case float64:
		return number(jsonNumber(t))
	case int:
		return number(strconv.Itoa(t))
	case json.Number:
		return number(t.String())
	case string:
		switch {
		case intText.MatchString(t) && len(t) <= maxDigits:
			i, _ := new(big.Int).SetString(t, 10)
			return value{kind: kindInt, i: i}
		case floatText.MatchString(t):
			f, _ := strconv.ParseFloat(t, 64)
			return value{kind: kindFloat, f: f}
		}
		return value{kind: kindText, s: t}
	}
	return value{kind: kindText, s: pythonText(v)}
}

func jsonNumber(f float64) string {
	data, err := json.Marshal(f)
	if err != nil {
		return plain(f)
	}
	return string(data)
}

// number reads a JSON number: Python makes a float of the ones having a decimal point or an exponent.
func number(s string) value {
	if !strings.ContainsAny(s, ".eE") {
		if i, ok := new(big.Int).SetString(s, 10); ok {
			return value{kind: kindInt, i: i}
		}
	}
	f, _ := strconv.ParseFloat(s, 64)
	return value{kind: kindFloat, f: f}
}

func (v value) String() string {
	switch v.kind {
	case kindBool:
		if v.b {
			return "True"
		}
		return "False"
	case kindInt:
		return v.i.String()
	case kindFloat:
		return pythonFloat(v.f)
	case kindText:
		return v.s
	}
	return "None"
}

func pythonFloat(f float64) string {
	switch {
	case math.IsNaN(f):
		return "nan"
	case math.IsInf(f, 0):
		return strings.ToLower(strings.TrimPrefix(strconv.FormatFloat(f, 'f', -1, 64), "+"))
	}
	if abs := math.Abs(f); abs != 0 && (abs < 1e-4 || abs >= 1e16) {
		return strconv.FormatFloat(f, 'e', -1, 64)
	}
	s := plain(f)
	if !strings.Contains(s, ".") {
		s += ".0"
	}
	return s
}

// pythonText writes a value like str() of Python. The order of the keys of an object is not known here.
func pythonText(v any) string {
	switch t := v.(type) {
	case []any:
		parts := make([]string, len(t))
		for i, x := range t {
			parts[i] = pythonRepr(x)
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case map[string]any:
		parts := make([]string, 0, len(t))
		for k, x := range t {
			parts = append(parts, pythonRepr(k)+": "+pythonRepr(x))
		}
		slices.Sort(parts)
		return "{" + strings.Join(parts, ", ") + "}"
	case string:
		return t
	case nil, bool, float64, int, json.Number:
		return serverValue(v).String()
	}
	return fmt.Sprint(v)
}

func pythonRepr(v any) string {
	s, ok := v.(string)
	if !ok {
		return pythonText(v)
	}
	if strings.Contains(s, "'") && !strings.Contains(s, `"`) {
		return `"` + s + `"`
	}
	return "'" + strings.NewReplacer(`\`, `\\`, "'", `\'`, "\n", `\n`, "\r", `\r`, "\t", `\t`).Replace(s) + "'"
}

func isPythonSpace(r rune) bool { return unicode.IsSpace(r) || r >= 0x1c && r <= 0x1f }

// trimNumber removes the spaces around a number and writes it with ASCII digits: Python reads the ones of any script.
func trimNumber(s string) string {
	return strings.Map(func(r rune) rune {
		if r > unicode.MaxASCII {
			// Unicode puts the ten digits of a script together, zero first.
			for _, t := range unicode.Nd.R16 {
				if rune(t.Lo) <= r && r <= rune(t.Hi) {
					return '0' + (r-rune(t.Lo))%10
				}
			}
			for _, t := range unicode.Nd.R32 {
				if rune(t.Lo) <= r && r <= rune(t.Hi) { //nolint:gosec // a code point
					return '0' + (r-rune(t.Lo))%10 //nolint:gosec // a code point
				}
			}
		}
		return r
	}, strings.TrimFunc(s, isPythonSpace))
}

func readInt(s string) (*big.Int, bool) {
	s = trimNumber(s)
	if !pyInt.MatchString(s) || len(s) > maxDigits {
		return nil, false
	}
	return new(big.Int).SetString(strings.ReplaceAll(s, "_", ""), 10)
}

func readFloat(s string) (float64, bool) {
	s = trimNumber(s)
	if !pyFloat.MatchString(s) && !pySpecial.MatchString(s) {
		return 0, false
	}
	f, _ := strconv.ParseFloat(strings.ReplaceAll(s, "_", ""), 64) // out of range gives an infinity, like Python
	return f, true
}

type version struct {
	numbers    [3]*big.Int
	prerelease []string
}

const identifiers = `(?:0|[1-9][0-9]*|[0-9]*[a-zA-Z-][0-9a-zA-Z-]*)`

var semanticVersion = regexp.MustCompile( //nolint:gochecknoglobals
	`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)` +
		`(?:-(` + identifiers + `(?:\.` + identifiers + `)*))?(?:\+[0-9a-zA-Z-]+(?:\.[0-9a-zA-Z-]+)*)?$`)

// readVersion reads a semantic version. The Python core refuses the ones longer than 255 characters, the Go SDK
// the ones having a number that does not fit in 64 bits.
func readVersion(s string, goSDK bool) (*version, bool) {
	m := semanticVersion.FindStringSubmatch(s)
	if m == nil || !goSDK && len(s) > 255 {
		return nil, false
	}
	v := &version{}
	for i := range v.numbers {
		v.numbers[i], _ = new(big.Int).SetString(m[i+1], 10)
		if goSDK && !v.numbers[i].IsUint64() {
			return nil, false
		}
	}
	if m[4] == "" {
		return v, true
	}
	v.prerelease = strings.Split(m[4], ".")
	for _, p := range v.prerelease {
		if goSDK && isNumeric(p) {
			if n, ok := new(big.Int).SetString(p, 10); !ok || !n.IsUint64() {
				return nil, false
			}
		}
	}
	return v, true
}

func isNumeric(s string) bool { return strings.Trim(s, "0123456789") == "" }

func (v *version) compare(o *version) int {
	for i := range v.numbers {
		if c := v.numbers[i].Cmp(o.numbers[i]); c != 0 {
			return c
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
	for i := range min(len(v.prerelease), len(o.prerelease)) {
		if c := comparePart(v.prerelease[i], o.prerelease[i]); c != 0 {
			return c
		}
	}
	return len(v.prerelease) - len(o.prerelease)
}

func comparePart(a, b string) int {
	na, nb := isNumeric(a), isNumeric(b)
	switch {
	case na && nb:
		x, _ := new(big.Int).SetString(a, 10)
		y, _ := new(big.Int).SetString(b, 10)
		return x.Cmp(y)
	case na:
		return -1
	case nb:
		return 1
	}
	return strings.Compare(a, b)
}
