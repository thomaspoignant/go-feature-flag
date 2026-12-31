package service_test

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/config"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/service"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/service/stream"
	"github.com/thomaspoignant/go-feature-flag/cmdhelpers/retrieverconf"
	"github.com/thomaspoignant/go-feature-flag/notifier"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

const (
	guardedByPrometheus = `{name: errors, type: errors, total: requests, bad: failures}`
	guardedByTraces     = `{name: errors, type: errors, traces: {}}`
)

func guardedFlags(t *testing.T, metric string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "flags.yaml")
	require.NoError(t, os.WriteFile(path, []byte(`my-flag:
  variations: {old: 1, new: 2}
  defaultRule:
    variation: old
    guardedRollout: {from: old, to: new, metrics: [`+metric+`]}
`), 0o600))
	return path
}

// startGuard returns the guard of a configuration, and what it logs.
func startGuard(t *testing.T, c *config.Config) (*service.Guard, *observer.ObservedLogs) {
	t.Helper()
	core, logs := observer.New(zapcore.WarnLevel)
	logger := zap.New(core)
	flagsets, err := service.NewFlagsetManager(c, logger, []notifier.Notifier{}, stream.NewSSEService(),
		stream.NewWebsocketService())
	require.NoError(t, err)
	t.Cleanup(flagsets.Close)
	guard, err := service.NewGuard(c, flagsets, logger)
	require.NoError(t, err)
	t.Cleanup(guard.Close)
	return guard, logs
}

func fileFlags(path, format string) config.CommonFlagSet {
	return config.CommonFlagSet{FileFormat: format,
		Retriever: &retrieverconf.RetrieverConf{Kind: retrieverconf.FileRetriever, Path: path}}
}

func TestNewGuard_Disabled(t *testing.T) {
	guard, _ := startGuard(t, &config.Config{
		CommonFlagSet: fileFlags(guardedFlags(t, guardedByTraces), "")})
	assert.Nil(t, guard)
}

func TestNewGuard_Status(t *testing.T) {
	for name, tt := range map[string]struct {
		format, metric string
		guard          config.Guard
		wantError      string
		wantLog        string // then nothing is guarded
	}{
		"traces": {metric: guardedByTraces,
			guard: config.Guard{Traces: config.GuardTraces{Enabled: true}}},
		"prometheus": {format: "yaml", metric: guardedByPrometheus,
			guard: config.Guard{Prometheus: config.GuardPrometheus{URL: "http://127.0.0.1:1"}}},
		"both": {metric: guardedByTraces + `, {name: more, type: errors, total: a, bad: b}`,
			guard: config.Guard{Traces: config.GuardTraces{Enabled: true},
				Prometheus: config.GuardPrometheus{URL: "http://127.0.0.1:1"}}},
		"traces not enabled": {metric: guardedByTraces,
			guard:     config.Guard{Prometheus: config.GuardPrometheus{URL: "http://127.0.0.1:1"}},
			wantError: "guard.traces.enabled is false"},
		"prometheus not set": {metric: guardedByPrometheus,
			guard: config.Guard{Traces: config.GuardTraces{Enabled: true}}, wantError: "guard.prometheus.url is not set"},
		"toml": {format: "toml", metric: guardedByTraces,
			guard: config.Guard{Traces: config.GuardTraces{Enabled: true}}, wantLog: "not available in TOML"},
	} {
		t.Run(name, func(t *testing.T) {
			tt.guard.Enabled, tt.guard.Interval = true, 100*time.Millisecond
			c := &config.Config{Guard: tt.guard,
				CommonFlagSet: fileFlags(guardedFlags(t, tt.metric), "yaml")}
			c.StartWithRetrieverError = true
			c.FileFormat = tt.format
			guard, logs := startGuard(t, c)
			assert.Equal(t, tt.guard.Traces.Enabled, guard.ReceivesTraces())
			if tt.wantLog != "" {
				assert.Equal(t, 1, logs.FilterMessageSnippet(tt.wantLog).Len())
				assert.Empty(t, guard.Statuses())
				return
			}
			require.Eventually(t, func() bool { return len(guard.Statuses()) == 1 }, 5*time.Second, 10*time.Millisecond)
			status := guard.Statuses()[0]
			assert.Equal(t, "my-flag", status.Flag)
			if tt.wantError == "" {
				assert.Empty(t, status.Error)
			} else {
				assert.Contains(t, status.Error, tt.wantError)
			}
		})
	}
}

func TestNewGuard_RetrieverThatCannotBeWritten(t *testing.T) {
	flags := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("f: {variations: {a: 1}, defaultRule: {variation: a}}"))
	}))
	defer flags.Close()
	guard, logs := startGuard(t, &config.Config{
		Guard: config.Guard{Enabled: true, Traces: config.GuardTraces{Enabled: true}},
		CommonFlagSet: config.CommonFlagSet{Retrievers: &[]retrieverconf.RetrieverConf{
			{Kind: retrieverconf.HTTPRetriever, URL: flags.URL}}},
	})
	assert.Empty(t, guard.Statuses())
	assert.Equal(t, 1, logs.FilterMessage("guarded rollouts are not available for this retriever").Len())
	assert.Equal(t, 1, logs.FilterMessage("guard is enabled but no flag file can be written").Len())
}

// Each decision is sent to the peers, with a key that lets them refresh the right flagset.
func TestNewGuard_RefreshesPeers(t *testing.T) {
	for name, tt := range map[string]struct {
		adminKey, wantKey string
		status            int
	}{
		"key of the flagset": {wantKey: "flagset-key", status: http.StatusOK},
		"admin key":          {adminKey: "admin-key", wantKey: "admin-key", status: http.StatusOK},
		"peer that refuses":  {wantKey: "flagset-key", status: http.StatusUnauthorized},
	} {
		t.Run(name, func(t *testing.T) {
			calls := make(chan string, 100)
			peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls <- r.Method + " " + r.URL.Path + " " + r.Header.Get("X-API-Key")
				w.WriteHeader(tt.status)
			}))
			defer peer.Close()
			path := guardedFlags(t, guardedByTraces)
			guard, logs := startGuard(t, &config.Config{
				Guard: config.Guard{Enabled: true, Interval: 100 * time.Millisecond, PeersAPIKey: tt.adminKey,
					Traces: config.GuardTraces{Enabled: true}, Peers: []string{peer.URL + "/"}},
				FlagSets: []config.FlagSet{
					{Name: "shop", APIKeys: []string{"flagset-key"}, CommonFlagSet: fileFlags(path, "yaml")}},
			})
			select {
			case call := <-calls:
				assert.Equal(t, "POST /admin/v1/retriever/refresh "+tt.wantKey, call)
			case <-time.After(5 * time.Second):
				require.Fail(t, "the peer is not refreshed")
			}
			require.Eventually(t, func() bool { return len(guard.Statuses()) == 1 }, 5*time.Second, 10*time.Millisecond)
			assert.Equal(t, "shop", guard.Statuses()[0].Flagset)
			content, err := os.ReadFile(path)
			require.NoError(t, err)
			assert.Contains(t, string(content), "status: watching")
			refused := func() bool { return logs.FilterMessage("impossible to refresh a peer").Len() > 0 }
			if tt.status == http.StatusOK {
				assert.False(t, refused())
			} else {
				assert.Eventually(t, refused, 5*time.Second, 10*time.Millisecond)
			}
		})
	}
}
