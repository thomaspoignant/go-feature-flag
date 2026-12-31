package flagsmith

import (
	"errors"
	"regexp"
	"strings"
)

var errRegex = errors.New("not supported")

const (
	digitClass = `\p{Nd}`
	wordClass  = `\p{L}\p{N}_`
	spaceClass = `\t-\r\x1c-\x20\x85\p{Z}`
)

// serverRegex converts a Python regular expression, which must match from the first character of the text. What
// has no equivalent (look-around, back references) is an error.
func serverRegex(p string) (*regexp.Regexp, error) {
	t := regexTranslator{in: []rune(p)}
	if err := t.run(); err != nil {
		return nil, err
	}
	return regexp.Compile(`\A(?:` + t.out.String() + `)`)
}

type regexTranslator struct {
	in        []rune
	i         int
	out       strings.Builder
	multiline bool
}

func (t *regexTranslator) peek(n int) rune {
	if t.i+n < len(t.in) {
		return t.in[t.i+n]
	}
	return 0
}

func (t *regexTranslator) run() error {
	t.multiline = regexp.MustCompile(`\(\?[a-z]*m`).MatchString(string(t.in))
	for t.i < len(t.in) {
		var err error
		switch c := t.in[t.i]; c {
		case '\\':
			err = t.escape(false)
		case '[':
			err = t.class()
		case '(':
			err = t.group()
		case '{':
			t.repeat()
		case '}', ']':
			t.out.WriteString(`\` + string(c))
			t.i++
		case '$':
			if t.multiline {
				t.out.WriteByte('$')
			} else {
				t.out.WriteString(`(?:\n?\z)`) // Python also accepts one line feed at the end
			}
			t.i++
		default:
			t.out.WriteRune(c)
			t.i++
		}
		if err != nil {
			return err
		}
	}
	return nil
}

//nolint:funlen // a flat list of escapes
func (t *regexTranslator) escape(inClass bool) error {
	c := t.peek(1)
	t.i += 2
	if inClass {
		switch c {
		case 'd':
			t.out.WriteString(digitClass)
			return nil
		case 'D':
			t.out.WriteString(`\P{Nd}`)
			return nil
		case 'w':
			t.out.WriteString(wordClass)
			return nil
		case 's':
			t.out.WriteString(spaceClass)
			return nil
		case 'b':
			t.out.WriteString(`\x08`)
			return nil
		case 'W', 'S', 'B', 'A', 'Z':
			return errRegex
		}
	}
	switch c {
	case 0:
		return errRegex
	case 'd':
		t.out.WriteString(digitClass)
	case 'D':
		t.out.WriteString(`\P{Nd}`)
	case 'w':
		t.out.WriteString(`[` + wordClass + `]`)
	case 'W':
		t.out.WriteString(`[^` + wordClass + `]`)
	case 's':
		t.out.WriteString(`[` + spaceClass + `]`)
	case 'S':
		t.out.WriteString(`[^` + spaceClass + `]`)
	case 'Z':
		t.out.WriteString(`\z`)
	case 'A', 'b', 'B', 'n', 't', 'r', 'f', 'v', 'a':
		t.out.WriteString(`\` + string(c))
	case 'x':
		return t.code(2)
	case 'u':
		return t.code(4)
	case 'U':
		return t.code(8)
	default:
		if c < 0x80 && (c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9') {
			return errRegex
		}
		t.quote(c)
	}
	return nil
}

func (t *regexTranslator) quote(c rune) {
	if c < 0x80 && strings.ContainsRune("!\"#$%&'()*+,-./:;<=>?@[\\]^_`{|}~", c) {
		t.out.WriteByte('\\')
	}
	t.out.WriteRune(c)
}

func (t *regexTranslator) code(digits int) error {
	if t.i+digits > len(t.in) || !isHex(string(t.in[t.i:t.i+digits])) {
		return errRegex
	}
	t.out.WriteString(`\x{` + string(t.in[t.i:t.i+digits]) + `}`)
	t.i += digits
	return nil
}

func (t *regexTranslator) class() error {
	t.out.WriteByte('[')
	t.i++
	if t.peek(0) == '^' {
		t.out.WriteByte('^')
		t.i++
	}
	for first := true; ; first = false {
		if t.i >= len(t.in) {
			return errRegex
		}
		switch c := t.in[t.i]; {
		case c == ']' && !first:
			t.out.WriteByte(']')
			t.i++
			return nil
		case c == '\\':
			if err := t.escape(true); err != nil {
				return err
			}
		case c == '-':
			t.out.WriteByte('-')
			t.i++
		default:
			t.quote(c)
			t.i++
		}
	}
}

func (t *regexTranslator) group() error {
	if t.peek(1) != '?' {
		t.out.WriteByte('(')
		t.i++
		return nil
	}
	rest := string(t.in[t.i:])
	if strings.HasPrefix(rest, "(?#") {
		end := strings.IndexByte(rest, ')')
		if end < 0 {
			return errRegex
		}
		t.i += len([]rune(rest[:end+1]))
		return nil
	}
	m := regexp.MustCompile(`^\(\?(?:P<[A-Za-z_][A-Za-z_0-9]*>|[ims]*(?:-[ims]+)?:|[ims]+\))`).FindString(rest)
	if m == "" || strings.HasSuffix(m, ")") && t.i > 0 {
		return errRegex // look-around, back reference, or flags that are not at the start
	}
	t.out.WriteString(m)
	t.i += len(m)
	return nil
}

var repetition = regexp.MustCompile(`^\{([0-9]*)(,?)([0-9]*)\}`) //nolint:gochecknoglobals

func (t *regexTranslator) repeat() {
	m := repetition.FindStringSubmatch(string(t.in[t.i:]))
	if m == nil || m[1] == "" && m[2] == "" {
		t.out.WriteString(`\{`)
		t.i++
		return
	}
	low := m[1]
	if low == "" {
		low = "0"
	}
	t.out.WriteString("{" + low + m[2] + m[3] + "}")
	t.i += len(m[0])
}
