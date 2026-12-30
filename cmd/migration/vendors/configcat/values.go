package configcat

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math"
	"slices"
	"strconv"
	"strings"
)

// Attributes that ConfigCat gives to every user. The empty text means that the attribute is not known.
const (
	attributeIdentifier = "Identifier"
	attributeEmail      = "Email"
	attributeCountry    = "Country"
)

// user is the User Object of ConfigCat. The context is {"Identifier": …, "Email": …, "Country": …, custom attributes},
// as decoded from JSON.
type user struct {
	attributes map[string]any
	// standard is false when one of the three attributes above is not a text. SDKs that accept it keep the empty text.
	standard bool
}

// newUser returns nil when there is no User Object at all.
func newUser(attributes map[string]any) *user {
	if attributes == nil {
		return nil
	}
	u := &user{attributes: attributes, standard: true}
	for _, name := range []string{attributeIdentifier, attributeEmail, attributeCountry} {
		if v := attributes[name]; v != nil {
			if _, ok := v.(string); !ok {
				u.standard = false
			}
		}
	}
	return u
}

// text gives the attribute as a text; false when it is missing, or of a type that ConfigCat ignores.
func (u *user) text(name string) (string, bool) {
	switch v := u.attributes[name].(type) {
	case string:
		if v == "" && u.standard && (name == attributeIdentifier || name == attributeEmail || name == attributeCountry) {
			return "", false
		}
		return v, true
	case float64:
		switch {
		case math.IsNaN(v):
			return "NaN", true
		case math.IsInf(v, 1):
			return "Infinity", true
		case math.IsInf(v, -1):
			return "-Infinity", true
		}
		return strconv.FormatFloat(v, 'g', 16, 64), true
	case []any, []string:
		list, ok := asList(v)
		if !ok {
			return "", false
		}
		var b bytes.Buffer
		enc := json.NewEncoder(&b)
		enc.SetEscapeHTML(false)
		if enc.Encode(list) != nil {
			return "", false
		}
		return strings.TrimRight(b.String(), "\n"), true
	}
	return "", false
}

func (u *user) number(name string) (float64, bool) {
	switch v := u.attributes[name].(type) {
	case float64:
		return v, true
	case string:
		f, err := strconv.ParseFloat(strings.ReplaceAll(strings.TrimSpace(v), ",", "."), 64)
		return f, err == nil
	}
	return 0, false
}

func (u *user) list(name string) ([]string, bool) {
	v := u.attributes[name]
	if s, ok := v.(string); ok {
		var list []string
		err := json.Unmarshal([]byte(s), &list)
		return list, err == nil
	}
	return asList(v)
}

func asList(v any) ([]string, bool) {
	switch t := v.(type) {
	case []string:
		return t, true
	case []any:
		list := make([]string, len(t))
		for i := range t {
			s, ok := t[i].(string)
			if !ok {
				return nil, false
			}
			list[i] = s
		}
		return list, true
	}
	return nil, false
}

func (u *user) version(name string) (version, bool) {
	s, ok := u.attributes[name].(string)
	if !ok {
		return version{}, false
	}
	return parseVersion(s)
}

// version is a semantic version. The build metadata is checked but never compared.
type version struct {
	core [3]uint64
	pre  []string
}

func parseVersion(s string) (version, bool) {
	var v version
	s, build, hasBuild := strings.Cut(strings.TrimSpace(s), "+")
	if hasBuild {
		for id := range strings.SplitSeq(build, ".") {
			if !isIdentifier(id) {
				return v, false
			}
		}
	}
	s, pre, hasPre := strings.Cut(s, "-")
	parts := strings.Split(s, ".")
	if len(parts) != len(v.core) {
		return v, false
	}
	for i, p := range parts {
		n, ok := parseNumber(p)
		if !ok {
			return v, false
		}
		v.core[i] = n
	}
	if hasPre {
		v.pre = strings.Split(pre, ".")
		for _, id := range v.pre {
			if _, ok := parseNumber(id); !isIdentifier(id) || isDigits(id) && !ok {
				return v, false
			}
		}
	}
	return v, true
}

func isIdentifier(s string) bool {
	for i := range len(s) {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && c != '-' {
			return false
		}
	}
	return s != ""
}

func isDigits(s string) bool {
	return s != "" && strings.Trim(s, "0123456789") == ""
}

func parseNumber(s string) (uint64, bool) {
	if !isDigits(s) || len(s) > 1 && s[0] == '0' {
		return 0, false
	}
	n, err := strconv.ParseUint(s, 10, 64)
	return n, err == nil
}

func (v version) compare(o version) int {
	if c := slices.Compare(v.core[:], o.core[:]); c != 0 {
		return c
	}
	if len(v.pre) == 0 || len(o.pre) == 0 {
		// A version without pre-release is after all its pre-releases.
		return cmp.Compare(len(o.pre), len(v.pre))
	}
	return slices.CompareFunc(v.pre, o.pre, func(a, b string) int {
		x, okA := parseNumber(a)
		y, okB := parseNumber(b)
		switch {
		case okA && okB:
			return cmp.Compare(x, y)
		case okA:
			return -1
		case okB:
			return 1
		}
		return strings.Compare(a, b)
	})
}

// hash is how ConfigCat hides the values of the hashed comparators. scope is the flag key, or the segment name.
func hash(value, salt, scope string) [sha256.Size]byte {
	return sha256.Sum256([]byte(value + salt + scope))
}

func hashText(value, salt, scope string) string {
	h := hash(value, salt, scope)
	return hex.EncodeToString(h[:])
}

// hashes decodes a list of hashes. One that is not hexadecimal matches nobody.
func hashes(list []string) map[[sha256.Size]byte]bool {
	out := make(map[[sha256.Size]byte]bool, len(list))
	for _, s := range list {
		decoded, err := hex.DecodeString(s)
		if err != nil {
			continue
		}
		var h [sha256.Size]byte
		copy(h[:], decoded)
		out[h] = true
	}
	return out
}
