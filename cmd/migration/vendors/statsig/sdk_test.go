package statsig_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"maps"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	sdk "github.com/statsig-io/go-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/prove"
	reference "github.com/thomaspoignant/go-feature-flag/cmd/migration/reference/statsig"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/server"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors/statsig"
)

const (
	serverKey = "secret-already-used"
	clientKey = "client-already-used"
)

// service imports raw and serves it. It returns the URL and the path of the flag file.
func service(t *testing.T, raw []byte) (url, path string) {
	t.Helper()
	file, _, err := statsig.Vendor{}.Import(raw)
	require.NoError(t, err)
	path = filepath.Join(t.TempDir(), "production.yaml")
	require.NoError(t, file.Save(path))
	return serve(t, "file: "+path), path
}

func serveFile(t *testing.T, file *flagfile.File) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "production.yaml")
	require.NoError(t, file.Save(path))
	return serve(t, "file: "+path)
}

func serve(t *testing.T, from string) string {
	t.Helper()
	vendors.Register(statsig.Vendor{})
	config := filepath.Join(t.TempDir(), "migration.yaml")
	require.NoError(t, os.WriteFile(config, []byte(`
pollingInterval: 20ms
environments:
  - name: production
    vendor: statsig
    serverKeys: [`+serverKey+`]
    clientKeys: [`+clientKey+`]
    `+from), 0o600))
	cfg, err := server.LoadConfig(config)
	require.NoError(t, err)
	s, err := server.New(cfg, slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	wait, err := s.Start(ctx)
	require.NoError(t, err)
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(func() { cancel(); srv.CloseClientConnections(); srv.Close(); wait() })
	return srv.URL
}

func client(t *testing.T, url string) *sdk.Client {
	t.Helper()
	c, details := sdk.NewClientWithDetails(serverKey, &sdk.Options{
		API:                url + "/v1", // the only change in the application
		ConfigSyncInterval: 100 * time.Millisecond, IDListSyncInterval: 100 * time.Millisecond,
		StatsigLoggerOptions: sdk.StatsigLoggerOptions{DisableInitDiagnostics: true, DisableSyncDiagnostics: true},
		OutputLoggerOptions:  sdk.OutputLoggerOptions{LogCallback: func(string, error) {}},
	})
	require.True(t, details.Success)
	require.NoError(t, details.Error)
	require.Contains(t, string(details.Source), "Network")
	t.Cleanup(c.Shutdown)
	return c
}

func names(t *testing.T, raw []byte) []string {
	t.Helper()
	file, _, err := statsig.Vendor{}.Import(raw)
	require.NoError(t, err)
	list := make([]string, 0, len(file.Flags))
	for k := range file.Flags {
		list = append(list, k)
	}
	return list
}

func TestOfficialSDK(t *testing.T) {
	for seed := range uint64(3) {
		raw := reference.Reference{}.RandomEnvironment(rand.New(rand.NewPCG(seed, 7)), 25)
		url, _ := service(t, raw)
		want, err := reference.Reference{}.New(raw)
		require.NoError(t, err)
		users, err := reference.Reference{}.Contexts(raw)
		require.NoError(t, err)
		flags := names(t, raw)
		got := reference.NewEvaluator(client(t, url))
		r := rand.New(rand.NewPCG(1, 2))
		for range 300 {
			user := users(r)
			for _, flag := range flags {
				if why, _ := want.(prove.Skipper).Skip(flag, user); why != "" {
					continue // a random answer
				}
				a, b := want.Evaluate(flag, user), got.Evaluate(flag, user)
				require.True(t, reflect.DeepEqual(a, b), "%s for %v: want %v, got %v", flag, user, a, b)
			}
		}
		want.Close()
	}
}

const simple = `{"has_updates":true,"time":1700000000000,"feature_gates":[
	{"name":"beta","type":"feature_gate","salt":"s","enabled":true,"idType":"userID",
	 "entity":"feature_gate","defaultValue":false,
	 "rules":[{"name":"Testers","id":"r1","salt":"r1","passPercentage":100,"returnValue":true,
	  "idType":"userID","conditions":[
	   {"type":"unit_id","operator":"in_segment_list","targetValue":"testers","idType":"userID","additionalValues":{}}]}]},
	{"name":"checkout","type":"feature_gate","salt":"s","enabled":true,"idType":"userID",
	 "entity":"feature_gate","defaultValue":false,
	 "rules":[{"name":"Everyone","id":"r2","salt":"r2","passPercentage":100,"returnValue":true,
	  "idType":"userID","conditions":[
	   {"type":"public","additionalValues":{}}]}]}],
	"dynamic_configs":[],"layer_configs":[],"id_lists":{"testers":true},"id_list_contents":{"testers":["n4bQgYhM"]}}`

// n4bQgYhM is the hash of "test".

func TestChangesReachTheSDK(t *testing.T) {
	url, path := service(t, []byte(simple))
	c := client(t, url)
	user := func(id string) sdk.User { return sdk.User{UserID: id} }
	assert.True(t, c.CheckGate(user("test"), "beta"))
	assert.False(t, c.CheckGate(user("other"), "beta"))
	assert.True(t, c.CheckGate(user("other"), "checkout"))

	file, err := flagfile.Load(path)
	require.NoError(t, err)
	file.Flags["gate:checkout"].Disable = true
	list := file.Segments["testers"].Rules[0].If
	list.Values = append(list.Values, "2SmKENGw") // "other" is added
	const other = "2SmKENGw"
	require.Equal(t, other, list.Values[1])
	require.NoError(t, file.Save(path))
	assert.Eventually(t, func() bool { return !c.CheckGate(user("other"), "checkout") },
		5*time.Second, 20*time.Millisecond)

	// Nobody is left in the list: the file of the list is a new one.
	list.Values = []any{}
	require.NoError(t, file.Save(path))
	assert.Eventually(t, func() bool { return !c.CheckGate(user("test"), "beta") }, 5*time.Second, 20*time.Millisecond)
}

func do(t *testing.T, method, url string, header map[string]string, body []byte) (int, []byte, http.Header) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, url, bytes.NewReader(body))
	require.NoError(t, err)
	for k, v := range header {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp.StatusCode, data, resp.Header
}

