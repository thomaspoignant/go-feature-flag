package growthbook

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
)

// The JS SDK gives a meaning to details that a flag file does not have: the order of the keys of an object, an empty
// or malformed part, a field that another one makes useless. Only when a part of the document has such a detail, its
// text is kept next to the fields of the flag file, in extraOriginal. Render uses the text as long as it still says
// the same thing as the fields: an edited part always wins.
const (
	extraOriginal = "original" // a JSON text, or several by name ("" when a field was missing)
	extraNoSeed   = "noSeed"   // filter: the JS SDK does not hash a missing seed like an empty one
)

// orderedObject is a JSON object that remembers the order of its keys.
type orderedObject struct {
	keys   []string
	values map[string]any
}

// parse reads JSON like encoding/json, with orderedObject for the objects and every digit of the whole numbers.
func parse(raw []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	return parseNext(dec)
}

func parseNext(dec *json.Decoder) (any, error) {
	t, err := dec.Token()
	if err != nil {
		return nil, err
	}
	switch t := t.(type) {
	case json.Number:
		return flagfile.DecodeValue([]byte(t))
	case json.Delim:
		if t == '[' {
			list := []any{}
			for dec.More() {
				v, err := parseNext(dec)
				if err != nil {
					return nil, err
				}
				list = append(list, v)
			}
			_, err = dec.Token()
			return list, err
		}
		out := &orderedObject{values: map[string]any{}}
		for dec.More() {
			k, err := dec.Token()
			if err != nil {
				return nil, err
			}
			key, _ := k.(string)
			v, err := parseNext(dec)
			if err != nil {
				return nil, err
			}
			if _, twice := out.values[key]; !twice {
				out.keys = append(out.keys, key)
			}
			out.values[key] = v
		}
		_, err = dec.Token()
		return out, err
	}
	return t, nil
}

// read gives nil when there is no value.
func read(raw json.RawMessage) any {
	if len(raw) == 0 {
		return nil
	}
	v, err := parse(raw)
	if err != nil {
		return nil
	}
	return v
}

