package statsig

import (
	"errors"
	"fmt"
	"regexp"
	"regexp/syntax"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
)

// The languages of the SDKs do not read the same regular expressions: \w has the letters with accents in Python and not
// in Go, "p{,3}" is a repetition in Python and a text in Go. A pattern that a person writes is sent to the SDKs with
// only what they all read alike, and the meaning that it has in Go. What Statsig wrote is sent as it is, see extraSeal.

// rewriteError tells that a condition must be written in another way in the document. It is not a mistake.
type rewriteError struct {
	pattern string
	// present adds a condition that is only true for the users who have the attribute: the older Node SDK reads a
	// missing one as the text "undefined", or "null".
	present bool
	// why is empty when no usual text makes a difference.
	why string
}

func (e *rewriteError) Error() string { return e.why }

var errSyntax = errors.New("not all SDKs have it in their regular expressions")

// regexProblem gives a rewriteError when a pattern is valid, but not written like in all the languages.
func regexProblem(c *flagfile.Condition, all []*flagfile.Condition) error {
	text, _ := first(c.Values).(string)
	re, err := regexp.Compile(text)
	if text == "" || err != nil {
		return fmt.Errorf("%q needs a regular expression that is valid in Go", c.Op)
	}
	dots, pattern := portable(text, ".")
	if pattern == nil {
		_, pattern = portable(text, `[^\x0a]`)
	}
	if pattern != nil {
		return fmt.Errorf("the regular expression %q: %w", text, pattern)
	}
	written, _ := portable(text, `[^\x0a]`)
	guarded := slices.ContainsFunc(all, func(x *flagfile.Condition) bool { return isPresent(x) && sameSource(x, c) })
	if re.MatchString("") && !guarded {
		if !canBeMissing(c) {
			return fmt.Errorf("the regular expression %q matches an empty text, and the SDKs do not agree when there is no "+
				"value: write one that needs a character", text)
		}
		return fmt.Errorf(`the regular expression %q matches an empty text, and the SDKs do not agree on the users `+
			`without %q: write one that needs a character, or add {op: %s, attribute: %q, values: [""]} `+
			`to the same "all" to leave them out`,
			text, c.Attribute, opStrContainsAny, c.Attribute)
	}
	out := &rewriteError{pattern: written}
	if !guarded && (re.MatchString("undefined") || re.MatchString(jsonNull)) {
		out.present = true
		out.why = fmt.Sprintf("the regular expression %q also matches a user without %q in the older Node SDK", text,
			c.Attribute)
	} else if dots != text {
		out.why = fmt.Sprintf("not all SDKs read the regular expression %q alike, for letters with accents for example", text)
	}
	if written == text && !out.present {
		return nil
	}
	return out
}

// isPresent finds the conditions that are true for the users who have an attribute, even empty. The older Python SDK
// says that the others have it too, so it only comes with a regular expression, which is false for them.
func isPresent(c *flagfile.Condition) bool {
	return c.Op == opStrContainsAny && len(c.Values) == 1 && c.Values[0] == "" && canBeMissing(c)
}

// canBeMissing is true for the attributes that an application adds. The Go SDK gives an empty text for the fields that
// all the users have, like the email, and for the other kinds of conditions.
func canBeMissing(c *flagfile.Condition) bool {
	return (c.Kind == "" || c.Kind == kindUserField) && otherNames[strings.ToLower(c.Attribute)] == ""
}

func sameSource(a, b *flagfile.Condition) bool {
	kind := func(c *flagfile.Condition) string {
		if c.Kind == "" {
			return kindUserField
		}
		return c.Kind
	}
	return kind(a) == kind(b) && a.Attribute == b.Attribute
}

// present is the condition of isPresent, on the same attribute as c.
func present(c *flagfile.Condition) *flagfile.Condition {
	return &flagfile.Condition{Op: opStrContainsAny, Kind: c.Kind, Attribute: c.Attribute, Values: []any{""}}
}

// portable writes a pattern with the syntax that all the SDKs share. dot is how to write a character that is not the
// end of a line.
func portable(pattern, dot string) (string, error) {
	re, err := syntax.Parse(pattern, syntax.Perl)
	if err != nil {
		return "", err
	}
	w := &regexWriter{dot: dot}
	if err := w.write(re); err != nil {
		return "", err
	}
	return w.out, nil
}

type regexWriter struct {
	out string
	dot string
}

func (w *regexWriter) add(text string) { w.out += text }

