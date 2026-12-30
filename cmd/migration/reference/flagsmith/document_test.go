package flagsmith_test

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"os"
	"os/exec"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"

	client "github.com/Flagsmith/flagsmith-go-client/v5"
	"github.com/Flagsmith/flagsmith-go-client/v5/flagengine/environments"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
	reference "github.com/thomaspoignant/go-feature-flag/cmd/migration/reference/flagsmith"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors/flagsmith"
)

// nodeEnv names a directory where the package "flagsmith-nodejs" is installed (npm install flagsmith-nodejs).
const nodeEnv = "MIGRATION_FLAGSMITH_NODE"

// sdkAnswers is all an official SDK says about a document, one text per user.
type sdkAnswers struct {
	Error   string   `json:"error"`
	Answers []string `json:"answers"`
}

// startSDK runs a script of testdata, which compares nothing: it only prints the answers of an official SDK.
func startSDK(t *testing.T, command string, args ...string) func(documents []string, users []any) []sdkAnswers {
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
	return func(documents []string, users []any) []sdkAnswers {
		line, err := json.Marshal(map[string]any{"documents": documents, "users": users})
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

// startSDKs gives the official SDKs that are installed. The one for Go always is.
func startSDKs(t *testing.T) map[string]func([]string, []any) []sdkAnswers {
	t.Helper()
	sdks := map[string]func([]string, []any) []sdkAnswers{"go": func(documents []string, users []any) []sdkAnswers {
		out := make([]sdkAnswers, len(documents))
		for i, d := range documents {
			out[i] = goAnswers(t, d, users)
		}
		return out
	}}
	if p := os.Getenv(reference.PythonEnv); p != "" {
		sdks["python"] = startSDK(t, p, "-I", "-W", "ignore", "testdata/sdk.py")
	}
	if p := os.Getenv(nodeEnv); p != "" {
		sdks["node"] = startSDK(t, "node", "testdata/sdk.cjs", p)
	}
	return sdks
}

type offline struct{ env environments.EnvironmentModel }

func (o *offline) GetEnvironment() *environments.EnvironmentModel { return &o.env }

// goAnswers does the same as the scripts of testdata with the official Go SDK. It gives the flags in any order.
func goAnswers(t *testing.T, document string, users []any) (out sdkAnswers) {
	t.Helper()
	defer func() {
		if r := recover(); r != nil { // the SDK does not check everything
			out = sdkAnswers{Error: fmt.Sprint(r)}
		}
	}()
	var o offline
	if err := json.Unmarshal([]byte(document), &o.env); err != nil {
		return sdkAnswers{Error: err.Error()}
	}
	c := client.NewClient("", client.WithOfflineMode(), client.WithOfflineHandler(&o),
		client.WithSlogLogger(slog.New(slog.DiscardHandler)))
	for _, u := range users {
		user := reflect.ValueOf(u).Convert(reflect.TypeFor[map[string]any]()).Interface().(map[string]any)
		id, known := user["identifier"].(string)
		var flags client.Flags
		var err error
		answer := ""
		if known {
			var traits []*client.Trait
			given := reflect.ValueOf(user["traits"])
			for _, k := range given.MapKeys() {
				traits = append(traits, &client.Trait{TraitKey: k.String(), TraitValue: given.MapIndex(k).Interface()})
			}
			segments, failure := c.GetIdentitySegments(id, traits)
			for _, s := range segments {
				answer += fmt.Sprintf("segment %d %q\n", s.ID, s.Name)
			}
			answer += fmt.Sprintln(failure)
			flags, err = c.GetIdentityFlags(t.Context(), id, traits)
		} else {
			flags, err = c.GetEnvironmentFlags(t.Context()) //nolint:staticcheck // applications still use it
		}
		list := flags.AllFlags()
		sort.Slice(list, func(i, j int) bool { return list[i].FeatureName < list[j].FeatureName })
		for _, f := range list {
			answer += fmt.Sprintf("%q %v %#v %q %q %d %+v\n", f.FeatureName, f.Enabled, f.Value, f.Reason, f.Variant,
				f.FeatureID, f.Experiment)
		}
		out.Answers = append(out.Answers, answer+fmt.Sprint(err))
	}
	return out
}

// TestSameDocument gives the original document and ours to the same official SDK: every answer must be the same text,
// with the same reasons and in the same order. One document in two is damaged first. The number of documents is
// MIGRATION_DOCUMENTS, and the first one MIGRATION_FIRST.
func TestSameDocument(t *testing.T) {
	sdks := startSDKs(t)
	count := map[string]int{}
	first := size("MIGRATION_FIRST", 0)
	for i := first; i < first+size("MIGRATION_DOCUMENTS", 100); i++ {
		r := rand.New(rand.NewPCG(uint64(i), 23))
		raw, change := reference.Reference{}.RandomEnvironment(r, 6), ""
		if i%2 == 1 {
			raw, change = damage(t, r, raw)
		}
		file, warnings, err := flagsmith.Vendor{}.Import(raw)
		if err != nil {
			count["refused"]++
			for name, ask := range sdks {
				if a := ask([]string{string(raw)}, []any{}); a[0].Error == "" {
					count["refused, but "+name+" loads it: "+err.Error()]++
				}
			}
			continue
		}
		data, err := file.Marshal("yaml")
		require.NoError(t, err)
		file, err = flagfile.Parse(data)
		require.NoError(t, err)
		ours, err := flagsmith.Vendor{}.Render(file)
		if err != nil {
			t.Errorf("document %d (%s): imported but not rendered: %v", i, change, err)
			continue
		}
		contexts, err := reference.Reference{}.Contexts(raw)
		if err != nil {
			contexts, err = reference.Reference{}.Contexts(ours)
		}
		require.NoError(t, err)
		users := make([]any, 40)
		for j := range users {
			users[j] = contexts(r)
		}
		announced := slices.ContainsFunc(warnings, func(w vendors.Warning) bool {
			return strings.HasPrefix(w.Message, "malformed document")
		})
		// Only the Go SDK accepts the options without id, of the random documents made for it.
		if announced && change == "" && !strings.Contains(fmt.Sprint(warnings), "mv_fs_value_uuid") {
			t.Errorf("document %d is not malformed: %v", i, warnings)
		}
		for name, ask := range sdks {
			a := ask([]string{string(raw), string(ours)}, users)
			switch {
			case a[0].Error != "" && a[1].Error != "":
				count[name+" loads neither"]++
			case a[1].Error != "":
				t.Errorf("document %d (%s): %s only loads the original: %s", i, change, name, a[1].Error)
			case a[0].Error != "":
				count[name+" only loads ours"]++
				if !announced {
					t.Errorf("document %d (%s): %s only loads ours, and no warning: %s", i, change, name, a[0].Error)
				}
			default:
				count[name+" same document"]++
				for j := range users {
					if a[0].Answers[j] != a[1].Answers[j] {
						if announced {
							count[name+" other answers for a malformed document, with a warning"]++
							break
						}
						user, _ := json.Marshal(users[j])
						x, y := firstDifference(a[0].Answers[j], a[1].Answers[j])
						t.Errorf("document %d (%s), %s, %d warnings: user %s\noriginal ...%s\nours     ...%s", i, change, name,
							len(warnings), user, x, y)
						break
					}
					count[name+" same answers"]++
				}
			}
		}
	}
	keys := make([]string, 0, len(count))
	for k := range count {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		t.Logf("%7d %s", count[k], k)
	}
}

func firstDifference(a, b string) (string, string) {
	i := 0
	for i < min(len(a), len(b)) && a[i] == b[i] {
		i++
	}
	cut := func(s string) string { return s[max(0, i-150):min(len(s), i+100)] }
	return cut(a), cut(b)
}

// damage changes one to three places of a document at random, and says what it did.
func damage(t *testing.T, r *rand.Rand, raw []byte) ([]byte, string) {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.UseNumber()
	var root any
	require.NoError(t, dec.Decode(&root))
	replacements := []any{
		nil, "", "x", "5", 0, 1, -1, 2.5, json.Number("5.0"), true, false, []any{}, map[string]any{}, []any{nil},
		json.RawMessage(`{"b": 1, "a": {"z": [], "y": null}}`), json.Number("9007199254740993"),
	}
	var done []string
	for range 1 + r.IntN(3) {
		type place struct {
			path   string
			set    func(any)
			remove func()
			twice  func()
		}
		var places []place
		var walk func(path string, v any)
		walk = func(path string, v any) {
			switch t := v.(type) {
			case map[string]any:
				keys := make([]string, 0, len(t))
				for k := range t {
					keys = append(keys, k)
				}
				sort.Strings(keys)
				for _, k := range keys {
					places = append(places, place{path + "." + k, func(x any) { t[k] = x }, func() { delete(t, k) },
						func() { t["added"] = "x" }})
					walk(path+"."+k, t[k])
				}
			case []any:
				for i := range t {
					places = append(places, place{path + "[]", func(x any) { t[i] = x }, func() { t[i] = nil },
						func() { t[i] = t[(i+1)%len(t)] }})
					walk(path+"[]", t[i])
				}
			}
		}
		walk("", root)
		// Every kind of place has the same chance, not every place.
		var kinds []string
		for _, p := range places {
			if !slices.Contains(kinds, p.path) {
				kinds = append(kinds, p.path)
			}
		}
		kind := kinds[r.IntN(len(kinds))]
		places = slices.DeleteFunc(places, func(p place) bool { return p.path != kind })
		p := places[r.IntN(len(places))]
		switch r.IntN(4) {
		case 0:
			p.remove()
			done = append(done, "without "+p.path)
		case 1:
			p.twice()
			done = append(done, "twice "+p.path)
		default:
			v := replacements[r.IntN(len(replacements))]
			p.set(v)
			text, _ := json.Marshal(v)
			done = append(done, p.path+" = "+string(text))
		}
	}
	data, err := json.Marshal(root)
	require.NoError(t, err)
	return data, strings.Join(done, "; ")
}
