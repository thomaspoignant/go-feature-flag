package statsig

import (
	"bytes"
	"encoding/json"
	"maps"
	"slices"
	"strings"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
)

// The fields of a flag file say what the Go SDK understands. The other SDKs give a meaning to more details: a missing
// field is not an empty one, and they accept other types. When a part of the document (a flag, a rule, a condition...)
// is not exactly what we would write from the fields, the text of its different fields is kept in extraOriginal, next
// to them. Render uses these texts as long as they still say the same thing as the fields: an edited part always wins.
const (
	// extraOriginal has a JSON text for each field ("" when it was missing), or for the whole part if it is no object.
	extraOriginal = "original"
	// extraFields has the fields that the Go SDK does not know. They are sent to the SDKs, and can be edited.
	extraFields = "fields"
)

// fields are the ones of a JSON object, not decoded.
type fields map[string]json.RawMessage

// fieldsOf gives nil for anything but an object.
func fieldsOf(raw []byte) fields {
	var out fields
	if json.Unmarshal(raw, &out) != nil {
		return nil
	}
	return out
}

func (f fields) text() json.RawMessage {
	data, err := json.Marshal(map[string]json.RawMessage(f))
	if err != nil {
		return nil
	}
	return data
}

// normal writes a JSON text without spaces, and its strings in only one way. The order of the keys and the way numbers
// are written do not change.
func normal(raw []byte) (string, bool) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var out strings.Builder
	// first is false when a comma is needed, key when the next text is the name of a field.
	type level struct{ object, first, key bool }
	levels := []level{{first: true}}
	for {
		t, err := dec.Token()
		if err != nil {
			break
		}
		top := &levels[len(levels)-1]
		if d, ok := t.(json.Delim); ok && (d == '}' || d == ']') {
			out.WriteString(d.String())
			levels = levels[:len(levels)-1]
			continue
		}
		switch {
		case top.object && !top.key:
			out.WriteByte(':')
		case !top.first:
			out.WriteByte(',')
		}
		top.first, top.key = false, top.object && !top.key
		if d, ok := t.(json.Delim); ok {
			out.WriteString(d.String())
			levels = append(levels, level{object: d == '{', first: true})
			continue
		}
		data, err := json.Marshal(t)
		if err != nil {
			return "", false
		}
		out.Write(data)
	}
	return out.String(), json.Valid(raw)
}

// losesText tells if Go replaces a character that it cannot read, where the other SDKs keep it.
func losesText(raw []byte, read string) bool {
	const replacement = "\ufffd"
	return strings.Count(read, replacement) !=
		bytes.Count(raw, []byte(replacement))+bytes.Count(bytes.ToLower(raw), []byte(`\ufffd`))
}

// same tells if every SDK reads two texts the same way. A missing field is only the same as a missing one.
func same(a, b json.RawMessage) bool {
	if len(a) == 0 || len(b) == 0 {
		return len(a) == len(b)
	}
	if bytes.Equal(a, b) {
		return true
	}
	x, okA := normal(a)
	y, okB := normal(b)
	return okA && okB && x == y && !losesText(a, x) && !losesText(b, y)
}

// textToKeep writes a value on one line, without what a file cannot contain.
func textToKeep(raw json.RawMessage) string {
	var out bytes.Buffer
	if json.Compact(&out, raw) != nil {
		return ""
	}
	return strings.ToValidUTF8(out.String(), "\ufffd")
}

// keep puts in extra what our text of a part loses of the original one.
func keep(extra *map[string]any, original, ours json.RawMessage) {
	var kept any
	from, to := fieldsOf(original), fieldsOf(ours)
	if from == nil {
		kept = textToKeep(original)
	} else {
		different := map[string]any{}
		for name := range maps.Keys(union(from, to)) {
			if !same(from[name], to[name]) || withoutMinusZero(from[name]) != string(from[name]) {
				different[name] = textToKeep(from[name])
			}
		}
		if len(different) == 0 {
			return
		}
		kept = different
	}
	if *extra == nil {
		*extra = map[string]any{}
	}
	(*extra)[extraOriginal] = kept
}

