package launchdarkly_test

import (
	"bufio"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"math/rand/v2"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
	reference "github.com/thomaspoignant/go-feature-flag/cmd/migration/reference/launchdarkly"
)

// follower keeps the flags of a stream like an SDK does.
type follower struct {
	mu     sync.Mutex
	flags  map[string]any
	counts map[string]int // number of events by name
	next   map[string]any // second protocol: applied at the end of the transfer
}

func (f *follower) apply(event string, data []byte) error {
	var d map[string]any
	if err := json.Unmarshal(data, &d); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.counts[event]++
	switch event {
	case "put":
		f.flags = d
	case "patch":
		key, _ := d["key"].(string)
		delete(d, "key")
		old, _ := f.flags[key].(map[string]any)
		// The SDKs ignore a version that is not newer.
		if was, _ := old["version"].(float64); old == nil || d["version"].(float64) > was {
			f.flags[key] = d
		}
	case "server-intent":
		payload := d["payloads"].([]any)[0].(map[string]any)
		f.next = map[string]any{}
		if payload["intentCode"] == "xfer-changes" {
			f.next = maps.Clone(f.flags)
			f.counts["changes"]++
		}
	case "put-object":
		f.next[d["key"].(string)] = d["object"]
	case "payload-transferred":
		f.flags = f.next
	default:
		return fmt.Errorf("unexpected event %q", event)
	}
	return nil
}

func (f *follower) current() map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return maps.Clone(f.flags)
}

func follow(t *testing.T, url string) *follower {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
	require.NoError(t, err)
	req.Header.Set("Authorization", "mob-key")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	f := &follower{counts: map[string]int{}}
	go func() {
		defer func() { _ = resp.Body.Close() }()
		lines, event := bufio.NewReader(resp.Body), ""
		for {
			line, err := lines.ReadString('\n')
			if err != nil {
				return
			}
			if name, ok := strings.CutPrefix(line, "event: "); ok {
				event = strings.TrimSpace(name)
			}
			if data, ok := strings.CutPrefix(line, "data: "); ok {
				if err := f.apply(event, []byte(data)); err != nil {
					t.Error(err)
					return
				}
			}
		}
	}()
	return f
}

// edit changes the file at random, in ways that touch other flags than the edited one.
func edit(r *rand.Rand, f *flagfile.File) {
	flags, segments := slices.Sorted(maps.Keys(f.Flags)), slices.Sorted(maps.Keys(f.Segments))
	flag := f.Flags[flags[r.IntN(len(flags))]]
	switch r.IntN(6) {
	case 0, 1:
		flag.Disable = !flag.Disable
	case 2:
		rules := flag.Targeting
		flag.Targeting = rules[:r.IntN(len(rules)+1)]
	case 3:
		if len(segments) > 0 {
			s := f.Segments[segments[r.IntN(len(segments))]]
			s.Rules = s.Rules[:r.IntN(len(s.Rules)+1)]
		}
	case 4:
		if len(flags) > 5 {
			delete(f.Flags, flags[r.IntN(len(flags))])
		}
	case 5:
		if len(segments) > 1 {
			delete(f.Segments, segments[r.IntN(len(segments))])
		}
	}
}

// TestClientStreams checks after each edit that the changes sent to the SDKs give what they would get by asking for
// every flag.
func TestClientStreams(t *testing.T) {
	partial := 0
	for seed := range uint64(2) {
		raw := reference.Reference{}.RandomEnvironment(rand.New(rand.NewPCG(seed, 4)), 25)
		url, path := service(t, raw)
		users, err := reference.Reference{}.Contexts(raw)
		require.NoError(t, err)
		r := rand.New(rand.NewPCG(seed, 5))
		type stream struct {
			context string
			f       *follower
		}
		var streams []stream
		for len(streams) < 12 {
			data, err := json.Marshal(users(r))
			require.NoError(t, err)
			context := base64.RawURLEncoding.EncodeToString(data)
			header := map[string]string{"Authorization": "mob-key"}
			if status, _, _ := request(t, http.MethodGet, url+"/msdk/evalx/contexts/"+context, nil, header); status != 200 {
				continue
			}
			for _, p := range []string{"/meval/", "/sdk/stream/eval/"} {
				streams = append(streams, stream{context, follow(t, url+p+context+"?withReasons=true")})
			}
		}
		for step := range 20 {
			file, err := flagfile.Load(path)
			require.NoError(t, err)
			if step > 0 {
				edit(r, file)
			}
			require.NoError(t, file.Save(path))
			time.Sleep(60 * time.Millisecond) // the file is read every 20 ms
			for _, s := range streams {
				require.Eventually(t, func() bool {
					_, _, body := request(t, http.MethodGet, url+"/msdk/evalx/contexts/"+s.context+"?withReasons=true", nil,
						map[string]string{"Authorization": "mob-key"})
					var want map[string]any
					return json.Unmarshal(body, &want) == nil && assert.ObjectsAreEqual(want, s.f.current())
				}, 5*time.Second, 5*time.Millisecond, "seed %d, step %d", seed, step)
			}
		}
		for _, s := range streams {
			partial += s.f.counts["patch"] + s.f.counts["changes"]
		}
	}
	assert.Greater(t, partial, 10, "the answers are sent one by one when possible")
}

