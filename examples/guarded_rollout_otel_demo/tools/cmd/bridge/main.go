// Command bridge lets a service that speaks to flagd use GO Feature Flag without a change.
//
// It serves the flagd evaluation API (flagd.evaluation.v1 and v2, over gRPC, gRPC-Web and Connect) and the OFREP
// evaluation API, and answers each call with the OFREP API of a GO Feature Flag relay proxy.
//
// Most services of the OpenTelemetry Demo evaluate their flags without a targeting key. The bridge reads the user from
// the W3C baggage that the instrumentation of the caller adds to the request, so a percentage always gives the same
// variation to the same user.
package main

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"buf.build/gen/go/open-feature/flagd/connectrpc/go/flagd/evaluation/v1/evaluationv1connect"
	"buf.build/gen/go/open-feature/flagd/connectrpc/go/flagd/evaluation/v2/evaluationv2connect"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "healthcheck" {
		os.Exit(healthcheck())
	}
	if err := run(); err != nil {
		slog.Error("the bridge stopped", "error", err)
		os.Exit(1)
	}
}

func run() error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	var tracerProvider trace.TracerProvider = noop.NewTracerProvider()
	if env("BRIDGE_TRACES", "true") == "true" {
		exporter, err := otlptracehttp.New(ctx) // configured by the OTEL_EXPORTER_OTLP_* variables
		if err != nil {
			return err
		}
		provider := sdktrace.NewTracerProvider(
			sdktrace.WithBatcher(exporter, sdktrace.WithBatchTimeout(500*time.Millisecond)))
		defer func() {
			shutdownCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			_ = provider.Shutdown(shutdownCtx)
		}()
		tracerProvider = provider
	}

	b := newBridge(
		strings.TrimRight(env("RELAY_URL", "http://relay:1031"), "/"),
		strings.Split(env("BRIDGE_KEY_SOURCES", defaultKeySources), ","),
		tracerProvider.Tracer("goff-flagd-bridge"),
	)
	go b.watchChanges(ctx, 500*time.Millisecond)

	mux := http.NewServeMux()
	mux.Handle(evaluationv1connect.NewServiceHandler(&serviceV1{b}))
	mux.Handle(evaluationv2connect.NewServiceHandler(&serviceV2{b}))
	mux.HandleFunc("POST /ofrep/v1/evaluate/flags/{key}", b.ofrepEvaluate)
	mux.HandleFunc("POST /ofrep/v1/evaluate/flags", b.ofrepEvaluate)
	mux.HandleFunc("GET /stats", b.serveStats)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		slog.Warn("call to an API that the bridge does not have", "path", r.URL.Path)
		http.NotFound(w, r)
	})

	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	protocols.SetUnencryptedHTTP2(true) // gRPC without TLS
	errs := make(chan error, 2)
	for _, addr := range []string{env("BRIDGE_ADDR", ":8013"), env("BRIDGE_OFREP_ADDR", ":8016")} {
		server := &http.Server{Addr: addr, Handler: mux, Protocols: protocols, ReadHeaderTimeout: 5 * time.Second}
		go func() { errs <- server.ListenAndServe() }()
		defer func() { _ = server.Close() }()
	}
	slog.Info("the bridge is ready", "relay", b.relayURL, "keySources", b.keySources)
	select {
	case err := <-errs:
		return err
	case <-ctx.Done():
		return nil
	}
}

func healthcheck() int {
	resp, err := http.Get("http://127.0.0.1:8013/healthz") //nolint:noctx // a one-shot command
	if err != nil {
		return 1
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 1
	}
	return 0
}

func env(name, fallback string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return fallback
}
