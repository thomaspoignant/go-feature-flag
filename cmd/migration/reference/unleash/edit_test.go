package unleash_test

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"math/rand/v2"
	"os"
	"os/exec"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/prove"
	reference "github.com/thomaspoignant/go-feature-flag/cmd/migration/reference/unleash"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors/unleash"
)

// nodeEnv and pythonEnv name the directories where the packages are installed (npm install unleash-client, and
// pip install --target <directory> yggdrasil-engine).
const (
	nodeEnv   = "MIGRATION_UNLEASH_NODE"
	pythonEnv = "MIGRATION_UNLEASH_PYTHON"
)

type object = map[string]any

// editor changes a flag file as its owner could: any field, with values that are often valid.
type editor struct {
	r *rand.Rand
	// parts are the values already in the file, by type, to copy them elsewhere.
	parts map[reflect.Type][]reflect.Value
	// places are what can be changed, by the name of the field.
	places map[string][]place
}

type place struct {
	v   reflect.Value
	set func(reflect.Value) // for the values of maps, that cannot be set in place
}

// Values that mean something for Unleash, or that look like they do.
var (
	editTexts = []string{ //nolint:gochecknoglobals
		"", "enabled", "disabled", "blue", "control", "default", "random", "userId", "sessionId", "country", "plan", "flag",
		"flag-0", "flag-1", "flag-2", "1", "2", "07", "99", "FR", "user-1", "a,b", " a ", "18", "abc", "1.2.3",
		"2024-02-29T12:00:00.000Z", "2024-02-29", "IN", "NOT_IN", "STR_CONTAINS", "NUM_GT", "DATE_AFTER", "SEMVER_LT",
		"IN_CIDR", "UNKNOWN", "segment", "rollout", "userWithId", "remoteAddress", "applicationHostname", "customStrategy",
		"flexibleRollout", "gradualRolloutUserId", "gradualRolloutSessionId", "gradualRolloutRandom", "unleash-rollout",
		"unleash-variant", "unleash-random", "off", "mine", "json", "variable",
	}
	editKeys = []string{ //nolint:gochecknoglobals
		"name", "enabled", "Enabled", "strategies", "variants", "dependencies", "type", "description", "project", "stale",
		"impressionData", "createdAt", "lastSeenAt", "strategy", "parameters", "id", "sortOrder", "title", "constraints",
		"segments", "Segments", "disabled", "caseInsensitive", "overrides", "groupIdMissing", "invalidPercentage",
		"noGroupId", "percentageWritten", "from", "stickinessMissing", "weightType", "stickiness", "value", "values",
		"groupId", "rollout", "percentage", "userIds", "IPs", "hostNames", "variant", "payload", "note",
	}
	editValues = []any{ //nolint:gochecknoglobals
		nil, true, false, 0.0, 1.0, 50.0, 0.5, []any{}, []any{1.0}, []any{"x"}, object{}, object{"groupId": "g"},
		object{"rollout": "10"}, object{"stickiness": "userId"}, object{"enabled": true}, []any{object{"feature": "flag-1"}},
		object{"type": "json", "value": "{}"}, object{"type": "text", "value": "x"}, object{"name": "blue"},
		object{"enabled": true, "variant": object{"name": "blue"}},
		[]any{object{"contextName": "userId", "values": []any{"user-1"}}},
	}
)

func (e *editor) walk(name string, v reflect.Value, set func(reflect.Value)) {
	if v.Kind() == reflect.Interface && !v.IsNil() {
		v = v.Elem()
	}
	e.parts[v.Type()] = append(e.parts[v.Type()], v)
	e.places[name] = append(e.places[name], place{v, set})
	switch v.Kind() {
	case reflect.Pointer:
		if !v.IsNil() {
			e.walk(name+".", v.Elem(), v.Elem().Set)
		}
	case reflect.Struct:
		for i := range v.NumField() {
			if f := v.Type().Field(i); f.Name != "ModifiedAt" && f.Name != "Source" && f.Name != "FormatVersion" {
				e.walk(v.Type().Name()+"."+f.Name, v.Field(i), v.Field(i).Set)
			}
		}
	case reflect.Slice:
		for i := range v.Len() {
			e.walk(name+"[]", v.Index(i), v.Index(i).Set)
		}
	case reflect.Map:
		for _, k := range sortedKeys(v) {
			e.walk(name+"{}", v.MapIndex(k), func(x reflect.Value) { v.SetMapIndex(k, x) })
		}
	}
}

