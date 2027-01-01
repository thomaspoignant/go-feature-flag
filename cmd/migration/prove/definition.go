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
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors"
)

// Users cannot show everything: an answer that is not compared, a rule that is only reached after a date, a value of a
// long list. So the whole file is also compared with the one that the import makes from the original.

// Change is a part of the file that is not as the import makes it from Options.Raw.
type Change struct {
	// Part is a flag, a segment or the settings, like "the segment \"beta\"".
	Part string `json:"part"`
	// What lists the first differences. The settings can have keys, so there are only their names.
	What []string `json:"what,omitempty"`
}

// definitions compares the flags of two files, and everything that they depend on.
type definitions struct {
	files  [2]*flagfile.File // the one of the import, then the one that is proven
	simple [2]*flagfile.File // see vendors.Simplifier
	known  map[string]bool   // the result for each flag and segment alone
	strict bool              // see withoutNotes and Options.Rendered
	global []string          // the settings that are not the same
}

const partSettings = "the settings of the environment"

func newDefinitions(vendor vendors.Vendor, imported, file *flagfile.File, strict bool) (*definitions, error) {
	data, err := imported.Marshal("yaml") // like file, which was written and read again
	if err != nil {
		return nil, err
	}
	if imported, err = flagfile.Parse(data); err != nil {
		return nil, err
	}
	d := &definitions{files: [2]*flagfile.File{imported, file}, known: map[string]bool{}, strict: strict}
	d.simple = d.files
	if s, ok := vendor.(vendors.Simplifier); ok {
		d.simple = [2]*flagfile.File{s.Simplify(imported), s.Simplify(file)}
	}
	a, b := imported.Source, file.Source
	for _, name := range sortedKeys(imported.Extra, file.Extra) {
		if strict && slices.Contains(visibleSettings[a.Vendor], name) {
			continue // see visibilityOf
		}
		// A segment, because sameText does not compare its notes when they do not count.
		one := func(extra map[string]any) flagfile.Segment {
			if v, ok := extra[name]; ok {
				return flagfile.Segment{Extra: map[string]any{name: v}}
			}
			return flagfile.Segment{}
		}
		if !d.sameText(one(imported.Extra), one(file.Extra)) {
			d.global = append(d.global, name)
		}
	}
	// The import command gives a name to what has none in the original.
	for _, s := range []struct {
		name string
		same bool
	}{
		{"source.version", a.Version == b.Version},
		{"source.environment", a.Environment == "" || a.Environment == b.Environment},
		{"source.project", a.Project == "" || a.Project == b.Project},
	} {
		if !s.same {
			d.global = append(d.global, s.name)
		}
	}
	return d, nil
}

// all lists everything that is not the same.
func (d *definitions) all() (out []Change) {
	if len(d.global) > 0 {
		out = append(out, Change{partSettings, d.global})
	}
	a, b := d.files[0], d.files[1]
	for _, key := range sortedKeys(a.Flags, b.Flags) {
		out = append(out, d.change(part{flag: true, key: key})...)
	}
	for _, key := range sortedKeys(a.Segments, b.Segments) {
		out = append(out, d.change(part{key: key})...)
	}
	return out
}

// change is empty when a part is the same.
func (d *definitions) change(p part) []Change {
	if d.same(p) {
		return nil
	}
	a, b := d.simplified(p)
	return []Change{{p.String(), differences(d.tree(a), d.tree(b))}}
}

// changed lists what is not the same for a flag: itself, or what it needs to give an answer. The required flags of
// proven are left out, with what they need.
func (d *definitions) changed(key string, proven func(flag string) bool) (out []Change) {
	if len(d.global) > 0 {
		out = append(out, Change{partSettings, d.global})
	}
	seen, next := map[string]bool{}, []part{{flag: true, key: key}}
	for len(next) > 0 {
		p := next[0]
		next = next[1:]
		if seen[p.String()] || p.flag && p.key != key && proven(p.key) {
			continue
		}
		seen[p.String()] = true
		out = append(out, d.change(p)...)
		for _, file := range d.files {
			next = append(next, needsOfPart(file, p)...)
		}
	}
	return out
}

func (d *definitions) same(p part) bool {
	name := p.String()
	if _, ok := d.known[name]; !ok {
		a, b := d.simplified(p)
		d.known[name] = d.sameText(a, b)
	}
	return d.known[name]
}

