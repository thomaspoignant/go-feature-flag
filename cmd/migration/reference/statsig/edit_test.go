package statsig_test

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"math"
	"math/rand/v2"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/prove"
	reference "github.com/thomaspoignant/go-feature-flag/cmd/migration/reference/statsig"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/server"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors/statsig"
)

// nodeEnv is the directory where the packages for Node.js are installed (npm install statsig-node
// @statsig/statsig-node-core), and pythonEnv the python3 that has the others (pip install statsig
// statsig-python-core). Without them, only the Go SDK is compared.
const (
	nodeEnv   = "MIGRATION_STATSIG_NODE"
	pythonEnv = "MIGRATION_STATSIG_PYTHON"
)

type object = map[string]any

// place is a value of a flag file, and what replaces or removes it.
type place struct {
	value  any
	set    func(v any)
	remove func()
}

// editor changes a flag file as its owner could. The places are listed by kind, like "/flags/*/targeting/#/if/op", so
// that the rare fields change as often as the others.
type editor struct {
	r      *rand.Rand
	places map[string][]place
}

func (e *editor) walk(v any, kind string, replace func(any)) {
	add := func(at string, p place) { e.places[at] = append(e.places[at], p) }
	switch v := v.(type) {
	case object:
		for _, k := range slices.Sorted(maps.Keys(v)) {
			name := k
			for _, named := range []string{"/flags", "/segments", "/variations", "/original", "/fields"} {
				if strings.HasSuffix(kind, named) {
					name = "*"
				}
			}
			set := func(x any) { v[k] = x }
			add(kind+"/"+name, place{v[k], set, func() { delete(v, k) }})
			e.walk(v[k], kind+"/"+name, set)
		}
	case []any:
		if strings.HasSuffix(kind, "/all") {
			kind = strings.TrimSuffix(kind, "/all") // with the rules that have only one condition
		} else {
			kind += "/#"
		}
		for i := range v {
			set := func(x any) { v[i] = x }
			add(kind, place{v[i], set, func() { replace(slices.Delete(slices.Clone(v), i, i+1)) }})
			e.walk(v[i], kind, set)
		}
	}
}

func one[T any](r *rand.Rand, list ...T) T { return list[r.IntN(len(list))] }

func clone(v any) any {
	data, _ := json.Marshal(v)
	var out any
	_ = json.Unmarshal(data, &out)
	return out
}

// Values that mean something for Statsig, or that look like they do.
var editTexts = map[string][]string{ //nolint:gochecknoglobals
	"op": {
		"any", "none", "any_case_sensitive", "none_case_sensitive", "str_starts_with_any", "str_ends_with_any",
		"str_contains_any", "str_contains_none", "array_contains_any", "array_contains_none", "array_contains_all",
		"not_array_contains_all", "gt", "gte", "lt", "lte", "version_gt", "version_gte", "version_lt", "version_lte",
		"version_eq", "version_neq", "str_matches", "eq", "neq", "before", "after", "on", "in_segment_list",
		"not_in_segment_list", "hashed_id", "pass_gate", "fail_gate", "gate_off", "ANY", "unknown", "and", "",
	},
	"contextKind": {
		"", "user_field", "ip_based", "ua_based", "environment_field", "current_time", "user_bucket", "unit_id", "target_app",
		"public", "pass_gate", "user", "unknown", "UNIT_ID",
	},
	"attribute": {
		"userID", "UserID", "userid", "user_id", "stableID", "stableid", "companyID", "companyid", "email", "Email", "country",
		"ip", "ip_address", "userAgent", "user_agent", "appVersion", "appversion", "app_version", "locale", "plan", "Plan",
		"age", "tags", "signup", "version", "os_name", "browser_version", "tier", "Tier", "custom field", "", "nobody",
	},
	"method": {"statsig-percentage", "statsig-user-bucket", "statsig-autotune", "random", ""},
	"onMiss": {"", "off", "default", "next"},
	"entity": {"", "feature_gate", "dynamic_config", "experiment", "layer", "segment", "holdout", "unknown"},
	"flag":   {"config:item-0", "config:item-1", "gate:item-0", "config:nope", "layer:item-0", "item-0", ""},
	"": {
		"", "x", "on", "off", "default", "item-0", "item-1", "nope", "FR", "pro", "42", "1.2.3", "2", "true", "null", "^a",
		"2020-09-13T12:26:40Z", "production", "0", "beta", "vip", "Control", "disabled",
	},
}

