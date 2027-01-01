package prove

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
)

// Some answers cannot be compared. An edit of the flag would then be seen by nobody, so its definition is compared with
// the one that the import makes from the original.

// definitions compares the flags of two files, and everything that they depend on.
type definitions struct {
	files  [2]*flagfile.File // the one of the import, then the one that is proven
	known  map[string]bool   // the result for each flag and segment alone
	strict bool              // every text counts, see Options.Rendered
	global []string
}

func newDefinitions(imported, file *flagfile.File, strict bool) (*definitions, error) {
	data, err := imported.Marshal("yaml") // like file, which was written and read again
	if err != nil {
		return nil, err
	}
	if imported, err = flagfile.Parse(data); err != nil {
		return nil, err
	}
	d := &definitions{files: [2]*flagfile.File{imported, file}, known: map[string]bool{}, strict: strict}
	a, b := imported.Source, file.Source
	// The import command gives a name to what has none in the original.
	if !d.sameText(imported.Extra, file.Extra) || a.Version != b.Version ||
		a.Environment != "" && a.Environment != b.Environment || a.Project != "" && a.Project != b.Project {
		d.global = []string{"the settings of the environment"}
	}
	return d, nil
}

// changed lists what is not the same for a flag: itself, or what it needs to give an answer.
func (d *definitions) changed(key string) []string {
	out, seen := slices.Clone(d.global), map[string]bool{}
	next := []part{{flag: true, key: key}}
	for len(next) > 0 {
		p := next[0]
		next = next[1:]
		if seen[p.String()] {
			continue
		}
		seen[p.String()] = true
		if !d.same(p) {
			out = append(out, p.String())
		}
		for _, file := range d.files {
			next = append(next, needsOfPart(file, p)...)
		}
	}
	return out
}

func (d *definitions) same(p part) bool {
	name := p.String()
	if _, ok := d.known[name]; !ok {
		a, b := p.in(d.files[0]), p.in(d.files[1])
		if p.flag && !d.strict {
			a, b = withValues(d.files[0], p.key), withValues(d.files[1], p.key)
		}
		d.known[name] = d.sameText(a, b)
	}
	return d.known[name]
}

// anyChanged tells if a flag, a segment or the settings are not the same.
func (d *definitions) anyChanged() bool {
	return len(d.global) > 0 || slices.ContainsFunc(d.files[:], func(file *flagfile.File) bool {
		for key := range file.Flags {
			if !d.same(part{flag: true, key: key}) {
				return true
			}
		}
		for key := range file.Segments {
			if !d.same(part{key: key}) {
				return true
			}
		}
		return false
	})
}

// part is a flag or a segment.
type part struct {
	flag bool
	key  string
}

func (p part) String() string {
	if p.flag {
		return fmt.Sprintf("the flag %q", p.key)
	}
	return fmt.Sprintf("the segment %q", p.key)
}

func (p part) in(file *flagfile.File) any {
	if p.flag {
		return file.Flags[p.key]
	}
	return file.Segments[p.key]
}

// needsOfPart lists the flags and the segments that one reads in a file.
func needsOfPart(file *flagfile.File, p part) (out []part) {
	condition := func(c *flagfile.Condition) { out = append(out, needsOfCondition(file, c)...) }
	if !p.flag {
		if def := file.Segments[p.key]; def != nil {
			for i := range def.Rules {
				walkCondition(def.Rules[i].If, condition)
			}
		}
		return out
	}
	def := file.Flags[p.key]
	if def == nil {
		return nil
	}
	for i := range def.Requires {
		out = append(out, part{flag: true, key: def.Requires[i].Flag})
	}
	rules := def.Targeting
	if def.DefaultRule != nil {
		rules = append(slices.Clone(rules), *def.DefaultRule)
	}
	for i := range rules {
		walkCondition(rules[i].If, condition)
		out = append(out, banditOf(file, rules[i].Split)...)
		if rules[i].Flag != "" {
			out = append(out, part{flag: true, key: rules[i].Flag})
		}
	}
	return out
}

func needsOfCondition(file *flagfile.File, c *flagfile.Condition) []part {
	out := banditOf(file, c.Split)
	if key := flagRead(c); key != "" {
		out = append(out, part{flag: true, key: key})
	}
	for _, key := range segmentsOf(file, c) {
		out = append(out, part{key: key})
	}
	if strings.HasPrefix(c.Attribute, "$.") { // a segment of Flagsmith can read the flags
		for _, key := range sortedKeys(file.Flags) {
			if strings.Contains(c.Attribute, key) {
				out = append(out, part{flag: true, key: key})
			}
		}
	}
	return out
}