func sortedKeys(m reflect.Value) []reflect.Value {
	keys := m.MapKeys()
	slices.SortFunc(keys, func(a, b reflect.Value) int { return strings.Compare(a.String(), b.String()) })
	return keys
}

// clone copies a value with all that it points to, so that a later edit changes one place only.
func clone(v reflect.Value) reflect.Value {
	out := reflect.New(v.Type()).Elem()
	switch v.Kind() {
	case reflect.Pointer:
		if !v.IsNil() {
			out.Set(reflect.New(v.Type().Elem()))
			out.Elem().Set(clone(v.Elem()))
		}
	case reflect.Interface:
		if !v.IsNil() {
			out.Set(clone(v.Elem()))
		}
	case reflect.Struct:
		for i := range v.NumField() {
			if v.Type().Field(i).Name != "ModifiedAt" {
				out.Field(i).Set(clone(v.Field(i)))
			}
		}
	case reflect.Slice:
		for i := range v.Len() {
			out = reflect.Append(out, clone(v.Index(i)))
		}
	case reflect.Map:
		if !v.IsNil() {
			out.Set(reflect.MakeMap(v.Type()))
		}
		for _, k := range v.MapKeys() {
			out.SetMapIndex(k, clone(v.MapIndex(k)))
		}
	default:
		out.Set(v)
	}
	return out
}

func one[T any](r *rand.Rand, list []T) T { return list[r.IntN(len(list))] }

// value makes a new value, or copies one from elsewhere in the file.
func (e *editor) value(t reflect.Type) reflect.Value {
	if same := e.parts[t]; len(same) > 0 && e.r.IntN(2) == 0 {
		return clone(one(e.r, same))
	}
	v := reflect.New(t).Elem()
	switch t.Kind() {
	case reflect.String:
		v.SetString(one(e.r, editTexts))
	case reflect.Bool:
		v.SetBool(e.r.IntN(2) == 0)
	case reflect.Float64:
		v.SetFloat(one(e.r, []float64{0, 1, 30, 50, 99, 100, 101, 500, 1000, 0.5, 33.3, -1}))
	case reflect.Int64:
		v.SetInt(e.r.Int64N(100))
	case reflect.Pointer:
		if e.r.IntN(5) > 0 {
			v.Set(reflect.New(t.Elem()))
			v.Elem().Set(e.value(t.Elem()))
		}
	case reflect.Slice:
		for range e.r.IntN(3) {
			v = reflect.Append(v, e.value(t.Elem()))
		}
	case reflect.Map:
		v.Set(reflect.MakeMap(t))
		for range e.r.IntN(3) {
			v.SetMapIndex(e.key(), e.value(t.Elem()))
		}
	case reflect.Struct:
		for range 1 + e.r.IntN(2) {
			f := v.Field(e.r.IntN(v.NumField()))
			f.Set(e.value(f.Type()))
		}
	case reflect.Interface:
		var x any = one(e.r, editTexts)
		if e.r.IntN(2) == 0 {
			x = one(e.r, editValues)
		}
		if x != nil {
			v.Set(reflect.ValueOf(x))
		}
	}
	return v
}

func (e *editor) key() reflect.Value {
	return reflect.ValueOf(one(e.r, append(editKeys, "blue", "flag-0", "1", "2")))
}

