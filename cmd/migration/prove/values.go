package prove

import (
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"math/rand/v2"
	"net/netip"
	"regexp/syntax"
	"slices"
	"strconv"
	"strings"
	"time"
)

// removed is the value of an attribute that the user must not have.
type removed struct{}

// around gives the value of a condition and others next to it, without knowing the operator: the search keeps the ones
// that do what it needs.
func around(r *rand.Rand, v any) []any {
	switch v := v.(type) {
	case float64:
		return aroundNumber(v)
	case int:
		return aroundNumber(float64(v))
	case bool:
		return []any{v, !v, strconv.FormatBool(v), strconv.FormatBool(!v)}
	case string:
		return aroundText(r, v)
	case []any:
		out := []any{v}
		for _, x := range v {
			if _, isList := x.([]any); !isList {
				out = append(out, around(r, x)...)
			}
		}
		return out
	case nil:
		return nil
	}
	return []any{v}
}

func aroundNumber(n float64) []any {
	out := []any{
		n, n + 1, n - 1, n + 0.5, n - 0.5, n * 1000, n / 1000, n * 2,
		formatNumber(n), formatNumber(n + 1), formatNumber(n - 1),
	}
	if n > 1e8 { // a date in seconds or in milliseconds
		out = append(out, n+86400, n-86400, n+864e5, n-864e5)
		for _, unix := range []int64{int64(n), int64(n / 1000)} {
			if t := time.Unix(unix, 0).UTC(); t.Year() < 3000 {
				out = append(out, aroundTime(t)...)
			}
		}
	}
	return out
}

// isJSON tells if a value can be written in JSON: "Infinity" is a text that some conditions have, not a number.
func isJSON(v any) bool {
	switch v := v.(type) {
	case float64:
		return !math.IsInf(v, 0) && !math.IsNaN(v)
	case []any:
		return !slices.ContainsFunc(v, func(x any) bool { return !isJSON(x) })
	case map[string]any:
		for _, x := range v {
			if !isJSON(x) {
				return false
			}
		}
	}
	return true
}

func formatNumber(n float64) string { return strconv.FormatFloat(n, 'f', -1, 64) }

func aroundTime(t time.Time) []any {
	moves := []time.Duration{0, time.Second, -time.Second, 48 * time.Hour, -48 * time.Hour}
	out := make([]any, 0, 3*len(moves)) //nolint:mnd // written in three ways
	for _, d := range moves {
		moved := t.Add(d)
		out = append(out, moved.Format(time.RFC3339Nano), float64(moved.Unix()), float64(moved.UnixMilli()))
	}
	return out
}

func aroundText(r *rand.Rand, s string) []any {
	out := []any{s, s + "x", "x" + s, "x" + s + "x", strings.ToUpper(s), strings.ToLower(s)}
	if n, err := strconv.ParseFloat(s, 64); err == nil {
		out = append(out, aroundNumber(n)...)
	}
	for _, version := range VersionsNear(s) {
		out = append(out, version)
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		out = append(out, aroundTime(t)...)
	}
	if b, err := strconv.ParseBool(s); err == nil {
		out = append(out, b, !b, strconv.FormatBool(!b))
	}
	if address, _, _ := strings.Cut(strings.TrimSpace(s), "/"); strings.ContainsAny(address, ".:") {
		if ip, err := netip.ParseAddr(address); err == nil {
			out = append(out, address, ip.Next().String(), ip.Prev().String())
		}
	}
	// Some documents write a list, "divisor|remainder" or "1.2.3:semver" in a text.
	var list []any
	if strings.HasPrefix(s, "[") && json.Unmarshal([]byte(s), &list) == nil {
		out = append(out, around(r, list)...)
	}
	out = append(out, aroundParts(s)...)
	if strings.ContainsAny(s, `^$\[(.*+?|{`) {
		for range 6 {
			if text, ok := matching(r, s); ok {
				out = append(out, text)
			}
		}
	}
	return out
}

// aroundParts reads the parts of a text that has several values.
func aroundParts(s string) []any {
	var out []any
	for _, separator := range []string{",", "|", ":"} {
		if parts := strings.Split(s, separator); len(parts) > 1 {
			for _, part := range parts[:min(len(parts), 50)] {
				out = append(out, part, strings.TrimSpace(part))
				if n, err := strconv.ParseFloat(part, 64); err == nil {
					out = append(out, n, n+1, n-1)
				}
				for _, version := range VersionsNear(part) {
					out = append(out, version)
				}
			}
		}
	}
	if a, b, ok := strings.Cut(s, "|"); ok {
		divisor, err1 := strconv.ParseFloat(a, 64)
		remainder, err2 := strconv.ParseFloat(b, 64)
		if err1 == nil && err2 == nil {
			out = append(out, divisor+remainder, 2*divisor+remainder, remainder)
		}
	}
	return out
}

