package flagfile

import (
	"bytes"
	"strings"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

// located is a YAML node with the first line that is after it.
type located struct {
	node  *yaml.Node
	limit int
}

func (e *editor) yamlRule() (object, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(e.text, &doc); err != nil {
		return object{}, err
	}
	if len(doc.Content) == 0 {
		return object{}, ErrNotFound
	}
	at := located{node: doc.Content[0], limit: documentEnd(e.text, doc.Content[0].Line)}
	path := []string{e.flagKey, "defaultRule"}
	if e.ruleIndex != defaultRuleIndex {
		path[1] = "targeting"
	}
	for _, name := range path {
		var ok bool
		if at, ok = at.field(name); !ok {
			return object{}, errShared
		}
	}
	if e.ruleIndex != defaultRuleIndex {
		var ok bool
		if at, ok = at.item(e.text, e.ruleIndex); !ok {
			return object{}, errShared
		}
	}
	return newYAMLObject(e.text, at.node, at.limit, newline(e.text))
}

// field is not found when the field comes from an alias or a merge.
func (l located) field(name string) (located, bool) {
	if l.node.Kind != yaml.MappingNode {
		return located{}, false
	}
	for i := 0; i+1 < len(l.node.Content); i += 2 {
		if l.node.Content[i].Value != name {
			continue
		}
		out := located{node: l.node.Content[i+1], limit: l.limit}
		if i+2 < len(l.node.Content) {
			out.limit = l.node.Content[i+2].Line
		}
		return out, true
	}
	return located{}, false
}

func (l located) item(text []byte, index int) (located, bool) {
	if l.node.Kind != yaml.SequenceNode || index >= len(l.node.Content) {
		return located{}, false
	}
	out := located{node: l.node.Content[index], limit: l.limit}
	if index+1 < len(l.node.Content) && l.node.Style&yaml.FlowStyle == 0 {
		// The dash of the next item can be on a line above its content.
		lines := bytes.Split(text, []byte("\n"))
		out.limit = l.node.Content[index+1].Line
		for out.limit > out.node.Line+1 && !bytes.HasPrefix(bytes.TrimSpace(lines[out.limit-1]), []byte("-")) {
			out.limit--
		}
	}
	return out, true
}

// newYAMLObject opens a mapping. limit is the first line after it.
func newYAMLObject(text []byte, n *yaml.Node, limit int, nl string) (object, error) {
	if n.Kind != yaml.MappingNode || len(n.Content) == 0 {
		return object{}, errShared
	}
	lines := lineOffsets(text)
	if n.Style&yaml.FlowStyle != 0 {
		return newFlow(text, offset(text, lines, n), nl)
	}
	column := n.Content[0].Column
	o := object{text: text, nl: nl, indent: strings.Repeat(" ", column-1), unit: "  "}
	for i := 0; i+1 < len(n.Content); i += 2 {
		key, value := n.Content[i], n.Content[i+1]
		end := limit
		if i+2 < len(n.Content) {
			end = n.Content[i+2].Line
		}
		end = trimEnd(text, lines, key.Line, end, column)
		o.entries = append(o.entries, entry{name: key.Value, node: value, start: offset(text, lines, key),
			value: offset(text, lines, value), end: lineStart(lines, end, text)})
		if isBlock(value) && value.Column > column {
			o.unit = strings.Repeat(" ", value.Column-column)
		}
	}
	return o, nil
}

// trimEnd gives the blank lines and the comments that are before the next key to this key. limit and the result are
// the first line after the entry.
func trimEnd(text []byte, lines []int, first, limit, column int) int {
	for ; limit > first+1; limit-- {
		line := text[lineStart(lines, limit-1, text):lineStart(lines, limit, text)]
		content := bytes.TrimSpace(line)
		indent := len(line) - len(bytes.TrimLeft(line, " "))
		if len(content) > 0 && (content[0] != '#' || indent >= column) {
			break
		}
	}
	return limit
}

// documentEnd returns the line of the marker that ends the document, or the one after the last line.
func documentEnd(text []byte, first int) int {
	lines := bytes.SplitAfter(text, []byte("\n"))
	for i := first; i < len(lines); i++ {
		if bytes.HasPrefix(lines[i], []byte("---")) || bytes.HasPrefix(lines[i], []byte("...")) {
			return i + 1
		}
	}
	if len(lines[len(lines)-1]) == 0 {
		return len(lines)
	}
	return len(lines) + 1
}

// lineOffsets returns where each line starts.
func lineOffsets(text []byte) []int {
	lines := []int{0}
	for i, c := range text {
		if c == '\n' {
			lines = append(lines, i+1)
		}
	}
	return lines
}

// lineStart returns where a line starts, the first one is 1.
func lineStart(lines []int, line int, text []byte) int {
	if line > len(lines) {
		return len(text)
	}
	return lines[line-1]
}

// offset returns the position of a node. The columns of YAML are in characters, not in bytes.
func offset(text []byte, lines []int, n *yaml.Node) int {
	pos := lineStart(lines, n.Line, text)
	for range n.Column - 1 {
		_, size := utf8.DecodeRune(text[pos:])
		pos += size
	}
	return pos
}