var editNames = strings.Fields(`all any not op contextKind attribute values negate split extra name kind if
	flag variation onMiss method salt seed buckets weight rules exclude variations variationOrder disable offVariation
	requires targeting defaultRule metadata id groupName idType entity explicitParameters isActive hasSharedParams
	targetAppIDs forwardAllExposures useNewLayerEval version isExperimentGroup isControlGroup samplingRate notAList
	disabledInStatsig original asImported fields hiddenAutotunes app_id layers sampleRate higherIsBetter trained stats
	default_environment overrides override_rules targetValue operator returnValue passPercentage
	enabled`) //nolint:gochecknoglobals

func (e *editor) value(field string) any {
	if list, ok := editTexts[field]; ok && field != "" && e.r.IntN(5) > 0 {
		return one(e.r, list...)
	}
	switch n := e.r.IntN(12); {
	case n < 4:
		return one(e.r, editTexts[""]...)
	case n < 7:
		return one(e.r, 0.0, 1.0, 5.0, 50.0, 100.0, 33.33, 101.0, -1.0, 0.004, 500.0, 1600000000.0, 1600000000000.0, 18.0)
	case n < 8:
		return e.r.IntN(2) == 0
	case n < 9:
		return nil
	case n < 11:
		out := []any{}
		for range e.r.IntN(3) {
			out = append(out, e.value(""))
		}
		return out
	}
	return one[any](e.r, object{}, object{"x": 1.0}, object{"op": "any", "attribute": "plan", "values": []any{"pro"}},
		object{"op": "pass_gate", "values": []any{"item-0"}}, object{"variation": "on"}, object{"variation": "default"},
		object{"id": "x"}, object{"disabledInStatsig": true})
}

// other copies the value of the same field elsewhere in the file: most of these edits are valid.
func (e *editor) other(field string) any {
	var all []place
	for _, k := range slices.Sorted(maps.Keys(e.places)) {
		if k[strings.LastIndex(k, "/")+1:] == field {
			all = append(all, e.places[k]...)
		}
	}
	if len(all) == 0 {
		return e.value(field)
	}
	return clone(one(e.r, all...).value)
}

// edit changes one place, and says what it did.
func (e *editor) edit(file any) string {
	e.places = map[string][]place{}
	e.walk(file, "", func(any) {})
	for _, k := range []string{"/source", "/source/vendor", "/formatVersion"} {
		delete(e.places, k)
	}
	if e.r.IntN(4) == 0 {
		if what := e.usual(file); what != "" {
			return what
		}
	}
	kind := one(e.r, slices.Sorted(maps.Keys(e.places))...)
	p := one(e.r, e.places[kind]...)
	field := kind[strings.LastIndex(kind, "/")+1:]
	did := func(what string, v any) string {
		return fmt.Sprintf("%s %s = %.200s, was %.200s", what, kind, text(v), text(p.value))
	}
	n := e.r.IntN(12)
	if m, ok := p.value.(object); ok && n < 6 {
		name := one(e.r, editNames...)
		if n < 3 {
			name = one(e.r, append(slices.Sorted(maps.Keys(m)), name)...)
		}
		v := one(e.r, e.value, e.other)(name)
		was := text(m[name])
		m[name] = v
		return fmt.Sprintf("field %q of %s = %.200s, was %.200s", name, kind, text(v), was)
	}
	if list, ok := p.value.([]any); ok && n < 8 {
		v := e.value("")
		if len(list) > 0 && n < 5 {
			v = clone(one(e.r, list...))
		}
		if n == 7 {
			v = e.other("#")
		}
		p.set(slices.Insert(slices.Clone(list), e.r.IntN(len(list)+1), v))
		return did("added in", v)
	}
	switch {
	case n < 3:
		p.remove()
		return did("removed", nil)
	case n < 7:
		v := e.other(field)
		p.set(v)
		return did("copied", v)
	}
	v := e.value(field)
	if x, ok := p.value.(float64); ok && n < 11 {
		v = x + one(e.r, 1.0, -1.0, 0.5, 10.0)
	}
	p.set(v)
	return did("replaced", v)
}