// simplified gives a part of the two files in the form that is compared.
func (d *definitions) simplified(p part) (a, b any) {
	if p.flag {
		return withValues(d.simple[0], p.key, d.strict), withValues(d.simple[1], p.key, d.strict)
	}
	return p.in(d.simple[0]), p.in(d.simple[1])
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

// withValues gives a flag with the values of the variations in place of their names, and without the variations that
// nothing serves: the import chooses the names. In LaunchDarkly they also have a number, that the SDKs receive. The
// settings of visible are left out when strict is true: visibilityOf compares them.
func withValues(file *flagfile.File, key string, strict bool) any {
	def, numbered := file.Flags[key], file.Source.Vendor == vendorLaunchDarkly
	if def == nil {
		return nil
	}
	tree, err := treeOf(def)
	flag, ok := tree.(map[string]any)
	if err != nil || !ok {
		return def
	}
	extra, _ := flag["extra"].(map[string]any)
	if strict {
		for _, name := range visibleFields[file.Source.Vendor] {
			delete(extra, name)
		}
	}
	delete(flag, "variations")
	named := namedExtra(def, extra)
	valueIn := func(def *flagfile.Flag, name any) any {
		text, ok := name.(string)
		if !ok || def == nil {
			return name
		}
		v, ok := def.Variations[text]
		switch i := slices.Index(def.VariationOrder, text); {
		case !ok || numbered && i < 0:
			return name
		case numbered:
			return []any{v, i}
		}
		out := []any{v}
		for _, field := range sortedKeys(named) {
			if more, ok := named[field][text]; ok {
				out = append(out, map[string]any{field: more})
			}
		}
		return out
	}
	value := func(name any) any { return valueIn(def, name) }
	if order, _ := flag["variationOrder"].([]any); numbered {
		for i := range order {
			order[i] = value(order[i])
		}
		replaceRequired(flag, func(i int, name any) any { return valueIn(file.Flags[def.Requires[i].Flag], name) })
	} else {
		delete(flag, "variationOrder")
	}
	if !strict && file.Source.Vendor == vendorUnleash {
		delete(flag, "offVariation") // the SDKs do not receive it, and it is not used while the flag is enabled
	}
	if name, ok := flag["offVariation"]; ok {
		flag["offVariation"] = value(name)
	}
	if extra != nil && len(extra) == 0 {
		delete(flag, "extra")
	}
	replaceVariations(flag, value)
	return flag
}

// namedExtra takes out of extra the fields that have something for each variation, by name: their type in ConfigCat,
// their attachment in Flipt, or their original text.
func namedExtra(def *flagfile.Flag, extra map[string]any) map[string]map[string]any {
	out := map[string]map[string]any{}
	for field, v := range extra {
		values, ok := v.(map[string]any)
		if !ok || len(values) == 0 {
			continue
		}
		other := func(name string) bool { _, ok := def.Variations[name]; return !ok }
		if !slices.ContainsFunc(slices.Collect(maps.Keys(values)), other) {
			out[field] = values
			delete(extra, field)
		}
	}
	return out
}

// replaceRequired changes the variations of the required flags. i is the number of the requirement.
func replaceRequired(flag map[string]any, value func(i int, name any) any) {
	requires, _ := flag["requires"].([]any)
	for i, r := range requires {
		names, _ := r.(map[string]any)["variations"].([]any)
		for j := range names {
			names[j] = value(i, names[j])
		}
	}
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
			if bucket, ok := b.(map[string]any); ok {
				name, _ := bucket["variation"].(string) // the empty one is not written
				bucket["variation"] = value(name)
			}
		}
	}
}

// sameText compares two parts of a file as they are written, without the order of the names, the empty fields and the
// way to write a number.
func (d *definitions) sameText(a, b any) bool {
	return reflect.DeepEqual(d.tree(a), d.tree(b))
}

// tree gives what sameText compares. What cannot be written is not the same as anything.
func (d *definitions) tree(v any) any {
	out, err := written(v)
	if err != nil {
		return err
	}
	if def, ok := out.(map[string]any); ok {
		delete(def, "metadata") // no answer depends on it, and visibilityOf compares the project of Unleash
	}
	if !d.strict {
		out = withoutNotes(out)
	}
	return out
}