// unordered gives the types of encoding/json.
func unordered(v any) any {
	switch v := v.(type) {
	case *orderedObject:
		out := make(map[string]any, len(v.values))
		for k, x := range v.values {
			out[k] = unordered(x)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, x := range v {
			out[i] = unordered(x)
		}
		return out
	}
	return v
}

// orderedText writes a value of parse.
func orderedText(v any) string {
	switch v := v.(type) {
	case *orderedObject:
		out := make([]string, len(v.keys))
		for i, k := range v.keys {
			out[i] = orderedText(k) + ":" + orderedText(v.values[k])
		}
		return "{" + strings.Join(out, ",") + "}"
	case []any:
		out := make([]string, len(v))
		for i, x := range v {
			out[i] = orderedText(x)
		}
		return "[" + strings.Join(out, ",") + "]"
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return jsonNull
	}
	return string(raw)
}

// textToKeep gives the text of a value, and tells if a flag file would lose a part of it: the order of the keys, or
// a half of a surrogate pair. exact is true for the values that keep every digit.
func textToKeep(raw json.RawMessage, exact bool) (string, bool) {
	v := read(raw)
	text, simple := orderedText(v), unordered(v)
	if !exact {
		simple = plain(simple)
	}
	if loseText(raw) {
		var out bytes.Buffer
		if json.Compact(&out, raw) == nil {
			return strings.ToValidUTF8(out.String(), "\ufffd"), true
		}
	}
	return text, text != orderedText(simple)
}

// loseText tells if Go replaces a character that it cannot read, where JS keeps it.
func loseText(raw []byte) bool {
	const replacement = "\ufffd"
	return strings.Count(orderedText(read(raw)), replacement) !=
		bytes.Count(raw, []byte(replacement))+bytes.Count(bytes.ToLower(raw), []byte(`\ufffd`))
}

// restore gives the original text of a value, if the value has not changed since. exact is the one of textToKeep.
func restore(value, original any, exact bool) any {
	text, ok := original.(string)
	if !ok || !json.Valid([]byte(text)) {
		return value
	}
	v, err := parse([]byte(text))
	if err != nil || !reflect.DeepEqual(plain(unordered(v)), plain(value)) {
		return value
	}
	if exact && orderedText(value) != orderedText(unordered(v)) {
		return value // only the last digits of a large number were edited
	}
	return json.RawMessage(text)
}

// same tells if the SDKs read two texts the same way. The order of the keys only counts when strict is true.
func same(a, b json.RawMessage, strict bool) bool {
	if bytes.Equal(a, b) {
		return true
	}
	if len(a) == 0 || len(b) == 0 || loseText(a) {
		return false
	}
	x, err1 := parse(a)
	y, err2 := parse(b)
	if err1 != nil || err2 != nil {
		return false
	}
	if !strict {
		x, y = unordered(x), unordered(y)
	}
	return orderedText(x) == orderedText(y)
}

// normal writes the default values of the most usual fields like Render.
func normal(original, ours fields) fields {
	out := maps.Clone(original)
	missing := func(name string) bool { return len(ours[name]) == 0 }
	if missing("condition") && same(out["condition"], []byte("{}"), true) {
		delete(out, "condition")
	}
	if missing("force") && missing("coverage") && same(out["coverage"], []byte("1"), true) {
		delete(out, "coverage")
	}
	if missing("seed") && len(out["key"]) > 0 && same(out["seed"], out["key"], true) {
		delete(out, "seed")
	}
	var weights []float64
	if _, ok := out["weights"]; !ok && json.Unmarshal(ours["weights"], &weights) == nil && !slices.ContainsFunc(weights,
		func(w float64) bool { return w != 1/float64(len(weights)) }) {
		out["weights"] = ours["weights"]
	}
	return out
}

type fields map[string]json.RawMessage

func (f fields) write(names []string) []byte {
	out := make([]string, len(names))
	for i, name := range names {
		out[i] = orderedText(name) + ":" + string(f[name])
	}
	return []byte("{" + strings.Join(out, ",") + "}")
}

func fieldsOf(raw []byte) (fields, error) {
	var out fields
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	if out == nil {
		return nil, errors.New("not an object")
	}
	return out, nil
}

// linked are the fields whose meaning depends on each other: the original ones are used together or not at all.
var linked = [][]string{ //nolint:gochecknoglobals
	{"filters", "namespace"},
	{"coverage", "weights", "ranges", "range", "meta"},
}

func linkedTo(name string) []string {
	for _, group := range linked {
		if slices.Contains(group, strings.ToLower(name)) {
			return group
		}
	}
	return []string{name}
}

// differences lists the fields of the original that we would write in another way. odd tells if the order of the keys
// matters in the conditions.
func differences(original, ours fields, odd bool) map[string]any {
	original = normal(original, ours)
	strict := func(name string) bool {
		switch name {
		case "force", "variations", "contextualVariations":
			return true
		}
		return odd
	}
	out := map[string]any{}
	keep := func(name string) {
		if raw, ok := original[name]; ok {
			out[name] = string(raw)
		} else if _, ok := ours[name]; ok {
			out[name] = ""
		}
	}
	names := maps.Clone(original)
	maps.Copy(names, ours)
	for name := range names {
		if !same(original[name], ours[name], strict(name)) {
			keep(name)
			for _, other := range linkedTo(name) {
				keep(other)
			}
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// restoreFields puts the original fields back in ours. unchanged tells if a document still means the same thing.
func restoreFields(ours fields, kept any, unchanged func(fields) bool) {
	original, _ := kept.(map[string]any)
	with := func(base fields, names []string) fields {
		out := maps.Clone(base)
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
	if all := with(ours, names); unchanged(all) {
		return
	}
	// A part was edited: keep the others.
	for len(names) > 0 {
		group := slices.DeleteFunc(slices.Clone(names), func(name string) bool {
			return name != names[0] && !slices.Contains(linkedTo(names[0]), strings.ToLower(name))
		})
		names = slices.DeleteFunc(names, func(name string) bool { return slices.Contains(group, name) })
		if some := with(ours, group); unchanged(some) {
			ours = some
		}
	}
}

// keepRule keeps what the flag file loses of a rule of the document, now written as the given rules. It also checks
// that the rule can be written back.
func (f *featureReader) keepRule(w writer, rules []flagfile.Rule, text json.RawMessage) error {
	written, err := w.renderRules(f.key, f.flag, rules)
	if err != nil {
		return err
	}
	if len(written) != 1 {
		return fmt.Errorf("it is written back as %d rules", len(written))
	}
	original, err := fieldsOf(text)
	if err != nil {
		original = fields{} // null is an empty rule
	}
	raw, err := json.Marshal(written[0])
	if err != nil {
		return err
	}
	ours, err := fieldsOf(raw)
	if err != nil {
		return err
	}
	if different := differences(original, ours, f.odd); different != nil {
		last := &rules[len(rules)-1]
		if last.Extra == nil {
			last.Extra = map[string]any{}
		}
		last.Extra[extraOriginal] = different
	}
	return nil
}

// restoreRule puts the original fields of a rule back, if they still mean the same thing.
func (w writer) restoreRule(key string, r *nativeRule) error {
	if r.original == nil {
		return nil
	}
	wanted, err := json.Marshal(r)
	if err != nil {
		return err
	}
	ours, err := fieldsOf(wanted)
	if err != nil {
		return err
	}
	r.text = wanted
	unchanged := func(text []byte) bool {
		var n nativeRule
		if json.Unmarshal(text, &n) != nil {
			return false
		}
		f := (&importer{file: w.file}).featureReader(key)
		f.rule(0, &n)
		rules, err := w.renderRules(key, f.flag, f.flag.Targeting)
		if err != nil || len(rules) != 1 {
			return false
		}
		got, err := json.Marshal(rules[0])
		return err == nil && bytes.Equal(got, wanted)
	}
	restoreFields(ours, r.original, func(candidate fields) bool {
		// Go reads "Force" like "force", and uses the last one: the order can matter.
		names := slices.Sorted(maps.Keys(candidate))
		for range 2 {
			if text := candidate.write(names); unchanged(text) {
				r.text = text
				return true
			}
			slices.Reverse(names)
		}
		return false
	})
	return nil
}

// keepSegments does the same for the saved groups and the contextual bandits.
func (im *importer) keepSegments(w writer, p *nativePayload) error {
	bandits, _ := fieldsOf(p.Bandits)
	for id, s := range im.file.Segments {
		text := p.SavedGroups[id]
		if s.Extra[extraType] == groupBandit {
			text = bandits[s.Name]
			im.keepContexts(w, s, text)
		}
		written, err := w.renderSegment(s)
		if err != nil {
			return fmt.Errorf("segment %q: %w", id, err)
		}
		raw, err := json.Marshal(written)
		if err != nil {
			return fmt.Errorf("segment %q: %w", id, err)
		}
		if !same(text, raw, w.broken[id]) {
			s.Extra[extraOriginal] = string(text)
		}
	}
	return nil
}

func (im *importer) keepContexts(w writer, s *flagfile.Segment, text json.RawMessage) {
	var definition struct {
		Contexts []json.RawMessage `json:"contexts"`
	}
	if json.Unmarshal(text, &definition) != nil || len(definition.Contexts) != len(s.Rules) {
		return
	}
	for i := range s.Rules {
		r := &s.Rules[i]
		written, err := w.renderContext(r)
		if err != nil {
			continue // reported by the caller
		}
		raw, err := json.Marshal(written)
		if err == nil && !same(definition.Contexts[i], raw, r.If != nil && w.mayBreak(*r.If)) {
			r.Extra[extraOriginal] = string(definition.Contexts[i])
		}
	}
}

// restoreText gives the original text of a part of the document, if it is still written like the part. again imports
// the text and writes it.
func restoreText(written, original any, again func(json.RawMessage) (any, error)) (any, error) {
	text, ok := original.(string)
	if !ok || !json.Valid([]byte(text)) {
		return written, nil
	}
	wanted, err := json.Marshal(written)
	if err != nil {
		return nil, err
	}
	other, err := again(json.RawMessage(text))
	if err != nil {
		return written, nil //nolint:nilerr // the text is not usable
	}
	if got, err := json.Marshal(other); err != nil || !bytes.Equal(got, wanted) {
		return written, nil //nolint:nilerr // the part was edited
	}
	return json.RawMessage(text), nil
}
