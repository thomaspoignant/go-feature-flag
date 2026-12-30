package server_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/server"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors"
)

// fake is a vendor whose documents are flag files.
type fake struct{}

func (fake) Name() string            { return "fake" }
func (fake) Dialect() engine.Dialect { return dialect{} }

func (fake) Import(raw []byte) (*flagfile.File, []vendors.Warning, error) {
	f, err := flagfile.Parse(raw)
	return f, []vendors.Warning{{Flag: "a", Message: "to read"}}, err
}
func (fake) Render(f *flagfile.File) ([]byte, error) { return f.Marshal("json") }

func (fake) Fetch(ctx context.Context, o vendors.FetchOptions) ([]vendors.Environment, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, o.URL+"/flags", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", o.Keys[0])
	res, err := o.Client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return nil, errors.New(res.Status)
	}
	raw, err := io.ReadAll(res.Body)
	return []vendors.Environment{{Name: "x", Raw: raw}}, err
}

func (fake) Routes(mux *http.ServeMux, envs vendors.Environments) {
	mux.HandleFunc("GET /fake", func(w http.ResponseWriter, r *http.Request) {
		e := envs.Find("fake", vendors.ServerKey, r.Header.Get("Authorization"))
		if e == nil {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if s := e.Current(); s != nil {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(s.Payload)
		}
	})
	mux.HandleFunc("POST /usage", func(_ http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		envs.Find("fake", vendors.ServerKey, r.Header.Get("Authorization")).Forward("/usage", r.Header, body)
	})
}

type dialect struct{ engine.Dialect }

func (dialect) Prepare(ctx map[string]any) (any, error) { return ctx, nil }

func flag(value string) string {
	return `{"formatVersion":1,"source":{"vendor":"fake"},"flags":{"a":{"variations":{"x":"` + value +
		`"},"defaultRule":{"variation":"x"}}}}`
}

func start(t *testing.T, config string) (url string, stop func()) {
	t.Helper()
	vendors.Register(fake{})
	path := filepath.Join(t.TempDir(), "migration.yaml")
	require.NoError(t, os.WriteFile(path, []byte("pollingInterval: 10ms\nenvironments:\n"+config), 0o600))
	cfg, err := server.LoadConfig(path)
	require.NoError(t, err)
	s, err := server.New(cfg, slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	wait, err := s.Start(ctx)
	require.NoError(t, err)
	srv := httptest.NewServer(s.Handler())
	stop = func() { cancel(); srv.Close(); wait() }
	t.Cleanup(stop)
	return srv.URL, stop
}

func call(t *testing.T, method, url, key string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(method, url, http.NoBody)
	require.NoError(t, err)
	req.Header.Set("Authorization", key)
	res, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = res.Body.Close() }()
	body, err := io.ReadAll(res.Body)
	require.NoError(t, err)
	return res.StatusCode, string(body)
}

// value is what the flag "a" serves.
func value(t *testing.T, url string) string {
	t.Helper()
	_, body := call(t, http.MethodGet, url+"/fake", "secret")
	var f flagfile.File
	if json.Unmarshal([]byte(body), &f) != nil || f.Flags["a"] == nil {
		return ""
	}
	v, _ := f.Flags["a"].Variations["x"].(string)
	return v
}

func eventually(t *testing.T, want string, get func() string) {
	t.Helper()
	require.EventuallyWithT(t, func(c *assert.CollectT) { assert.Equal(c, want, get()) }, 5*time.Second, 5*time.Millisecond)
}

func TestFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "flags.json")
	require.NoError(t, os.WriteFile(path, []byte(flag("one")), 0o600))
	t.Setenv("TEST_KEY", "secret")
	url, _ := start(t, `  - {name: p, vendor: fake, serverKeys: ["${TEST_KEY}"], clientKeys: [public], file: `+path+`}`)

	assert.Equal(t, "one", value(t, url))
	for _, key := range []string{"", "public", "secre", "secret "[:6] + "x"} {
		code, _ := call(t, http.MethodGet, url+"/fake", key)
		assert.Equal(t, http.StatusUnauthorized, code, "key %q", key)
	}
	code, body := call(t, http.MethodGet, url+"/migration/health", "")
	assert.Equal(t, http.StatusOK, code)
	assert.JSONEq(t, `{"environments":[{"name":"p","vendor":"fake","ready":true,"flags":1}]}`, body)

	// Invalid files are ignored, and so are files of another vendor. A valid one is served again after them.
	for _, invalid := range []string{"{", `{"formatVersion":1,"source":{"vendor":"other"}}`} {
		require.NoError(t, flagfile.WriteAtomic(path, []byte(invalid)))
		time.Sleep(50 * time.Millisecond)
		assert.Equal(t, "one", value(t, url))
	}
	require.NoError(t, flagfile.WriteAtomic(path, []byte(flag("two"))))
	eventually(t, "two", func() string { return value(t, url) })
	require.NoError(t, os.Remove(path))
	time.Sleep(50 * time.Millisecond)
	assert.Equal(t, "two", value(t, url))
}

