package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	ffclient "github.com/thomaspoignant/go-feature-flag"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/config"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard/controller"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard/plan"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard/source"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard/store"
	"github.com/thomaspoignant/go-feature-flag/cmdhelpers/retrieverconf"
	"github.com/thomaspoignant/go-feature-flag/utils"
	"go.uber.org/zap"
)

const peerTimeout = 3 * time.Second

// Guard runs the guarded rollouts of the relay proxy.
type Guard struct {
	controller *controller.Controller
	traces     *source.Traces
	cancel     context.CancelFunc
	done       sync.WaitGroup
}

// NewGuard starts the guarded rollouts, it returns nil when they are not enabled.
func NewGuard(c *config.Config, flagsets FlagsetManager, logger *zap.Logger) (*Guard, error) {
	if !c.Guard.Enabled {
		return nil, nil //nolint:nilnil // the feature is optional
	}
	targets, err := guardTargets(c, flagsets, logger)
	if err != nil {
		return nil, err
	}
	g := &Guard{}
	if c.Guard.Traces.Enabled {
		g.traces = source.NewTraces(source.TracesOptions{})
	}
	g.controller = controller.New(controller.Options{
		Targets: targets, Logger: logger, Interval: c.Guard.Interval, ReadInterval: c.Guard.ReadInterval,
		Open: func(flagset, flagKey string, p plan.GuardedRollout) (guard.Source, error) {
			return g.open(c.Guard, flagset, flagKey, p, logger)
		},
	})
	ctx, cancel := context.WithCancel(context.Background())
	g.cancel = cancel
	g.done.Go(func() { g.controller.Run(ctx) })
	return g, nil
}

func (g *Guard) open(c config.Guard, flagset, flagKey string, p plan.GuardedRollout, logger *zap.Logger) (
	guard.Source, error) {
	if p.FromTraces() && g.traces == nil {
		return nil, errors.New("a metric reads the traces but guard.traces.enabled is false")
	}
	var sources []guard.Source
	if p.FromPrometheus() {
		if c.Prometheus.URL == "" {
			return nil, errors.New("a metric reads Prometheus but guard.prometheus.url is not set")
		}
		s, err := source.NewPrometheus(source.PrometheusConfig{
			URL: c.Prometheus.URL, Headers: c.Prometheus.Headers, Exposures: p.Exposures,
			Timeout: c.Prometheus.Timeout,
			OnError: func(metric string, err error) {
				logger.Warn("guarded rollout: impossible to read a metric",
					zap.String("flag", flagKey), zap.String("metric", metric), zap.Error(err))
			},
		}, p)
		if err != nil {
			return nil, err
		}
		sources = append(sources, s)
	}
	// The traces are opened last: they stay registered in the receiver until they are closed.
	if p.FromTraces() {
		sources = append(sources, g.traces.Source(flagset, flagKey, p))
	}
	return source.Combine(sources...), nil
}

// guardTargets lists the flag files that can be written. The other ones are ignored: they cannot hold a release.
func guardTargets(c *config.Config, flagsets FlagsetManager, logger *zap.Logger) ([]controller.Target, error) {
	clients, err := flagsets.AllFlagSets()
	if err != nil {
		return nil, err
	}
	if flagsets.IsDefaultFlagSet() {
		return guardFlagsetTargets(c.Guard, utils.DefaultFlagSetName, "", c.CommonFlagSet, clients, logger)
	}
	var targets []controller.Target
	for _, f := range c.GetFlagSets() {
		apiKey := ""
		if len(f.APIKeys) > 0 {
			apiKey = f.APIKeys[0]
		}
		name, err := flagsets.FlagSetName(apiKey)
		if err != nil {
			continue
		}
		t, err := guardFlagsetTargets(c.Guard, name, apiKey, f.CommonFlagSet, clients, logger)
		if err != nil {
			return nil, err
		}
		targets = append(targets, t...)
	}
	return targets, nil
}

func guardFlagsetTargets(c config.Guard, name, apiKey string, f config.CommonFlagSet,
	clients map[string]*ffclient.GoFeatureFlag, logger *zap.Logger) ([]controller.Target, error) {
	var confs []retrieverconf.RetrieverConf
	if f.Retriever != nil {
		confs = append(confs, *f.Retriever)
	}
	if f.Retrievers != nil {
		confs = append(confs, *f.Retrievers...)
	}
	client := clients[name]
	refresh := func(ctx context.Context, peers bool) {
		if client != nil {
			client.ForceRefresh()
		}
		if peers {
			refreshPeers(ctx, c, apiKey, logger)
		}
	}
	if strings.EqualFold(f.FileFormat, "toml") {
		logger.Warn("guarded rollouts are not available in TOML files, use YAML or JSON", zap.String("flagset", name))
		return nil, nil
	}
	var targets []controller.Target
	for _, conf := range confs {
		s, err := store.New(conf)
		if err != nil {
			logger.Warn("guarded rollouts are not available for this retriever",
				zap.String("flagset", name), zap.String("kind", string(conf.Kind)), zap.Error(err))
			continue
		}
		format := f.FileFormat
		if format == "" {
			format = "yaml"
		}
		targets = append(targets, controller.Target{Flagset: name, Store: s, Format: format, Refresh: refresh})
	}
	if len(targets) == 0 && len(confs) > 0 {
		logger.Error("guard is enabled but no flag file can be written", zap.String("flagset", name))
	}
	return targets, nil
}

// refreshPeers asks the other relay proxies to read the flags now. A peer that does not answer reads them later, with
// its polling interval.
func refreshPeers(ctx context.Context, c config.Guard, flagsetKey string, logger *zap.Logger) {
	ctx, cancel := context.WithTimeout(ctx, peerTimeout)
	defer cancel()
	var wg sync.WaitGroup
	for _, peer := range c.Peers {
		wg.Go(func() {
			if err := refreshPeer(ctx, peer, c.PeersAPIKey, flagsetKey); err != nil {
				logger.Warn("impossible to refresh a peer", zap.String("peer", peer), zap.Error(err))
			}
		})
	}
	wg.Wait()
}

func refreshPeer(ctx context.Context, peer, adminKey, flagsetKey string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		strings.TrimSuffix(peer, "/")+"/admin/v1/retriever/refresh", http.NoBody)
	if err != nil {
		return err
	}
	if adminKey == "" {
		adminKey = flagsetKey
	}
	if adminKey != "" {
		req.Header.Set("X-API-Key", adminKey)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	_, _ = io.Copy(io.Discard, res.Body)
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("unexpected status %d", res.StatusCode)
	}
	return nil
}

// Statuses returns what is known about the guarded rollouts.
func (g *Guard) Statuses() []controller.Status { return g.controller.Statuses() }

// ReceivesTraces is true when the OpenTelemetry traces are enabled.
func (g *Guard) ReceivesTraces() bool { return g.traces != nil }

// TracesHandler receives the OpenTelemetry traces of the services that use a flagset.
func (g *Guard) TracesHandler(flagset string) http.Handler { return g.traces.Handler(flagset) }

// Close stops watching. The releases stay on their last approved percentage.
func (g *Guard) Close() {
	if g == nil {
		return
	}
	g.cancel()
	g.done.Wait()
}
