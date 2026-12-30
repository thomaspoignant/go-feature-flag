package all_test

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"math/rand/v2"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/prove"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/server"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors"
)

// TestRandomEdits changes any field of the flag files of random environments, like an operator who makes a mistake. The
// service must refuse the file, or our engine and the SDK of the vendor reading our document must agree.
// MIGRATION_SEED, MIGRATION_ENVIRONMENTS, MIGRATION_EDITS (per environment) and MIGRATION_VERBOSE make a longer run.
func TestRandomEdits(t *testing.T) {
	size := func(name string, byDefault int) int {
		if n, err := strconv.Atoi(os.Getenv(name)); err == nil {
			return n
		}
		return byDefault
	}
	first, count, edits := size("MIGRATION_SEED", 0), size("MIGRATION_ENVIRONMENTS", 6), size("MIGRATION_EDITS", 100)
	for _, name := range []string{"configcat", "growthbook"} {
		t.Run(name, func(t *testing.T) {
			vendor, err := vendors.Get(name)
			require.NoError(t, err)
			ref, err := prove.Get(name)
			require.NoError(t, err)
			c := &editChecker{vendor: vendor, ref: ref, refused: map[string]int{}, accepted: map[string]int{}}
			failures := map[string]int{}
			for seed := first; seed < first+count; seed++ {
				r := rand.New(rand.NewPCG(uint64(seed), 77))
				raw := ref.RandomEnvironment(r, 5)
				file, _, err := vendor.Import(raw)
				require.NoError(t, err)
				original, err := json.Marshal(file)
				require.NoError(t, err)
				for i := range edits {
					if what, err := c.check(r, raw, original); err != nil {
						if failures[what]++; failures[what] == 1 && len(failures) <= 12 {
							t.Errorf("seed %d, edit %d: %s: %v", seed, i, what, err)
						}
					}
				}
			}
			total := func(m map[string]int) (n int) {
				for _, v := range m {
					n += v
				}
				return n
			}
			t.Logf("%d edited files used, %d refused, %d answers, %d kinds of difference", total(c.accepted),
				total(c.refused), c.answers, len(failures))
			if os.Getenv("MIGRATION_VERBOSE") != "" {
				for _, what := range slices.Sorted(maps.Keys(c.accepted)) {
					t.Logf("%6d used %6d refused  %s", c.accepted[what], c.refused[what], what)
				}
				for _, what := range slices.Sorted(maps.Keys(failures)) {
					t.Logf("%6d different  %s", failures[what], what)
				}
			}
			require.Positive(t, c.answers)
		})
	}
}

type editChecker struct {
	vendor            vendors.Vendor
	ref               prove.Reference
	refused, accepted map[string]int
	answers           int
}

// check edits the file once and gives what it changed.
func (c *editChecker) check(r *rand.Rand, raw, original []byte) (string, error) {
	var tree any
	if err := json.Unmarshal(original, &tree); err != nil {
		return "", err
	}
	e := collectPaths(tree)
	what := e.edit(r)
	if r.IntN(4) == 0 {
		what += ", then " + collectPaths(e.root).edit(r)
	}
	kind, _, _ := strings.Cut(what, " = ")
	data, err := json.Marshal(e.root)
	if err != nil {
		return kind, err
	}
	file, err := flagfile.Parse(data)
	if err != nil {
		c.refused[kind]++
		return kind, nil
	}
	if file.Source.Vendor != c.vendor.Name() {
		c.refused[kind]++
		return kind, nil
	}
	en, err := vendors.NewEngine(file)
	var payload []byte
	if err == nil {
		payload, err = c.vendor.Render(file)
	}
	if err != nil {
		c.refused[kind]++
		return kind, nil
	}
	c.accepted[kind]++
	sdk, err := c.ref.New(payload)
	if err != nil {
		return kind, fmt.Errorf("%s: the SDK cannot read the document: %w", what, err)
	}
	defer sdk.Close()
	var contexts []func(r *rand.Rand) map[string]any
	for _, document := range [][]byte{payload, raw} {
		if next, err := c.ref.Contexts(document); err == nil && usable(next) {
			contexts = append(contexts, next)
		}
	}
	for range 30 {
		user := safely(contexts[r.IntN(len(contexts))], r)
		if user == nil && c.vendor.Name() != "configcat" {
			continue
		}
		for key := range file.Flags {
			want := sdk.Evaluate(key, user)
			got := c.ref.Normalize(file, key, en.Evaluate(key, user))
			want.Value, got.Value = flagfile.Rounded(want.Value), flagfile.Rounded(got.Value)
			c.answers++
			if fmt.Sprintf("%#v", want) != fmt.Sprintf("%#v", got) {
				context, _ := json.Marshal(user)
				if len(context) > 600 {
					context = context[:600]
				}
				definition, _ := json.Marshal(file.Flags[key])
				return kind, fmt.Errorf("%s\nflag %q: the SDK answers %v, we answer %v\nuser %s\nflag %s",
					what, key, want, got, context, definition)
			}
		}
	}
	return kind, nil
}