func TestKeys(t *testing.T) {
	url, _ := service(t, []byte(simple))
	header := func(key string) map[string]string { return map[string]string{"STATSIG-API-KEY": key} }
	tests := []struct {
		name, method, path string
		header             map[string]string
		body               string
		want               int
	}{
		{"server key in the header", "GET", "/v1/download_config_specs", header(serverKey), "", 200},
		{"server key in the path", "GET", "/v1/download_config_specs/" + serverKey + ".json", nil, "", 200},
		{"server key, v2", "GET", "/v2/download_config_specs/" + serverKey + ".json", nil, "", 200},
		{"no key", "GET", "/v1/download_config_specs", nil, "", 401},
		{"unknown key", "GET", "/v1/download_config_specs", header("secret-other"), "", 401},
		{"client key", "GET", "/v1/download_config_specs", header(clientKey), "", 401},
		{"client key in the path", "GET", "/v1/download_config_specs/" + clientKey + ".json", nil, "", 401},
		{"client key, v2", "GET", "/v2/download_config_specs", header(clientKey), "", 401},
		{"client key, id lists", "POST", "/v1/get_id_lists", header(clientKey), "", 401},
		{"server key, id lists", "POST", "/v1/get_id_lists", header(serverKey), "{}", 200},
		{"server key, id lists with GET", "GET", "/v1/get_id_lists/" + serverKey + ".json", nil, "", 200},
		{"unknown list", "GET", "/v1/id_list_files/abc", header(serverKey), "", 404},
		{"client initialize", "POST", "/v1/initialize?k=" + clientKey, nil, `{"user":{"userID":"a"}}`, 200},
		{"server key on initialize", "POST", "/v1/initialize", header(serverKey), `{"user":{"userID":"a"}}`, 401},
		{"unknown key on initialize", "POST", "/v1/initialize?k=x", nil, `{"user":{"userID":"a"}}`, 401},
		{"bad body", "POST", "/v1/initialize?k=" + clientKey, nil, `{`, 400},
		{"bad encoding", "POST", "/v1/initialize?se=1&k=" + clientKey, nil, `!!`, 400},
		{"bad compression", "POST", "/v1/initialize?gz=1&k=" + clientKey, nil, `!!`, 400},
		{"large body", "POST", "/v1/initialize?k=" + clientKey, nil, strings.Repeat(" ", 2<<20), 413},
		{"events of a server", "POST", "/v1/log_event", header(serverKey), "{}", 202},
		{"events of a browser", "POST", "/v1/rgstr?k=" + clientKey, nil, "{}", 202},
		{"exception", "POST", "/v1/sdk_exception", header(serverKey), "{}", 202},
		{"events of nobody", "POST", "/v1/rgstr", nil, "{}", 401},
		{"question of a browser", "OPTIONS", "/v1/initialize", nil, "", 204},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			code, body, _ := do(t, tt.method, url+tt.path, tt.header, []byte(tt.body))
			assert.Equal(t, tt.want, code)
			if code == http.StatusUnauthorized {
				assert.NotContains(t, string(body), "Testers")
			}
			assert.NotContains(t, string(body), "id_list_contents")
		})
	}
}

