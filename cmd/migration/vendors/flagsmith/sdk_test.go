package flagsmith_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	client "github.com/Flagsmith/flagsmith-go-client/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
	reference "github.com/thomaspoignant/go-feature-flag/cmd/migration/reference/flagsmith"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/server"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors/flagsmith"
)

const (
	serverKey = "ser.the-key-already-used"
	clientKey = "client-key"
)

// service imports raw and serves it. It returns the URL and the path of the flag file.
func service(t *testing.T, raw []byte) (string, string) {
	t.Helper()
	vendors.Register(flagsmith.Vendor{})
	file, _, err := flagsmith.Vendor{}.Import(raw)
	require.NoError(t, err)
	path := filepath.Join(t.TempDir(), "production.yaml")
	require.NoError(t, file.Save(path))
	config := filepath.Join(t.TempDir(), "migration.yaml")
	require.NoError(t, os.WriteFile(config, []byte(`
pollingInterval: 20ms
environments:
  - name: production
    vendor: flagsmith
    serverKeys: [`+serverKey+`]
    clientKeys: [`+clientKey+`]
    file: `+path), 0o600))
	cfg, err := server.LoadConfig(config)
	require.NoError(t, err)
	s, err := server.New(cfg, slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	wait, err := s.Start(ctx)
	require.NoError(t, err)
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(func() { cancel(); srv.CloseClientConnections(); srv.Close(); wait() })
	return srv.URL, path
}

func local(t *testing.T, url string, options ...client.Option) *client.Client {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	c := client.NewClient(serverKey, append([]client.Option{
		client.WithBaseURL(url + "/api/v1/"), // the only change in the application
		client.WithLocalEvaluation(ctx),
		client.WithSlogLogger(slog.New(slog.DiscardHandler)),
	}, options...)...)
	require.NoError(t, c.UpdateEnvironment(ctx))
	return c
}

// sdkFlags asks the official SDK for the flags of a user.
func sdkFlags(t *testing.T, c *client.Client, user map[string]any) map[string]client.Flag {
	t.Helper()
	var flags client.Flags
	var err error
	if id, ok := user["identifier"].(string); ok {
		var traits []*client.Trait //nolint:prealloc // a test
		for k, v := range user["traits"].(map[string]any) {
			traits = append(traits, &client.Trait{TraitKey: k, TraitValue: v})
		}
		flags, err = c.GetIdentityFlags(t.Context(), id, traits)
	} else {
		flags, err = c.GetEnvironmentFlags(t.Context()) //nolint:staticcheck // applications still use it
	}
	require.NoError(t, err)
	out := map[string]client.Flag{}
	for _, f := range flags.AllFlags() {
		out[f.FeatureName] = f
	}
	return out
}

func TestOfficialSDK(t *testing.T) {
	t.Setenv(reference.PythonEnv, "")
	raw := reference.Reference{}.RandomEnvironment(rand.New(rand.NewPCG(3, 7)), 12)
	url, _ := service(t, raw)
	want, err := reference.Reference{}.New(raw)
	require.NoError(t, err)
	users, err := reference.Reference{}.Contexts(raw)
	require.NoError(t, err)
	c, r := local(t, url), rand.New(rand.NewPCG(1, 2))
	for range 1000 {
		user := users(r)
		flags := sdkFlags(t, c, user)
		require.Len(t, flags, 12)
		for name, f := range flags {
			expected := want.Evaluate(name, user).Value.(map[string]any)
			if expected["enabled"] != f.Enabled || !reflect.DeepEqual(expected["value"], f.Value) {
				t.Fatalf("%s for %v: want %v, got %+v", name, user, expected, f)
			}
		}
	}
}

// TestRemoteEvaluation uses the official SDK in its default mode, and compares with what our engine answers.
func TestRemoteEvaluation(t *testing.T) {
	raw := reference.Reference{}.RandomEnvironment(rand.New(rand.NewPCG(3, 8)), 8)
	url, _ := service(t, raw)
	users, err := reference.Reference{}.Contexts(raw)
	require.NoError(t, err)
	e, r := evaluator(t, raw), rand.New(rand.NewPCG(1, 2))
	for _, key := range []string{serverKey, clientKey} {
		c := client.NewClient(key, client.WithBaseURL(url+"/api/v1/"), client.WithRemoteEvaluation(),
			client.WithSlogLogger(slog.New(slog.DiscardHandler)))
		for range 200 {
			user := users(r)
			delete(user, "engine")
			if user["identifier"] == nil {
				delete(user, "traits")
			} else if user["identifier"] == "" {
				continue // seen as an anonymous user, see TestIdentityAnswer
			}
			for name, f := range sdkFlags(t, c, user) {
				a := e.Evaluate(name, user)
				require.Empty(t, a.Error)
				value := a.Value.(map[string]any)
				require.Equal(t, value["enabled"], f.Enabled, "%s for %v", name, user)
				require.Equal(t, flagfile.Rounded(value["value"]), f.Value, "%s for %v", name, user)
				require.NotEmpty(t, f.Reason)
			}
		}
	}
}

func TestRealtime(t *testing.T) {
	url, path := service(t, document("[]"))
	c := local(t, url, client.WithRealtime(), client.WithRealtimeBaseURL(url+"/"),
		client.WithEnvironmentRefreshInterval(time.Second))
	user := map[string]any{"identifier": "u", "traits": map[string]any{}}
	require.Equal(t, "old", sdkFlags(t, c, user)["checkout"].Value)
	file, err := flagfile.Load(path)
	require.NoError(t, err)
	file.Flags["checkout"].Variations["default"] = map[string]any{"enabled": false, "value": "changed"}
	require.NoError(t, file.Save(path))
	require.Eventually(t, func() bool { return sdkFlags(t, c, user)["checkout"].Value == "changed" },
		10*time.Second, 20*time.Millisecond)
}

func call(t *testing.T, method, url, key, body string) (int, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, url, strings.NewReader(body))
	require.NoError(t, err)
	if key != "" {
		req.Header.Set("X-Environment-Key", key)
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp.StatusCode, string(data)
}

func TestKeys(t *testing.T) {
	url, _ := service(t, document("[]"))
	identity := `{"identifier":"u","traits":[]}`
	tests := []struct {
		name, method, path, key, body string
		want                          int
	}{
		{"definitions", "GET", "environment-document/", serverKey, "", 200},
		{"client key never gives the definitions", "GET", "environment-document/", clientKey, "", 401},
		{"definitions without key", "GET", "environment-document/", "", "", 401},
		{"flags", "GET", "flags/", clientKey, "", 200},
		{"flags with a server key", "GET", "flags/", serverKey, "", 200},
		{"without the slash", "GET", "flags", clientKey, "", 200},
		{"flags with an unknown key", "GET", "flags/", "nope", "", 401},
		{"flags without key", "GET", "flags/", "", "", 401},
		{"one flag", "GET", "flags/?feature=checkout", clientKey, "", 200},
		{"one unknown flag", "GET", "flags/?feature=nope", clientKey, "", 404},
		{"identity", "GET", "identities/?identifier=u", clientKey, "", 200},
		{"identity without identifier", "GET", "identities/", clientKey, "", 400},
		{"identity with traits", "POST", "identities/", clientKey, identity, 200},
		{"identity without key", "POST", "identities/", "", identity, 401},
		{"invalid identity", "POST", "identities/", clientKey, `{`, 400},
		{"huge identity", "POST", "identities/", clientKey, strings.Repeat(" ", 11<<20), 413},
		{"analytics", "POST", "analytics/flags/", clientKey, `{"checkout":1}`, 200},
		{"analytics without key", "POST", "analytics/flags/", "", `{}`, 401},
		{"former traits", "POST", "traits/", clientKey, `{"identity":{"identifier":"u"},"trait_key":"a","trait_value":1}`,
			200},
		{"browser", "OPTIONS", "identities/", "", "", 204},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			status, body := call(t, tt.method, url+"/api/v1/"+tt.path, tt.key, tt.body)
			assert.Equal(t, tt.want, status, body)
			assert.NotContains(t, body, serverKey)
		})
	}
	status, _ := call(t, "GET", url+"/sse/environments/nope/stream", "", "")
	assert.Equal(t, 401, status)
}

