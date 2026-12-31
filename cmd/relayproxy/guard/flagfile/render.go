package flagfile

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// pair is a field to write. The value is a string, an int, a float64, a time.Time or pairs.
type pair struct {
	key   string
	value any
}

type pairs []pair

// renderBlock writes the fields one per line, each with its line break.
func (o *object) renderBlock(fields pairs, indent string) string {
	var b strings.Builder
	for _, f := range fields {
		b.WriteString(indent + f.key + ":")
		if nested, ok := f.value.(pairs); ok {
			b.WriteString(o.nl + o.renderBlock(nested, indent+o.unit))
			continue
		}
		b.WriteString(" " + o.scalar(f.value) + o.nl)
	}
	return b.String()
}

// renderFlow writes a value between braces, when it is an object. indent is the one of its key.
func (o *object) renderFlow(value any, indent string) string {
	fields, ok := value.(pairs)
	if !ok {
		return o.scalar(value)
	}
	parts := make([]string, len(fields))
	for i, f := range fields {
		parts[i] = o.renderPair(f, indent+o.unit)
	}
	if !o.multiline {
		return "{" + strings.Join(parts, ","+o.separator("")) + "}"
	}
	inner := o.separator(indent + o.unit)
	return "{" + inner + strings.Join(parts, ","+inner) + o.separator(indent) + "}"
}

func (o *object) renderPair(p pair, indent string) string {
	key := p.key
	if o.quoted {
		key = jsonString(key)
	}
	if o.compact && o.quoted {
		return key + ":" + o.renderFlow(p.value, indent)
	}
	return key + ": " + o.renderFlow(p.value, indent)
}

// separator is what follows a comma.
func (o *object) separator(indent string) string {
	switch {
	case o.multiline:
		return o.nl + indent
	case o.compact:
		return ""
	default:
		return " "
	}
}

func (o *object) scalar(value any) string {
	switch v := value.(type) {
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	case time.Time:
		text := v.UTC().Format(time.RFC3339)
		if o.flow {
			return jsonString(text)
		}
		return text
	case string:
		return o.scalarString(v)
	default:
		return fmt.Sprint(v)
	}
}

var plainInFlow = regexp.MustCompile(`^[\w .-]+$`)

func (o *object) scalarString(s string) string {
	if o.quoted {
		return jsonString(s)
	}
	b, err := yaml.Marshal(s)
	text := strings.TrimSuffix(string(b), "\n")
	if err != nil || strings.Contains(text, "\n") || (o.flow && !plainInFlow.MatchString(text)) {
		return jsonString(s)
	}
	return text
}

// jsonString is also a valid YAML string.
func jsonString(s string) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s) // a string can always be encoded
	return strings.TrimSuffix(b.String(), "\n")
}
