package config

import (
	"errors"
	"fmt"
	"net/url"
	"time"
)

const minGuardInterval = 100 * time.Millisecond

// Guard configures the guarded rollouts: the releases that ramp up by themselves and undo themselves when the telemetry
// shows that they do harm. The relay proxy must be able to write to the location of the flag file.
type Guard struct {
	// Enabled starts the controller of the guarded rollouts.
	// Default: false
	Enabled bool `mapstructure:"enabled" koanf:"enabled"`

	// Interval (optional) is the time between two reads of the telemetry.
	// Default: 1s
	Interval time.Duration `mapstructure:"interval" koanf:"interval"`

	// ReadInterval (optional) is the time between two reads of the flag file by the controller.
	// Default: 5s
	ReadInterval time.Duration `mapstructure:"readInterval" koanf:"readinterval"`

	// Prometheus (optional) is the server queried by the metrics of the guarded rollouts.
	Prometheus GuardPrometheus `mapstructure:"prometheus" koanf:"prometheus"`

	// Traces (optional) receives OpenTelemetry traces on POST /v1/traces.
	Traces GuardTraces `mapstructure:"traces" koanf:"traces"`

	// Peers (optional) are the URLs of the other relay proxies, asked to refresh their flags after each decision
	// instead of waiting for their polling interval.
	Peers []string `mapstructure:"peers" koanf:"peers"`

	// PeersAPIKey (optional) is an admin API key of the peers.
	PeersAPIKey string `mapstructure:"peersApiKey" koanf:"peersapikey"` //nolint:gosec // G117
}

// GuardPrometheus is the Prometheus server, or any store with the same HTTP API.
type GuardPrometheus struct {
	URL     string            `mapstructure:"url" koanf:"url"`
	Headers map[string]string `mapstructure:"headers" koanf:"headers"`
}

// GuardTraces configures the receiver of the traces.
type GuardTraces struct {
	Enabled bool `mapstructure:"enabled" koanf:"enabled"`
}

// IsValid validates the configuration of the guarded rollouts.
func (g Guard) IsValid() error {
	if !g.Enabled {
		return nil
	}
	if g.Prometheus.URL == "" && !g.Traces.Enabled {
		return errors.New("guard needs a telemetry: set guard.prometheus.url or guard.traces.enabled")
	}
	for name, d := range map[string]time.Duration{"interval": g.Interval, "readInterval": g.ReadInterval} {
		// A number without unit is read as nanoseconds.
		if d != 0 && d < minGuardInterval {
			return fmt.Errorf("guard.%s must be at least %s, got %s", name, minGuardInterval, d)
		}
	}
	for _, raw := range append([]string{g.Prometheus.URL}, g.Peers...) {
		if raw == "" {
			continue
		}
		if u, err := url.Parse(raw); err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
			return fmt.Errorf("guard: %q is not an HTTP URL", raw)
		}
	}
	return nil
}
