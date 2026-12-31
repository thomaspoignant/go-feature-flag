// Command loadgen sends the traffic of a shop to the OpenTelemetry Demo: journeys of users that come back with the same
// identity, at a rate that goes up and down.
//
// The arrivals do not wait for the answers: when the shop is slow, the journeys overlap instead of becoming rarer.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log/slog"
	"math"
	"math/rand/v2"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"sync"
	"syscall"
	"time"

	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.40.0"
)

// config is the traffic to send. It can be changed while the program runs with POST /config.
type config struct {
	Rate        float64       `json:"rate"`        // journeys started per second, on average
	Swing       float64       `json:"swing"`       // 0.5: the rate goes from 50 % to 150 % of its average
	SwingPeriod time.Duration `json:"swingPeriod"` // duration of a full swing
	Checkout    float64       `json:"checkout"`    // share of the journeys that try to pay
}

// rateAt is the rate after the program ran for that long.
func (c config) rateAt(elapsed time.Duration) float64 {
	if c.SwingPeriod <= 0 {
		return c.Rate
	}
	phase := 2 * math.Pi * elapsed.Seconds() / c.SwingPeriod.Seconds()
	return c.Rate * (1 + c.Swing*math.Sin(phase))
}

func main() {
	if err := run(); err != nil {
		slog.Error("the load generator stopped", "error", err)
		os.Exit(1)
	}
}

func run() error {
	var cfg config
	baseURL := flag.String("url", envString("LOAD_URL", "http://frontend-proxy:8080"), "address of the shop")
	users := flag.Int("users", int(envFloat("LOAD_USERS", 1000)), "number of distinct users")
	think := flag.Duration("think", envDuration("LOAD_THINK", 300*time.Millisecond), "average pause between two steps")
	maxOpen := flag.Int("max-open", int(envFloat("LOAD_MAX_OPEN", 200)), "journeys in progress at most")
	duration := flag.Duration("duration", envDuration("LOAD_DURATION", 0), "stop after that time (0: never)")
	report := flag.Duration("report", envDuration("LOAD_REPORT", 10*time.Second), "time between two lines of report")
	listen := flag.String("listen", envString("LOAD_LISTEN", ":8089"), "address of /stats, /config and /reset")
	flag.Float64Var(&cfg.Rate, "rate", envFloat("LOAD_RATE", 2), "journeys per second")
	flag.Float64Var(&cfg.Swing, "swing", envFloat("LOAD_SWING", 0.3), "size of the swings of the rate, from 0 to 1")
	flag.DurationVar(&cfg.SwingPeriod, "swing-period", envDuration("LOAD_SWING_PERIOD", 5*time.Minute), "length of a swing")
	flag.Float64Var(&cfg.Checkout, "checkout", envFloat("LOAD_CHECKOUT", 0.7), "share of the journeys that pay")
	flag.Parse()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if *duration > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, *duration)
		defer cancel()
	}

	exporter, err := otlptracehttp.New(ctx) // configured by the OTEL_EXPORTER_OTLP_* variables
	if err != nil {
		return err
	}
	provider := sdktrace.NewTracerProvider(
		sdktrace.WithBatcher(exporter, sdktrace.WithBatchTimeout(500*time.Millisecond)),
		sdktrace.WithResource(resource.NewSchemaless(semconv.ServiceName(envString("OTEL_SERVICE_NAME", "frontend-web")))))
	defer func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = provider.Shutdown(shutdownCtx)
	}()

	g := &generator{
		baseURL: *baseURL,
		think:   *think,
		cfg:     cfg,
		stats:   newStats(),
		tracer:  provider.Tracer("loadgen"),
		busy:    make([]bool, *users),
		client: &http.Client{
			Timeout:   20 * time.Second,
			Transport: &http.Transport{MaxIdleConns: *maxOpen, MaxIdleConnsPerHost: *maxOpen},
		},
	}
	server := &http.Server{Addr: *listen, Handler: g.api(), ReadHeaderTimeout: 5 * time.Second}
	go func() {
		if err := server.ListenAndServe(); err != nil && ctx.Err() == nil {
			slog.Error("the API of the load generator is not available", "error", err)
		}
	}()
	defer func() { _ = server.Close() }()

	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-time.After(*report):
				fmt.Println(g.stats.line())
			}
		}
	}()
	g.run(ctx, *maxOpen)
	fmt.Println(g.stats.line())
	return nil
}

// run starts journeys as a Poisson process of variable rate, and waits for the open ones at the end.
func (g *generator) run(ctx context.Context, maxOpen int) {
	start := time.Now()
	slots := make(chan struct{}, maxOpen)
	var open sync.WaitGroup
	defer open.Wait()
	for {
		rate := g.config().rateAt(time.Since(start))
		wait := 100 * time.Millisecond // paused: look at the configuration again soon
		if rate > 0 {
			wait = time.Duration(rand.ExpFloat64() / rate * float64(time.Second))
		}
		if wait > time.Second {
			wait = time.Second // the process has no memory: a cut changes nothing but follows the rate better
			rate = 0
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		if rate <= 0 {
			continue
		}
		user, ok := g.takeUser()
		if !ok {
			g.stats.skip()
			continue
		}
		select {
		case slots <- struct{}{}:
			open.Go(func() {
				defer func() { g.freeUser(user); <-slots }()
				g.journey(ctx, newVisitor(user))
			})
		default:
			g.freeUser(user)
			g.stats.skip()
		}
	}
}

func (g *generator) config() config {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.cfg
}

// takeUser picks a user that has no journey in progress.
func (g *generator) takeUser() (int, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for range 20 {
		if u := rand.IntN(len(g.busy)); !g.busy[u] {
			g.busy[u] = true
			return u, true
		}
	}
	return 0, false
}

func (g *generator) freeUser(u int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.busy[u] = false
}

// api gives the results and changes the traffic: GET /stats, POST /reset, POST /config?rate=5&swing=0.5&checkout=0.8.
func (g *generator) api() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /stats", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		encoder := json.NewEncoder(w)
		encoder.SetIndent("", "  ")
		_ = encoder.Encode(g.stats.summary())
	})
	mux.HandleFunc("POST /reset", func(http.ResponseWriter, *http.Request) { g.stats.reset() })
	mux.HandleFunc("POST /config", func(w http.ResponseWriter, r *http.Request) {
		next := g.config()
		for name, target := range map[string]*float64{
			"rate": &next.Rate, "swing": &next.Swing, "checkout": &next.Checkout,
		} {
			if raw := r.FormValue(name); raw != "" {
				v, err := strconv.ParseFloat(raw, 64)
				if err != nil || v < 0 {
					http.Error(w, "invalid "+name, http.StatusBadRequest)
					return
				}
				*target = v
			}
		}
		g.mu.Lock()
		g.cfg = next
		g.mu.Unlock()
		_ = json.NewEncoder(w).Encode(next)
	})
	return mux
}

func envString(name, fallback string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return fallback
}

func envFloat(name string, fallback float64) float64 {
	if v, err := strconv.ParseFloat(os.Getenv(name), 64); err == nil {
		return v
	}
	return fallback
}

func envDuration(name string, fallback time.Duration) time.Duration {
	if v, err := time.ParseDuration(os.Getenv(name)); err == nil {
		return v
	}
	return fallback
}
