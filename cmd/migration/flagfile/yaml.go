package flagfile

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"gopkg.in/yaml.v3"
)

// toYAML reads the next JSON value, in the same order. The YAML library is not used to encode the texts by itself: it
// loses line breaks at some places, and users would then change group.
func toYAML(dec *json.Decoder) (*yaml.Node, error) {
	token, err := dec.Token()
	if err != nil {
		return nil, err
	}
	switch t := token.(type) {
	case json.Delim:
		n := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		if t == '[' {
			n = &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
		}
		for dec.More() {
			child, err := toYAML(dec) // keys and values, one after the other
			if err != nil {
				return nil, err
			}
			n.Content = append(n.Content, child)
		}
		if _, err := dec.Token(); err != nil {
			return nil, err
		}
		if len(n.Content) == 0 || t == '[' && !slices.ContainsFunc(n.Content, notScalar) {
			n.Style = yaml.FlowStyle
		}
		return n, nil
	case string:
		return textNode(t), nil
	case json.Number:
		tag := "!!int"
		_, err := strconv.ParseInt(t.String(), 10, 64)
		_, errUnsigned := strconv.ParseUint(t.String(), 10, 64)
		if err != nil && errUnsigned != nil { // decimal, or too big for an integer
			tag = "!!float"
		}
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: tag, Value: t.String()}, nil
	case bool:
		value := "false"
		if t {
			value = "true"
		}
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!bool", Value: value}, nil
	}
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!null", Value: "null"}, nil
}

func notScalar(n *yaml.Node) bool { return n.Kind != yaml.ScalarNode }

// otherMeaning matches the texts that some YAML readers take for something else, like 7941503e6867 (infinity),
// 12:30:45 (a number in base 60), 2026-01-01, 1,000, .inf or :symbol. The readers do not agree on the numbers, so every
// text that starts like one is there, and e12 too.
var otherMeaning = regexp.MustCompile(`^(?:[-+.0-9:=~]|` +
	`(?i:y|n|yes|no|on|off|true|false|null|nan|inf|infinity|e[-+]?[0-9_]+|<<)$)`)

func textNode(s string) *yaml.Node {
	n := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: s}
	special := func(r rune) bool { return !unicode.IsPrint(r) }
	if otherMeaning.MatchString(s) || strings.ContainsFunc(s, special) {
		n.Style = yaml.DoubleQuotedStyle
	}
	return n
}

// wholeNumber matches the whole numbers that JSON writes in the same way, with an optional +.
var wholeNumber = regexp.MustCompile(`^[-+]?[1-9][0-9]*$`)

// empty tells if a document has nothing.
func empty(document *yaml.Node) bool {
	return len(document.Content) == 1 && document.Content[0].ShortTag() == "!!null" && document.Content[0].Value == ""
}

// fromYAML reads a YAML text. The library makes a float64 of the whole numbers that do not fit in 64 bits: here they
// stay a json.Number with all their digits, as in a JSON file.
func fromYAML(data []byte) (any, error) {
	var document, next yaml.Node
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	if err := decoder.Decode(&document); errors.Is(err, io.EOF) {
		return nil, nil //nolint:nilnil // an empty file
	} else if err != nil {
		return nil, err
	}
	err := decoder.Decode(&next)
	for err == nil && empty(&next) { // a separator at the end
		err = decoder.Decode(&next)
	}
	switch {
	case err == nil:
		return nil, fmt.Errorf("line %d: a flag file has only one YAML document, remove the separator \"---\" before the "+
			"second one, or what follows it", max(1, next.Line))
	case !errors.Is(err, io.EOF):
		return nil, err
	}
	// The library only gives back texts, so the numbers go through it as a text that the file does not have.
	mark := "number:"
	for bytes.Contains(data, []byte(mark)) {
		mark = "_" + mark
	}
	found := false
	var visit func(n *yaml.Node)
	visit = func(n *yaml.Node) {
		for i, child := range n.Content {
			key := n.Kind == yaml.MappingNode && i%2 == 0
			if !key && child.ShortTag() == "!!float" && wholeNumber.MatchString(child.Value) {
				child.SetString(mark + strings.TrimPrefix(child.Value, "+"))
				found = true
			}
			visit(child)
		}
	}
	visit(&document)
	var tree any
	if err := document.Decode(&tree); err != nil || !found {
		return tree, err
	}
	return unmark(tree, mark), nil
}

// unmark replaces the texts that start with mark by the number that follows.
func unmark(v any, mark string) any {
	switch t := v.(type) {
	case string:
		if digits, ok := strings.CutPrefix(t, mark); ok {
			return json.Number(digits)
		}
	case map[string]any:
		for k := range t {
			t[k] = unmark(t[k], mark)
		}
	case map[any]any:
		for k := range t {
			t[k] = unmark(t[k], mark)
		}
	case []any:
		for i := range t {
			t[i] = unmark(t[i], mark)
		}
	}
	return v
}
