//nolint:goconst,prealloc // generated documents: names read best in place, and null is not an empty list
package configcat

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"slices"
	"strconv"
)

type obj = map[string]any

// The values used by the random environments. Hashed conditions cannot be read back from a document, so the random
// users also use these values.
var ( //nolint:gochecknoglobals
	emails    = []any{"ann@corp.com", "bob@corp.com", "zoé@example.fr", "", "admin", "x_y@corp.com"}
	countries = []any{"FR", "US", "Côte d'Ivoire", "fr", ""}
	plans     = []any{"free", "pro", "free, pro", "42", "42.5", "[\"dev\"]", " pro ", ""}
	versions  = slices.Concat([]any{"1.2.3", " 1.2.3 ", "1.2.3+build.5", "2.0.0-rc.9", "2.0.0-rc.10", "2.0.0-alpha.beta",
		"2.0.0", "2.0.0-rc.9.1", "2.0.0-9"}, invalidVersions)
	invalidVersions = []any{"1.2", "v1.2.3", "01.2.3", "1.2.3-", "", "2.0.0-01", "18446744073709551616.0.0"}
	numbers         = []any{-1.0, 0.0, 17.99, 18.0, 42.0, 42.5, 1e21, 0.1 + 0.2, 123456789012345680.0}
	numberTexts     = []any{"18", " 42 ", "42,5", "1e3", "abc", "NaN", "Infinity", "-Infinity", "0x10", "1e999", ""}
	dates           = []any{1.7e9, 1700000000.123, "1700000000", 0.0, "2024-01-01"}
	tags            = []any{"dev", "admin", "<b>&", "é", "42", ""}
)

func identifier(r *rand.Rand) string { return "user-" + strconv.Itoa(r.IntN(200)) }

type generator struct {
	r     *rand.Rand
	salt  string
	flags []string
	types []int
	names []string
	sites int
	large bool // whole numbers that a float64 cannot hold: the JS SDK refuses the whole document
}

// RandomEnvironment implements prove.Reference.
func (Reference) RandomEnvironment(r *rand.Rand, count int) []byte {
	g := &generator{r: r, salt: fmt.Sprintf("%x=", r.Uint64()), large: r.IntN(20) == 0}
	for i := range count {
		g.flags = append(g.flags, fmt.Sprintf("flag-%d", i))
		g.types = append(g.types, r.IntN(4))
	}
	preferences := obj{"u": "http://localhost", "r": 0, "s": g.salt}
	if g.chance(30) {
		preferences = nil
		g.salt = ""
	}
	segments := []any{}
	for i := range 1 + count/3 {
		name := fmt.Sprintf("s%d", i)
		g.names = append(g.names, name)
		list := []any{}
		for range r.IntN(3) + min(1, g.r.IntN(20)) {
			list = append(list, g.userCondition(name))
		}
		segments = append(segments, obj{"n": name, "r": list})
	}
	settings := obj{}
	for i, key := range g.flags {
		settings[key] = g.setting(i, key)
	}
	doc := obj{"s": segments, "f": settings}
	if preferences != nil {
		doc["p"] = preferences
	}
	data, err := json.Marshal(doc)
	if err != nil {
		return []byte(`{"f":{}}`)
	}
	return data
}

func pick[T any](g *generator, list ...T) T { return list[g.r.IntN(len(list))] }

func (g *generator) chance(oneIn int) bool { return g.r.IntN(oneIn) == 0 }

// value gives one of the few values of a type, so that prerequisites are often met.
func (g *generator) value(t int) obj {
	if g.chance(400) {
		return pick(g, obj{}, obj{"i": 5}, obj{"d": 5}, obj{"s": "other", "b": true})
	}
	switch t {
	case 0:
		return obj{"b": g.chance(2)}
	case 1:
		return obj{"s": pick(g, "red", "green", "a text with spaces", "", "true")}
	case 2:
		if g.large {
			return obj{"i": pick(g, 1<<53-1, 1<<53, 1<<53+1)}
		}
		return obj{"i": pick(g, 1, 2, -3, 1<<53-1)}
	}
	return obj{"d": pick[any](g, 1, 2.5, -3, 1e21, 1<<53+1)}
}

func (g *generator) served(t int) obj {
	g.sites++
	out := obj{"v": g.value(t)}
	if !g.chance(20) {
		out["i"] = fmt.Sprintf("%08x", g.sites)
	}
	return out
}

func (g *generator) setting(i int, key string) obj {
	t := g.types[i]
	s := g.served(t)
	s["t"] = t
	if g.chance(100) {
		s["t"] = pick(g, -1, 9, 0)
	}
	if g.chance(2) {
		s["a"] = pick(g, "Email", "Country", "Plan", "Age", "Tags", "Version", "Identifier")
		if g.chance(12) {
			s["a"] = pick(g, "Missing", "Vip", "")
		}
	}
	var rules []any
	for range g.r.IntN(5) {
		rule := obj{}
		if !g.chance(100) {
			rule["c"] = g.conditions(i, key)
		}
		switch {
		case g.chance(200):
		case g.chance(3):
			rule["p"] = g.options(t)
		default:
			rule["s"] = g.served(t)
			if g.chance(200) {
				rule["p"] = g.options(t)
			}
		}
		rules = append(rules, rule)
	}
	if rules != nil {
		s["r"] = rules
	}
	if g.chance(3) {
		s["p"] = g.options(t)
	}
	return s
}