func TestDocumentIsNotSentTwice(t *testing.T) {
	url, _ := service(t, []byte(simple))
	key := map[string]string{"STATSIG-API-KEY": serverKey}
	for _, path := range []string{"/v1/download_config_specs", "/v2/download_config_specs"} {
		_, body, _ := do(t, "GET", url+path, key, nil)
		var d struct {
			Time       int64 `json:"time"`
			HasUpdates bool  `json:"has_updates"`
		}
		require.NoError(t, json.Unmarshal(body, &d))
		require.True(t, d.HasUpdates)
		require.Positive(t, d.Time)
		since, err := json.Marshal(d.Time)
		require.NoError(t, err)
		_, body, _ = do(t, "GET", url+path+"?sinceTime="+string(since), key, nil)
		assert.JSONEq(t, `{"has_updates":false,"time":`+string(since)+`}`, string(body))
	}
}

func TestIDListFiles(t *testing.T) {
	url, path := service(t, []byte(simple))
	index := func() (out struct {
		Testers struct {
			URL    string `json:"url"`
			FileID string `json:"fileID"`
			Size   int    `json:"size"`
		} `json:"testers"`
	}) {
		_, body, _ := do(t, "POST", url+"/v1/get_id_lists", map[string]string{"STATSIG-API-KEY": serverKey}, []byte("{}"))
		require.NoError(t, json.Unmarshal(body, &out))
		return out
	}
	first := index().Testers
	code, body, _ := do(t, "GET", first.URL, nil, nil)
	assert.Equal(t, 200, code)
	assert.Equal(t, "+n4bQgYhM\n", string(body))

	file, err := flagfile.Load(path)
	require.NoError(t, err)
	list := file.Segments["testers"].Rules[0].If
	list.Values = append(list.Values, "abcdefgh")
	require.NoError(t, file.Save(path))
	require.Eventually(t, func() bool { return index().Testers.Size == 20 }, 5*time.Second, 20*time.Millisecond)
	second := index().Testers
	assert.Equal(t, first.FileID, second.FileID, "ids were only added")
	assert.Equal(t, first.URL, second.URL)
	code, body, header := do(t, "GET", second.URL, map[string]string{"Range": "bytes=10-"}, nil)
	assert.Equal(t, 206, code)
	assert.Equal(t, "+abcdefgh\n", string(body))
	assert.Equal(t, "10", header.Get("Content-Length"))
	_, body, _ = do(t, "GET", second.URL+"?range=10-", nil, nil)
	assert.Equal(t, "+abcdefgh\n", string(body))
	_, body, _ = do(t, "GET", second.URL, map[string]string{"Range": "bytes=20-"}, nil)
	assert.Empty(t, body)

	list.Values = list.Values[1:]
	require.NoError(t, file.Save(path))
	require.Eventually(t, func() bool { return index().Testers.FileID != first.FileID },
		5*time.Second, 20*time.Millisecond)
}