// TestIndirectChanges checks the flags that change without being edited.
func TestIndirectChanges(t *testing.T) {
	flag := func(key, rest string) string {
		return `"` + key + `":{"key":"` + key + `","version":2000000000,"on":true,"variations":["yes","no"],"offVariation":1,
			"fallthrough":{"variation":0}` + rest + `}`
	}
	inSegment := `,"fallthrough":{"variation":1},"rules":[{"variation":0,"clauses":[
		{"op":"segmentMatch","values":["outer"]}]}]`
	raw := `{"flags":{` + flag("base", "") + `,` + flag("child", `,"prerequisites":[{"key":"base","variation":0}]`) + `,` +
		flag("grandchild", `,"prerequisites":[{"key":"child","variation":0}]`) + `,` + flag("segment", inSegment) + `,` +
		flag("other", "") + `},"segments":{
		"outer":{"key":"outer","rules":[{"clauses":[{"op":"segmentMatch","values":["inner"]}]}]},
		"inner":{"key":"inner","included":["u"]}}}`
	tests := []struct {
		name string
		edit func(f *flagfile.File)
		want map[string]string
	}{
		{"nothing", func(*flagfile.File) {}, nil},
		{"unrelated flag", func(f *flagfile.File) { f.Flags["other"].Disable = true }, map[string]string{"other": "no"}},
		{
			"prerequisite", func(f *flagfile.File) { f.Flags["base"].Disable = true },
			map[string]string{"base": "no", "child": "no", "grandchild": "no"},
		},
		{
			"segment of a segment", func(f *flagfile.File) { f.Segments["inner"].Rules = nil },
			map[string]string{"segment": "no"},
		},
		{"segment deleted", func(f *flagfile.File) { delete(f.Segments, "inner") }, map[string]string{"segment": "no"}},
		{"flag deleted", func(f *flagfile.File) { delete(f.Flags, "other") }, map[string]string{"other": ""}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			url, path := service(t, []byte(raw))
			user := base64.RawURLEncoding.EncodeToString([]byte(`{"kind":"user","key":"u"}`))
			want := map[string]string{"base": "yes", "child": "yes", "grandchild": "yes", "segment": "yes", "other": "yes"}
			for _, p := range []string{"/meval/", "/sdk/stream/eval/"} {
				f := follow(t, url+p+user)
				values := func() map[string]string {
					out := map[string]string{}
					for key, flag := range f.current() {
						m, _ := flag.(map[string]any)
						out[key], _ = m["value"].(string)
					}
					return out
				}
				require.Eventually(t, func() bool { return assert.ObjectsAreEqual(want, values()) }, 5*time.Second,
					5*time.Millisecond)
				file, err := flagfile.Load(path)
				require.NoError(t, err)
				before := *file
				before.Flags, before.Segments = maps.Clone(file.Flags), maps.Clone(file.Segments)
				original, err := before.Marshal("yaml")
				require.NoError(t, err)
				tt.edit(file)
				require.NoError(t, file.Save(path))
				after := maps.Clone(want)
				for key, value := range tt.want {
					if after[key] = value; value == "" {
						delete(after, key)
					}
				}
				assert.Eventually(t, func() bool { return assert.ObjectsAreEqual(after, values()) }, 5*time.Second,
					5*time.Millisecond, p)
				back, err := flagfile.Parse(original)
				require.NoError(t, err)
				require.NoError(t, back.Save(path))
				assert.Eventually(t, func() bool { return assert.ObjectsAreEqual(want, values()) }, 5*time.Second,
					5*time.Millisecond, "%s, back to the first flags", p)
			}
		})
	}
}