// withoutNotes removes what the imports keep to write an unedited document again as it was. An edit makes them useless.
func withoutNotes(v any) any {
	switch v := v.(type) {
	case []any:
		for i := range v {
			v[i] = withoutNotes(v[i])
		}
	case map[string]any:
		for _, note := range []string{"asImported", "original"} {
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

const mostDifferences = 5

// differences says in a few lines what is not the same in two trees of treeOf.
func differences(a, b any) []string {
	var out []string
	compareTrees("", a, b, func(path, text string) {
		out = append(out, strings.TrimPrefix(strings.TrimPrefix(path+": "+text, "."), ": "))
	})
	if more := len(out) - mostDifferences; more > 0 {
		out = append(out[:mostDifferences], fmt.Sprintf("and %d more", more))
	}
	return out
}

func compareTrees(path string, a, b any, add func(path, text string)) {
	if reflect.DeepEqual(a, b) {
		return
	}
	x, okX := a.(map[string]any)
	y, okY := b.(map[string]any)
	if okX && okY {
		for _, name := range sortedKeys(x, y) {
			v, before := x[name]
			w, after := y[name]
			switch at := path + "." + name; {
			case !before:
				add(at, "added, "+short(w))
			case !after:
				add(at, "removed, it was "+short(v))
			default:
				compareTrees(at, v, w, add)
			}
		}
		return
	}
	was, okWas := a.([]any)
	is, okIs := b.([]any)
	switch {
	case okWas && okIs && len(was) == 1 && len(is) == 1 && allSimple(was):
		compareTrees(path, was[0], is[0], add)
	case okWas && okIs && allSimple(was) && allSimple(is):
		compareLists(path, was, is, add)
	case okWas && okIs && len(was) == len(is):
		for i := range was {
			compareTrees(fmt.Sprintf("%s[%d]", path, i+1), was[i], is[i], add)
		}
	case okWas && okIs:
		add(path, fmt.Sprintf("%d elements instead of %d", len(is), len(was)))
	case a == nil:
		add(path, "it is not in the original")
	case b == nil:
		add(path, "it is missing")
	default:
		if was, is := listInText(a), listInText(b); was != nil && is != nil {
			compareLists(path, was, is, add)
			return
		}
		add(path, short(b)+" instead of "+short(a))
	}
}

// listInText reads the lists that Flipt and Flagsmith write in a text, when they are too long to be shown.
func listInText(v any) []any {
	const least = 60
	text, _ := v.(string)
	if len(text) < least {
		return nil
	}
	if tree, err := written(json.RawMessage(text)); err == nil {
		if list, _ := tree.([]any); allSimple(list) {
			return list
		}
		return nil
	}
	parts := strings.Split(text, ",")
	if len(parts) == 1 {
		return nil
	}
	out := make([]any, len(parts))
	for i := range parts {
		out[i] = parts[i]
	}
	return out
}

func allSimple(list []any) bool {
	return !slices.ContainsFunc(list, func(v any) bool {
		switch v.(type) {
		case map[string]any, []any:
			return true
		}
		return false
	})
}

// compareLists names the values that are in only one of two lists.
func compareLists(path string, was, is []any, add func(path, text string)) {
	count := map[any]int{}
	for _, v := range is {
		count[v]++
	}
	only := func(list []any) (out []string) {
		for _, v := range list {
			if count[v]--; count[v] < 0 {
				out = append(out, short(v))
			}
		}
		return out
	}
	missing := only(was)
	clear(count)
	for _, v := range was {
		count[v]++
	}
	added := only(is)
	tell := func(verb string, values []string) {
		const most = 3
		if n := len(values); n > most {
			add(path, fmt.Sprintf("%d values %s, like %s", n, verb, strings.Join(values[:most], ", ")))
		} else if n > 0 {
			add(path, fmt.Sprintf("%s %s", strings.Join(values, ", "), verb))
		}
	}
	tell("removed", missing)
	tell("added", added)
	if len(missing)+len(added) == 0 {
		add(path, "the same values in another order")
	}
}

// readable writes the numbers of plainNumber in the usual way, when no digit is lost.
func readable(v any) any {
	switch v := v.(type) {
	case json.Number:
		if n, err := v.Float64(); err == nil {
			data, err := json.Marshal(n)
			if text := json.Number(data); err == nil && plainNumber(text.String()) == v {
				return text
			}
		}
	case []any:
		out := make([]any, len(v))
		for i := range v {
			out[i] = readable(v[i])
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(v))
		for k := range v {
			out[k] = readable(v[k])
		}
		return out
	}
	return v
}

// short writes a value on a part of a line.
func short(v any) string {
	const most = 60
	data, err := json.Marshal(readable(v))
	if err != nil {
		return "?"
	}
	text := []rune(string(data))
	if len(text) > most {
		return string(text[:most]) + "..."
	}
	return string(text)
}