// TestInitialize compares what a browser receives with what the official SDK gives to servers that do the same.
func TestInitialize(t *testing.T) {
	size := reference.Size
	compared, skipped := 0, 0
	first := size("MIGRATION_SEED", 0)
	for seed := first; seed < first+size("MIGRATION_ENVIRONMENTS", 12); seed++ {
		r := rand.New(rand.NewPCG(uint64(seed), 3))
		var d map[string]any
		require.NoError(t, json.Unmarshal(reference.Reference{}.RandomEnvironment(r, 25), &d))
		for _, group := range []string{"dynamic_configs", "layer_configs"} {
			list, _ := d[group].([]any)
			for _, s := range list {
				if s := s.(map[string]any); seed%3 == 0 {
					s["type"] = "dynamic_config"
				}
			}
		}
		autotunes, _ := d["cmab_configs"].(map[string]any)
		for _, a := range autotunes {
			a.(map[string]any)["sampleRate"] = 0 // the users who explore have random answers
		}
		switch seed % 4 {
		case 1:
			d["sdk_keys_to_app_ids"] = map[string]any{clientKey: "app-1"}
		case 2:
			d["hashed_sdk_keys_to_app_ids"] = map[string]any{"0": "app-1"}
			d["hashed_sdk_keys_to_entities"] = map[string]any{
				sdkHash(clientKey): map[string]any{"gates": []any{"item-0"}, "configs": []any{"item-1"}},
			}
		}
		if seed%4 != 0 {
			d["session_replay_info"] = map[string]any{
				"recording_blocked": seed%4 == 1, "sampling_rate": seed % 2, "targeting_gate": "item-0",
				"session_recording_event_triggers":    map[string]any{"buy": map[string]any{"values": []any{"1"}}},
				"session_recording_exposure_triggers": map[string]any{"item-0": map[string]any{"sampling_rate": 1}},
			}
		}
		raw, err := json.Marshal(d)
		require.NoError(t, err)
		file, _, err := statsig.Vendor{}.Import(raw)
		require.NoError(t, err)
		if seed%2 == 1 {
			forEverybody(r, file)
			raw, err = statsig.Vendor{}.Render(file)
			require.NoError(t, err)
		}
		url := serveFile(t, file)
		want, err := reference.NewClient(raw)
		require.NoError(t, err)
		users, err := reference.Reference{}.Contexts(raw)
		require.NoError(t, err)
		for i := range size("MIGRATION_USERS", 60) {
			user := users(r)
			if user["userAgent"] == nil || user["userAgent"] == "" {
				user["userAgent"] = "Mozilla/5.0 (X11; Linux x86_64; rv:121.0) Gecko/20100101 Firefox/121.0"
			}
			if user["ip"] == nil || user["ip"] == "" {
				user["ip"] = "8.8.8.8"
			}
			hash := []string{"djb2", "none", "sha256"}[i%3]
			expected := want.GetClientInitializeResponseWithOptions(reference.ParseUser(user),
				&sdk.GCIROptions{ClientKey: clientKey, HashAlgorithm: hash})
			if !expected.HasUpdates {
				skipped++ // the Go SDK fails for all flags when one of them crashes
				continue
			}
			body, err := json.Marshal(map[string]any{"user": user, "hash": hash})
			require.NoError(t, err)
			path := "/v1/initialize?k=" + clientKey
			if i%2 == 0 {
				body = []byte(base64.StdEncoding.EncodeToString(body))
				slices.Reverse(body)
				path += "&se=1"
			}
			code, body, _ := do(t, "POST", url+path, nil, body)
			require.Equal(t, 200, code)
			var got map[string]any
			require.NoError(t, json.Unmarshal(body, &got))
			data, err := json.Marshal(expected)
			require.NoError(t, err)
			var wanted map[string]any
			require.NoError(t, json.Unmarshal(data, &wanted))
			for _, part := range []string{"feature_gates", "dynamic_configs", "layer_configs", "hash_used", "can_record_session",
				"session_recording_rate", "recording_blocked", "passes_session_recording_targeting",
				"session_recording_event_triggers", "session_recording_exposure_triggers"} {
				list, ok := wanted[part].(map[string]any)
				if !ok {
					require.Equal(t, wanted[part], got[part])
					continue
				}
				require.Len(t, got[part], len(list), part)
				for name, answer := range list {
					compared++
					if strings.HasPrefix(part, "session") {
						require.Equal(t, answer, got[part].(map[string]any)[name])
						continue
					}
					mine, _ := got[part].(map[string]any)[name].(map[string]any)
					require.Equal(t, answer, mine, "seed %d, %s %s for %v", seed, part, name, user)
				}
			}
		}
		want.Shutdown()
	}
	t.Logf("%d answers compared, %d users skipped", compared, skipped)
	assert.Greater(t, compared, 10*skipped)
}