// usable tells if a generator of users, made for the documents of the vendor, works with an edited one.
func usable(next func(r *rand.Rand) map[string]any) (ok bool) {
	defer func() { ok = recover() == nil }()
	for seed := range uint64(10) {
		next(rand.New(rand.NewPCG(seed, seed)))
	}
	return true
}

func safely(next func(r *rand.Rand) map[string]any, r *rand.Rand) (user map[string]any) {
	defer func() { _ = recover() }()
	return next(r)
}

// place is a value of the file: container is the map or the list that holds it.
type place struct {
	container any
	key       string
	index     int
	set       func(v any) // replaces the container in its own container
}

// editor changes a file as a tree. The places are listed by kind, so that the rare fields change as often as others.
type editor struct {
	root   any
	places map[string][]place
}

func collectPaths(tree any) *editor {
	e := &editor{root: tree, places: map[string][]place{}}
	e.walk(tree, "", func(v any) { e.root = v })
	return e
}

func (e *editor) walk(v any, kind string, set func(any)) {
	switch v := v.(type) {
	case map[string]any:
		for _, k := range slices.Sorted(maps.Keys(v)) {
			name := k
			for _, named := range []string{"/flags", "/segments", "/variations", "/metadata", "/original", "/otherFields"} {
				if strings.HasSuffix(kind, named) {
					name = "*"
				}
			}
			at := kind + "/" + name
			e.places[at] = append(e.places[at], place{container: v, key: k, set: set})
			if name != "*" || !strings.HasSuffix(kind, "/metadata") {
				e.walk(v[k], shorter(at), func(x any) { v[k] = x })
			}
		}
	case []any:
		at := kind + "/#"
		for i := range v {
			e.places[at] = append(e.places[at], place{container: v, index: i, set: set})
			e.walk(v[i], shorter(at), func(x any) { v[i] = x })
		}
	}
}

// shorter forgets how deep a condition is.
func shorter(kind string) string {
	for _, nested := range []string{"/all/#", "/any/#", "/not"} {
		if i := strings.Index(kind, "/if"); i >= 0 && strings.HasSuffix(kind, nested) {
			return kind[:i] + "/if/nested"
		}
	}
	return kind
}

// names are the fields of a flag file, and the ones that a dialect may read in "extra".
var names = []string{ //nolint:gochecknoglobals
	"all", "any", "not", "op", "contextKind", "attribute", "values", "negate", "split", "extra", "name", "kind", "if",
	"flag", "variation", "onMiss", "method", "salt", "seed", "buckets", "weight", "rules", "exclude", "variations",
	"variationOrder", "disable", "offVariation", "requires", "targeting", "defaultRule", "metadata", "segments", "type",
}