func TestUpstream(t *testing.T) {
	var served, usage atomic.Value
	var posts atomic.Int32
	served.Store(flag("one"))
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.Method == http.MethodPost {
			if posts.Add(1) == 1 {
				w.WriteHeader(http.StatusBadGateway) // sent again later
				return
			}
			usage.Store(r.URL.Path)
			return
		}
		_, _ = io.WriteString(w, served.Load().(string))
	}))
	defer upstream.Close()
	backup := filepath.Join(t.TempDir(), "backup.json")
	config := `  - {name: p, vendor: fake, serverKeys: [secret], upstream: {token: token, backup: ` + backup + `, url: "` + upstream.URL + `"}}`
	url, stop := start(t, config)
	eventually(t, "one", func() string { return value(t, url) })
	served.Store("{")
	time.Sleep(50 * time.Millisecond)
	assert.Equal(t, "one", value(t, url), "an invalid document is ignored")
	served.Store(flag("two"))
	eventually(t, "two", func() string { return value(t, url) })
	call(t, http.MethodPost, url+"/usage", "secret")
	eventually(t, "/usage", func() string { s, _ := usage.Load().(string); return s })
	stop()

	upstream.Close()
	url, _ = start(t, config)
	assert.Equal(t, "two", value(t, url), "restarted from the backup, without the upstream")

	url, _ = start(t, `  - {name: p, vendor: fake, serverKeys: [secret], upstream: {token: t, url: "`+upstream.URL+`"}}`)
	code, _ := call(t, http.MethodGet, url+"/migration/health", "")
	assert.Equal(t, http.StatusServiceUnavailable, code)
	code, _ = call(t, http.MethodPost, url+"/ofrep/v1/evaluate/flags/a", "Bearer secret")
	assert.Equal(t, http.StatusServiceUnavailable, code)
}

func TestInvalidConfig(t *testing.T) {
	vendors.Register(fake{})
	tests := []struct{ name, environments, want string }{
		{"no environment", "", "no environment"},
		{"no name", "- {vendor: fake}", "name and vendor"},
		{"no source", "- {name: a, vendor: fake, serverKeys: [k]}", "file or upstream"},
		{"two sources", "- {name: a, vendor: fake, serverKeys: [k], file: f, upstream: {url: u}}", "file or upstream"},
		{"no key", "- {name: a, vendor: fake, file: f}", "no key"},
		{"empty key", `- {name: a, vendor: fake, file: f, serverKeys: ["${NOT_SET_ANYWHERE}"]}`, "a key is empty"},
		{"same key", "- {name: a, vendor: fake, file: f, serverKeys: [k]}\n- {name: b, vendor: fake, file: f, serverKeys: [k]}",
			"same key"},
		{"not yaml", "[", "invalid configuration"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "migration.yaml")
			require.NoError(t, os.WriteFile(path, []byte("environments:\n"+tt.environments), 0o600))
			_, err := server.LoadConfig(path)
			require.ErrorContains(t, err, tt.want)
		})
	}
	_, err := server.LoadConfig(filepath.Join(t.TempDir(), "missing.yaml"))
	require.ErrorIs(t, err, os.ErrNotExist)
	_, err = server.New(&server.Config{Environments: []server.EnvironmentConfig{{Vendor: "nobody"}}}, slog.New(slog.DiscardHandler))
	require.Error(t, err)
}

