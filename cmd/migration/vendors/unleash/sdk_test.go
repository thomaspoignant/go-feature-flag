package unleash_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	sdk "github.com/Unleash/unleash-go-sdk/v5"
	sdkcontext "github.com/Unleash/unleash-go-sdk/v5/context"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/prove"
	reference "github.com/thomaspoignant/go-feature-flag/cmd/migration/reference/unleash"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/server"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors/unleash"
)

const (
	serverToken   = "*:development.server-token"
	frontendToken = "*:development.frontend-token"
	upstreamToken = "*:development.upstream-token"
)

const simpleDocument = `{"version":2,"query":{"environment":"development"},"features":[
	{"name":"checkout","enabled":true,"project":"shop","impressionData":true,"strategies":[{"name":"flexibleRollout",
		"parameters":{"rollout":"100","stickiness":"default","groupId":"checkout"},"segments":[1],
		"constraints":[{"contextName":"plan","operator":"IN","values":["pro"]}],
		"variants":[{"name":"blue","weight":1000,"stickiness":"default","payload":{"type":"string","value":"#00f"}}]}]},
	{"name":"search","enabled":true,"project":"default","strategies":[]},
	{"name":"stopped","enabled":false,"project":"default","strategies":[{"name":"default"}]}],
	"segments":[{"id":1,"name":"french","constraints":[{"contextName":"country","operator":"IN","values":["FR"]}]}]}`

func TestMain(m *testing.M) {
	vendors.Register(unleash.Vendor{FlushInterval: 30 * time.Millisecond})
	os.Exit(m.Run())
}

// start runs the service until stop is called.
func start(t *testing.T, source string) (url string, stop func()) {
	t.Helper()
	config := filepath.Join(t.TempDir(), "migration.yaml")
	require.NoError(t, os.WriteFile(config, []byte(`
pollingInterval: 20ms
environments:
  - name: development
    vendor: unleash
    serverKeys: ["`+serverToken+`"]
    clientKeys: ["`+frontendToken+`"]
`+source), 0o600))
	cfg, err := server.LoadConfig(config)
	require.NoError(t, err)
	s, err := server.New(cfg, slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	wait, err := s.Start(ctx)
	require.NoError(t, err)
	srv := httptest.NewServer(s.Handler())
	var once sync.Once
	stop = func() {
		once.Do(func() { cancel(); srv.CloseClientConnections(); srv.Close(); wait() })
	}
	t.Cleanup(stop)
	return srv.URL, stop
}

// serveFile imports raw and serves the flag file, whose path is returned.
func serveFile(t *testing.T, raw string) (url, path string) {
	t.Helper()
	file, _, err := unleash.Vendor{}.Import([]byte(raw))
	require.NoError(t, err)
	path = filepath.Join(t.TempDir(), "development.yaml")
	require.NoError(t, file.Save(path))
	url, _ = start(t, "    file: "+path)
	return url, path
}

// silent is the listener of the SDK, which needs one to never block.
type silent struct{ sent atomic.Int64 }

func (*silent) OnError(error)               {}
func (*silent) OnWarning(error)             {}
func (*silent) OnReady()                    {}
func (*silent) OnUpdate()                   {}
func (*silent) OnCount(string, bool)        {}
func (l *silent) OnSent(sdk.MetricsData)    { l.sent.Add(1) }
func (*silent) OnRegistered(sdk.ClientData) {}

func client(t *testing.T, url string, options ...sdk.ConfigOption) *sdk.Client {
	t.Helper()
	c, err := sdk.NewClient(append([]sdk.ConfigOption{
		sdk.WithUrl(url), sdk.WithAppName("shop"), sdk.WithEnvironment("development"),
		sdk.WithCustomHeaders(http.Header{"Authorization": {serverToken}}),
		sdk.WithListener(&silent{}), sdk.WithStorage(&sdk.BootstrapStorage{}),
		sdk.WithBackupPath(t.TempDir()), sdk.WithRefreshInterval(50 * time.Millisecond),
	}, options...)...)
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })
	ready := make(chan struct{})
	go func() { c.WaitForReady(); close(ready) }()
	select {
	case <-ready:
	case <-time.After(5 * time.Second):
		t.Fatal("the SDK is not ready")
	}
	return c
}

func contextOf(user map[string]any) sdkcontext.Context {
	get := func(k string) string { s, _ := user[k].(string); return s }
	props := map[string]string{}
	inner, _ := user["properties"].(map[string]any)
	for k, v := range inner {
		props[k] = fmt.Sprint(v)
	}
	return sdkcontext.Context{
		UserId: get("userId"), SessionId: get("sessionId"), RemoteAddress: get("remoteAddress"),
		Environment: get("environment"), AppName: get("appName"), CurrentTime: get("currentTime"), Properties: props,
	}
}