// usual does what people do the most: serve a variation to everybody, or write a regular expression.
func (e *editor) usual(file any) string {
	flags, _ := file.(object)["flags"].(object)
	if len(flags) == 0 {
		return ""
	}
	key := one(e.r, slices.Sorted(maps.Keys(flags))...)
	f, _ := flags[key].(object)
	variations, _ := f["variations"].(object)
	if len(variations) == 0 {
		return ""
	}
	name := one(e.r, slices.Sorted(maps.Keys(variations))...)
	rules, _ := f["targeting"].([]any)
	n := e.r.IntN(6)
	if n > 1 && len(rules) == 0 {
		n = 0
	}
	switch n {
	case 0:
		f["defaultRule"] = object{"variation": name}
		return "defaultRule for everybody = " + name + " of " + key
	case 1:
		f["defaultRule"] = object{"split": object{"method": "statsig-percentage", "attribute": "userID", "salt": "x",
			"buckets": []any{object{"variation": name, "weight": 40.0}}}}
		return "defaultRule for some = " + name + " of " + key
	}
	rule, _ := one(e.r, rules...).(object)
	if n == 2 {
		delete(rule, "split")
		delete(rule, "flag")
		rule["variation"] = name
		return "rule without split = " + name + " of " + key
	}
	c := object{"op": "str_matches", "attribute": one(e.r, "word", "email", "locale"), "values": []any{randomPattern(e.r)}}
	switch e.r.IntN(8) {
	case 0:
		c["attribute"], c["contextKind"] = "tier", "environment_field"
	case 1:
		c["attribute"], c["contextKind"] = "stableID", "unit_id"
	case 2:
		c["attribute"], c["contextKind"] = "country", "ip_based"
	}
	rule["if"] = c
	if e.r.IntN(3) == 0 {
		present := object{"op": "str_contains_any", "attribute": c["attribute"], "values": []any{""}}
		rule["if"] = object{"all": []any{present, c}}
	}
	return "regular expression = " + text(rule["if"]) + " of " + key
}

func randomPattern(r *rand.Rand) string {
	if r.IntN(2) == 0 {
		return one(r, patterns...)
	}
	out := ""
	for range 1 + r.IntN(5) {
		out += one(r, patternParts...)
	}
	return out
}

//nolint:gochecknoglobals
var (
	patterns = []string{
		".", ".*", `^\w+$`, "[^a]", "pro|", `\d+`, `^\S+@\S+$`, `@corp\.com$`, `\bpro\b`, "p{,3}", "[]a]", "[a&&b]", `\<`, `[\d-x]`,
		`\x{41}`, `(?i)^pro`, `(?i)k|s`, `[[:alpha:]]+`, `\pL`, `\p{Greek}`, "^$", "u", "null", "^und", "l$", `[\w.-]+`, `[^\w]`, `[^\W]`,
		`^[a-z-9]$`, `\Apro\z`, `(?s)^.$`, "(?m)^a$", `(?P<name>a)\-b`, `a\/b`, `\@`, `\#`, `\ `, "(a|b)*c?", "[😀a]", "😀+", "^.$", "[é-ü]",
		`^.{1,3}$`, `[\s_]`, `\x00`, "[^&~-]", "a{2}", "(?U)a+", `\Qa.b\E`, `[+--]`, `[\]\[]`, "^(a|ab)$", "(?i)É", "x*", "(|a)b", `\101`,
	}
	patternParts = []string{
		"a", "b", "é", "1", ".", `\w`, `\d`, `\s`, `\W`, `\D`, "[^a]", `[\w-]`, `[\d-x]`, "[a&&b]", "[]a]", "[^]a]", `\-`, `\.`, "{,3}", "{2}",
		"?", "*", "+", "(?:a|b)", "|", "^", "$", " ", "/", "#", "&", "~", "-", "<", "(?i)k", "[a-c]", "_", "(1)", "[[]", "[~~]", "[a--b]",
	}
	words = []string{
		"abc", "é", "É", "null", "undefined", "pro", "pro plan", "a-b", "1", "\u0661", "\u00a0", "a b", "x", "\u212a", "\u017f", "&", "p{,3}",
		"]a]", "<", "A", "_", "-", "ab1_é", "user@corp.com", "ppp", "a\tb", "\v", "\r", "a.b", "ab", "aa", "a/b", "#", "[", "~", "K", "k", "α",
		"😀", "a😀", "a\n", "a\nb", "\n", "\u2028", "None",
	}
)

func text(v any) string {
	data, _ := json.Marshal(v)
	return string(data)
}

type sdk struct {
	name string
	ask  func(any) [][][][]any
}

