package config_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/spf13/pflag"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/config"
	"go.uber.org/zap"
)

func TestGuard_IsValid(t *testing.T) {
	t.Parallel()
	prometheus := config.GuardPrometheus{URL: "http://localhost:9090"}
	tests := []struct {
		name    string
		guard   config.Guard
		wantErr string
	}{
		{name: "disabled", guard: config.Guard{}},
		{name: "nothing is checked when disabled", guard: config.Guard{Interval: 1, Peers: []string{"nope"}}},
		{name: "prometheus", guard: config.Guard{Enabled: true, Prometheus: prometheus}},
		{name: "traces", guard: config.Guard{Enabled: true, Traces: config.GuardTraces{Enabled: true}}},
		{
			name: "every option",
			guard: config.Guard{
				Enabled: true, Prometheus: config.GuardPrometheus{URL: "https://user:password@prometheus/prefix"},
				Interval: 100 * time.Millisecond, ReadInterval: time.Minute,
				Peers: []string{"http://relay-1:1031", "https://relay-2"}, PeersAPIKey: "admin",
			},
		},
		{name: "no telemetry", guard: config.Guard{Enabled: true}, wantErr: "guard needs a telemetry"},
		{
			name:    "interval without unit",
			guard:   config.Guard{Enabled: true, Prometheus: prometheus, Interval: 1000},
			wantErr: "guard.interval must be at least 100ms, got 1µs",
		},
		{
			name:    "negative read interval",
			guard:   config.Guard{Enabled: true, Prometheus: prometheus, ReadInterval: -time.Second},
			wantErr: "guard.readInterval must be at least 100ms, got -1s",
		},
		{
			name:    "interval too long",
			guard:   config.Guard{Enabled: true, Prometheus: prometheus, Interval: time.Minute},
			wantErr: "guard.interval must be at most 10s, got 1m0s",
		},
		{
			name:    "prometheus without scheme",
			guard:   config.Guard{Enabled: true, Prometheus: config.GuardPrometheus{URL: "localhost:9090"}},
			wantErr: "guard.prometheus.url is not an HTTP URL",
		},
		{
			name:    "peer that is not HTTP",
			guard:   config.Guard{Enabled: true, Prometheus: prometheus, Peers: []string{"ftp://relay-1"}},
			wantErr: "guard.peers[0] is not an HTTP URL",
		},
		{
			name:    "peer without host",
			guard:   config.Guard{Enabled: true, Prometheus: prometheus, Peers: []string{"http://"}},
			wantErr: "guard.peers[0] is not an HTTP URL",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := tt.guard.IsValid()
			if tt.wantErr == "" {
				assert.NoError(t, err)
				return
			}
			assert.ErrorContains(t, err, tt.wantErr)
		})
	}
}

func TestGuard_load(t *testing.T) {
	const retriever = "retrievers:\n  - kind: file\n    path: flags.yaml\n"
	tests := []struct {
		name    string
		file    string
		env     map[string]string
		want    config.Guard
		wantErr string
	}{
		{name: "disabled by default", file: retriever},
		{
			name: "file",
			file: retriever + `
guard:
  enabled: true
  interval: 2s
  readInterval: 10s
  prometheus:
    url: http://prometheus:9090
    headers:
      X-Scope-OrgID: tenant
  traces:
    enabled: true
  peers: ["http://relay-2:1031"]
  peersApiKey: admin-key
`,
			want: config.Guard{
				Enabled: true, Interval: 2 * time.Second, ReadInterval: 10 * time.Second,
				Prometheus: config.GuardPrometheus{
					URL: "http://prometheus:9090", Headers: map[string]string{"X-Scope-OrgID": "tenant"},
				},
				Traces: config.GuardTraces{Enabled: true},
				Peers:  []string{"http://relay-2:1031"}, PeersAPIKey: "admin-key",
			},
		},
		{
			name: "environment variables",
			file: retriever,
			env: map[string]string{
				"GUARD_ENABLED": "true", "GUARD_READINTERVAL": "3s", "GUARD_PROMETHEUS_URL": "http://prometheus:9090",
				"GUARD_PEERSAPIKEY": "admin-key",
			},
			want: config.Guard{
				Enabled: true, ReadInterval: 3 * time.Second, PeersAPIKey: "admin-key",
				Prometheus: config.GuardPrometheus{URL: "http://prometheus:9090"},
			},
		},
		{name: "invalid", file: retriever + "guard:\n  enabled: true\n", wantErr: "guard needs a telemetry"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for k, v := range tt.env {
				t.Setenv(k, v)
			}
			file := filepath.Join(t.TempDir(), "goff-proxy.yaml")
			require.NoError(t, os.WriteFile(file, []byte(tt.file), 0o600))
			f := pflag.NewFlagSet("config", pflag.ContinueOnError)
			f.String("config", "", "Location of your config file")
			require.NoError(t, f.Parse([]string{"--config=" + file}))

			c, err := config.New(f, zap.NewNop(), "v1")
			require.NoError(t, err)
			err = c.IsValid()
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, c.Guard)
		})
	}
}