var texts = []string{ //nolint:gochecknoglobals
	"", "$ne", "$eq", "$exists", "$notInGroup", "$and", "$not", "$future", "eq", "ne", "in", "nin", "exists", "gt", "id",
	"always", "never", "invalid", "unknown:99", "unknown:1", "equals", "isOneOf", "numberLess", "isInSegment",
	"flagEquals", "gate",
	"experiment", "percentage", "next", "off", "default", "v1", "v2", "a.b", "0", "1", "null", "{}", "[]",
	`{"a":1}`, "condition",
	"values", "list", "remote", "contextualBandit", "bool", "string", "int", "double", "features", "Features",
	"savedGroups", "SavedGroups", "experiments", "encryptedFeatures", "p", "s", "f", "P", "true", "é",
}

// operators of the two dialects.
var operators = strings.Fields(`is isIgnoreCase eq ne 
	lt lte gt gte veq vne vgt vgte vlt vlte in nin ini nini exists type
	inGroup notInGroup regex regexi size elemMatch all savedGroup prerequisite inRange never invalid not and or nor alli
	savedGroups always isInSegment isNotInSegment flagEquals flagNotEquals isOneOf isNotOneOf containsAnyOf
	notContainsAnyOf semverIsOneOf semverIsNotOneOf semverLess semverLessOrEquals semverGreater semverGreaterOrEquals
	numberEquals numberNotEquals numberLess numberLessOrEquals numberGreater numberGreaterOrEquals isOneOfHashed
	isNotOneOfHashed dateBefore dateAfter equalsHashed notEqualsHashed startsWithAnyOfHashed notStartsWithAnyOfHashed
	endsWithAnyOfHashed notEndsWithAnyOfHashed arrayContainsAnyOfHashed arrayNotContainsAnyOfHashed equals notEquals
	startsWithAnyOf notStartsWithAnyOf endsWithAnyOf notEndsWithAnyOf arrayContainsAnyOf arrayNotContainsAnyOf unknown:0
	unknown:5 unknown:36 unknown:300 unknown:x`) //nolint:gochecknoglobals

func randomValue(r *rand.Rand, depth int) any {
	switch r.IntN(11) {
	case 0:
		return nil
	case 1:
		return r.IntN(2) == 0
	case 2:
		return float64(r.IntN(200) - 50)
	case 3:
		return []any{0.5, 1.5, 1e21, -0.25, 12345678901234567.0}[r.IntN(5)]
	case 4, 5, 6:
		return texts[r.IntN(len(texts))]
	case 7, 8:
		out := []any{}
		for range r.IntN(3) {
			if depth < 2 {
				out = append(out, randomValue(r, depth+1))
			}
		}
		return out
	default:
		out := map[string]any{}
		for range r.IntN(3) {
			if depth < 2 {
				out[names[r.IntN(len(names))]] = randomValue(r, depth+1)
			}
		}
		return out
	}
}

func clone(v any) any {
	raw, _ := json.Marshal(v)
	var out any
	_ = json.Unmarshal(raw, &out)
	return out
}

// other gives the value of another place of the same field: most of these edits are valid.
func (e *editor) other(r *rand.Rand, kind string) any {
	field := kind[strings.LastIndex(kind, "/")+1:]
	var all []place
	for _, k := range slices.Sorted(maps.Keys(e.places)) {
		if k[strings.LastIndex(k, "/")+1:] == field && (field != "*" && field != "#" || k == kind) {
			all = append(all, e.places[k]...)
		}
	}
	return clone(all[r.IntN(len(all))].value())
}

func (p place) value() any {
	if m, ok := p.container.(map[string]any); ok {
		return m[p.key]
	}
	return p.container.([]any)[p.index] //nolint:forcetypeassert,errcheck // a map or a list
}

