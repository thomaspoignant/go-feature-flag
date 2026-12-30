package flagfile

import (
	"encoding/json"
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

// otherMeaning matches the texts that some YAML readers take for a boolean or a number.
var otherMeaning = regexp.MustCompile(`^(?i:y|n|yes|no|on|off|[-+]?[0-9][0-9_:.]*)$`)

func textNode(s string) *yaml.Node {
	n := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: s}
	special := func(r rune) bool { return !unicode.IsPrint(r) }
	if s == "<<" || otherMeaning.MatchString(s) || strings.ContainsFunc(s, special) {
		n.Style = yaml.DoubleQuotedStyle
	}
	return n
}