// edit changes one place, and returns the name of what changed.
func (e *editor) edit(file *flagfile.File) string {
	e.parts, e.places = map[reflect.Type][]reflect.Value{}, map[string][]place{}
	e.walk("File", reflect.ValueOf(file).Elem(), func(reflect.Value) {})
	delete(e.places, "File")
	if n := e.r.IntN(30); n < 6 {
		return e.special(file, n)
	}
	name := one(e.r, slices.Sorted(maps.Keys(e.places)))
	p := one(e.r, e.places[name])
	switch n := e.r.IntN(4); {
	case p.v.Kind() == reflect.Slice && n > 0:
		i, size := e.r.IntN(p.v.Len()+1), p.v.Len()
		list := reflect.MakeSlice(p.v.Type(), 0, size+1)
		switch {
		case n == 1 || size < 2 || i == size: // insert
			list = reflect.AppendSlice(list, p.v.Slice(0, i))
			list = reflect.Append(list, e.value(p.v.Type().Elem()))
			list = reflect.AppendSlice(list, p.v.Slice(i, size))
		case n == 2: // remove
			list = reflect.AppendSlice(reflect.AppendSlice(list, p.v.Slice(0, i)), p.v.Slice(i+1, size))
		default: // swap
			list = reflect.AppendSlice(list, p.v)
			reflect.Swapper(list.Interface())(i, e.r.IntN(size))
		}
		p.set(list)
	case p.v.Kind() == reflect.Map && n > 0:
		if p.v.IsNil() {
			m := reflect.MakeMap(p.v.Type())
			p.set(m)
			p.v = m
		}
		if n == 1 && p.v.Len() > 0 {
			p.v.SetMapIndex(one(e.r, sortedKeys(p.v)), reflect.Value{})
		} else {
			p.v.SetMapIndex(e.key(), e.value(p.v.Type().Elem()))
		}
	default:
		p.set(e.value(p.v.Type()))
	}
	return name
}

// special makes the edits that are too rare at random.
func (e *editor) special(file *flagfile.File, n int) string {
	conditions := e.places["Condition.Op"]
	if n < 3 || len(conditions) == 0 {
		e.serve(file)
		return "one variation for a rule"
	}
	var ops []string
	for _, p := range conditions {
		ops = append(ops, p.v.String())
	}
	switch n {
	case 3:
		if i := slices.Index(ops, "customStrategy"); i >= 0 {
			name := one(e.r, []string{"default", "yours", "userWithId", "flexibleRollout", "applicationHostname"})
			for _, p := range e.places["Rule.Kind"] {
				if p.v.String() == "customStrategy" {
					p.set(reflect.ValueOf(name))
				}
			}
			return "name of a custom strategy"
		}
		fallthrough
	case 4:
		key := one(e.r, []string{"noGroupId", "groupIdMissing", "stickinessMissing"})
		if list := e.places["Split.Extra"]; len(list) > 0 {
			one(e.r, list).set(reflect.ValueOf(object{key: true}))
		}
		return key
	}
	var lists []place
	for i, p := range e.places["Condition.Values"] {
		if len(ops) > i && (ops[i] == "userWithId" || ops[i] == "remoteAddress") {
			lists = append(lists, p)
		}
	}
	if len(lists) > 0 {
		value := one(e.r, []string{"user-1,user-2", " user-1", "10.0.0.0/8,8.0.0.0/7", "user-1"})
		one(e.r, lists).set(reflect.ValueOf([]any{value}))
	}
	return "list of a strategy"
}

// serve makes the most natural edits: a rule, or everybody else, gets one variation.
func (e *editor) serve(file *flagfile.File) {
	if len(file.Flags) == 0 {
		return
	}
	f := file.Flags[one(e.r, slices.Sorted(maps.Keys(file.Flags)))]
	if f == nil || len(f.Variations) == 0 {
		return
	}
	rule := flagfile.Rule{Variation: flagfile.Ptr(one(e.r, slices.Sorted(maps.Keys(f.Variations))))}
	if e.r.IntN(3) == 0 || len(f.Targeting) == 0 {
		f.DefaultRule = &rule
		return
	}
	rule.If = &flagfile.Condition{Op: "IN", Attribute: "country", Values: []any{"FR", "DE"}}
	f.Targeting = slices.Insert(f.Targeting, e.r.IntN(len(f.Targeting)+1), rule)
}