// TestOfficialSDK compares the Go SDK connected to this service with the same SDK connected to a server that sends
// the original document. Random answers and the flags on which the SDK writes warnings are not used.
func TestOfficialSDK(t *testing.T) {
	raw := reference.Reference{}.RandomEnvironment(rand.New(rand.NewPCG(3, 9)), 25)
	original := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(raw) }))
	t.Cleanup(original.Close)
	url, _ := serveFile(t, string(raw))
	users, err := reference.Reference{}.Contexts(raw)
	require.NoError(t, err)
	evaluator, err := reference.Reference{}.New(raw)
	require.NoError(t, err)
	t.Cleanup(evaluator.Close)
	skipper, ok := evaluator.(prove.Skipper)
	require.True(t, ok)
	var doc struct {
		Features []struct {
			Name string `json:"name"`
		} `json:"features"`
	}
	require.NoError(t, json.Unmarshal(raw, &doc))

	want := client(t, original.URL+"/api", sdk.WithDisableMetrics(true))
	clients := map[string]*sdk.Client{
		"polling": client(t, url+"/api"),
		"streaming": client(t, url+"/api",
			sdk.WithExperimentalMode(map[string]string{"type": "streaming"})),
		"without /api": client(t, url, sdk.WithDisableMetrics(true)),
	}
	for name, got := range clients {
		t.Run(name, func(t *testing.T) {
			r, compared := rand.New(rand.NewPCG(1, 2)), 0
			for range 200 {
				user := users(r)
				for _, f := range doc.Features {
					if why, _ := skipper.Skip(f.Name, user); why != "" {
						continue
					}
					ctx := contextOf(user)
					a, b := want.GetVariant(f.Name, sdk.WithVariantContext(ctx)), got.GetVariant(f.Name, sdk.WithVariantContext(ctx))
					if !reflect.DeepEqual(a, b) {
						t.Fatalf("%s for %v: want %v, got %v", f.Name, user, a, b)
					}
					compared++
				}
			}
			assert.Greater(t, compared, 3000)
		})
	}
}

func TestKillSwitch(t *testing.T) {
	url, path := serveFile(t, simpleDocument)
	user := sdk.WithContext(sdkcontext.Context{Properties: map[string]string{"plan": "pro", "country": "FR"}})
	clients := map[string]*sdk.Client{
		"polling":   client(t, url+"/api"),
		"streaming": client(t, url+"/api", sdk.WithExperimentalMode(map[string]string{"type": "streaming"})),
	}
	for name, c := range clients {
		require.True(t, c.IsEnabled("checkout", user), name)
		require.False(t, c.IsEnabled("checkout"), name)
	}
	file, err := flagfile.Load(path)
	require.NoError(t, err)
	file.Flags["checkout"].Disable = true
	require.NoError(t, file.Save(path))
	for name, c := range clients {
		assert.Eventually(t, func() bool { return !c.IsEnabled("checkout", user) }, 5*time.Second, 10*time.Millisecond, name)
	}
}

// upstream is a small Unleash server.
type upstream struct {
	*httptest.Server
	mu       sync.Mutex
	document string
	status   int
	calls    map[string]int
	bodies   map[string][]string
	tokens   map[string]bool
	spec     string
}

func newUpstream(t *testing.T, document string) *upstream {
	u := &upstream{document: document, calls: map[string]int{}, bodies: map[string][]string{}, tokens: map[string]bool{}}
	u.Server = httptest.NewServer(http.HandlerFunc(u.handle))
	t.Cleanup(u.Close)
	return u
}

