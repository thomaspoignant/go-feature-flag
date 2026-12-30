package configcat_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"maps"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	sdk "github.com/configcat/go-sdk/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
	reference "github.com/thomaspoignant/go-feature-flag/cmd/migration/reference/configcat"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/server"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors/configcat"
)

const (
	sdkKey    = "configcat-sdk-1/0123456789012345678901/abcdefghijklmnopqrstuv"
	clientKey = "0123456789012345678901/client-client-client--"
)

// service imports raw and serves it. It returns the URL and the path of the flag file.
func service(t *testing.T, raw []byte) (string, string) {
	t.Helper()
	vendors.Register(configcat.Vendor{})
	file, _, err := configcat.Vendor{}.Import(raw)
	require.NoError(t, err)
	path := filepath.Join(t.TempDir(), "production.yaml")
	require.NoError(t, file.Save(path))
	config := filepath.Join(t.TempDir(), "migration.yaml")
	require.NoError(t, os.WriteFile(config, []byte(`
pollingInterval: 20ms
environments:
  - name: production
    vendor: configcat
    serverKeys: [`+sdkKey+`]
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
	t.Cleanup(func() { srv.Close(); cancel(); wait() })
	return srv.URL, path
}

func client(t *testing.T, url string) *sdk.Client {
	t.Helper()
	c := sdk.NewCustomClient(sdk.Config{
		SDKKey: sdkKey, BaseURL: url, // the only change in the application
		PollInterval: 50 * time.Millisecond, LogLevel: sdk.LogLevelNone,
	})
	t.Cleanup(c.Close)
	return c
}

func TestOfficialSDK(t *testing.T) {
	raw := reference.Reference{}.RandomEnvironment(rand.New(rand.NewPCG(3, 7)), 25)
	url, _ := service(t, raw)
	want, err := reference.Reference{}.New(raw)
	require.NoError(t, err)
	defer want.Close()
	users, err := reference.Reference{}.Contexts(raw)
	require.NoError(t, err)
	var native struct {
		F map[string]any `json:"f"`
	}
	require.NoError(t, json.Unmarshal(raw, &native))
	c := client(t, url)
	r := rand.New(rand.NewPCG(1, 2))
	for range 500 {
		user := users(r)
		id, ok := user["Identifier"].(string)
		if !ok {
			continue
		}
		// Lists need a Go type: they are covered by the comparison of the reference.
		maps.DeleteFunc(user, func(k string, v any) bool {
			_, isList := v.([]any)
			return isList || k == "Email" || k == "Country"
		})
		snap := c.Snapshot(&sdk.UserData{Identifier: id, Custom: user})
		for flag := range native.F {
			got := snap.GetValue(flag)
			if i, ok := got.(int); ok {
				got = float64(i)
			}
			require.Equal(t, want.Evaluate(flag, user).Value, got, "%s for %v", flag, user)
		}
	}
}

func TestChangeReachesTheApplication(t *testing.T) {
	url, path := service(t, []byte(`{"p":{"s":"x"},"f":{"checkout":{"t":0,"v":{"b":true},"r":[],"p":[]}}}`))
	c := client(t, url)
	require.True(t, c.GetBoolValue("checkout", false, nil))
	file, err := flagfile.Load(path)
	require.NoError(t, err)
	file.Flags["checkout"].Variations["false"] = false
	file.Flags["checkout"].DefaultRule.Variation = flagfile.Ptr("false")
	require.NoError(t, file.Save(path))
	assert.Eventually(t, func() bool { return !c.GetBoolValue("checkout", true, nil) }, 5*time.Second, 20*time.Millisecond)
}

func TestRoutes(t *testing.T) {
	url, _ := service(t, []byte(`{"p":{"s":"x"},"f":{}}`))
	call := func(method, path, etag string) *http.Response {
		req, err := http.NewRequestWithContext(t.Context(), method, url+path, nil)
		require.NoError(t, err)
		req.Header.Set("If-None-Match", etag)
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		t.Cleanup(func() { _ = resp.Body.Close() })
		return resp
	}
	etag := call("GET", "/configuration-files/"+sdkKey+"/config_v6.json", "").Header.Get("ETag")
	require.NotEmpty(t, etag)
	etag5 := call("GET", "/configuration-files/"+sdkKey+"/config_v5.json", "").Header.Get("ETag")
	require.NotEmpty(t, etag5)
	tests := []struct {
		name, method, path, etag string
		want                     int
	}{
		{"server key", "GET", sdkKey + "/config_v6.json", "", http.StatusOK},
		{"client key", "GET", clientKey + "/config_v6.json", "", http.StatusOK},
		{"unknown key", "GET", "a/b/config_v6.json", "", http.StatusUnauthorized},
		{"known version", "GET", sdkKey + "/config_v6.json", etag, http.StatusNotModified},
		{"known version, weak", "GET", sdkKey + "/config_v6.json", `"a", W/` + etag, http.StatusNotModified},
		{"other version", "GET", sdkKey + "/config_v6.json", `"a"`, http.StatusOK},
		{"format 5", "GET", sdkKey + "/config_v5.json", "", http.StatusOK},
		{"format 5, version of format 6", "GET", sdkKey + "/config_v5.json", etag, http.StatusOK},
		{"format 5, known version", "GET", clientKey + "/config_v5.json", etag5, http.StatusNotModified},
		{"format 5, unknown key", "GET", "a/b/config_v5.json", "", http.StatusUnauthorized},
		{"format 4", "GET", sdkKey + "/config_v4.json", "", http.StatusOK},
		{"format 3", "GET", sdkKey + "/config_v3.json", "", http.StatusNotFound},
		{"no key", "GET", "config_v5.json", "", http.StatusNotFound},
		{"preflight", "OPTIONS", sdkKey + "/config_v6.json", "", http.StatusNoContent},
		{"write", "POST", sdkKey + "/config_v6.json", "", http.StatusMethodNotAllowed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp := call(tt.method, "/configuration-files/"+tt.path, tt.etag)
			assert.Equal(t, tt.want, resp.StatusCode)
			if tt.want < 400 {
				assert.Equal(t, "*", resp.Header.Get("Access-Control-Allow-Origin"))
			}
		})
	}
}

func TestFetch(t *testing.T) {
	const doc = `{"p":{"s":"x"},"f":{}}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, password, _ := r.BasicAuth()
		switch {
		case r.URL.Path == "/configuration-files/a/b/config_v6.json":
			_, _ = w.Write([]byte(doc))
		case user != "u" || password != "p:w":
			w.WriteHeader(http.StatusUnauthorized)
		case r.URL.Path == "/v1/products/shop/configs":
			_, _ = w.Write([]byte(`[{"configId":"c1","name":"Main"}]`))
		case r.URL.Path == "/v1/products/shop/environments":
			_, _ = w.Write([]byte(`[{"environmentId":"e1","name":"Production"},{"environmentId":"e2","name":"Test"}]`))
		default:
			_, _ = w.Write([]byte(`{"primary":"a/b"}`))
		}
	}))
	defer srv.Close()
	v := configcat.Vendor{}
	envs, err := v.Fetch(t.Context(), vendors.FetchOptions{URL: srv.URL, Keys: []string{"production=a/b"}})
	require.NoError(t, err)
	assert.Equal(t, []vendors.Environment{{Name: "production", Raw: []byte(doc)}}, envs)

	_, err = v.Fetch(t.Context(), vendors.FetchOptions{URL: srv.URL, Keys: []string{"secret/key"}})
	require.ErrorContains(t, err, "401")
	assert.NotContains(t, err.Error(), "secret")

	// The keys are listed by the API, then the documents come from the CDN.
	cdn := &http.Client{Transport: toServer{srv.URL}}
	envs, err = v.Fetch(t.Context(), vendors.FetchOptions{URL: srv.URL, Token: "u:p:w", Project: "shop", Client: cdn})
	require.NoError(t, err)
	require.Len(t, envs, 2)
	assert.Equal(t, "Main Test", envs[1].Name)

	_, err = v.Fetch(t.Context(), vendors.FetchOptions{})
	require.Error(t, err)
}

// toServer sends every request to a test server.
type toServer struct{ url string }

func (s toServer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.URL.Scheme, r.URL.Host = "http", strings.TrimPrefix(s.url, "http://")
	return http.DefaultTransport.RoundTrip(r)
}