//nolint:gocyclo,cyclop // a flat list of edits
func (e *editor) edit(r *rand.Rand) string {
	kinds := slices.Sorted(maps.Keys(e.places))
	if len(kinds) == 0 {
		return "nothing left"
	}
	kind := kinds[r.IntN(len(kinds))]
	p := e.places[kind][r.IntN(len(e.places[kind]))]
	was := p.value()
	show := func(action string, v any) string {
		text, _ := json.Marshal(v)
		before, _ := json.Marshal(was)
		return fmt.Sprintf("%s %s = %.300s, was %.300s", action, kind, text, before)
	}
	put := func(v any) {
		if m, ok := p.container.(map[string]any); ok {
			m[p.key] = v
		} else {
			p.container.([]any)[p.index] = v //nolint:forcetypeassert,errcheck // a map or a list
		}
	}
	action := r.IntN(12)
	if p.key == "op" && action < 9 {
		v := operators[r.IntN(len(operators))]
		if r.IntN(4) == 0 {
			v = "$" + v
		}
		put(v)
		return show("operator", v)
	}
	if object, ok := p.container.(map[string]any); ok {
		switch action {
		case 0, 1:
			delete(object, p.key)
			return show("remove", nil)
		case 2:
			name := names[r.IntN(len(names))]
			if r.IntN(3) == 0 {
				name = texts[r.IntN(len(texts))]
			}
			v := randomValue(r, 0)
			if places := e.places[kind[:strings.LastIndex(kind, "/")+1]+name]; r.IntN(2) == 0 && len(places) > 0 {
				v = clone(places[0].value())
			}
			object[name] = v
			return show("add near", map[string]any{name: v})
		case 3:
			name := texts[r.IntN(len(texts))]
			delete(object, p.key)
			object[name] = was
			return show("rename", name)
		}
	} else {
		list := p.container.([]any) //nolint:forcetypeassert,errcheck // a map or a list
		switch action {
		case 0:
			p.set(slices.Delete(slices.Clone(list), p.index, p.index+1))
			return show("remove", nil)
		case 1:
			v := e.other(r, kind)
			p.set(append(slices.Clone(list), v))
			return show("append to", v)
		case 2:
			v := randomValue(r, 0)
			p.set(slices.Insert(slices.Clone(list), p.index, v))
			return show("insert in", v)
		case 3:
			j := r.IntN(len(list))
			list[p.index], list[j] = list[j], list[p.index]
			return show("swap in", j)
		}
	}
	switch text, isText := was.(string); {
	case action < 8:
		v := e.other(r, kind)
		put(v)
		return show("other", v)
	case isText && action < 10:
		v := []string{
			"$" + text, strings.ToUpper(text), " " + text, strings.TrimPrefix(text, "$"), "$" + texts[r.IntN(len(texts))],
			texts[r.IntN(len(texts))],
		}[r.IntN(6)]
		put(v)
		return show("text", v)
	}
	if n, ok := was.(float64); ok && action < 10 {
		v := []float64{n + 1, -n, n / 2, n * 1.1, 0, 1, 0.5}[r.IntN(7)]
		put(v)
		return show("number", v)
	}
	if b, ok := was.(bool); ok && action < 11 {
		put(!b)
		return show("switch", !b)
	}
	v := randomValue(r, 0)
	put(v)
	return show("set", v)
}

// TestDecryptionKey checks that a key that would do nothing, or would not work, stops the service.
func TestDecryptionKey(t *testing.T) {
	const key = "MDEyMzQ1Njc4OWFiY2RlZg==" // 0123456789abcdef
	for _, name := range vendors.Names() {
		t.Run(name, func(t *testing.T) {
			build := func(key string) error {
				_, err := server.New(&server.Config{Environments: []server.EnvironmentConfig{
					{Name: "production", Vendor: name, DecryptionKey: key},
				}}, slog.New(slog.DiscardHandler))
				return err
			}
			require.NoError(t, build(""))
			if name == "growthbook" {
				require.NoError(t, build(key))
				require.ErrorContains(t, build("wrong"), "invalid decryptionKey")
				return
			}
			require.ErrorContains(t, build(key), "decryptionKey is not possible")
		})
	}
}