func TestRun(t *testing.T) {
	vendors.Register(fake{})
	s, err := server.New(&server.Config{Listen: "127.0.0.1:0", PollingInterval: time.Second}, slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	require.NoError(t, s.Run(ctx))

	s, err = server.New(&server.Config{PollingInterval: time.Second, Environments: []server.EnvironmentConfig{
		{Name: "a", Vendor: "fake", File: filepath.Join(t.TempDir(), "missing")}}}, slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	require.ErrorIs(t, s.Run(t.Context()), os.ErrNotExist)
}

// status is what the health page says of an environment.
func status(t *testing.T, url, name string) (code int, ready, refused bool) {
	t.Helper()
	code, body := call(t, http.MethodGet, url+"/migration/health", "")
	var h struct {
		Environments []struct {
			Name              string
			Ready             bool
			LastChangeRefused bool
		}
	}
	require.NoError(t, json.Unmarshal([]byte(body), &h))
	for _, e := range h.Environments {
		if e.Name == name {
			return code, e.Ready, e.LastChangeRefused
		}
	}
	t.Fatalf("no environment %q", name)
	return 0, false, false
}

func TestOneInvalidFile(t *testing.T) {
	good, bad := filepath.Join(t.TempDir(), "good.json"), filepath.Join(t.TempDir(), "bad.json")
	require.NoError(t, os.WriteFile(good, []byte(flag("one")), 0o600))
	require.NoError(t, os.WriteFile(bad, []byte("{"), 0o600))
	url, _ := start(t, "  - {name: bad, vendor: fake, serverKeys: [other], file: "+bad+"}\n"+
		"  - {name: good, vendor: fake, serverKeys: [secret], file: "+good+"}")
	assert.Equal(t, "one", value(t, url), "the other environment is served")
	code, ready, refused := status(t, url, "bad")
	assert.Equal(t, http.StatusServiceUnavailable, code)
	assert.False(t, ready)
	assert.True(t, refused)

	require.NoError(t, flagfile.WriteAtomic(bad, []byte(flag("two"))))
	eventually(t, "200 true false", func() string { return fmt.Sprint(status(t, url, "bad")) })

	require.NoError(t, flagfile.WriteAtomic(good, []byte("{")))
	eventually(t, "200 true true", func() string { return fmt.Sprint(status(t, url, "good")) })
	require.NoError(t, flagfile.WriteAtomic(good, []byte(flag("one"))))
	eventually(t, "200 true false", func() string { return fmt.Sprint(status(t, url, "good")) })
}

// TestUnfinishedFile writes a file slowly, like an editor or a copy on a slow disk.
func TestUnfinishedFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "flags.yaml")
	head := "formatVersion: 1\nsource: {vendor: fake}\nflags:\n"
	one := func(name, value string) string {
		return "  " + name + ": {variations: {x: " + value + "}, defaultRule: {variation: x}}\n"
	}
	require.NoError(t, os.WriteFile(path, []byte(head+one("a", "one")+one("b", "one")), 0o600))
	url, _ := start(t, "  - {name: p, vendor: fake, serverKeys: [secret], file: "+path+"}")
	flags := func() string {
		_, body := call(t, http.MethodGet, url+"/fake", "secret")
		var f flagfile.File
		require.NoError(t, json.Unmarshal([]byte(body), &f))
		out := ""
		for _, key := range []string{"a", "b"} {
			if f.Flags[key] != nil {
				out += fmt.Sprint(key, "=", f.Flags[key].Variations["x"], " ")
			}
		}
		return out
	}
	require.NoError(t, os.WriteFile(path, []byte(head+one("a", "two")), 0o600))
	for range 3 {
		assert.Equal(t, "a=one b=one ", flags(), "the file may not be complete")
		time.Sleep(5 * time.Millisecond)
	}
	require.NoError(t, os.WriteFile(path, []byte(head+one("a", "two")+one("b", "two")), 0o600))
	eventually(t, "a=two b=two ", flags)
	require.NoError(t, os.WriteFile(path, []byte(head+one("a", "two")), 0o600))
	eventually(t, "a=two ", flags) // it stays the same: the flag is really removed
}

func TestCompression(t *testing.T) {
	path := filepath.Join(t.TempDir(), "flags.json")
	long := strings.Repeat("long ", 30_000)
	require.NoError(t, os.WriteFile(path, []byte(flag(long)), 0o600))
	url, _ := start(t, "  - {name: p, vendor: fake, serverKeys: [secret], file: "+path+"}")
	tests := []struct {
		name, path, accept, want string
	}{
		{"accepted", "/fake", "br;q=1.0, gzip;q=0.8", "gzip"},
		{"accepted, from the cache", "/fake", "gzip", "gzip"},
		{"not asked", "/fake", "identity", ""},
		{"refused", "/fake", "gzip;q=0", ""},
		{"too small", "/migration/health", "gzip", ""},
		{"an error", "/unknown", "gzip", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			read := func(accept string) (*http.Response, []byte) {
				req, err := http.NewRequest(http.MethodGet, url+tt.path, http.NoBody)
				require.NoError(t, err)
				req.Header.Set("Authorization", "secret")
				req.Header.Set("Accept-Encoding", accept)
				res, err := http.DefaultClient.Do(req)
				require.NoError(t, err)
				defer func() { _ = res.Body.Close() }()
				body, err := io.ReadAll(res.Body)
				require.NoError(t, err)
				return res, body
			}
			res, body := read(tt.accept)
			assert.Equal(t, tt.want, res.Header.Get("Content-Encoding"))
			_, plain := read("identity")
			if tt.want != "" {
				assert.Less(t, len(body), len(plain)/20)
				z, err := gzip.NewReader(bytes.NewReader(body))
				require.NoError(t, err)
				body, err = io.ReadAll(z)
				require.NoError(t, err)
				assert.Equal(t, "Accept-Encoding", res.Header.Get("Vary"))
			}
			assert.Equal(t, string(plain), string(body))
		})
	}
}