const someText = "other"

// others gives values of every type, for the conditions that must not match, and for the ones without a value.
func others(r *rand.Rand) []any {
	return []any{
		removed{}, removed{}, "", " ", someText, "OTHER", "true", "false", "1", "0", 0.0, 1.0, -1.0, 1e15, 0.5, true, false,
		"1.0.0", "0.0.1", "99.0.0", "2001-01-01T00:00:00Z", "2101-01-01T00:00:00Z", 4133000000.0, "10.0.0.1", "::1", "a@b.c",
		[]any{}, []any{someText}, map[string]any{"a": 1.0}, randomID(r), float64(r.IntN(1000)),
		strconv.Itoa(r.IntN(1000)),
	}
}

// randomID is another place in the splits.
func randomID(r *rand.Rand) string { return fmt.Sprintf("aimed-%x", r.Uint32()) }

// matching writes a text that a regular expression matches, most of the time.
func matching(r *rand.Rand, pattern string) (string, bool) {
	re, err := syntax.Parse(pattern, syntax.Perl)
	if err != nil {
		return "", false
	}
	var b strings.Builder
	write(r, &b, re)
	return b.String(), true
}

func write(r *rand.Rand, b *strings.Builder, re *syntax.Regexp) {
	const maxLength, more = 1000, 3
	if b.Len() > maxLength {
		return
	}
	repeat := func(from, to int) {
		if to < 0 {
			to = from + more
		}
		for range min(from+r.IntN(to-from+1), maxLength) {
			write(r, b, re.Sub[0])
		}
	}
	switch re.Op {
	case syntax.OpLiteral:
		b.WriteString(string(re.Rune))
	case syntax.OpCharClass:
		if len(re.Rune) > 0 {
			i := r.IntN(len(re.Rune)/2) * 2
			from, to := re.Rune[i], re.Rune[i+1]
			if from <= 'a' && to >= 'z' { // "anything but"
				from, to = 'a', 'z'
			}
			b.WriteRune(from + r.Int32N(to-from+1))
		}
	case syntax.OpAnyChar, syntax.OpAnyCharNotNL:
		b.WriteByte("az09 "[r.IntN(5)])
	case syntax.OpStar:
		repeat(0, -1)
	case syntax.OpPlus:
		repeat(1, -1)
	case syntax.OpQuest:
		repeat(0, 1)
	case syntax.OpRepeat:
		repeat(re.Min, re.Max)
	case syntax.OpAlternate:
		write(r, b, re.Sub[r.IntN(len(re.Sub))])
	case syntax.OpConcat, syntax.OpCapture:
		for _, sub := range re.Sub {
			write(r, b, sub)
		}
	default: // the beginning, the end, and what matches an empty text
	}
}

// place is where an attribute is written in a user: the names of the objects, then its own.
type place []string

// with returns a copy of the user with another value at a place. The objects that are not changed are shared.
func with(user map[string]any, p place, v any) map[string]any {
	if len(p) == 0 {
		out, _ := v.(map[string]any)
		return out
	}
	out := make(map[string]any, len(user)+1)
	for k, x := range user {
		out[k] = x
	}
	if len(p) > 1 {
		inner, exists := out[p[0]].(map[string]any)
		if _, gone := v.(removed); gone && !exists {
			return out
		}
		out[p[0]] = with(inner, p[1:], v)
		return out
	}
	if _, gone := v.(removed); gone {
		delete(out, p[0])
	} else {
		out[p[0]] = v
	}
	return out
}

// at reads the value at a place.
func at(user map[string]any, p place) (any, bool) {
	var v any = user
	for _, name := range p {
		object, ok := v.(map[string]any)
		if !ok {
			return nil, false
		}
		if v, ok = object[name]; !ok {
			return nil, false
		}
	}
	return v, true
}

// plainName ignores what the vendors write in several ways, like userID and user_id.
func plainName(name string) string { return strings.ToLower(strings.ReplaceAll(name, "_", "")) }

// parts splits the path of a nested attribute: "/address/city", "address.city" or "$.identity.traits['city']".
func parts(attribute string) []string {
	if !strings.ContainsAny(attribute, "/.[") {
		return []string{attribute}
	}
	separators := "/"
	if !strings.HasPrefix(attribute, "/") {
		separators = ".[]'\""
	}
	out := strings.FieldsFunc(attribute, func(c rune) bool { return strings.ContainsRune(separators, c) })
	for i := range out {
		if separators == "/" {
			out[i] = strings.NewReplacer("~1", "/", "~0", "~").Replace(out[i])
		}
	}
	if len(out) == 0 {
		return []string{attribute}
	}
	return out
}