func (u *upstream) handle(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	u.mu.Lock()
	defer u.mu.Unlock()
	u.tokens[r.Header.Get("Authorization")] = true
	if u.status != 0 {
		w.WriteHeader(u.status)
		return
	}
	if r.Header.Get("Authorization") != upstreamToken {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if r.Method == http.MethodPost {
		u.bodies[r.URL.Path] = append(u.bodies[r.URL.Path], string(body))
		w.WriteHeader(http.StatusAccepted)
		return
	}
	u.spec = r.Header.Get("Unleash-Client-Spec")
	etag := fmt.Sprintf(`"%d"`, len(u.document))
	w.Header().Set("ETag", etag)
	if r.Header.Get("If-None-Match") == etag {
		u.calls["304"]++
		w.WriteHeader(http.StatusNotModified)
		return
	}
	u.calls["200"]++
	_, _ = io.WriteString(w, u.document)
}

func (u *upstream) with(f func()) {
	u.mu.Lock()
	defer u.mu.Unlock()
	f()
}

func TestCacheInFrontOfUnleash(t *testing.T) {
	up := newUpstream(t, simpleDocument)
	backup := filepath.Join(t.TempDir(), "backup.json")
	source := func(url string) string {
		return fmt.Sprintf("    upstream: {url: %q, token: %q, backup: %q}", url, upstreamToken, backup)
	}
	url, stop := start(t, source(up.URL+"/api"))
	user := sdk.WithContext(sdkcontext.Context{Properties: map[string]string{"plan": "pro", "country": "FR"}})
	c := client(t, url+"/api", sdk.WithMetricsInterval(50*time.Millisecond))
	require.True(t, c.IsEnabled("checkout", user))
	browser := `{"appName":"web","bucket":{"start":"2020-01-01T00:00:00Z","stop":"2020-01-01T00:01:00Z",
		"toggles":{"checkout":{"yes":2,"no":1,"variants":{"blue":2}}}}}`
	for range 3 {
		status, _, _ := call(t, "POST", url+"/api/frontend/client/metrics", frontendToken, browser)
		require.Equal(t, http.StatusOK, status)
	}

	t.Run("a change reaches the SDK", func(t *testing.T) {
		assert.True(t, c.IsEnabled("search"))
		up.with(func() {
			up.document = strings.Replace(up.document, `"name":"search","enabled":true`, `"name":"search","enabled":false`, 1)
		})
		assert.Eventually(t, func() bool { return !c.IsEnabled("search") }, 5*time.Second, 10*time.Millisecond)
	})
	t.Run("the usage reaches Unleash", func(t *testing.T) {
		assert.Eventually(t, func() bool {
			yes := map[string]int64{}
			up.mu.Lock()
			defer up.mu.Unlock()
			for _, body := range up.bodies["/api/client/metrics/bulk"] {
				var bulk struct {
					Metrics []struct {
						FeatureName string           `json:"featureName"`
						AppName     string           `json:"appName"`
						Environment string           `json:"environment"`
						Yes         int64            `json:"yes"`
						Variants    map[string]int64 `json:"variants"`
					} `json:"metrics"`
				}
				require.NoError(t, json.Unmarshal([]byte(body), &bulk))
				for _, m := range bulk.Metrics {
					assert.Equal(t, "development", m.Environment)
					yes[m.AppName+" "+m.FeatureName] += m.Yes
					yes[m.AppName+" "+m.FeatureName+" blue"] += m.Variants["blue"]
				}
			}
			return len(up.bodies["/api/client/register"]) == 1 && yes["shop checkout"] == 1 &&
				yes["web checkout"] == 6 && yes["web checkout blue"] == 6
		}, 5*time.Second, 20*time.Millisecond)
	})
	up.with(func() {
		assert.Equal(t, 2, up.calls["200"], "the document is only downloaded when it changes")
		assert.Positive(t, up.calls["304"])
		assert.Equal(t, "5.2.0", up.spec)
		assert.Equal(t, map[string]bool{upstreamToken: true}, up.tokens, "the tokens of the SDKs are not sent")
		up.status = http.StatusBadGateway
	})
	stop()

	t.Run("a restart while Unleash is down", func(t *testing.T) {
		again, _ := start(t, source(up.URL))
		c := client(t, again+"/api")
		assert.True(t, c.IsEnabled("checkout", user))
		assert.False(t, c.IsEnabled("search"))
		up.with(func() {
			up.status = 0
			up.document = strings.Replace(
				up.document, `"name":"search","enabled":false`, `"name":"search","enabled":true `, 1)
		})
		assert.Eventually(t, func() bool { return c.IsEnabled("search") }, 5*time.Second, 10*time.Millisecond)
	})
}

func TestNoFlagsYet(t *testing.T) {
	up := newUpstream(t, simpleDocument)
	up.status = http.StatusServiceUnavailable
	url, _ := start(t, fmt.Sprintf("    upstream: {url: %q, token: %q}", up.URL, upstreamToken))
	for _, tt := range [][2]string{
		{"/api/client/features", serverToken}, {"/api/client/delta", serverToken}, {"/api/frontend", frontendToken},
	} {
		status, _, _ := call(t, "GET", url+tt[0], tt[1], "")
		assert.Equal(t, http.StatusServiceUnavailable, status, tt[0])
	}
}