// forEverybody writes rules and default rules that serve a variation, without split. The importer never does. The flags
// that Statsig wrote in a way that cannot be edited do not change.
func forEverybody(r *rand.Rand, file *flagfile.File) {
	for _, key := range slices.Sorted(maps.Keys(file.Flags)) {
		if strings.HasPrefix(key, "autotune:") {
			continue
		}
		before, edited := file.Flags[key], *file.Flags[key]
		f := &edited
		f.Targeting = slices.Clone(f.Targeting)
		file.Flags[key] = f
		names := slices.Sorted(maps.Keys(f.Variations))
		if r.IntN(2) == 0 {
			f.DefaultRule = &flagfile.Rule{Variation: &names[r.IntN(len(names))]}
		}
		for i := range f.Targeting {
			if rule := &f.Targeting[i]; r.IntN(4) == 0 && rule.Extra["asImported"] == nil && rule.Flag == "" {
				rule.Variation, rule.Split = &names[r.IntN(len(names))], nil
			}
		}
		if _, err := (statsig.Vendor{}).Render(file); err != nil {
			file.Flags[key] = before
		}
	}
}

func sdkHash(name string) string {
	var h int32
	for _, c := range name {
		h = h*31 + c
	}
	data, _ := json.Marshal(uint32(h))
	return string(data)
}

// TestUpstream puts the service in front of another one, like in front of Statsig.
func TestUpstream(t *testing.T) {
	url, path := service(t, []byte(simple))
	cache := serve(t, "upstream: {url: '"+url+"', token: '"+serverKey+"'}")
	require.Eventually(t, func() bool {
		code, _, _ := do(t, "GET", cache+"/v1/download_config_specs", map[string]string{"STATSIG-API-KEY": serverKey}, nil)
		return code == 200
	}, 5*time.Second, 20*time.Millisecond)
	c := client(t, cache)
	assert.True(t, c.CheckGate(sdk.User{UserID: "test"}, "beta"))
	assert.False(t, c.CheckGate(sdk.User{UserID: "x"}, "beta"))
	file, err := flagfile.Load(path)
	require.NoError(t, err)
	file.Segments["testers"].Rules[0].If.Values = []any{"abcdefgh"}
	require.NoError(t, file.Save(path))
	assert.Eventually(t, func() bool { return !c.CheckGate(sdk.User{UserID: "test"}, "beta") },
		5*time.Second, 20*time.Millisecond)
}