// places knows where the users of a vendor have their attributes. It is learned from generated users, so nothing here
// depends on the vendor.
type places struct {
	byName map[string][]place
	// ids are the places whose value is different for nearly every user.
	ids []place
	// objects are the places of the objects that contain attributes. The user itself is the first.
	objects []place
	all     []place
	// fixed are the fields that are the same for every user, like the evaluator to compare with. They never change.
	fixed map[string]bool
}

const maxPlaceDepth = 4

func learnPlaces(users []map[string]any) *places {
	type seen struct {
		p      place
		values map[string]bool
		count  int
	}
	known := map[string]*seen{}
	out := &places{byName: map[string][]place{}, objects: []place{{}}, fixed: map[string]bool{}}
	objects := map[string]bool{}
	var walk func(p place, object map[string]any)
	walk = func(p place, object map[string]any) {
		for _, name := range sortedKeys(object) {
			inner := append(slices.Clone(p), name)
			key := strings.Join(inner, "\x00")
			s := known[key]
			if s == nil {
				s = &seen{p: inner, values: map[string]bool{}}
				known[key] = s
			}
			s.count++
			if child, ok := object[name].(map[string]any); ok {
				if len(inner) < maxPlaceDepth {
					objects[key] = true
					walk(inner, child)
				}
				continue
			}
			if text, ok := object[name].(string); ok {
				s.values[text] = true
			}
		}
	}
	for _, u := range users {
		walk(nil, u)
	}
	keys := sortedKeys(known)
	slices.SortStableFunc(keys, func(a, b string) int { return known[b].count - known[a].count })
	for _, key := range keys {
		s := known[key]
		if len(s.p) == 1 && s.count == len(users) && len(users) > 1 && len(s.values) == 1 && sameText(users, s.p) {
			out.fixed[s.p[0]] = true
			continue
		}
		out.all = append(out.all, s.p)
		if objects[key] {
			out.objects = append(out.objects, s.p)
		}
		name := plainName(s.p[len(s.p)-1])
		out.byName[name] = append(out.byName[name], s.p)
		if len(s.values)*2 > s.count && len(s.values) > len(users)/20+2 {
			out.ids = append(out.ids, s.p)
		}
	}
	return out
}

func sameText(users []map[string]any, p place) bool {
	first, _ := at(users[0], p)
	for _, u := range users {
		if v, _ := at(u, p); v != first {
			return false
		}
	}
	return true
}

// of gives the places where an attribute can be. kind is the object that has it, for the vendors with several.
func (ps *places) of(attribute, kind string) []place {
	const maxPlaces = 12
	var out []place
	add := func(p place) {
		if len(p) > 0 && !ps.fixed[p[0]] && len(out) < maxPlaces &&
			!slices.ContainsFunc(out, func(q place) bool { return slices.Equal(p, q) }) {
			out = append(out, p)
		}
	}
	names := parts(attribute)
	for _, p := range ps.objects {
		if kind != "" && len(p) > 0 && p[len(p)-1] == kind {
			add(append(slices.Clone(p), names...))
		}
	}
	for _, p := range ps.byName[plainName(attribute)] {
		add(p)
	}
	if strings.HasPrefix(attribute, "$") { // Flagsmith reads a path only when no attribute has this name
		for _, p := range ps.objects {
			add(append(slices.Clone(p), attribute))
		}
	}
	if len(names) > 1 {
		for _, p := range ps.byName[plainName(names[0])] {
			add(append(slices.Clone(p), names[1:]...))
		}
		for _, p := range ps.byName[plainName(names[len(names)-1])] {
			add(p)
		}
	}
	if len(out) < 3 { //nolint:mnd // an attribute that few users have: try it everywhere
		for _, p := range ps.objects {
			add(append(slices.Clone(p), names...))
			add(append(slices.Clone(p), names[len(names)-1]))
			add(append(slices.Clone(p), attribute))
		}
	}
	return out
}

func sortedKeys[T any](all ...map[string]T) []string {
	if len(all) == 1 {
		return slices.Sorted(maps.Keys(all[0]))
	}
	seen := map[string]bool{}
	for _, m := range all {
		for key := range m {
			seen[key] = true
		}
	}
	return slices.Sorted(maps.Keys(seen))
}
