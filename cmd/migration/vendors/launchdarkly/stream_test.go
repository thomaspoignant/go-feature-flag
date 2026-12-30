package launchdarkly_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/launchdarkly/go-sdk-common/v3/ldcontext"
	"github.com/launchdarkly/go-sdk-common/v3/ldlog"
	"github.com/launchdarkly/go-sdk-common/v3/ldvalue"
	ldclient "github.com/launchdarkly/go-server-sdk/v7"
	"github.com/launchdarkly/go-server-sdk/v7/ldcomponents"
	"github.com/launchdarkly/go-server-sdk/v7/subsystems"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
	reference "github.com/thomaspoignant/go-feature-flag/cmd/migration/reference/launchdarkly"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/server"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors/launchdarkly"
)

func dataSystemClient(
	t *testing.T, system subsystems.ComponentConfigurer[subsystems.DataSystemConfiguration],
) *ldclient.LDClient {
	t.Helper()
	c, err := ldclient.MakeCustomClient(sdkKey, ldclient.Config{
		DataSystem: system, Events: ldcomponents.NoEvents(),
		Logging: ldcomponents.Logging().MinLevel(ldlog.None),
	}, 5*time.Second)
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// TestDataSystem checks the second version of the protocol of LaunchDarkly.
func TestDataSystem(t *testing.T) {
	raw := reference.Reference{}.RandomEnvironment(rand.New(rand.NewPCG(8, 1)), 25)
	url, _ := service(t, raw)
	want, err := reference.Reference{}.New(raw)
	require.NoError(t, err)
	users, err := reference.Reference{}.Contexts(raw)
	require.NoError(t, err)
	var native struct{ Flags map[string]any }
	require.NoError(t, json.Unmarshal(raw, &native))

	modes := func() *ldcomponents.DataSystemModes {
		return ldcomponents.DataSystem().WithRelayProxyEndpoints(url)
	}
	for name, system := range map[string]*ldcomponents.DataSystemConfigurationBuilder{
		"default": modes().Default(), "streaming": modes().Streaming(), "polling": modes().Polling(),
	} {
		t.Run(name, func(t *testing.T) {
			// Without the older protocol to fall back on, a wrong answer cannot be hidden.
			c := dataSystemClient(t, system.FDv1CompatibleSynchronizer(nil))
			r := rand.New(rand.NewPCG(1, 2))
			for range 300 {
				user := users(r)
				data, err := json.Marshal(user)
				require.NoError(t, err)
				data = bytes.ReplaceAll(data, []byte("30000000000000000000"), []byte("3e19")) // as in TestOfficialSDK
				var ctx ldcontext.Context
				if json.Unmarshal(data, &ctx) != nil {
					continue
				}
				for flag := range native.Flags {
					expected := want.Evaluate(flag, user)
					got, _ := c.JSONVariation(flag, ctx, ldvalue.Null())
					require.Truef(t, reflect.DeepEqual(expected.Value, got.AsArbitraryValue()), "%s for %s", flag, data)
				}
			}
		})
	}
}

// restartable is a service that can be stopped and started again on the same URL.
type restartable struct {
	t       *testing.T
	config  *server.Config
	handler atomic.Pointer[http.Handler]
	srv     *httptest.Server
	stop    func()
}

func newRestartable(t *testing.T, path string) *restartable {
	t.Helper()
	vendors.Register(launchdarkly.Vendor{})
	s := &restartable{t: t, config: &server.Config{
		PollingInterval: 20 * time.Millisecond,
		Environments: []server.EnvironmentConfig{
			{Name: "production", Vendor: launchdarkly.Name, ServerKeys: []string{sdkKey}, File: path},
		},
	}}
	s.start()
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if h := s.handler.Load(); h != nil {
			(*h).ServeHTTP(w, r)
			return
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(func() { s.halt(); s.srv.Close() })
	return s
}

func (s *restartable) start() {
	s.t.Helper()
	next, err := server.New(s.config, slog.New(slog.NewTextHandler(io.Discard, nil)))
	require.NoError(s.t, err)
	ctx, cancel := context.WithCancel(context.Background())
	wait, err := next.Start(ctx)
	require.NoError(s.t, err)
	s.stop = func() { cancel(); wait() }
	h := next.Handler()
	s.handler.Store(&h)
}

func (s *restartable) halt() {
	s.handler.Store(nil)
	s.srv.CloseClientConnections()
	s.stop()
	s.stop = func() {}
}

// TestChanges edits the flags in every way an operator can, with SDKs connected: none may keep an old flag.
func TestChanges(t *testing.T) {
	file, _, err := launchdarkly.Vendor{}.Import([]byte(`{"flags":{
		"a":{"key":"a","version":1900000000,"on":true,"variations":["on","off"],"offVariation":1,
			"fallthrough":{"variation":0}},
		"b":{"key":"b","version":3,"on":true,"variations":["on","off"],"offVariation":1,"fallthrough":{"variation":0}}},
		"segments":{}}`))
	require.NoError(t, err)
	path := t.TempDir() + "/production.yaml"
	require.NoError(t, file.Save(path))
	original, err := os.ReadFile(path)
	require.NoError(t, err)
	s := newRestartable(t, path)
	modes := func() *ldcomponents.DataSystemModes {
		return ldcomponents.DataSystem().WithRelayProxyEndpoints(s.srv.URL)
	}
	v1 := ldcomponents.StreamingDataSource().InitialReconnectDelay(10 * time.Millisecond)
	v2 := ldcomponents.StreamingDataSourceV2().BaseURI(s.srv.URL).InitialReconnectDelay(10 * time.Millisecond)
	clients := map[string]*ldclient.LDClient{
		"first protocol":  client(t, v1, s.srv.URL),
		"second protocol": dataSystemClient(t, modes().Custom().Synchronizers(v2)),
	}
	user := ldcontext.New("someone")
	expect := func(step, a, b string) {
		t.Helper()
		for name, c := range clients {
			assert.Eventuallyf(t, func() bool {
				gotA, _ := c.StringVariation("a", user, "missing")
				gotB, _ := c.StringVariation("b", user, "missing")
				return gotA == a && gotB == b
			}, 10*time.Second, 10*time.Millisecond, "%s, %s", step, name)
		}
	}
	edit := func(change func(f *flagfile.File)) {
		t.Helper()
		f, err := flagfile.Load(path)
		require.NoError(t, err)
		change(f)
		require.NoError(t, f.Save(path))
	}
	expect("first load", "on", "on")
	edit(func(f *flagfile.File) { f.Flags["a"].Disable = true })
	expect("one flag off", "off", "on")
	edit(func(f *flagfile.File) { f.Flags["a"].Disable, f.Flags["b"].Disable = false, true })
	expect("two changes at once", "on", "off")
	edit(func(f *flagfile.File) { delete(f.Flags, "b") })
	expect("flag deleted", "on", "missing")
	edit(func(f *flagfile.File) {
		b := *f.Flags["a"]
		b.Disable = true
		f.Flags["b"] = &b
	})
	expect("flag created again", "on", "off")
	require.NoError(t, os.WriteFile(path, original, 0o600))
	expect("older file put back", "on", "on")

	s.halt()
	edit(func(f *flagfile.File) { f.Flags["a"].Disable = true })
	s.start()
	expect("restarted with a change", "off", "on")
	edit(func(f *flagfile.File) { f.Flags["b"].Disable = true })
	expect("changed after the restart", "off", "off")
	s.halt()
	s.start()
	edit(func(f *flagfile.File) { f.Flags["a"].Disable, f.Flags["b"].Disable = false, false })
	expect("changed after a restart without change", "on", "on")
}

// TestSmallEvents checks that an edited flag is sent alone, not with all the others.
func TestSmallEvents(t *testing.T) {
	url, path := service(t, []byte(`{"flags":{"a":{"key":"a","on":true},"b":{"key":"b","on":true}},"segments":{}}`))
	tests := []struct {
		name, path  string
		first, next []string
	}{
		{"first protocol", "/all", []string{"put"}, []string{"patch"}},
		{
			"second protocol", "/sdk/stream",
			[]string{"server-intent", "put-object", "put-object", "payload-transferred"},
			[]string{"server-intent", "put-object", "payload-transferred"},
		},
	}
	for i, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, url+tt.path, nil)
			require.NoError(t, err)
			req.Header.Set("Authorization", sdkKey)
			resp, err := http.DefaultClient.Do(req)
			require.NoError(t, err)
			defer func() { _ = resp.Body.Close() }()
			lines := bufio.NewScanner(resp.Body)
			read := func(n int) []string {
				var names []string
				for len(names) < n && lines.Scan() {
					if name, ok := strings.CutPrefix(lines.Text(), "event: "); ok {
						names = append(names, name)
					}
				}
				return names
			}
			assert.Equal(t, tt.first, read(len(tt.first)))
			f, err := flagfile.Load(path)
			require.NoError(t, err)
			f.Flags["a"].Disable = i%2 == 0
			require.NoError(t, f.Save(path))
			assert.Equal(t, tt.next, read(len(tt.next)))
		})
	}
}
