package growthbook_test

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	sdk "github.com/growthbook/growthbook-golang"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
	reference "github.com/thomaspoignant/go-feature-flag/cmd/migration/reference/growthbook"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/server"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors/growthbook"
)

const (
	clientKey = "sdk-abc123"
	serverKey = "sdk-server1"
)

// service imports raw and serves it. It returns the URL and the path of the flag file.
func service(t *testing.T, raw []byte, options ...string) (string, string) {
	t.Helper()
	file, _, err := growthbook.Vendor{}.Import(raw)
	require.NoError(t, err)
	path := filepath.Join(t.TempDir(), "production.yaml")
	require.NoError(t, file.Save(path))
	return start(t, "file: "+path+"\n    "+strings.Join(options, "\n    ")), path
}

// start serves an environment.
func start(t *testing.T, options string) string {
	t.Helper()
	s, err := configured(t, options)
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	wait, err := s.Start(ctx)
	require.NoError(t, err)
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(func() { srv.CloseClientConnections(); srv.Close(); cancel(); wait() })
	return srv.URL
}

func configured(t *testing.T, options string) (*server.Server, error) {
	t.Helper()
	vendors.Register(growthbook.Vendor{})
	config := filepath.Join(t.TempDir(), "migration.yaml")
	require.NoError(t, os.WriteFile(config, []byte(`
pollingInterval: 20ms
environments:
  - name: production
    vendor: growthbook
    serverKeys: [`+serverKey+`]
    clientKeys: [`+clientKey+`]
    `+options), 0o600))
	cfg, err := server.LoadConfig(config)
	require.NoError(t, err)
	return server.New(cfg, slog.New(slog.DiscardHandler))
}

func client(t *testing.T, url string, source sdk.ClientOption) *sdk.Client {
	t.Helper()
	c, err := sdk.NewClient(context.Background(), sdk.WithClientKey(clientKey), source,
		sdk.WithApiHost(url), // the only change in the application
		sdk.WithLogger(slog.New(slog.DiscardHandler)))
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })
	require.NoError(t, c.EnsureLoaded(t.Context()))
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
		Features map[string]any `json:"features"`
	}
	require.NoError(t, json.Unmarshal(raw, &native))
	c := client(t, url, sdk.WithPollDataSource(time.Hour))
	r := rand.New(rand.NewPCG(1, 2))
	for range 500 {
		user := users(r)
		u, err := c.WithAttributes(user)
		require.NoError(t, err)
		for flag := range native.Features {
			require.Equal(t, want.Evaluate(flag, user).Value, u.EvalFeature(t.Context(), flag).Value, "%s for %v", flag, user)
		}
	}
}

func TestChangeReachesTheApplication(t *testing.T) {
	for name, source := range map[string]sdk.ClientOption{
		"polling": sdk.WithPollDataSource(30 * time.Millisecond), "streaming": sdk.WithSseDataSource(),
	} {
		t.Run(name, func(t *testing.T) {
			// GrowthBook gives a date: a document edited here must not look older.
			url, path := service(t, []byte(`{"dateUpdated":"2099-01-01T00:00:00Z","features":{"checkout":{"defaultValue":true}}}`))
			c := client(t, url, source)
			require.Equal(t, true, c.EvalFeature(t.Context(), "checkout").Value)
			file, err := flagfile.Load(path)
			require.NoError(t, err)
			file.Flags["checkout"].Variations["false"] = false
			file.Flags["checkout"].DefaultRule.Variation = flagfile.Ptr("false")
			require.NoError(t, file.Save(path))
			assert.Eventually(t, func() bool {
				return c.EvalFeature(context.Background(), "checkout").Value == false
			}, 10*time.Second, 20*time.Millisecond)
		})
	}
}

func TestRoutes(t *testing.T) {
	url, _ := service(t, []byte(`{"features":{}}`))
	call := func(method, path, etag string) *http.Response {
		req, err := http.NewRequestWithContext(t.Context(), method, url+path, nil)
		require.NoError(t, err)
		req.Header.Set("If-None-Match", etag)
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		t.Cleanup(func() { _ = resp.Body.Close() })
		return resp
	}
	etag := call("GET", "/api/features/"+clientKey, "").Header.Get("ETag")
	require.NotEmpty(t, etag)
	tests := []struct {
		name, method, path, etag string
		want                     int
	}{
		{"client key", "GET", "/api/features/" + clientKey, "", http.StatusOK},
		{"server key", "GET", "/api/features/" + serverKey, "", http.StatusOK},
		{"unknown key", "GET", "/api/features/sdk-x", "", http.StatusUnauthorized},
		{"known version", "GET", "/api/features/" + clientKey, etag, http.StatusNotModified},
		{"known version, weak", "GET", "/api/features/" + clientKey, `"a", W/` + etag, http.StatusNotModified},
		{"other version", "GET", "/api/features/" + clientKey, `"a"`, http.StatusOK},
		{"stream, unknown key", "GET", "/sub/sdk-x", "", http.StatusUnauthorized},
		{"remote evaluation", "POST", "/api/eval/" + clientKey, "", http.StatusNotImplemented},
		{"preflight", "OPTIONS", "/api/eval/" + clientKey, "", http.StatusNoContent},
		{"write", "POST", "/api/features/" + clientKey, "", http.StatusMethodNotAllowed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp := call(tt.method, tt.path, tt.etag)
			assert.Equal(t, tt.want, resp.StatusCode)
			if tt.want != http.StatusMethodNotAllowed {
				assert.Equal(t, "*", resp.Header.Get("Access-Control-Allow-Origin"))
			}
			if tt.want == http.StatusOK {
				assert.Equal(t, "enabled", resp.Header.Get("X-Sse-Support"))
			}
		})
	}

	resp := call("GET", "/sub/"+clientKey, "")
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Contains(t, resp.Header.Get("Content-Type"), "text/event-stream")
	event := ""
	for lines := bufio.NewScanner(resp.Body); lines.Scan() && !strings.HasPrefix(lines.Text(), "data:"); {
		event += lines.Text() + "\n"
	}
	assert.Contains(t, event, "event: features")
}