func TestIdentityAnswer(t *testing.T) {
	url, path := service(t, oneCondition("GREATER_THAN", "age", "17"))
	type answer struct {
		Identifier string           `json:"identifier"`
		Flags      []map[string]any `json:"flags"`
		Traits     []map[string]any `json:"traits"`
	}
	ask := func(body string) answer {
		status, data := call(t, "POST", url+"/api/v1/identities/", clientKey, body)
		require.Equal(t, 200, status, data)
		var a answer
		require.NoError(t, json.Unmarshal([]byte(data), &a))
		return a
	}
	feature := map[string]any{"id": 100.0, "name": "checkout", "type": "STANDARD"}
	tests := []struct {
		name, body, reason string
		enabled            bool
		value              any
		traits             int
	}{
		{"in the segment", `{"identifier":"u","traits":[{"trait_key":"age","trait_value":18},{"trait_key":"gone","trait_value":null}]}`,
			"TARGETING_MATCH; segment=beta", true, "new", 1},
		{"traits of a previous call are forgotten", `{"identifier":"u"}`, "DEFAULT", false, "old", 0},
		{"identity", `{"identifier":"boss"}`, "TARGETING_MATCH; segment=identity_overrides", true, 42.0, 0},
		{"no identifier", `{"identifier":null,"transient":true,"traits":[{"trait_key":"age","trait_value":18}]}`,
			"TARGETING_MATCH; segment=beta", true, "new", 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := ask(tt.body)
			assert.NotEmpty(t, a.Identifier)
			assert.Len(t, a.Traits, tt.traits)
			assert.Equal(t, []map[string]any{{"feature": feature, "enabled": tt.enabled, "feature_state_value": tt.value,
				"reason": tt.reason, "variant": nil}}, a.Flags)
		})
	}
	// Settings of the environment.
	file, err := flagfile.Load(path)
	require.NoError(t, err)
	file.Extra["hideDisabledFlags"] = true
	require.NoError(t, file.Save(path))
	require.Eventually(t, func() bool { return len(ask(`{"identifier":"u"}`).Flags) == 0 }, 5*time.Second,
		10*time.Millisecond)
	assert.Len(t, ask(`{"identifier":"boss"}`).Flags, 1)
}

