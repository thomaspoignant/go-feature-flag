package flipt_test

import (
	"bufio"
	"encoding/json"
	"io"
	"maps"
	"math/rand/v2"
	"os"
	"os/exec"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
	reference "github.com/thomaspoignant/go-feature-flag/cmd/migration/reference/flipt"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors/flipt"
)

// nodeEnv names a directory where the package is installed (npm install @flipt-io/flipt-client-js).
const nodeEnv = "MIGRATION_FLIPT_NODE"

// sdkAnswers is all an official SDK says about a document, one text per user.
type sdkAnswers struct {
	Error   string   `json:"error"`
	Answers []string `json:"answers"`
}

// startSDK runs a script of testdata, which compares nothing: it only prints the answers of an official SDK.
func startSDK(t *testing.T, command string, args ...string) func(documents, flags []string, users []any) []sdkAnswers {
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
	return func(documents, flags []string, users []any) []sdkAnswers {
		line, err := json.Marshal(map[string]any{"documents": documents, "flags": flags, "users": users})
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

// TestSameDocument gives the original document and ours to the same official SDK: every answer must be the same text,
// with the same reasons. One document in two is damaged first. The number of documents is
// MIGRATION_DOCUMENTS, and the first one MIGRATION_FIRST.
func TestSameDocument(t *testing.T) {
	p := os.Getenv(nodeEnv)
	if p == "" {
		t.Skipf("set %s to compare the official JavaScript SDK", nodeEnv)
	}
	ask := startSDK(t, "node", "testdata/sdk.cjs", p)
	count := map[string]int{}
	first := size("MIGRATION_FIRST", 0)
	for i := first; i < first+size("MIGRATION_DOCUMENTS", 100); i++ {
		r := rand.New(rand.NewPCG(uint64(i), 23))
		raw, change := reference.Reference{}.RandomEnvironment(r, 6), ""
		if i%2 == 1 {
			raw, change = damage(t, r, raw)
		}
		file, _, err := flipt.Vendor{}.Import(raw)
		if err != nil {
			count["refused"]++
			// The engine reads a list as an object without names, and accepts a namespace without key: refusing is safer.
			if a := ask([]string{string(raw)}, []string{}, []any{}); a[0].Error == "" {
				count["refused, but the SDK loads it"]++
				if !strings.Contains(change, "= [") && !strings.Contains(change, `.namespace.key = ""`) {
					t.Errorf("document %d (%s): refused, but the SDK loads it: %v", i, change, err)
				}
			}
			continue
		}
		data, err := file.Marshal("yaml")
		require.NoError(t, err)
		file, err = flagfile.Parse(data)
		require.NoError(t, err)
		ours, err := flipt.Vendor{}.Render(file)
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
		flags := append(slices.Sorted(maps.Keys(file.Flags)), "missing")
		a := ask([]string{string(raw), string(ours)}, flags, users)
		if a[0].Error != "" || a[1].Error != "" {
			t.Errorf("document %d (%s): the original gives %q, ours %q", i, change, a[0].Error, a[1].Error)
			continue
		}
		count["same document"]++
		// The first answer is the list of the flags.
		for j := range a[0].Answers {
			if a[0].Answers[j] != a[1].Answers[j] {
				user, _ := json.Marshal(users[max(0, j-1)])
				x, y := firstDifference(a[0].Answers[j], a[1].Answers[j])
				t.Errorf("document %d (%s): user %s\noriginal ...%s\nours     ...%s", i, change, user, x, y)
				break
			}
			count["same answers"]++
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
		if len(kinds) == 0 {
			break // nothing is left
		}
		kind := kinds[r.IntN(len(kinds))]
		places = slices.DeleteFunc(places, func(p place) bool { return p.path != kind })
		if kind == ".serverVersion" {
			continue // written by the import, not by Flipt
		}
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
