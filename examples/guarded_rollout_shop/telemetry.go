package main

import (
	"context"
	"errors"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"go.opentelemetry.io/contrib/exporters/autoexport"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/baggage"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

const (
	flagKey      = "new-checkout"
	variationOld = "old"
	variationNew = "new"
	notEvaluated = "none"

	baggageVariation = "variation"
	purchaseEvent    = "purchase"

	exportDelay = 500 * time.Millisecond
	// statusClientGone is what nginx logs when the client did not wait for the answer.
	statusClientGone = 499
)

type telemetry struct {
	service   string
	registry  *prometheus.Registry
	requests  *prometheus.CounterVec
	failures  *prometheus.CounterVec
	purchases *prometheus.CounterVec
	durations *prometheus.HistogramVec
	tracer    trace.Tracer
}

// newTelemetry sends the traces to a comma separated list of OTLP/HTTP endpoints, and keeps the metrics for Prometheus.
func newTelemetry(service, tracesTo string) (*telemetry, error) {
	labels := []string{"route", "variation"}
	constant := prometheus.Labels{"service": service}
	t := &telemetry{service: service, registry: prometheus.NewRegistry(),
		requests: prometheus.NewCounterVec(prometheus.CounterOpts{Name: "shop_requests_total",
			Help: "Requests answered.", ConstLabels: constant}, labels),
		failures: prometheus.NewCounterVec(prometheus.CounterOpts{Name: "shop_request_failures_total",
			Help: "Requests that failed, or whose client gave up.", ConstLabels: constant}, labels),
		purchases: prometheus.NewCounterVec(prometheus.CounterOpts{Name: "shop_purchases_total",
			Help: "Checkouts that became a purchase.", ConstLabels: constant}, labels),
		durations: prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "shop_request_duration_seconds",
			Help: "Duration of the requests.", ConstLabels: constant,
			Buckets: []float64{.005, .01, .025, .05, .075, .1, .25, .5, .75, 1, 2.5, 5, 7.5, 10}}, labels)}
	t.registry.MustRegister(t.requests, t.failures, t.purchases, t.durations)
	if err := os.Setenv("OTEL_SERVICE_NAME", service); err != nil {
		return nil, err
	}
	var options []sdktrace.TracerProviderOption
	for endpoint := range strings.SplitSeq(tracesTo, ",") {
		if endpoint == "" {
			continue
		}
		// The exporters are configured like in any application, one after the other.
		if err := errors.Join(os.Setenv("OTEL_TRACES_EXPORTER", "otlp"),
			os.Setenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", endpoint)); err != nil {
			return nil, err
		}
		exporter, err := autoexport.NewSpanExporter(context.Background())
		if err != nil {
			return nil, err
		}
		options = append(options, sdktrace.WithBatcher(exporter, sdktrace.WithBatchTimeout(exportDelay)))
	}
	if len(options) == 0 {
		options = append(options, sdktrace.WithSampler(sdktrace.NeverSample()))
	}
	otel.SetTracerProvider(sdktrace.NewTracerProvider(options...))
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(
		propagation.TraceContext{}, propagation.Baggage{}))
	t.tracer = otel.Tracer("shop")
	return t, nil
}

// recorder remembers what the handler answered.
type recorder struct {
	http.ResponseWriter
	status    int
	variation string
	purchased bool
}

func (r *recorder) WriteHeader(status int) {
	r.status = status
	r.ResponseWriter.WriteHeader(status)
}

func (r *recorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

// handle measures a route. The variation comes from the baggage, or from the handler that evaluated the flag.
func (t *telemetry) handle(route string, h func(*recorder, *http.Request)) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		start := time.Now()
		ctx := otel.GetTextMapPropagator().Extract(req.Context(), propagation.HeaderCarrier(req.Header))
		ctx, span := t.tracer.Start(ctx, req.Method+" "+route, trace.WithSpanKind(trace.SpanKindServer))
		defer span.End()
		rec := &recorder{ResponseWriter: w, status: http.StatusOK,
			variation: baggage.FromContext(ctx).Member(baggageVariation).Value()}
		aborted := true
		defer func() {
			if aborted { // the connection was dropped
				rec.status = http.StatusBadGateway
			}
			t.observe(route, rec, span, time.Since(start))
		}()
		h(rec, req.WithContext(ctx))
		aborted = false
		if ctx.Err() != nil {
			rec.status = statusClientGone
		}
	}
}

func (t *telemetry) observe(route string, rec *recorder, span trace.Span, d time.Duration) {
	labels := []string{route, rec.variation}
	t.requests.WithLabelValues(labels...).Inc()
	t.durations.WithLabelValues(labels...).Observe(d.Seconds())
	span.SetAttributes(attribute.Int("http.response.status_code", rec.status))
	if rec.status >= statusClientGone {
		t.failures.WithLabelValues(labels...).Inc()
		span.SetStatus(codes.Error, strconv.Itoa(rec.status))
	}
	if rec.purchased {
		t.purchases.WithLabelValues(labels...).Inc()
		span.AddEvent(purchaseEvent)
	}
}

// serve runs the service until the process is stopped.
func (t *telemetry) serve(addr string, mux *http.ServeMux) error {
	mux.Handle("GET /metrics", promhttp.HandlerFor(t.registry, promhttp.HandlerOpts{}))
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) })
	server := &http.Server{Addr: addr, Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	return server.ListenAndServe()
}

var client = &http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: 256, IdleConnTimeout: time.Minute},
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

// call sends a request to another service, with the trace and the baggage.
func call(ctx context.Context, method, url string, headers map[string]string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, url, http.NoBody)
	if err != nil {
		return nil, err
	}
	otel.GetTextMapPropagator().Inject(ctx, propagation.HeaderCarrier(req.Header))
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	return client.Do(req)
}