// reread writes and reads the file, as after a real edit.
func reread(t *testing.T, file *flagfile.File, format string) (*flagfile.File, error) {
	t.Helper()
	data, err := file.Marshal(format)
	require.NoError(t, err)
	return flagfile.Parse(data)
}

type sdkAnswers struct {
	Error   string  `json:"error"`
	Warning string  `json:"warning"`
	Answers [][]any `json:"answers"`
}

type question struct {
	Documents []string        `json:"documents"`
	Flags     [][]string      `json:"flags"`
	Users     [][]object      `json:"users"`
	ours      [][][]any       // by document, user and flag; nil when it is random
	edits     []string        // what changed
	parsed    []*editDocument // to know what the SDKs do in another way
}

// startSDK runs a script of testdata, which compares nothing: it only prints the answers of an official SDK.
func startSDK(t *testing.T, command string, args ...string) func(*question) []sdkAnswers {
	t.Helper()
	cmd := exec.Command(command, args...)
	cmd.Stderr = os.Stderr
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
	return func(q *question) []sdkAnswers {
		line, err := json.Marshal(q)
		require.NoError(t, err)
		_, err = in.Write(append(line, '\n'))
		require.NoError(t, err)
		answer, err := out.ReadBytes('\n')
		require.NoError(t, err)
		var a []sdkAnswers
		require.NoError(t, json.Unmarshal(answer, &a))
		return a
	}
}

// TestRandomEdits changes any field of random flag files. The service then gives the same answers as the official SDKs
// reading its document, or refuses the file. The number of files is MIGRATION_EDITS, and the first one MIGRATION_FIRST.
func TestRandomEdits(t *testing.T) {
	vendors.Register(unleash.Vendor{})
	sdks := map[string]func(*question) []sdkAnswers{}
	if p := os.Getenv(nodeEnv); p != "" {
		sdks["node"] = startSDK(t, "node", "testdata/sdk.cjs", p)
	}
	if p := os.Getenv(pythonEnv); p != "" {
		sdks["yggdrasil"] = startSDK(t, "python3", "-I", "testdata/sdk.py", p)
	}
	count, refusals := map[string]int{}, map[string]int{}
	first, files := number("MIGRATION_FIRST", 0), number("MIGRATION_EDITS", 250)
	q := &question{}
	for i := first; i < first+files && !t.Failed(); i++ {
		r := rand.New(rand.NewPCG(uint64(i), 77))
		raw := reference.Reference{}.RandomEnvironment(r, 4)
		file, _, err := unleash.Vendor{}.Import(raw)
		require.NoError(t, err)
		file, err = reread(t, file, "yaml")
		require.NoError(t, err)
		_, err = unleash.Vendor{}.Render(file)
		require.NoError(t, err, "file %d is refused without an edit", i)
		e, changes := &editor{r: r}, []string{}
		for range 1 + r.IntN(2) {
			changes = append(changes, e.edit(file))
			if file, err = reread(t, file, "json"); err != nil { // a new type, that Parse refuses
				break
			}
		}
		count["edits"] += len(changes)
		if err != nil {
			count["files refused"]++
			continue
		}
		var document []byte
		en, err := vendors.NewEngine(file)
		if err == nil {
			document, err = unleash.Vendor{}.Render(file)
		}
		if err != nil {
			count["files refused"]++
			refusals[quoted.ReplaceAllString(err.Error(), "…")]++
			continue
		}
		count["files accepted"]++
		where := fmt.Sprintf("file %d, %v", i, changes)
		compareGo(t, where, en, document, r, q, count)
		if len(q.Documents) >= 100 {
			compareOthers(t, sdks, q, count)
			q = &question{}
		}
	}
	compareOthers(t, sdks, q, count)
	for _, k := range slices.Sorted(maps.Keys(count)) {
		t.Logf("%9d %s", count[k], k)
	}
	t.Logf("%d different refusals", len(refusals))
	if !t.Failed() {
		require.Greater(t, count["files accepted"], files/3, "too few files are compared")
		require.Greater(t, count["go: same answers"], 100*count["files accepted"])
	}
	if os.Getenv("MIGRATION_REFUSALS") != "" {
		for _, k := range slices.Sorted(maps.Keys(refusals)) {
			t.Logf("%6d %s", refusals[k], k)
		}
	}
}

