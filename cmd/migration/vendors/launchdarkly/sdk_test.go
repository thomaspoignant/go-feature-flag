package launchdarkly_test

import (
	"bytes"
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
	"testing"
	"time"

	"github.com/launchdarkly/go-sdk-common/v3/ldcontext"
	"github.com/launchdarkly/go-sdk-common/v3/ldlog"
	"github.com/launchdarkly/go-sdk-common/v3/ldvalue"
	ldclient "github.com/launchdarkly/go-server-sdk/v7"
	"github.com/launchdarkly/go-server-sdk/v7/interfaces"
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

func TestMain(m *testing.M) {
	vendors.Register(launchdarkly.Vendor{})
	os.Exit(m.Run())
}

const sdkKey = "sdk-the-key-already-used"

// service imports raw and serves it. It returns the URL and the path of the flag file.
func service(t *testing.T, raw []byte) (string, string) {
	t.Helper()
	file, _, err := launchdarkly.Vendor{}.Import(raw)
	require.NoError(t, err)
	path := filepath.Join(t.TempDir(), "production.yaml")
	require.NoError(t, file.Save(path))
	config := filepath.Join(t.TempDir(), "migration.yaml")
	require.NoError(t, os.WriteFile(config, []byte(`
pollingInterval: 20ms
environments:
  - name: production
    vendor: launchdarkly
    serverKeys: [`+sdkKey+`]
    clientKeys: [client-side-id, mob-key]
    file: `+path), 0o600))
	cfg, err := server.LoadConfig(config)
	require.NoError(t, err)
	s, err := server.New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	wait, err := s.Start(ctx)
	require.NoError(t, err)
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(func() { cancel(); srv.CloseClientConnections(); srv.Close(); wait() })
	return srv.URL, path
}

func client(t *testing.T, source subsystems.ComponentConfigurer[subsystems.DataSource], url string) *ldclient.LDClient {
	t.Helper()
	c, err := ldclient.MakeCustomClient(sdkKey, ldclient.Config{
		ServiceEndpoints: ldcomponents.RelayProxyEndpoints(url), // the only change in the application
		DataSource:       source,
		Logging:          ldcomponents.Logging().MinLevel(ldlog.None),
	}, 5*time.Second)
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func TestOfficialSDK(t *testing.T) {
	raw := reference.Reference{}.RandomEnvironment(rand.New(rand.NewPCG(3, 7)), 25)
	url, _ := service(t, raw)
	want, err := reference.Reference{}.New(raw)
	require.NoError(t, err)
	users, err := reference.Reference{}.Contexts(raw)
	require.NoError(t, err)
	var native struct{ Flags map[string]any }
	require.NoError(t, json.Unmarshal(raw, &native))

	clients := map[string]*ldclient.LDClient{
		"streaming": client(t, ldcomponents.StreamingDataSource(), url),
		"polling":   client(t, ldcomponents.PollingDataSource(), url),
	}
	for name, c := range clients {
		t.Run(name, func(t *testing.T) {
			r := rand.New(rand.NewPCG(1, 2))
			for range 500 {
				user := users(r)
				data, err := json.Marshal(user)
				require.NoError(t, err)
				// The Go SDK misreads this number when a JSON text has all its digits.
				data = bytes.ReplaceAll(data, []byte("30000000000000000000"), []byte("3e19"))
				var ctx ldcontext.Context
				if json.Unmarshal(data, &ctx) != nil {
					continue // the application cannot even build this context
				}
				for flag := range native.Flags {
					expected := want.Evaluate(flag, user)
					got, _ := c.JSONVariation(flag, ctx, ldvalue.Null())
					if !reflect.DeepEqual(expected.Value, got.AsArbitraryValue()) {
						t.Fatalf("%s for %s: want %v, got %v", flag, data, expected.Value, got)
					}
				}
			}
		})
	}
}

func TestKillSwitch(t *testing.T) {
	url, path := service(t, []byte(`{"flags":{"checkout":{"key":"checkout","version":1,"on":true,"variations":[true,false],
		"offVariation":1,"fallthrough":{"variation":0},"salt":"x"}},"segments":{}}`))
	c := client(t, ldcomponents.StreamingDataSource(), url)
	user := ldcontext.New("someone")
	on, err := c.BoolVariation("checkout", user, false)
	require.NoError(t, err)
	require.True(t, on)
	changes := c.GetFlagTracker().AddFlagValueChangeListener("checkout", user, ldvalue.Null())

	file, err := flagfile.Load(path)
	require.NoError(t, err)
	file.Flags["checkout"].Disable = true
	require.NoError(t, file.Save(path))
	select {
	case change := <-changes:
		assert.Equal(t, ldvalue.Bool(false), change.NewValue)
	case <-time.After(5 * time.Second):
		t.Fatal("the application never received the change")
	}
	assert.Equal(t, interfaces.DataSourceStateValid, c.GetDataSourceStatusProvider().GetStatus().State)
}

func TestKeys(t *testing.T) {
	url, _ := service(t, []byte(`{"flags":{}}`))
	tests := []struct {
		name, method, path, key string
		want                    int
	}{
		{"server key", "GET", "/sdk/latest-all", sdkKey, http.StatusOK},
		{"unknown key", "GET", "/sdk/latest-all", "nope", http.StatusUnauthorized},
		{"no key", "GET", "/all", "", http.StatusUnauthorized},
		{"client key never gives the definitions", "GET", "/sdk/latest-all", "client-side-id", http.StatusUnauthorized},
		{"events", "POST", "/bulk", sdkKey, http.StatusAccepted},
		{"events without key", "POST", "/bulk", "", http.StatusUnauthorized},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req, err := http.NewRequestWithContext(t.Context(), tt.method, url+tt.path, nil)
			require.NoError(t, err)
			req.Header.Set("Authorization", tt.key)
			resp, err := http.DefaultClient.Do(req)
			require.NoError(t, err)
			_ = resp.Body.Close()
			assert.Equal(t, tt.want, resp.StatusCode)
		})
	}
}
