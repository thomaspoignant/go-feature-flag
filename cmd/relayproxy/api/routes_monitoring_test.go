package api_test

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/api"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/config"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/metric"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/service"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/service/stream"
	"github.com/thomaspoignant/go-feature-flag/cmdhelpers/retrieverconf"
	"github.com/thomaspoignant/go-feature-flag/notifier"
	"github.com/thomaspoignant/go-feature-flag/testutils"
	"go.uber.org/zap"
)

func TestPprofEndpointsStarts(t *testing.T) {
	type test struct {
		name               string
		MonitoringPort     int
		EnablePprof        bool
		expectedStatusCode int
	}
	tests := []test{
		{
			name:               "pprof available in proxy port",
			EnablePprof:        true,
			expectedStatusCode: http.StatusOK,
		},
		{
			name:               "pprof available in monitoring port",
			EnablePprof:        true,
			MonitoringPort:     1032,
			expectedStatusCode: http.StatusOK,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			z, err := zap.NewProduction()
			require.NoError(t, err)
			c := &config.Config{
				CommonFlagSet: config.CommonFlagSet{
					Retrievers: &[]retrieverconf.RetrieverConf{
						{
							Kind: "file",
							Path: "../../../testdata/flag-config.yaml",
						},
					},
				},
				Server: config.Server{
					Mode: config.ServerModeHTTP,
					Port: testutils.GetFreePort(t),
				},
				MonitoringPort: tt.MonitoringPort,
				EnablePprof:    tt.EnablePprof,
			}

			flagsetManager, err := service.NewFlagsetManager(c, z, []notifier.Notifier{}, nil, nil)
			require.NoError(t, err)
			apiServer := api.New(c, service.Services{
				MonitoringService: service.NewMonitoring(flagsetManager),
				WebsocketService:  stream.NewWebsocketService(),
				FlagsetManager:    flagsetManager,
				Metrics:           metric.Metrics{},
			}, z)

			portToCheck := c.ServerPort(z)
			if tt.MonitoringPort != 0 {
				portToCheck = tt.MonitoringPort
			}

			go apiServer.StartWithContext(context.Background())
			defer apiServer.Stop(context.Background())
			waitForServer(t, fmt.Sprintf("http://localhost:%d", portToCheck))
			resp, err := http.Get(fmt.Sprintf("http://localhost:%d/debug/pprof/heap", portToCheck))
			require.NoError(t, err)
			defer func() { _ = resp.Body.Close() }()
			require.Equal(t, tt.expectedStatusCode, resp.StatusCode)
		})
	}
}

// Test_VersionHeader_On_MonitoringServer checks that the version header middleware is attached
// to the monitoring server when it runs on a dedicated port, and that it honours
// disableVersionHeader on both servers.
func Test_VersionHeader_On_MonitoringServer(t *testing.T) {
	tests := []struct {
		name                 string
		disableVersionHeader bool
		expectedVersion      string
	}{
		{
			name:                 "version header enabled",
			disableVersionHeader: false,
			expectedVersion:      "1.2.3",
		},
		{
			name:                 "version header disabled",
			disableVersionHeader: true,
			expectedVersion:      "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			conf := testConfig(t)
			conf.Version = "1.2.3"
			conf.DisableVersionHeader = tt.disableVersionHeader
			conf.Server.MonitoringPort = testutils.GetFreePort(t)
			baseURL := startTestServer(t, conf)
			monitoringURL := fmt.Sprintf("http://localhost:%d", conf.Server.MonitoringPort)

			monitoringResp := doRequest(t, http.MethodGet, monitoringURL+"/health", nil)
			assert.Equal(t, http.StatusOK, monitoringResp.StatusCode)
			assert.Equal(t,
				tt.expectedVersion,
				monitoringResp.Header.Get("X-GOFEATUREFLAG-VERSION"),
				"monitoring server")

			apiResp := doRequest(t, http.MethodGet, baseURL+"/v1/flag/change", nil)
			assert.Equal(t, http.StatusOK, apiResp.StatusCode)
			assert.Equal(t,
				tt.expectedVersion,
				apiResp.Header.Get("X-GOFEATUREFLAG-VERSION"),
				"api server")
		})
	}
}

