package flagfile

import (
	"bytes"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// entry is a field of an object, with its position in the text.
type entry struct {
	name string
	// start is where the key starts. end is after the value: after the line break in a block, before the comma in
	// a flow.
	start, end int
	// value is where the value starts. In a block it is only used for the values that are on one line.
	value int
	// node is only set in a block.
	node *yaml.Node
}

// object is a mapping of the file, in one of two styles: block is the usual YAML, flow is JSON or the YAML in braces.
type object struct {
	text    []byte
	flow    bool
	entries []entry
	nl      string
	// indent starts the lines of the entries, unit is added for each level below.
	indent, unit string

	// The next fields describe a flow.
	multiline bool // one entry per line
	quoted    bool // the keys have double quotes
	compact   bool // no space after the punctuation
}

func (o *object) index(name string) int {
	for i := len(o.entries) - 1; i >= 0; i-- { // JSON uses the last duplicate
		if o.entries[i].name == name {
			return i
		}
	}
	return -1
}

func (o *object) find(name string) *entry {
	if i := o.index(name); i >= 0 {
		return &o.entries[i]
	}
	return nil
}

// replaceString changes a string, and keeps its quotes and the comment that follows.
func (o *object) replaceString(e *entry, value string) splice {
	if o.flow {
		if current, err := decodeString(o.text[e.value:e.end]); err == nil && current == value {
			return splice{}
		}
		return splice{e.value, e.end, o.quoteLike(o.text[e.value], value)}
	}
	n := e.node
	if n.Kind == yaml.ScalarNode && n.Value == value {
		return splice{}
	}
	end := e.value
	switch {
	case n.Kind != yaml.ScalarNode || n.Anchor != "" || n.Value == "":
		return o.replace(e, value)
	case n.Style == 0 && bytes.HasPrefix(o.text[e.value:], []byte(n.Value)):
		end += len(n.Value)
	case n.Style == yaml.SingleQuotedStyle || n.Style == yaml.DoubleQuotedStyle:
		end = skipQuoted(o.text, e.value)
	default:
		return o.replace(e, value)
	}
	return splice{e.value, end, o.quoteLike(o.text[e.value], value)}
}

func (o *object) quoteLike(quote byte, value string) string {
	switch {
	case quote == '"':
		return jsonString(value)
	case quote == '\'':
		return "'" + strings.ReplaceAll(value, "'", "''") + "'"
	default:
		return o.scalar(value)
	}
}

// replace changes a whole value.
func (o *object) replace(e *entry, value any) splice {
	if o.flow {
		return splice{e.value, e.end, o.renderFlow(value, o.indent)}
	}
	fields, isObject := value.(pairs)
	if isObject && isBlock(e.node) {
		// Keep the line of the key, which can have a comment.
		first := bytes.LastIndexByte(o.text[:e.value], '\n') + 1
		if first > e.start {
			return splice{first, e.end, o.renderBlock(fields, lineIndent(o.text, e.value))}
		}
	}
	text := o.renderBlock(pairs{{e.name, value}}, o.indent)
	return splice{e.start, e.end, strings.TrimPrefix(text, o.indent)}
}

func (o *object) insertAfter(e *entry, p pair) splice {
	if !o.flow {
		text := o.renderBlock(pairs{p}, o.indent)
		if e.end > 0 && o.text[e.end-1] != '\n' { // end of the file
			text = o.nl + text
		}
		return splice{e.end, e.end, text}
	}
	return splice{e.end, e.end, "," + o.separator(o.indent) + o.renderPair(p, o.indent)}
}

func (o *object) remove(e *entry) splice {
	i := o.index(e.name)
	isLast := i == len(o.entries)-1
	switch {
	case o.flow && !isLast:
		return splice{e.start, o.entries[i+1].start, ""}
	case o.flow && i > 0:
		return splice{o.entries[i-1].end, e.end, ""}
	case o.flow:
		return splice{e.start, e.end, ""}
	}
	start := bytes.LastIndexByte(o.text[:e.start], '\n') + 1
	if len(bytes.TrimLeft(o.text[start:e.start], " ")) == 0 {
		return splice{start, e.end, ""}
	}
	// The first field of a list item is on the line of the dash, what follows takes its place.
	end := e.end
	for end < len(o.text) && bytes.IndexByte([]byte(" \r\n"), o.text[end]) >= 0 {
		end++
	}
	return splice{e.start, end, ""}
}

// nested is true when the unit comes from the object itself.
func (o *object) nested() bool {
	return slices.ContainsFunc(o.entries, func(e entry) bool { return isBlock(e.node) })
}

func isBlock(n *yaml.Node) bool {
	return n.Kind == yaml.MappingNode && n.Style&yaml.FlowStyle == 0 && len(n.Content) > 0
}

// child opens the object that is the value of an entry.
func (o *object) child(e *entry) (object, error) {
	if o.flow {
		return newFlow(o.text, e.value, o.nl)
	}
	limit := bytes.Count(o.text[:e.end], []byte("\n")) + 1
	if !bytes.HasSuffix(o.text[:e.end], []byte("\n")) {
		limit++ // the end of the file
	}
	out, err := newYAMLObject(o.text, e.node, limit, o.nl)
	if err == nil && !out.flow && !out.nested() {
		out.unit = o.unit
	}
	return out, err
}
