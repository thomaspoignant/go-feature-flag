package flagsmith

import (
	"regexp"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
)

// path is a property like $.identity.identifier: Flagsmith reads it in the evaluation context, not in the traits.
type path struct{ names []string }

// The evaluators do not accept the same names without quotes.
//
//nolint:gochecknoglobals
var (
	serverName = regexp.MustCompile(`^[A-Za-z_\x{80}-\x{FFFF}][A-Za-z0-9_\x{80}-\x{FFFF}-]*`)
	goName     = regexp.MustCompile(`^[A-Za-z0-9_#%;?^{}~\x{80}-\x{10FFFF}]+`)
)

// pathSpaces can be written before a step, and inside brackets.
const pathSpaces = " \t\n\r"

// parsePath returns nil when the property is the name of a trait. Wildcards, filters and indexes are not supported.
func parsePath(property string, goSDK bool) *path {
	rest, ok := strings.CutPrefix(property, "$")
	if !ok || !strings.HasPrefix(rest, ".") {
		return nil
	}
	p := &path{}
	for rest != "" {
		rest = strings.TrimLeft(rest, pathSpaces)
		var name string
		switch {
		case strings.HasPrefix(rest, "."):
			pattern := serverName
			if goSDK {
				pattern = goName
			}
			if name = pattern.FindString(rest[1:]); name == "" {
				return nil
			}
			rest = rest[1+len(name):]
		case strings.HasPrefix(rest, "["):
			rest = strings.TrimLeft(rest[1:], pathSpaces)
			if name, rest, ok = quotedName(rest, goSDK); !ok {
				return nil
			}
			if rest, ok = strings.CutPrefix(strings.TrimLeft(rest, pathSpaces), "]"); !ok {
				return nil
			}
		default:
			return nil
		}
		p.names = append(p.names, name)
	}
	if len(p.names) < 2 {
		return nil
	}
	return p
}

// quotedName reads a name between quotes, and gives what follows.
func quotedName(s string, goSDK bool) (name, rest string, ok bool) {
	if s == "" || s[0] != '\'' && s[0] != '"' {
		return "", "", false
	}
	quote, out := s[0], []byte{}
	for i := 1; i < len(s); i++ {
		switch c := s[i]; {
		case c == quote:
			return string(out), s[i+1:], true
		case c < ' ':
			return "", "", false
		case c != '\\':
			out = append(out, c)
		default:
			read, n := escaped(s[i+1:], quote, goSDK)
			if n == 0 {
				return "", "", false
			}
			out = append(out, read...)
			i += n
		}
	}
	return "", "", false
}

// escaped reads what follows a backslash, and tells how many bytes it takes: 0 when it is not valid.
func escaped(s string, quote byte, goSDK bool) (string, int) {
	if s == "" {
		return "", 0
	}
	switch c := s[0]; c {
	case 'b', 'f', 'n', 'r', 't':
		return string("\b\f\n\r\t"[strings.IndexByte("bfnrt", c)]), 1
	case '/', '\\':
		return string(c), 1
	case '\'', '"':
		if c == quote || goSDK {
			return string(c), 1
		}
	case 'x':
		if n, ok := hexadecimal(s[1:], 2); ok && goSDK {
			return string([]byte{byte(n)}), 3 // #nosec G115 -- two digits fit in a byte
		}
	case 'u', 'U':
		if c == 'U' && !goSDK {
			return "", 0
		}
		r, ok := hexadecimal(s[1:], 4)
		if !ok || !goSDK && r < ' ' {
			return "", 0
		}
		if !utf16.IsSurrogate(r) {
			return string(r), 5
		}
		if len(s) < 11 || s[5] != '\\' || s[6] != 'u' && (s[6] != 'U' || !goSDK) {
			return "", 0
		}
		low, ok := hexadecimal(s[7:], 4)
		if r = utf16.DecodeRune(r, low); !ok || r == utf8.RuneError {
			return "", 0
		}
		return string(r), 11
	}
	return "", 0
}

func hexadecimal(s string, size int) (rune, bool) {
	if len(s) < size || !isHex(s[:size]) {
		return 0, false
	}
	n, err := strconv.ParseUint(s[:size], 16, 32)
	return rune(n), err == nil // #nosec G115 -- four digits at most
}

// leaves calls visit for each condition having an operator.
func leaves(c *flagfile.Condition, visit func(*flagfile.Condition)) {
	if c == nil {
		return
	}
	if c.Op != "" {
		visit(c)
		return
	}
	leaves(c.Not, visit)
	for _, list := range [][]flagfile.Condition{c.All, c.Any} {
		for i := range list {
			leaves(&list[i], visit)
		}
	}
}

func segmentLeaves(s *flagfile.Segment, visit func(*flagfile.Condition)) {
	for i := range s.Rules {
		leaves(s.Rules[i].If, visit)
	}
}

// flagsRead lists the features whose answer is read by the conditions of a segment.
func flagsRead(s *flagfile.Segment) []string {
	var out []string
	segmentLeaves(s, func(c *flagfile.Condition) {
		if p := parsePath(c.Attribute, false); p != nil && p.names[0] == rootFlags {
			out = append(out, p.names[1])
		}
	})
	return out
}

// worksWithoutIdentity tells if the segment is evaluated when an application asks for the flags of the environment,
// without a user: only when all its conditions read the environment or other flags.
func worksWithoutIdentity(s *flagfile.Segment) bool {
	ok := true
	segmentLeaves(s, func(c *flagfile.Condition) {
		for _, prefix := range []string{"$.environment.", "$.environment[", "$.flags.", "$.flags["} {
			if strings.HasPrefix(c.Attribute, prefix) {
				return
			}
		}
		ok = false
	})
	return ok
}