// blockingCollector is a prometheus collector that holds every scrape in flight until it is released.
type blockingCollector struct {
	collecting chan struct{}
	release    chan struct{}
}

func (b *blockingCollector) Describe(chan<- *prometheus.Desc) {
	// nothing to describe: this collector exposes no metric
}

func (b *blockingCollector) Collect(chan<- prometheus.Metric) {
	select {
	case b.collecting <- struct{}{}:
		<-b.release
	case <-b.release:
	}
}

// Test_Metrics_LimitsRequestsInFlight checks that /metrics rejects the requests over the limit:
// each request in flight holds its own copy of the gathered metrics.
func Test_Metrics_LimitsRequestsInFlight(t *testing.T) {
	tests := []struct {
		name           string
		monitoringPort bool
	}{
		{name: "metrics on the API port"},
		{name: "metrics on the monitoring port", monitoringPort: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			conf := testConfig(t)
			if tt.monitoringPort {
				conf.Server.MonitoringPort = testutils.GetFreePort(t)
			}
			log := newTestLogger(t)
			metrics, err := metric.NewMetrics()
			require.NoError(t, err)
			blocker := &blockingCollector{collecting: make(chan struct{}), release: make(chan struct{})}
			require.NoError(t, metrics.Registry.Register(blocker))
			release := sync.OnceFunc(func() { close(blocker.release) })
			flagsetManager, err := service.NewFlagsetManager(conf, log.ZapLogger, nil, nil, nil)
			require.NoError(t, err)
			t.Cleanup(flagsetManager.Close)
			wsService := stream.NewWebsocketService()
			t.Cleanup(wsService.Close)

			s := api.New(conf, service.Services{
				MonitoringService: service.NewMonitoring(flagsetManager),
				WebsocketService:  wsService,
				FlagsetManager:    flagsetManager,
				Metrics:           metrics,
			}, log.ZapLogger)
			go func() { s.StartWithContext(context.Background()) }()
			t.Cleanup(func() { s.Stop(context.Background()) })
			// cleanups run in reverse order: the scrapes are released before the server is stopped.
			t.Cleanup(release)
			metricsURL := fmt.Sprintf("http://localhost:%d", conf.ServerPort(log.ZapLogger))
			waitForServer(t, metricsURL)
			if tt.monitoringPort {
				metricsURL = fmt.Sprintf("http://localhost:%d", conf.Server.MonitoringPort)
				waitForServer(t, metricsURL)
			}

			statusCodes := make(chan int)
			scrape := func() {
				resp, err := http.Get(metricsURL + "/metrics")
				if err != nil {
					statusCodes <- 0
					return
				}
				_ = resp.Body.Close()
				statusCodes <- resp.StatusCode
			}

			// one scrape is sent at a time until one is rejected, all the previous ones are still in flight.
			inFlight := 0
			for refused := false; !refused && inFlight < 100; {
				go scrape()
				select {
				case <-blocker.collecting:
					inFlight++
				case statusCode := <-statusCodes:
					assert.Equal(t, http.StatusServiceUnavailable, statusCode)
					refused = true
				case <-time.After(10 * time.Second):
					require.FailNow(t, "the scrape is neither in flight nor answered")
				}
			}
			assert.Equal(t, 40, inFlight, "number of /metrics requests served at the same time")

			release()
			for range inFlight {
				assert.Equal(t, http.StatusOK, <-statusCodes)
			}

			resp := doRequest(t, http.MethodGet, metricsURL+"/metrics", nil)
			assert.Equal(t, http.StatusOK, resp.StatusCode, "/metrics should be available again")
		})
	}
}
