//go:build docker

package source_test

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard/plan"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard/source"
)

const listenScript = `cat > /tmp/p.yml <<EOC
global: {scrape_interval: 1s, scrape_timeout: 900ms}
scrape_configs: [{job_name: shop, static_configs: [{targets: ["host.testcontainers.internal:PORT"]}]}]
EOC
exec /bin/prometheus --config.file=/tmp/p.yml --storage.tsdb.path=/tmp/data`

func TestPrometheus_RealServer(t *testing.T) {
	requests := prometheus.NewCounterVec(prometheus.CounterOpts{Name: "requests_total"}, []string{"variation"})
	failures := prometheus.NewCounterVec(prometheus.CounterOpts{Name: "failures_total"}, []string{"variation"})
	latency := prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "duration_seconds",
		Buckets: []float64{0.1, 1}}, []string{"variation"})
	registry := prometheus.NewRegistry()
	registry.MustRegister(requests, failures, latency)
	requests.WithLabelValues("a").Add(1000)
	latency.WithLabelValues("a").Observe(0.5)

	listener, err := net.Listen("tcp", "0.0.0.0:0") //nolint:gosec // reached from the container
	require.NoError(t, err)
	app := httptest.NewUnstartedServer(promhttp.HandlerFor(registry, promhttp.HandlerOpts{}))
	app.Listener = listener
	app.Start()
	defer app.Close()

	port := listener.Addr().(*net.TCPAddr).Port
	ctx := context.Background()
	container, err := testcontainers.Run(ctx, "prom/prometheus:latest",
		testcontainers.WithEntrypoint("/bin/sh", "-c"),
		testcontainers.WithCmd(strings.Replace(listenScript, "PORT", strconv.Itoa(port), 1)),
		testcontainers.WithExposedPorts("9090/tcp"),
		testcontainers.WithHostPortAccess(port),
		testcontainers.WithWaitStrategy(wait.ForHTTP("/-/ready").WithPort("9090/tcp")))
	testcontainers.CleanupContainer(t, container)
	require.NoError(t, err)
	url, err := container.PortEndpoint(ctx, "9090/tcp", "http")
	require.NoError(t, err)

	s, err := source.NewPrometheus(source.PrometheusConfig{URL: url, Exposures: `requests_total{job="shop"}`},
		plan.GuardedRollout{From: "a", To: "b", Metrics: []plan.Metric{
			{Name: "errors", Type: engine.KindErrors, Total: `requests_total{job="shop"} # comment`, Bad: "failures_total"},
			{Name: "latency", Type: engine.KindLatency, Histogram: "duration_seconds_bucket"}}})
	require.NoError(t, err)
	defer s.Close()

	sum := func(during time.Duration, sum engine.Sample, quiet int) (engine.Sample, int) {
		for end := time.Now().Add(during); time.Now().Before(end); time.Sleep(300 * time.Millisecond) {
			o, err := s.Poll(ctx, time.Now())
			require.NoError(t, err)
			e, ok := o.Samples["errors"]
			if !ok {
				quiet++
			}
			assert.LessOrEqual(t, e.Control.Bad, e.Control.Total)
			assert.LessOrEqual(t, e.Treatment.Bad, e.Treatment.Total)
			sum.Control.Total += e.Control.Total
			sum.Treatment.Total += e.Treatment.Total
			sum.Treatment.Bad += e.Treatment.Bad
			for _, b := range o.Samples["latency"].Treatment.Buckets {
				sum.Bounds = append(sum.Bounds, b)
			}
		}
		return sum, quiet
	}
	require.Eventually(t, func() bool { return scraped(ctx, url) }, 15*time.Second, 200*time.Millisecond)
	got, quiet := sum(3*time.Second, engine.Sample{}, 0)
	assert.Zero(t, got.Control.Total, "the history is not a sample")
	assert.Positive(t, quiet, "3 polls out of 4 have no new scrape")

	requests.WithLabelValues("a").Add(10)
	requests.WithLabelValues("b").Add(5)
	failures.WithLabelValues("b").Add(2)
	latency.WithLabelValues("b").Observe(0.5)
	got, _ = sum(3*time.Second, engine.Sample{}, 0)
	assert.Equal(t, 10.0, got.Control.Total)
	assert.Equal(t, 5.0, got.Treatment.Total)
	assert.Equal(t, 2.0, got.Treatment.Bad)
	assert.Contains(t, got.Bounds, 1.0)

	app.Close() // the failed scrape makes the series stale
	time.Sleep(3 * time.Second)
	_, _ = s.Poll(ctx, time.Now())
	o, err := s.Poll(ctx, time.Now())
	require.NoError(t, err)
	assert.Empty(t, o.Samples, "a stopped target is silent")
}

func scraped(ctx context.Context, url string) bool {
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, url+"/api/v1/query?query=requests_total", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return strings.Contains(string(body), "variation")
}