func (g *generator) options(t int) []any {
	var out []any
	left := 100
	n := 2 + g.r.IntN(3)
	for i := range n {
		share := g.r.IntN(left + 1)
		if i == n-1 && !g.chance(10) {
			share = left
		}
		left -= share
		o := g.served(t)
		o["p"] = share
		out = append(out, o)
	}
	return out
}

func (g *generator) comparator() int {
	if g.chance(200) {
		return 2
	}
	return g.r.IntN(2)
}

func (g *generator) conditions(i int, key string) []any {
	var out []any
	for range 1 + g.r.IntN(2) {
		switch {
		case g.chance(400):
			out = append(out, obj{})
		case g.chance(5):
			out = append(out, obj{"s": obj{"s": g.r.IntN(len(g.names)), "c": g.comparator()}})
		case i > 0 && g.chance(4):
			p := g.r.IntN(i) // no cycle, most of the time
			if g.chance(20) {
				p = g.r.IntN(len(g.flags))
			}
			c := obj{"f": g.flags[p], "c": g.comparator(), "v": g.value(g.types[p])}
			if g.chance(40) {
				c["v"] = g.value(g.r.IntN(4))
			}
			if g.chance(150) {
				c["f"] = "missing"
			}
			out = append(out, obj{"p": c})
		default:
			out = append(out, obj{"u": g.userCondition(key)})
		}
	}
	return out
}

func hashed(value, salt, scope string) string {
	h := sha256.Sum256([]byte(value + salt + scope))
	return hex.EncodeToString(h[:])
}

//nolint:funlen // one case per family of comparators; the order of the draws must not change
func (g *generator) userCondition(scope string) obj {
	type family struct {
		comparators []int
		attributes  []string
		values      []any
	}
	text := family{[]int{0, 1, 2, 3, 16, 17, 20, 21, 22, 23, 24, 25, 28, 29, 30, 31, 32, 33}, nil, nil}
	switch g.r.IntN(5) {
	case 0:
		text.attributes = []string{"Identifier"}
		for range 60 {
			text.values = append(text.values, identifier(g.r))
		}
	case 1:
		text.attributes, text.values = []string{"Email"}, emails
	case 2:
		text.attributes, text.values = []string{"Country"}, countries
	case 3:
		text.attributes, text.values = []string{"Plan"}, plans
	case 4:
		text.attributes = []string{"Age", "Tags", "Vip"}
		text.values = []any{"18", "42.5", "1e+21", "0.3", "true", `["dev"]`, `["<b>&","é"]`, `[]`, "1"}
	}
	f := text
	switch g.r.IntN(7) {
	case 0:
		f = family{[]int{4, 5, 6, 7, 8, 9}, []string{"Version"}, versions}
	case 1:
		f = family{[]int{10, 11, 12, 13, 14, 15}, []string{"Age"}, numbers}
	case 2:
		f = family{[]int{18, 19}, []string{"Signup"}, []any{1.7e9, 1.8e9, 1.6e9, 1700000000.123}}
	case 3:
		f = family{[]int{26, 27, 34, 35}, []string{"Tags"}, tags}
	}
	if g.chance(30) {
		f.attributes = []string{"Plan"}
	}
	c := pick(g, f.comparators...)
	if g.chance(500) {
		return obj{"a": pick(g, f.attributes...), "c": pick(g, 36, 255), "s": "x"}
	}
	out := obj{"a": pick(g, f.attributes...), "c": c}
	if g.chance(300) {
		return out
	}
	hide := func(s string) string { return s }
	switch c {
	case 16, 17, 20, 21, 26, 27:
		hide = func(s string) string { return hashed(s, g.salt, scope) }
	case 22, 23, 24, 25:
		start := c < 24
		hide = func(s string) string { return g.slice(s, start, scope) }
	case 2, 3, 30, 31, 32, 33:
		hide = func(s string) string { return g.part(s, c >= 30, c < 32) }
	}
	switch c {
	case 10, 11, 12, 13, 14, 15, 18, 19:
		out["d"] = pick(g, f.values...)
	case 6, 7, 8, 9, 20, 21, 28, 29:
		s, _ := pick(g, f.values...).(string)
		if c < 10 && slices.Contains(invalidVersions, any(s)) && !g.chance(10) {
			s = "2.0.0-rc.9"
		}
		out["s"] = hide(s)
	default:
		list := []string{}
		for range 1 + g.r.IntN(4) {
			s, _ := pick(g, f.values...).(string)
			if (c == 4 || c == 5) && slices.Contains(invalidVersions, any(s)) && !g.chance(10) {
				s = "1.2.3" // one invalid version makes the whole condition useless
			}
			list = append(list, hide(s))
		}
		if g.chance(100) {
			list = pick(g, []string{}, []string{"zz_zz"}, []string{"3_"}, []string{"ABCDEF"})
		}
		out["l"] = list
	}
	return out
}

// part takes a piece of a text: its start or its end when edge is set, else anything.
func (g *generator) part(s string, edge, start bool) string {
	n := g.r.IntN(len(s) + 1)
	if n == 0 && !g.chance(8) {
		n = 2 // the empty text matches everybody
	}
	switch {
	case edge && start:
		return string([]rune(s)[:min(n, len([]rune(s)))])
	case edge:
		runes := []rune(s)
		return string(runes[len(runes)-min(n, len(runes)):])
	}
	runes := []rune(s)
	from := g.r.IntN(len(runes) + 1)
	return string(runes[from:min(len(runes), from+n)])
}

func (g *generator) slice(s string, start bool, scope string) string {
	p := g.part(s, true, start)
	return strconv.Itoa(len(p)) + "_" + hashed(p, g.salt, scope)
}