// TestDocument reads the document like an application without SDK, from the API and from the stream.
func TestDocument(t *testing.T) {
	const secret = "MDEyMzQ1Njc4OWFiY2RlZg==" // 0123456789abcdef
	const date = "2026-01-02T03:04:05.678Z"
	section := growthbook.EncryptForTest(t, secret, `{"a":{"defaultValue":1}}`)
	for name, original := range map[string]string{
		"clear":     `{"status":200,"features":{"a":{"defaultValue":1}},"experiments":[],"dateUpdated":"` + date + `"}`,
		"encrypted": `{"status":200,"features":{},"dateUpdated":"` + date + `","encryptedFeatures":"` + section + `"}`,
	} {
		t.Run(name, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(original))
			}))
			defer upstream.Close()
			imported, err := growthbook.Vendor{}.Fetch(t.Context(), vendors.FetchOptions{
				URL: upstream.URL, Keys: []string{"sdk-1:" + secret},
			})
			require.NoError(t, err)
			url, path := service(t, imported[0].Raw, "decryptionKey: "+secret)
			c, err := sdk.NewClient(t.Context(), sdk.WithClientKey(clientKey), sdk.WithDecryptionKey(secret), sdk.WithApiHost(url),
				sdk.WithSseDataSource(), sdk.WithLogger(slog.New(slog.DiscardHandler)))
			require.NoError(t, err)
			defer func() { _ = c.Close() }()
			require.NoError(t, c.EnsureLoaded(t.Context()))
			require.InDelta(t, 1, c.EvalFeature(t.Context(), "a").Value, 0)

			stream, err := http.Get(url + "/sub/" + clientKey) //nolint:noctx // closed below
			require.NoError(t, err)
			defer func() { _ = stream.Body.Close() }()
			lines := bufio.NewScanner(stream.Body)
			event := func() string {
				for lines.Scan() {
					if data, ok := strings.CutPrefix(lines.Text(), "data: "); ok {
						return data
					}
				}
				return ""
			}
			check := func(sent, after string) string {
				var want, got map[string]any
				require.NoError(t, json.Unmarshal([]byte(original), &want))
				require.NoError(t, json.Unmarshal([]byte(sent), &got))
				last, _ := got["dateUpdated"].(string)
				_, err := time.Parse("2006-01-02T15:04:05.000Z", last)
				require.NoError(t, err)
				assert.Greater(t, last, after)
				delete(want, "dateUpdated")
				delete(got, "dateUpdated")
				assert.NotContains(t, sent, "defaultValue")
				assert.NotEmpty(t, got["encryptedFeatures"])
				want["features"] = map[string]any{}
				for name := range got {
					if strings.HasPrefix(name, "encrypted") {
						delete(want, name)
						delete(got, name)
					}
				}
				if after == date { // not edited yet
					assert.Equal(t, want, got)
				}
				return last
			}
			first := check(event(), date)
			resp, err := http.Get(url + "/api/features/" + clientKey) //nolint:noctx // the test server
			require.NoError(t, err)
			defer func() { _ = resp.Body.Close() }()
			assert.Equal(t, "enabled", resp.Header.Get("X-Sse-Support"))
			assert.NotEmpty(t, resp.Header.Get("ETag"))
			assert.True(t, strings.HasPrefix(resp.Header.Get("Content-Type"), "application/json"))
			body, err := io.ReadAll(resp.Body)
			require.NoError(t, err)
			assert.Equal(t, first, check(string(body), date))

			file, err := flagfile.Load(path)
			require.NoError(t, err)
			f := file.Flags["a"]
			f.Variations[*f.DefaultRule.Variation] = 2.0
			require.NoError(t, file.Save(path))
			check(event(), first)
			assert.Eventually(t, func() bool {
				return c.EvalFeature(context.Background(), "a").Value == 2.0
			}, 10*time.Second, 20*time.Millisecond)
		})
	}
}

