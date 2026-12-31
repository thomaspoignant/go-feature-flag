package config

import (
	"errors"
	"fmt"
	"net/url"
	"time"
)

const (
	minGuardInterval = 100 * time.Millisecond
	// maxGuardInterval keeps the reads much more frequent than the time after which a release is considered blind.
	maxGuardInterval = 10 * time.Second
)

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
	// Timeout (optional) is how long a query can last.
	// Default: 800ms
	Timeout time.Duration `mapstructure:"timeout" koanf:"timeout"`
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
	for name, d := range map[string]time.Duration{
		"interval": g.Interval, "readInterval": g.ReadInterval, "prometheus.timeout": g.Prometheus.Timeout} {
		// A number without unit is read as nanoseconds.
		if d != 0 && d < minGuardInterval {
			return fmt.Errorf("guard.%s must be at least %s, got %s", name, minGuardInterval, d)
		}
	}
	if g.Interval > maxGuardInterval {
		return fmt.Errorf("guard.interval must be at most %s, got %s", maxGuardInterval, g.Interval)
	}
	// The URLs are not in the errors: they may contain a password.
	if g.Prometheus.URL != "" && !isHTTPURL(g.Prometheus.URL) {
		return errors.New("guard.prometheus.url is not an HTTP URL")
	}
	for i, peer := range g.Peers {
		if !isHTTPURL(peer) {
			return fmt.Errorf("guard.peers[%d] is not an HTTP URL", i)
		}
	}
	return nil
}

func isHTTPURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Host != "" && (u.Scheme == "http" || u.Scheme == "https")
}