func union(a, b fields) fields {
	out := maps.Clone(a)
	maps.Copy(out, b)
	return out
}

// withoutMinusZero writes 0 for the number -0, which a YAML file cannot keep.
func withoutMinusZero(text json.RawMessage) string {
	if !bytes.Contains(text, []byte("-0")) {
		return string(text)
	}
	out := []byte{}
	quoted := false
	for i := 0; i < len(text); i++ {
		c := text[i]
		switch {
		case quoted && c == '\\':
			out = append(out, c)
			i++
			c = text[i]
		case c == '"':
			quoted = !quoted
		case !quoted && c == '-' && i+2 < len(text) && text[i+1] == '0' &&
			!strings.ContainsRune(".123456789eE", rune(text[i+2])):
			continue
		}
		out = append(out, c)
	}
	return string(out)
}

// restore puts the original texts of extra back in our text of a part. again reads a text and writes it as we do.
func restore(ours json.RawMessage, extra map[string]any, again func(json.RawMessage) (json.RawMessage, error),
) json.RawMessage {
	unchanged := func(text json.RawMessage) bool {
		got, err := again(text)
		return err == nil && withoutMinusZero(got) == withoutMinusZero(ours)
	}
	var original map[string]any
	switch kept := extra[extraOriginal].(type) {
	case string:
		if text := json.RawMessage(kept); json.Valid(text) && unchanged(text) {
			return text
		}
		return ours
	case map[string]any:
		original = kept
	default:
		return ours
	}
	current := fieldsOf(ours)
	with := func(names ...string) fields {
		out := maps.Clone(current)
		for _, name := range names {
			switch text, ok := original[name].(string); {
			case !ok:
			case text == "":
				delete(out, name)
			case json.Valid([]byte(text)):
				out[name] = json.RawMessage(text)
			}
		}
		return out
	}
	names := slices.Sorted(maps.Keys(original))
	if all := with(names...).text(); unchanged(all) {
		return all
	}
	for _, name := range names { // a field was edited: keep the others
		if one := with(name); unchanged(one.text()) {
			current = one
		}
	}
	return current.text()
}

// keepUnknown puts in extra the fields that the Go SDK does not know. known has their names in lower case, because the
// Go SDK ignores their case.
func keepUnknown(extra *map[string]any, original fields, known string) {
	unknown := map[string]any{}
	for name, raw := range original {
		if strings.Contains(known, " "+strings.ToLower(name)+" ") || rounded(raw) || withoutMinusZero(raw) != string(raw) {
			continue // a YAML file cannot have these numbers here, the text is kept with the other ones
		}
		if v, err := flagfile.DecodeValue(raw); err == nil {
			unknown[name] = v
		}
	}
	if len(unknown) == 0 {
		return
	}
	if *extra == nil {
		*extra = map[string]any{}
	}
	(*extra)[extraFields] = unknown
}

// write gives the text of a part from its native fields and its unknown ones.
func write(native any, extra map[string]any) (json.RawMessage, error) {
	data, err := json.Marshal(native)
	if err != nil {
		return nil, err
	}
	unknown, _ := extra[extraFields].(map[string]any)
	if len(unknown) == 0 {
		return fieldsOf(data).text(), nil
	}
	out := fieldsOf(data)
	for name, v := range unknown {
		if out[name], err = json.Marshal(v); err != nil {
			return nil, err
		}
	}
	return out.text(), nil
}

// lenient reads an object like the Go SDK, except that a field with a wrong type is left out: the Go SDK refuses the
// whole document, but others do not. It returns the names of these fields, "" for the object itself.
func lenient[T any](raw []byte, v *T) (wrong []string) {
	fresh := *v
	if json.Unmarshal(raw, &fresh) == nil {
		*v = fresh
		return nil
	}
	all := fieldsOf(raw)
	if all == nil {
		return []string{""}
	}
	for _, name := range slices.Sorted(maps.Keys(all)) {
		next := *v
		if json.Unmarshal(fields{name: all[name]}.text(), &next) == nil {
			*v = next
		} else {
			wrong = append(wrong, name)
		}
	}
	return wrong
}