// startSDK runs a script of testdata, which compares nothing: it only prints the answers of an official SDK.
func startSDK(t *testing.T, name, command string, args ...string) sdk {
	t.Helper()
	cmd := exec.Command(command, args...)
	cmd.Stderr = os.Stderr
	cmd.Env = append(os.Environ(), "NO_PROXY=127.0.0.1", "no_proxy=127.0.0.1")
	in, err := cmd.StdinPipe()
	require.NoError(t, err)
	pipe, err := cmd.StdoutPipe()
	require.NoError(t, err)
	require.NoError(t, cmd.Start())
	out := bufio.NewReader(pipe)
	t.Cleanup(func() {
		_ = in.Close()
		_, _ = io.Copy(io.Discard, out)
		_ = cmd.Wait()
	})
	return sdk{name, func(q any) [][][][]any {
		_, err := in.Write([]byte(text(q) + "\n"))
		require.NoError(t, err)
		line, err := out.ReadBytes('\n')
		require.NoError(t, err, "%s has stopped", name)
		var answers [][][][]any
		require.NoError(t, json.Unmarshal(line, &answers), name)
		return answers
	}}
}

// version is a flag file, the one that Statsig gave or an edited one.
type version struct {
	Key   string   `json:"key"`
	Flags []string `json:"flags"`
	Users []object `json:"users"`
	edit  string   // empty when it is not edited
	file  *flagfile.File
	ours  [][]any         // by user and flag
	odd   map[string]bool // see sealed
}

type checker struct {
	t       *testing.T
	sdks    []sdk
	count   map[string]int
	refused map[string]int
	kinds   map[string]int // the differences, by field
	waiting []*version
}

const notCompared = "not compared"

// load gives a version that the service accepts, with its answers, compared to the ones of the Go SDK.
func (c *checker) load(r *rand.Rand, data []byte, contexts ...[]byte) (*version, error) {
	file, err := flagfile.Parse(data)
	if err != nil {
		return nil, err
	}
	en, err := vendors.NewEngine(file)
	if err != nil {
		return nil, err
	}
	document, err := statsig.Vendor{}.Render(file)
	if err != nil {
		return nil, err
	}
	ref := reference.Reference{}
	v := &version{file: file, Flags: slices.Sorted(maps.Keys(file.Flags)), odd: map[string]bool{}}
	official, err := ref.New(document)
	require.NoError(c.t, err, "the Go SDK refuses the document")
	defer official.Close()
	for i := range 24 {
		next, err := ref.Contexts(append(contexts, document)[i%(len(contexts)+1)])
		require.NoError(c.t, err)
		user := ordinary(next(r))
		if user == nil {
			continue
		}
		if custom, _ := user["custom"].(object); custom != nil && r.IntN(4) > 0 {
			custom["word"] = one(r, words...)
		}
		var ours []any
		for _, key := range v.Flags {
			a := en.Evaluate(key, user)
			got, want := ref.Normalize(file, key, a), official.Evaluate(key, user)
			if strings.HasPrefix(key, "autotune:") && random(file.Flags[key], a.InExperiment) {
				ours = append(ours, notCompared)
				continue
			}
			c.count["go: answers"]++
			if text(want) != text(got) {
				c.t.Errorf("flag %q: the Go SDK gives %s, the service %s\nuser %s\nflag %s", key, text(want), text(got),
					text(user), text(file.Flags[key]))
				return nil, nil //nolint:nilnil // the test has failed
			}
			ours = append(ours, got.Value)
		}
		v.Users, v.ours = append(v.Users, user), append(v.ours, ours)
	}
	return v, nil
}

// random finds the autotunes that have no score to compare, and the users who explore.
func random(f *flagfile.Flag, explores bool) bool {
	return explores || f.DefaultRule != nil && !strings.Contains(text(f.DefaultRule), `"weights`)
}

// ordinary leaves out what the SDKs do not read alike in a user, whatever the flags are: the import warns about it, see
// vendors/statsig/core.go. A user without any id is one of these cases.
func ordinary(u object) object {
	ids, _ := u["customIDs"].(object)
	if id, _ := u["userID"].(string); id == "" {
		return nil
	}
	for k, v := range ids {
		if v == "" || v == nil || k != strings.ToLower(k) && ids[strings.ToLower(k)] != nil {
			delete(ids, k)
		}
	}
	for k, v := range u {
		if v == "" {
			delete(u, k)
		}
	}
	if v, _ := u["appVersion"].(string); !isVersion(v) {
		delete(u, "appVersion")
	}
	for _, name := range []string{"custom", "privateAttributes"} {
		attributes, _ := u[name].(object)
		for k, v := range attributes {
			lower := strings.ToLower(k)
			if slices.Contains([]string{"email", "country", "locale", "userid", "user_id", "ip", "useragent", "appversion",
				"app_version", "user_agent", "ip_address", "ipaddress"}, lower) {
				delete(attributes, k) // it has the name of a field of the user
				continue
			}
			switch x := v.(type) {
			case string:
				if _, err := strconv.ParseFloat(x, 64); err == nil && !isVersion(x) || x == "" || lower == "signup" {
					delete(attributes, k)
				}
			case float64:
				if x > 1e8 && x < 1e11 {
					attributes[k] = x * 1000 // in milliseconds
				}
			case []any:
				attributes[k] = slices.DeleteFunc(x, func(v any) bool { s, _ := v.(string); return s == "" })
			default:
				delete(attributes, k)
			}
		}
	}
	return u
}