func (w *regexWriter) write(re *syntax.Regexp) error {
	switch re.Op {
	case syntax.OpEmptyMatch:
		w.add("(?:)")
	case syntax.OpLiteral:
		return w.literal(re)
	case syntax.OpCharClass:
		return w.class(re.Rune)
	case syntax.OpAnyCharNotNL:
		w.add(w.dot)
	case syntax.OpAnyChar:
		w.add(`[\s\S]`)
	case syntax.OpBeginText:
		w.add("^")
	case syntax.OpEndText:
		w.add("$")
	case syntax.OpCapture:
		w.add("(")
		if err := w.write(re.Sub[0]); err != nil {
			return err
		}
		w.add(")")
	case syntax.OpStar, syntax.OpPlus, syntax.OpQuest, syntax.OpRepeat:
		return w.repeat(re)
	case syntax.OpConcat:
		for _, sub := range re.Sub {
			if err := w.group(sub, sub.Op == syntax.OpAlternate); err != nil {
				return err
			}
		}
	case syntax.OpAlternate:
		for i, sub := range re.Sub {
			if i > 0 {
				w.add("|")
			}
			if err := w.write(sub); err != nil {
				return err
			}
		}
	case syntax.OpWordBoundary, syntax.OpNoWordBoundary:
		return fmt.Errorf(`\b and \B depend on the language for the letters with accents, write (^|[^0-9A-Za-z_]) before `+
			`the word and ([^0-9A-Za-z_]|$) after it: %w`, errSyntax)
	case syntax.OpBeginLine, syntax.OpEndLine:
		return fmt.Errorf(`(?m) is not possible: %w`, errSyntax)
	default:
		return errSyntax
	}
	return nil
}

// literal writes a text, and the list of the forms of each letter when small and capital letters are the same.
func (w *regexWriter) literal(re *syntax.Regexp) error {
	for _, r := range re.Rune {
		if re.Flags&syntax.FoldCase == 0 || unicode.SimpleFold(r) == r {
			w.add(escaped(r, `\.+*?()|[]{}^$`))
			continue
		}
		ranges := []rune{r, r}
		for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
			ranges = append(ranges, f, f)
		}
		if err := w.class(ranges); err != nil {
			return err
		}
	}
	return nil
}

func (w *regexWriter) group(re *syntax.Regexp, needed bool) error {
	if !needed {
		return w.write(re)
	}
	w.add("(?:")
	if err := w.write(re); err != nil {
		return err
	}
	w.add(")")
	return nil
}

func (w *regexWriter) repeat(re *syntax.Regexp) error {
	sub := re.Sub[0]
	alone := sub.Op == syntax.OpCharClass || sub.Op == syntax.OpAnyChar || sub.Op == syntax.OpAnyCharNotNL ||
		sub.Op == syntax.OpCapture || sub.Op == syntax.OpLiteral && len(sub.Rune) == 1 && sub.Rune[0] < firstPair
	if err := w.group(sub, !alone); err != nil {
		return err
	}
	switch {
	case re.Op == syntax.OpStar:
		w.add("*")
	case re.Op == syntax.OpPlus:
		w.add("+")
	case re.Op == syntax.OpQuest:
		w.add("?")
	case re.Max == re.Min:
		w.add(fmt.Sprintf("{%d}", re.Min))
	case re.Max < 0:
		w.add(fmt.Sprintf("{%d,}", re.Min))
	default:
		w.add(fmt.Sprintf("{%d,%d}", re.Min, re.Max))
	}
	if re.Flags&syntax.NonGreedy != 0 {
		w.add("?")
	}
	return nil
}

// JavaScript reads the characters from firstPair, like emojis, as two characters.
const (
	firstPair = 0x10000
	maxRanges = 200
	maxPairs  = 20
)

// class writes a list of ranges. Go forgets if the class started with ^: it did when it goes up to the last character.
func (w *regexWriter) class(ranges []rune) error {
	start := "["
	if n := len(ranges); n > 0 && ranges[n-1] == unicode.MaxRune {
		start = "[^"
		var others []rune
		next := rune(0)
		for i := 0; i < n; i += 2 {
			if ranges[i] > next {
				others = append(others, next, ranges[i]-1)
			}
			next = ranges[i+1] + 1
		}
		if ranges = others; len(ranges) == 0 {
			w.add(`[\s\S]`)
			return nil
		}
	}
	var pairs []string
	var body strings.Builder
	for i := 0; i < len(ranges); i += 2 {
		from, to := ranges[i], ranges[i+1]
		if to >= firstPair {
			if from < firstPair || start == "[^" || len(pairs)+int(to-from) >= maxPairs {
				return fmt.Errorf("a list has too many characters, or an emoji: %w", errSyntax)
			}
			for r := from; r <= to; r++ {
				pairs = append(pairs, string(r))
			}
			continue
		}
		body.WriteString(escaped(from, classSpecial))
		if to > from+1 {
			body.WriteString("-")
		}
		if to > from {
			body.WriteString(escaped(to, classSpecial))
		}
	}
	switch {
	case len(ranges) == 0 || len(ranges) > 2*maxRanges:
		return fmt.Errorf("a list has no character, or too many: %w", errSyntax)
	case len(pairs) == 0:
		w.add(start + body.String() + "]")
	case body.Len() == 0:
		w.add("(?:" + strings.Join(pairs, "|") + ")")
	default:
		w.add("(?:" + strings.Join(pairs, "|") + "|" + start + body.String() + "])")
	}
	return nil
}

const classSpecial = `\[]^-&~`

func escaped(r rune, special string) string {
	switch {
	case r < ' ' || r == 0x7f:
		return fmt.Sprintf(`\x%02x`, r)
	case r < utf8.RuneSelf && strings.ContainsRune(special, r):
		return `\` + string(r)
	}
	return string(r)
}