// banditOf finds the contextual bandit of GrowthBook that gives the weights of a split. It is written like a segment.
func banditOf(file *flagfile.File, s *flagfile.Split) (out []part) {
	if s == nil {
		return nil
	}
	name, ok := s.Extra[extraBandit].(string)
	if !ok {
		return nil
	}
	for _, key := range sortedKeys(file.Segments) {
		if def := file.Segments[key]; def != nil && def.Name == name {
			out = append(out, part{key: key})
		}
	}
	return out
}

// withValues gives a flag with the values of the variations in place of their names, which some imports choose, and
// without the variations that nothing serves.
func withValues(file *flagfile.File, key string) any {
	def := file.Flags[key]
	if def == nil {
		return nil
	}
	tree, err := treeOf(def)
	flag, ok := tree.(map[string]any)
	if err != nil || !ok {
		return def
	}
	delete(flag, "variations")
	value := func(name any) any {
		if text, ok := name.(string); ok {
			if v, ok := def.Variations[text]; ok {
				return []any{v}
			}
		}
		return name
	}
	order, _ := flag["variationOrder"].([]any)
	for i := range order {
		order[i] = value(order[i])
	}
	if name, ok := flag["offVariation"]; ok {
		flag["offVariation"] = value(name)
	}
	replaceVariations(flag, value)
	return flag
}

// replaceVariations changes the variation of each rule and of each part of its split.
func replaceVariations(flag map[string]any, value func(name any) any) {
	rules, _ := flag["targeting"].([]any)
	for _, r := range append(slices.Clone(rules), flag["defaultRule"]) {
		rule, _ := r.(map[string]any)
		if name, ok := rule["variation"]; ok {
			rule["variation"] = value(name)
		}
		split, _ := rule["split"].(map[string]any)
		buckets, _ := split["buckets"].([]any)
		for _, b := range buckets {
			if bucket, _ := b.(map[string]any); bucket["variation"] != nil {
				bucket["variation"] = value(bucket["variation"])
			}
		}
	}
}

// sameText compares two parts of a file as they are written, without the order of the names, the empty fields and the
// way to write a number.
func (d *definitions) sameText(a, b any) bool {
	x, err := written(a)
	if err != nil {
		return false
	}
	y, err := written(b)
	for _, v := range []any{x, y} {
		if def, ok := v.(map[string]any); ok {
			delete(def, "metadata") // no answer depends on it
		}
	}
	if !d.strict {
		x, y = withoutNotes(x), withoutNotes(y)
	}
	return err == nil && reflect.DeepEqual(x, y)
}

// withoutNotes removes what the imports keep to write an unedited document again as it was. An edit makes them useless.
func withoutNotes(v any) any {
	switch v := v.(type) {
	case []any:
		for i := range v {
			v[i] = withoutNotes(v[i])
		}
	case map[string]any:
		for _, note := range []string{"asImported", "original", "percentageWritten"} {
			delete(v, note)
		}
		for _, k := range slices.Collect(maps.Keys(v)) {
			v[k] = withoutNotes(v[k])
		}
		if extra, ok := v["extra"].(map[string]any); ok && len(extra) == 0 {
			delete(v, "extra")
		}
	}
	return v
}

func written(v any) (any, error) {
	out, err := treeOf(v)
	return plainNumbers(out), err
}

func treeOf(v any) (any, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var out any
	err = decoder.Decode(&out)
	return out, err
}

// plainNumbers writes every number in the same way, without losing a digit.
func plainNumbers(v any) any {
	switch v := v.(type) {
	case json.Number:
		return plainNumber(v.String())
	case []any:
		for i := range v {
			v[i] = plainNumbers(v[i])
		}
	case map[string]any:
		for _, k := range slices.Collect(maps.Keys(v)) {
			v[k] = plainNumbers(v[k])
		}
	}
	return v
}

// plainNumber gives the digits of a number without the zeros around them, and where they are.
func plainNumber(text string) json.Number {
	digits, negative := strings.CutPrefix(text, "-")
	exponent := 0
	if at := strings.IndexAny(digits, "eE"); at >= 0 {
		var err error
		if exponent, err = strconv.Atoi(digits[at+1:]); err != nil {
			return json.Number(text)
		}
		digits = digits[:at]
	}
	whole, decimals, _ := strings.Cut(digits, ".")
	all := strings.TrimLeft(whole+decimals, "0")
	short := strings.TrimRight(all, "0")
	if short == "" {
		return "0"
	}
	exponent += len(all) - len(short) - len(decimals)
	if negative {
		short = "-" + short
	}
	return json.Number(fmt.Sprintf("%se%d", short, exponent))
}