func isVersion(s string) bool {
	return s != "" && strings.Trim(s, "0123456789.") == "" && !strings.HasPrefix(s, ".") && !strings.Contains(s, "..") &&
		!strings.HasSuffix(s, ".")
}

// compare asks the other SDKs, connected to the service.
func (c *checker) compare() {
	t := c.t
	t.Helper()
	list := c.waiting
	c.waiting = nil
	if len(list) == 0 || len(c.sdks) == 0 {
		return
	}
	dir := t.TempDir()
	var config strings.Builder
	config.WriteString("environments:\n")
	for i, v := range list {
		v.Key = fmt.Sprintf("secret-%d", i)
		path := filepath.Join(dir, v.Key+".yaml")
		require.NoError(t, v.file.Save(path))
		fmt.Fprintf(&config, "  - {name: e%d, vendor: statsig, serverKeys: [%s], file: %s}\n", i, v.Key, path)
	}
	path := filepath.Join(dir, "migration.yaml")
	require.NoError(t, os.WriteFile(path, []byte(config.String()), 0o600))
	cfg, err := server.LoadConfig(path)
	require.NoError(t, err)
	s, err := server.New(cfg, slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	wait, err := s.Start(ctx)
	require.NoError(t, err)
	srv := httptest.NewServer(s.Handler())
	defer func() { cancel(); srv.CloseClientConnections(); srv.Close(); wait() }()
	for _, sdk := range c.sdks {
		for i, answers := range sdk.ask(object{"url": srv.URL, "environments": list}) {
			c.compareOne(sdk.name, list[i], answers)
		}
	}
}

// compareOne compares the answers of an SDK, by user and flag: the value, and the id of the rule.
func (c *checker) compareOne(name string, v *version, answers [][][]any) {
	for u := range answers {
		for f, answer := range answers[u] {
			flag, want := v.Flags[f], v.ours[u][f]
			if want == notCompared || answer == nil {
				continue
			}
			got := answer[0]
			c.count[name+": answers"]++
			switch {
			case text(prove.Outcome{Value: got}) == text(prove.Outcome{Value: want}), want == nil && text(got) == "{}":
			case v.sealed(flag):
				c.count[name+": differences that come from Statsig"]++
			case v.known(name, flag, v.Users[u]) != "":
				c.count[name+": known, "+v.known(name, flag, v.Users[u])]++
			default:
				kind, _, _ := strings.Cut(v.edit, " = ")
				if c.kinds[kind]++; c.kinds[kind] == 1 && len(c.kinds) <= 12 {
					c.t.Errorf("%s, flag %q: %s gives %s with the rule %v, the service %s\nuser %s\n%s", v.edit, flag, name,
						text(got), answer[1], text(want), text(v.Users[u]), v.explain(flag, v.Users[u], answer[1]))
				}
			}
		}
	}
}

// explain shows the rules that gave the two answers.
func (v *version) explain(flag string, user object, id any) string {
	en, err := vendors.NewEngine(v.file)
	if err != nil {
		return err.Error()
	}
	f, a := v.file.Flags[flag], en.Evaluate(flag, user)
	out := fmt.Sprintf("service: rule %d, reason %s %s, flag %s", a.Rule, a.Reason, a.Error, text(f.Extra))
	for i, r := range f.Targeting {
		if i == a.Rule || r.Extra["id"] == id || id == "error" {
			out += fmt.Sprintf("\nrule %d: %s", i, text(r))
		}
	}
	return out
}

// sealed tells if the flag, or one that it uses, still has a part that is odd and exactly as Statsig wrote it. Without
// its seal, such a part is refused or written in another way.
func (v *version) sealed(flag string) bool {
	if known, ok := v.odd[flag]; ok {
		return known
	}
	v.odd[flag] = false
	render := func(file *flagfile.File) string {
		data, err := statsig.Vendor{}.Render(file)
		if err != nil {
			return err.Error()
		}
		return string(data)
	}
	data, _ := json.Marshal(v.file)
	want := render(v.file)
	keys := map[string]bool{}
	v.used(flag, keys, func(*flagfile.Condition) {})
	for key := range keys {
		for i := 0; ; i++ {
			file, _ := flagfile.Parse(data)
			f := file.Flags[key]
			extras := []map[string]any{f.Extra}
			for _, r := range f.Targeting {
				extras = append(extras, r.Extra)
				if r.If != nil {
					for _, c := range append([]flagfile.Condition{*r.If}, r.If.All...) {
						extras = append(extras, c.Extra)
					}
				}
			}
			if i == len(extras) {
				break
			}
			if delete(extras[i], "asImported"); render(file) != want {
				v.odd[flag] = true
				return true
			}
		}
	}
	return false
}

// used lists the flag and the ones that it uses, and calls visit for each of their conditions.
func (v *version) used(flag string, seen map[string]bool, visit func(c *flagfile.Condition)) {
	f := v.file.Flags[flag]
	if seen[flag] || f == nil {
		return
	}
	seen[flag] = true
	for _, r := range f.Targeting {
		if r.Split != nil {
			visit(&flagfile.Condition{Attribute: r.Split.Attribute, Kind: "unit_id"})
		}
		v.used(r.Flag, seen, visit)
		if r.If == nil {
			continue
		}
		for _, c := range append([]flagfile.Condition{*r.If}, r.If.All...) {
			visit(&c)
			if name, ok := append(c.Values, nil)[0].(string); ok && strings.HasSuffix(c.Op, "_gate") {
				v.used("gate:"+name, seen, visit)
			}
		}
	}
}

// known explains the only differences that are accepted after an edit. They depend on what the user has, and the import
// warns about them too.
func (v *version) known(sdk, flag string, user object) string {
	why := ""
	v.used(flag, map[string]bool{}, func(c *flagfile.Condition) {
		names := c.Attribute
		if c.Split != nil {
			names = c.Split.Attribute
		}
		for _, field := range []string{"customIDs", "statsigEnvironment"} {
			all, _ := user[field].(object)
			for name := range all {
				if sdk == "legacy node" && name != strings.ToLower(name) && name != names && strings.EqualFold(name, names) {
					why = "it finds an id or an environment written with other capital letters"
				}
			}
		}
		if (c.Kind == "ua_based" || c.Kind == "ip_based") && attribute(user, c.Attribute) == nil {
			why = "each SDK has its own table of browsers and countries"
		}
		if !slices.Contains([]string{"", "user_field", "ua_based", "ip_based"}, c.Kind) {
			return
		}
		value := attribute(user, c.Attribute)
		s, isText := value.(string)
		_, isNumber := value.(float64)
		switch {
		case value == nil:
		case (c.Op == "eq" || c.Op == "neq") && isVersion(s):
			why = "a number written as a text can be equal to a number"
		case strings.HasPrefix(c.Op, "version_") && !isVersion(s):
			why = "the attribute compared with a version is not a version"
		case c.Op == "str_matches" && !isText:
			why = "the attribute compared with a regular expression is not a text"
		case c.Op == "str_matches" && sdk == "legacy python" && strings.HasSuffix(s, "\n"):
			why = "it also finds the end of a text before a last line break"
		case c.Op == "str_matches" && sdk == "legacy node" && strings.ContainsFunc(s, func(r rune) bool { return r > 0xffff }):
			why = "an emoji is two characters for its regular expressions"
		case slices.Contains([]string{"gt", "gte", "lt", "lte"}, c.Op) && !isNumber:
			why = "the attribute compared with a number is not a number"
		case slices.Contains([]string{"before", "after", "on"}, c.Op) && !isNumber:
			why = "the attribute compared with a date is not a number"
		case slices.Contains([]string{"before", "after"}, c.Op) && sameSecond(value.(float64), c.Values):
			why = "two times in the same second, the Go SDK does not read the milliseconds"
		}
	})
	return why
}

func sameSecond(got float64, values []any) bool {
	want, isNumber := append(values, nil)[0].(float64)
	return isNumber && math.Trunc(got/1000) == math.Trunc(want/1000)
}

func attribute(user object, name string) any {
	custom, _ := user["custom"].(object)
	private, _ := user["privateAttributes"].(object)
	for _, m := range []object{user, custom, private} {
		for _, n := range []string{name, strings.ToLower(name)} {
			if v, ok := m[n]; ok {
				return v
			}
		}
	}
	return nil
}

// plain keeps the parts of a file that the service would accept if they were written by hand: the SDKs must agree on
// all of them, before and after the edits.
func plain(t *testing.T, file *flagfile.File) []byte {
	t.Helper()
	valid := func() bool {
		_, err := statsig.Vendor{}.Render(file)
		return err == nil
	}
	forget := func(extra map[string]any) {
		for _, name := range []string{"asImported", "original", "fields", "disabledInStatsig", "notAList", "useNewLayerEval"} {
			delete(extra, name)
		}
	}
	file.Extra = nil
	targeting := map[string][]flagfile.Rule{}
	for key, f := range file.Flags {
		forget(f.Extra)
		if targeting[key], f.Targeting = f.Targeting, nil; f.DefaultRule == nil {
			delete(file.Flags, key)
		}
	}
	require.True(t, valid())
	for _, key := range slices.Sorted(maps.Keys(file.Flags)) {
		f := file.Flags[key]
		for _, rule := range targeting[key] {
			forget(rule.Extra)
			condition := rule.If
			rule.If = nil
			f.Targeting = append(f.Targeting, rule)
			last := len(f.Targeting) - 1
			if !valid() {
				f.Targeting = f.Targeting[:last]
				continue
			}
			var list []flagfile.Condition
			if condition != nil && condition.All != nil {
				list = condition.All
			} else if condition != nil {
				list = []flagfile.Condition{*condition}
			}
			var kept []flagfile.Condition
			for _, one := range list {
				forget(one.Extra)
				f.Targeting[last].If = &flagfile.Condition{All: append(slices.Clone(kept), one)}
				if valid() {
					kept = append(kept, one)
				}
			}
			if f.Targeting[last].If = nil; len(kept) > 0 {
				f.Targeting[last].If = &flagfile.Condition{All: kept}
			} else if len(list) > 0 {
				f.Targeting = f.Targeting[:last] // it would match everybody
			}
		}
	}
	data, err := file.Marshal("json")
	require.NoError(t, err)
	return data
}

func newChecker(t *testing.T) *checker {
	t.Helper()
	c := &checker{t: t, count: map[string]int{}, refused: map[string]int{}, kinds: map[string]int{}}
	if p := os.Getenv(nodeEnv); p != "" {
		c.sdks = append(c.sdks, startSDK(t, "legacy node", "node", "testdata/sdk.cjs", "legacy", p),
			startSDK(t, "node core", "node", "testdata/sdk.cjs", "core", p))
	}
	if p := os.Getenv(pythonEnv); p != "" {
		c.sdks = append(c.sdks, startSDK(t, "legacy python", p, "testdata/sdk.py", "legacy"),
			startSDK(t, "python core", p, "testdata/sdk.py", "core"))
	}
	return c
}

func (c *checker) print() {
	for _, k := range slices.Sorted(maps.Keys(c.count)) {
		c.t.Logf("%9d %s", c.count[k], k)
	}
	c.t.Logf("%d reasons to refuse, %d kinds of differences", len(c.refused), len(c.kinds))
	if os.Getenv("MIGRATION_VERBOSE") != "" {
		for _, m := range []map[string]int{c.refused, c.kinds} {
			for _, k := range slices.Sorted(maps.Keys(m)) {
				c.t.Logf("%6d %s", m[k], k)
			}
		}
	}
}

// TestRandomEdits changes any field of random flag files. The service then gives the same answers as the official SDKs
// connected to it, or refuses the file. MIGRATION_ENVIRONMENTS is the number of files, MIGRATION_SEED the first one,
// MIGRATION_EDITS the number of edits of each, and MIGRATION_VERBOSE lists what was refused.
func TestRandomEdits(t *testing.T) {
	vendors.Register(statsig.Vendor{})
	c := newChecker(t)
	first, files := reference.Size("MIGRATION_SEED", 0), reference.Size("MIGRATION_ENVIRONMENTS", 40)
	edits := reference.Size("MIGRATION_EDITS", 12)
	start := time.Now()
	for i := first; i < first+files && len(c.kinds) < 40; i++ {
		r := rand.New(rand.NewPCG(uint64(i), 78))
		raw := reference.Reference{}.UsualEnvironment(r, 5)
		file, _, err := statsig.Vendor{}.Import(raw)
		require.NoError(t, err)
		data, err := file.Marshal("json")
		require.NoError(t, err)
		if i%4 < 3 {
			data = plain(t, file)
		}
		base, err := c.load(r, data)
		require.NoError(t, err, "file %d is refused without an edit", i)
		if base == nil {
			return
		}
		c.waiting = append(c.waiting, base)
		for range edits {
			c.edit(r, i, data)
		}
		if len(c.waiting) > 60 {
			c.compare()
		}
		if t.Failed() && len(c.kinds) == 0 {
			return
		}
	}
	c.compare()
	c.print()
	t.Log(time.Since(start).Round(1e9))
	if !t.Failed() {
		require.Greater(t, c.count["edits accepted"], files*edits/5, "too few files are compared")
	}
}

// TestRegularExpressions compares each random pattern that is accepted on all the words, and without the attribute.
func TestRegularExpressions(t *testing.T) {
	vendors.Register(statsig.Vendor{})
	c := newChecker(t)
	r := rand.New(rand.NewPCG(uint64(reference.Size("MIGRATION_SEED", 0)), 79))
	users := append(make([]object, 0, 1+len(words)), object{"userID": "a"})
	for _, w := range words {
		users = append(users, object{"userID": "a", "custom": object{"word": w}})
	}
	for range reference.Size("MIGRATION_ENVIRONMENTS", 3) {
		v := &version{Users: users, odd: map[string]bool{}, file: &flagfile.File{FormatVersion: 1, Flags: map[string]*flagfile.Flag{}}}
		v.file.Source.Vendor = "statsig"
		for i := range 200 {
			pattern := flagfile.Condition{Op: "str_matches", Attribute: "word", Values: []any{randomPattern(r)}}
			present := flagfile.Condition{Op: "str_contains_any", Attribute: "word", Values: []any{""}}
			condition := &pattern
			if i%2 == 0 {
				condition = &flagfile.Condition{All: []flagfile.Condition{present, pattern}}
			}
			key := fmt.Sprintf("gate:%d", i)
			v.file.Flags[key] = &flagfile.Flag{
				Variations: map[string]any{"on": true, "off": false}, OffVariation: flagfile.Ptr("off"),
				DefaultRule: &flagfile.Rule{Variation: flagfile.Ptr("off")},
				Targeting:   []flagfile.Rule{{If: condition, Variation: flagfile.Ptr("on"), Name: text(pattern.Values)}},
			}
			c.count["patterns"]++
			if _, err := (statsig.Vendor{}).Render(v.file); err != nil {
				c.count["patterns refused"]++
				c.refused[reason(err)]++
				delete(v.file.Flags, key)
				continue
			}
			v.Flags = append(v.Flags, key)
		}
		document, err := statsig.Vendor{}.Render(v.file)
		require.NoError(t, err)
		official, err := reference.Reference{}.New(document)
		require.NoError(t, err)
		en, err := vendors.NewEngine(v.file)
		require.NoError(t, err)
		for _, u := range users {
			ours := make([]any, 0, len(v.Flags))
			for _, key := range v.Flags {
				a := en.Evaluate(key, u)
				ours = append(ours, a.Value)
				require.Equal(t, official.Evaluate(key, u), reference.Reference{}.Normalize(v.file, key, a), "%s for %s",
					v.file.Flags[key].Targeting[0].Name, text(u))
			}
			v.ours = append(v.ours, ours)
		}
		official.Close()
		c.waiting = append(c.waiting, v)
		c.compare()
	}
	c.print()
}

func (c *checker) edit(r *rand.Rand, i int, data []byte) {
	var tree any
	require.NoError(c.t, json.Unmarshal(data, &tree))
	what := (&editor{r: r}).edit(tree)
	c.count["edits"]++
	edited, err := json.Marshal(tree)
	require.NoError(c.t, err)
	v, err := c.load(r, edited)
	if err != nil {
		c.count["edits refused"]++
		c.refused[reason(err)]++
		return
	}
	if v == nil {
		c.t.Errorf("file %d: %s", i, what)
		return
	}
	c.count["edits accepted"]++
	v.edit = what + fmt.Sprintf(" (file %d)", i)
	if len(v.Flags) > 0 && len(v.Users) > 0 {
		c.waiting = append(c.waiting, v)
	}
}

// reason gives the text of an error without the names of the file.
func reason(err error) string {
	parts := strings.Split(err.Error(), `"`)
	for i := 1; i < len(parts); i += 2 {
		parts[i] = "…"
	}
	return strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' {
			return '#'
		}
		return r
	}, strings.Join(parts, `"`))
}