func TestFetch(t *testing.T) {
	url, _ := service(t, document("[]"))
	api := http.NewServeMux()
	pages := map[string]string{
		"":  `{"name":"Paged","api_key":"k","feature_states":[],"identity_overrides":[{"identifier":"a"}]}`,
		"2": `{"name":"Paged","api_key":"k","feature_states":[],"identity_overrides":[{"identifier":"b"}]}`,
	}
	api.HandleFunc("GET /api/v1/environment-document/", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Environment-Key") != "ser.paged" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		page := r.URL.Query().Get("page_id")
		if page == "" {
			w.Header().Set("Link", `</api/v1/environment-document/?page_id=2>; rel="next"`)
		}
		_, _ = io.WriteString(w, pages[page])
	})
	api.HandleFunc("GET /api/v1/environments/", func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "Api-Key secret", r.Header.Get("Authorization"))
		assert.Equal(t, "9", r.URL.Query().Get("project"))
		_, _ = io.WriteString(w, `{"results":[{"name":"Paged","api_key":"k"}]}`)
	})
	api.HandleFunc("GET /api/v1/environments/k/api-keys/", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `[{"key":"ser.old","active":false},{"key":"ser.paged","active":true}]`)
	})
	srv := httptest.NewServer(api)
	t.Cleanup(srv.Close)
	tests := []struct {
		name string
		o    vendors.FetchOptions
		want string
		ids  int
		err  bool
	}{
		{"server key", vendors.FetchOptions{URL: url, Keys: []string{"prod=" + serverKey}}, "prod", 1, false},
		{"name of the document", vendors.FetchOptions{URL: url + "/api/v1/", Keys: []string{serverKey}}, "Production", 1,
			false},
		{"several pages", vendors.FetchOptions{URL: srv.URL, Keys: []string{"ser.paged"}}, "Paged", 2, false},
		{"organisation key", vendors.FetchOptions{URL: srv.URL, Token: "secret", Project: "9"}, "Paged", 2, false},
		{"snapshot", vendors.FetchOptions{Snapshot: document("[]")}, "snapshot", 1, false},
		{"client key", vendors.FetchOptions{URL: url, Keys: []string{clientKey}}, "", 0, true},
		{"wrong key", vendors.FetchOptions{URL: url, Keys: []string{"ser.nope"}}, "", 0, true},
		{"nothing", vendors.FetchOptions{URL: url}, "", 0, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			envs, err := flagsmith.Vendor{}.Fetch(t.Context(), tt.o)
			if tt.err {
				require.Error(t, err)
				assert.NotContains(t, err.Error(), "ser.nope")
				return
			}
			require.NoError(t, err)
			require.Len(t, envs, 1)
			assert.Equal(t, tt.want, envs[0].Name)
			var doc struct {
				Identities []any `json:"identity_overrides"`
			}
			require.NoError(t, json.Unmarshal(envs[0].Raw, &doc))
			assert.Len(t, doc.Identities, tt.ids)
		})
	}
}

func TestFromOpenFeature(t *testing.T) {
	tests := []struct {
		name     string
		in, want map[string]any
	}{
		{"nobody", map[string]any{"plan": "pro"}, map[string]any{}},
		{"flat", map[string]any{"targetingKey": "u", "plan": "pro", "transient": true},
			map[string]any{"identifier": "u", "traits": map[string]any{"plan": "pro"}}},
		{"nested wins", map[string]any{"targetingKey": "u", "plan": "pro", "traits": map[string]any{"plan": "free"}},
			map[string]any{"identifier": "u", "traits": map[string]any{"plan": "free"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) { assert.Equal(t, tt.want, flagsmith.Vendor{}.FromOpenFeature(tt.in)) })
	}
}