var quoted = regexp.MustCompile(`"[^"]*"|\d+`)

// compareGo compares the service with the Go SDK, and prepares the questions for the other SDKs.
func compareGo(
	t *testing.T, where string, en *engine.Engine, document []byte, r *rand.Rand, q *question, count map[string]int,
) {
	t.Helper()
	ref := reference.Reference{}
	sdk, err := ref.New(document)
	if err != nil {
		t.Errorf("%s: the Go SDK refuses the document: %v\n%s", where, err, document)
		return
	}
	defer sdk.Close()
	contexts, err := ref.Contexts(document)
	require.NoError(t, err)
	skipper, _ := sdk.(prove.Skipper)
	flags := slices.Sorted(maps.Keys(en.File.Flags))
	users, ours := make([]object, 40), make([][]any, 40)
	for i := range users {
		users[i] = contexts(r)
		for _, name := range flags {
			got := ref.Normalize(en.File, name, en.Evaluate(name, users[i])).Value
			why, same := skipper.Skip(name, users[i])
			switch want := sdk.Evaluate(name, users[i]).Value; {
			case why != "" && !same:
				count["go: not compared"]++
				got = nil
			case why != "":
				count["go: known differences"]++
			case reflect.DeepEqual(want, got):
				count["go: same answers"]++
			default:
				t.Errorf("%s, flag %q:\nuser %s\nGo SDK  %s\nservice %s\nedited %s\ndocument %s", where, name, text(users[i]),
					text(want), text(got), text(en.File.Flags[name]), feature(document, name))
				return
			}
			ours[i] = append(ours[i], got)
		}
	}
	if len(flags) == 0 {
		return
	}
	q.Documents, q.Flags = append(q.Documents, string(document)), append(q.Flags, flags)
	q.Users, q.ours, q.edits = append(q.Users, users), append(q.ours, ours), append(q.edits, where)
	parsed := &editDocument{}
	require.NoError(t, json.Unmarshal(document, parsed))
	q.parsed = append(q.parsed, parsed)
}

func compareOthers(t *testing.T, sdks map[string]func(*question) []sdkAnswers, q *question, count map[string]int) {
	t.Helper()
	if len(q.Documents) == 0 {
		return
	}
	for name, ask := range sdks {
		for d, a := range ask(q) {
			if a.Error != "" {
				t.Errorf("%s: %s refuses the document: %s\n%s", q.edits[d], name, a.Error, q.Documents[d])
				continue
			}
		users:
			for u, answers := range a.Answers {
				for f, got := range answers {
					flag, user, want := q.Flags[d][f], q.Users[d][u], q.ours[d][u][f]
					switch {
					case want == nil:
						count[name+": not compared"]++
					case text(want) == text(got):
						count[name+": same answers"]++
					case q.parsed[d].knownDifference(name, flag, user) != "":
						count[name+": known differences"]++
					default:
						t.Errorf("%s, flag %q:\nuser %s\n%s %s\nservice %s\ndocument %s", q.edits[d], flag, text(user), name,
							text(got), text(want), feature([]byte(q.Documents[d]), flag))
						break users
					}
				}
			}
		}
	}
}

func text(v any) string {
	data, _ := json.Marshal(v)
	return string(data)
}

func feature(document []byte, name string) string {
	var doc struct {
		Features []object `json:"features"`
	}
	_ = json.Unmarshal(document, &doc)
	for _, f := range doc.Features {
		if f["name"] == name {
			return text(f)
		}
	}
	return string(document)
}
