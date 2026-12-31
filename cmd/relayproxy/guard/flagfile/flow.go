package flagfile

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"
)

// The functions of this file read just enough of a text to know where the fields of a flow object are. The syntax has
// been checked before by a real parser. They accept JSON and the YAML written in braces.

var errSyntax = errors.New("could not locate the fields of the rule in the file")

func newFlow(text []byte, pos int, nl string) (object, error) {
	entries, err := scanObject(text, pos)
	if err != nil {
		return object{}, err
	}
	if len(entries) == 0 {
		return object{}, errSyntax
	}
	first := entries[0]
	open := bytes.IndexByte(text[pos:], '{') + pos
	o := object{text: text, flow: true, entries: entries, nl: nl, unit: "  "}
	o.multiline = bytes.IndexByte(text[open:first.start], '\n') >= 0
	o.quoted = text[first.start] == '"'
	o.compact = text[first.value-1] == ':'
	if o.multiline {
		o.indent = lineIndent(text, first.start)
		if unit, ok := strings.CutPrefix(o.indent, lineIndent(text, open)); ok && unit != "" {
			o.unit = unit
		}
	}
	return o, nil
}

// scanObject returns the fields of the object that starts at pos.
func scanObject(text []byte, pos int) ([]entry, error) {
	pos = skipProperties(text, pos)
	if pos >= len(text) || text[pos] != '{' {
		return nil, errShared
	}
	var entries []entry
	for pos = skipSpace(text, pos+1); pos < len(text) && text[pos] != '}'; pos = skipSpace(text, pos) {
		if text[pos] == ',' {
			pos++
			continue
		}
		e, err := scanEntry(text, pos)
		if err != nil {
			return nil, err
		}
		if e.end <= pos {
			return nil, errSyntax // not a field: never loop on it
		}
		entries = append(entries, e)
		pos = e.end
	}
	if pos >= len(text) {
		return nil, errSyntax
	}
	return entries, nil
}

func scanEntry(text []byte, pos int) (entry, error) {
	keyEnd := scanKey(text, pos)
	name, err := decodeString(text[pos:keyEnd])
	if err != nil {
		return entry{}, errSyntax
	}
	e := entry{name: name, start: pos, value: keyEnd, end: keyEnd}
	colon := skipSpace(text, keyEnd)
	if colon >= len(text) || text[colon] != ':' {
		return e, nil // YAML accepts a key without a value
	}
	e.value = skipSpace(text, colon+1)
	e.end = skipValue(text, e.value)
	return e, nil
}

func scanKey(text []byte, pos int) int {
	if text[pos] == '"' || text[pos] == '\'' {
		return skipQuoted(text, pos)
	}
	end := pos
	for ; end < len(text) && strings.IndexByte(",{}[]\n", text[end]) < 0; end++ {
		if text[end] == ':' && (end+1 == len(text) || strings.IndexByte(" \t\r\n,{}[]", text[end+1]) >= 0) {
			break
		}
	}
	return pos + len(bytes.TrimRight(text[pos:end], " \t\r"))
}

// scanItems returns where the items of the list that starts at pos are.
func scanItems(text []byte, pos int) ([]int, error) {
	if pos >= len(text) || text[pos] != '[' {
		return nil, errSyntax
	}
	var items []int
	for pos = skipSpace(text, pos+1); pos < len(text) && text[pos] != ']'; pos = skipSpace(text, pos) {
		if text[pos] == ',' {
			pos++
			continue
		}
		end := skipValue(text, pos)
		if end <= pos {
			return nil, errSyntax // not an item: never loop on it
		}
		items = append(items, pos)
		pos = end
	}
	return items, nil
}

// skipValue returns the end of the value that starts at pos: the next comma or closing bracket of the same level,
// without the spaces and the comments before it.
func skipValue(text []byte, pos int) int {
	depth, end := 0, pos
	tokenStart := true
	for pos < len(text) {
		c := text[pos]
		switch {
		case tokenStart && (c == '"' || c == '\''):
			pos = skipQuoted(text, pos)
			end, tokenStart = pos, false
			continue
		case c == '#' && isSpace(text[pos-1]):
			pos = skipLine(text, pos)
			continue
		case depth == 0 && (c == ',' || c == '}' || c == ']'):
			return end
		case c == '{' || c == '[':
			depth++
		case c == '}' || c == ']':
			depth--
		}
		pos++
		if !isSpace(c) {
			end = pos
			tokenStart = strings.IndexByte("{[,:", c) >= 0
		}
	}
	return end
}

// skipQuoted returns the position after the quoted string that starts at pos.
func skipQuoted(text []byte, pos int) int {
	quote := text[pos]
	for pos++; pos < len(text); pos++ {
		switch {
		case quote == '"' && text[pos] == '\\':
			pos++
		case text[pos] != quote:
		case quote == '\'' && pos+1 < len(text) && text[pos+1] == quote:
			pos++
		default:
			return pos + 1
		}
	}
	return len(text)
}

// skipSpace skips the white space and the YAML comments.
func skipSpace(text []byte, pos int) int {
	for pos < len(text) {
		switch {
		case isSpace(text[pos]):
			pos++
		case text[pos] == '#':
			pos = skipLine(text, pos)
		default:
			return pos
		}
	}
	return pos
}

// skipProperties skips the anchor and the tag of a YAML value.
func skipProperties(text []byte, pos int) int {
	for pos < len(text) && (text[pos] == '&' || text[pos] == '!') {
		for pos < len(text) && !isSpace(text[pos]) {
			pos++
		}
		pos = skipSpace(text, pos)
	}
	return pos
}

func skipLine(text []byte, pos int) int {
	if i := bytes.IndexByte(text[pos:], '\n'); i >= 0 {
		return pos + i
	}
	return len(text)
}

func isSpace(c byte) bool { return c == ' ' || c == '\t' || c == '\r' || c == '\n' }

// decodeString reads a JSON string or a YAML scalar. JSON comes first because YAML reads \ud83d\ude00 differently.
func decodeString(raw []byte) (string, error) {
	var s string
	if json.Unmarshal(raw, &s) == nil && len(raw) > 0 && raw[0] == '"' {
		return s, nil
	}
	err := yaml.Unmarshal(raw, &s)
	return s, err
}

func (e *editor) jsonRule() (object, error) {
	pos := skipSpace(e.text, 0)
	path := []string{e.flagKey, "defaultRule"}
	if e.ruleIndex != defaultRuleIndex {
		path[1] = "targeting"
	}
	for _, name := range path {
		entries, err := scanObject(e.text, pos)
		if err != nil {
			return object{}, err
		}
		found := (&object{entries: entries}).find(name)
		if found == nil {
			return object{}, fmt.Errorf("%w: no field %q", errSyntax, name)
		}
		pos = found.value
	}
	if e.ruleIndex != defaultRuleIndex {
		items, err := scanItems(e.text, pos)
		if err != nil {
			return object{}, err
		}
		if e.ruleIndex >= len(items) {
			return object{}, errSyntax
		}
		pos = items[e.ruleIndex]
	}
	return newFlow(e.text, pos, newline(e.text))
}