// A cache in front of GrowthBook also encrypts what GrowthBook sends in clear.
func TestEncryptedCache(t *testing.T) {
	const secret = "MDEyMzQ1Njc4OWFiY2RlZg==" // 0123456789abcdef
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"features":{"a":{"defaultValue":1}},"savedGroups":{"staff":["ann"]}}`))
	}))
	defer upstream.Close()
	url := start(t, "decryptionKey: "+secret+"\n    upstream: {url: "+upstream.URL+", token: sdk-1}")
	require.Eventually(t, func() bool {
		resp, err := http.Get(url + "/api/features/" + clientKey) //nolint:noctx // the test server
		if err != nil {
			return false
		}
		_ = resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	}, 10*time.Second, 20*time.Millisecond)
	c, err := sdk.NewClient(t.Context(), sdk.WithClientKey(clientKey), sdk.WithDecryptionKey(secret), sdk.WithApiHost(url),
		sdk.WithPollDataSource(20*time.Millisecond), sdk.WithLogger(slog.New(slog.DiscardHandler)))
	require.NoError(t, err)
	defer func() { _ = c.Close() }()
	require.NoError(t, c.EnsureLoaded(t.Context()))
	require.InDelta(t, 1, c.EvalFeature(t.Context(), "a").Value, 0)
	resp, err := http.Get(url + "/api/features/" + clientKey) //nolint:noctx // the test server
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	for _, text := range []string{"defaultValue", "staff", "ann"} {
		assert.NotContains(t, string(body), text)
	}
	assert.Contains(t, string(body), "encryptedSavedGroups")
}

func TestInvalidDecryptionKey(t *testing.T) {
	for _, key := range []string{"wrong", "AAAA"} {
		_, err := configured(t, "file: unused\n    decryptionKey: "+key)
		require.ErrorContains(t, err, `environment "production": invalid decryptionKey`)
		assert.NotContains(t, err.Error(), key)
	}
}

func TestFetch(t *testing.T) {
	const doc = `{"features":{}}`
	const secret = "MDEyMzQ1Njc4OWFiY2RlZg==" // 0123456789abcdef
	section := growthbook.EncryptForTest(t, secret, `{"a":{"defaultValue":1}}`)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/features/sdk-1":
			_, _ = w.Write([]byte(doc))
		case r.URL.Path == "/api/features/sdk-2":
			_, _ = w.Write([]byte(`{"features":{},"encryptedFeatures":"` + section + `"}`))
		case r.Header.Get("Authorization") != "Bearer token":
			w.WriteHeader(http.StatusUnauthorized)
		case r.URL.Path == "/api/v1/sdk-connections" && r.URL.Query().Get("offset") == "0":
			_, _ = w.Write([]byte(`{"sdkConnections":[{"name":"Production","key":"sdk-1"}],"hasMore":true,"nextOffset":1}`))
		case r.URL.Path == "/api/v1/sdk-connections":
			_, _ = w.Write([]byte(`{"sdkConnections":[{"name":"Test","key":"sdk-2","encryptPayload":true,"encryptionKey":"` +
				secret + `"}],"hasMore":false}`))
		}
	}))
	defer srv.Close()
	v := growthbook.Vendor{}
	for name, o := range map[string]vendors.FetchOptions{
		"keys":  {Keys: []string{"Production=sdk-1", "Test=sdk-2:" + secret}},
		"token": {Token: "token"},
	} {
		t.Run(name, func(t *testing.T) {
			o.URL = srv.URL
			envs, err := v.Fetch(t.Context(), o)
			require.NoError(t, err)
			require.Len(t, envs, 2)
			assert.Equal(t, vendors.Environment{Name: "Production", Raw: []byte(doc)}, envs[0])
			assert.Equal(t, "Test", envs[1].Name)
			assert.JSONEq(t, `{"features":{"a":{"defaultValue":1}},"encryptedFeatures":""}`, string(envs[1].Raw))
		})
	}
	envs, err := v.Fetch(t.Context(), vendors.FetchOptions{URL: srv.URL, Keys: []string{"sdk-2:" + secret}})
	require.NoError(t, err)
	assert.Equal(t, "environment-1", envs[0].Name)

	for _, u := range []string{srv.URL, "http://127.0.0.1:1", "http://bad host"} {
		_, err = v.Fetch(t.Context(), vendors.FetchOptions{URL: u, Keys: []string{"sdk-hidden:" + secret}})
		require.Error(t, err)
		assert.NotContains(t, err.Error(), "hidden")
		assert.NotContains(t, err.Error(), secret)
	}
	_, err = v.Fetch(t.Context(), vendors.FetchOptions{URL: srv.URL, Token: "wrong"})
	require.ErrorContains(t, err, "401")
	_, err = v.Fetch(t.Context(), vendors.FetchOptions{})
	require.Error(t, err)
}
