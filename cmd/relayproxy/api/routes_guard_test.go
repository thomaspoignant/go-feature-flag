package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/api"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/config"
	guardcontroller "github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard/controller"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/metric"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/service"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/service/stream"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

const (
	guardReleasesPath = "/admin/v1/guard/releases"
	guardTracesPath   = "/v1/traces"
	guardedFlag       = `new-checkout:
  variations: {old: false, new: true}
  defaultRule:
    variation: old
    guardedRollout:
      to: new
      metrics:
        - {name: errors, type: errors, traces: {}}
`
)

// guardConfig is a relay proxy with a guarded rollout and an API key of each type.
func guardConfig(t *testing.T, guard config.Guard) *config.Config {
	t.Helper()
	conf := testConfig(t)
	(*conf.Retrievers)[0].Path = filepath.Join(t.TempDir(), "flags.yaml")
	require.NoError(t, os.WriteFile((*conf.Retrievers)[0].Path, []byte(guardedFlag), 0o600))
	conf.AuthorizedKeys = config.APIKeys{Admin: []string{"admin-key"}, Evaluation: []string{"eval-key"}}
	conf.ForceReloadAPIKeys()
	conf.Guard = guard
	return conf
}

// startGuardServer is startTestServer with the guarded rollouts.
func startGuardServer(t *testing.T, conf *config.Config, logger *zap.Logger) string {
	t.Helper()
	metrics, err := metric.NewMetrics()
	require.NoError(t, err)
	flagsets, err := service.NewFlagsetManager(conf, logger, nil, nil, nil)
	require.NoError(t, err)
	t.Cleanup(flagsets.Close)
	guard, err := service.NewGuard(conf, flagsets, logger)
	require.NoError(t, err)
	t.Cleanup(guard.Close)
	websocket := stream.NewWebsocketService()
	t.Cleanup(websocket.Close)

	s := api.New(conf, service.Services{
		MonitoringService: service.NewMonitoring(flagsets), WebsocketService: websocket,
		FlagsetManager: flagsets, Metrics: metrics, Guard: guard,
	}, logger)
	go func() { s.StartWithContext(context.Background()) }()
	t.Cleanup(func() { s.Stop(context.Background()) })
	baseURL := fmt.Sprintf("http://localhost:%d", conf.ServerPort(logger))
	waitForServer(t, baseURL)
	return baseURL
}

func guardRequest(t *testing.T, method, url, key, body string) (int, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, url, strings.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		req.Header.Set("X-API-Key", key)
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	content, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp.StatusCode, string(content)
}

func Test_GuardRoutes(t *testing.T) {
	prometheusOnly := config.Guard{Enabled: true, Prometheus: config.GuardPrometheus{URL: "http://localhost:1"}}
	traces := config.Guard{Enabled: true, Traces: config.GuardTraces{Enabled: true}}
	tests := []struct {
		name         string
		guard        config.Guard
		key          string
		wantReleases int
		wantTraces   int
	}{
		{name: "guard disabled", key: "admin-key", wantReleases: http.StatusNotFound, wantTraces: http.StatusNotFound},
		{
			name: "traces disabled", guard: prometheusOnly, key: "admin-key",
			wantReleases: http.StatusOK, wantTraces: http.StatusNotFound,
		},
		{name: "admin key", guard: traces, key: "admin-key", wantReleases: http.StatusOK, wantTraces: http.StatusOK},
		{
			name: "evaluation key", guard: traces, key: "eval-key",
			wantReleases: http.StatusUnauthorized, wantTraces: http.StatusOK,
		},
		{
			name: "no key", guard: traces,
			wantReleases: http.StatusUnauthorized, wantTraces: http.StatusUnauthorized,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			baseURL := startGuardServer(t, guardConfig(t, tt.guard), zap.NewNop())
			status, _ := guardRequest(t, http.MethodGet, baseURL+guardReleasesPath, tt.key, "")
			assert.Equal(t, tt.wantReleases, status)
			status, _ = guardRequest(t, http.MethodPost, baseURL+guardTracesPath, tt.key, `{"resourceSpans":[]}`)
			assert.Equal(t, tt.wantTraces, status)
		})
	}
}

func Test_GuardReleases_content(t *testing.T) {
	baseURL := startGuardServer(t,
		guardConfig(t, config.Guard{Enabled: true, Traces: config.GuardTraces{Enabled: true}}), zap.NewNop())
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		_, body := guardRequest(t, http.MethodGet, baseURL+guardReleasesPath, "admin-key", "")
		var got struct {
			Releases []guardcontroller.Status `json:"releases"`
		}
		if !assert.NoError(c, json.Unmarshal([]byte(body), &got)) || !assert.Len(c, got.Releases, 1) {
			return
		}
		r := got.Releases[0]
		assert.Equal(c, "new-checkout", r.Flag)
		assert.Equal(c, "old", r.From)
		assert.Equal(c, "new", r.To)
		assert.Equal(c, "watching", string(r.State.Status))
		assert.Contains(c, r.Waiting, "no telemetry yet")
	}, 10*time.Second, 100*time.Millisecond)
}

// Test_GuardTraces_areNotObserved checks that the reception of the traces is neither traced nor logged with its body.
func Test_GuardTraces_areNotObserved(t *testing.T) {
	spans := tracetest.NewSpanRecorder()
	previous := otel.GetTracerProvider()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans)))
	t.Cleanup(func() { otel.SetTracerProvider(previous) })
	core, logs := observer.New(zapcore.DebugLevel)

	conf := guardConfig(t, config.Guard{Enabled: true, Traces: config.GuardTraces{Enabled: true}})
	baseURL := startGuardServer(t, conf, zap.New(core))
	observed := func(path string) (traced, dumped bool) {
		for _, s := range spans.Ended() {
			traced = traced || strings.Contains(s.Name(), path)
		}
		for _, l := range logs.All() {
			dumped = dumped || (l.Message == "Request info" && strings.Contains(fmt.Sprintf("%s", l.ContextMap()), path))
		}
		return traced, dumped
	}
	const otherPath = "/v1/allflags"
	for _, path := range []string{guardTracesPath, otherPath} {
		_, _ = guardRequest(t, http.MethodPost, baseURL+path, "eval-key", `{"resourceSpans":[],"path":"`+path+`"}`)
	}

	// The other endpoint is observed, or this test would prove nothing.
	assert.EventuallyWithT(t, func(c *assert.CollectT) {
		traced, dumped := observed(otherPath)
		assert.True(c, traced)
		assert.True(c, dumped)
	}, 5*time.Second, 50*time.Millisecond)
	traced, dumped := observed(guardTracesPath)
	assert.False(t, traced)
	assert.False(t, dumped)
}
