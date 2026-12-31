package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/baggage"
	"go.opentelemetry.io/otel/trace"
)

const truthFlush = 200 * time.Millisecond

// truth is the ground truth of a checkout: what really happened, whatever the telemetry says.
type truth struct {
	At        int64  `json:"t"` // start, milliseconds
	Duration  int64  `json:"d"`
	User      string `json:"u"`
	Variation string `json:"v"`
	Status    int    `json:"s"`
	Purchased bool   `json:"p,omitempty"`
	// Harm is the kind of the fault that this request really suffered from.
	Harm string `json:"h,omitempty"`
	// NoFlag is true when the flag could not be evaluated, the user got the default.
	NoFlag bool `json:"e,omitempty"`
}

type truthLog struct {
	mu  sync.Mutex
	out *bufio.Writer
}

func newTruthLog(path string) (*truthLog, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600) //nolint:gosec // given by the runner
	if err != nil {
		return nil, err
	}
	l := &truthLog{out: bufio.NewWriter(f)}
	go func() {
		for range time.Tick(truthFlush) {
			l.mu.Lock()
			_ = l.out.Flush()
			l.mu.Unlock()
		}
	}()
	return l, nil
}

func (l *truthLog) add(t truth) {
	line, _ := json.Marshal(t)
	l.mu.Lock()
	defer l.mu.Unlock()
	_, _ = l.out.Write(append(line, '\n'))
}

type gateway struct {
	*telemetry
	flags                     evaluator
	labelDefault              bool
	catalog, oldCode, newCode string
	log                       *truthLog
	mu                        sync.Mutex
	fault                     Scenario
	exposed                   time.Time // when the first user got the new variation
}

func runGateway(args []string) error {
	fs := newServiceFlags("gateway")
	catalog := fs.String("catalog", "", "URL of the catalog")
	oldCode := fs.String("checkout", "", "URL of the checkout")
	newCode := fs.String("new-checkout", "", "URL of the new checkout")
	eval := fs.String("eval", evalRelay, "who evaluates the flag: relay (OFREP) or inprocess (Go module)")
	relays := fs.String("relays", "", "comma separated URLs of the relay proxies")
	flags := fs.String("flags", "", "flag file, for -eval inprocess")
	fault := fs.String("fault", "", "fault of the new variation, JSON")
	label := fs.Bool("label-default", false, "count the users whose flag could not be evaluated with the old variation")
	log := fs.String("truth", os.DevNull, "file where the ground truth is written")
	_ = fs.Parse(args)
	t, err := newTelemetry("gateway", *fs.traces)
	if err != nil {
		return err
	}
	g := &gateway{telemetry: t, catalog: *catalog, oldCode: *oldCode, newCode: *newCode,
		labelDefault: *label}
	if g.flags, err = newEvaluator(*eval, strings.Split(*relays, ","), *flags); err != nil {
		return err
	}
	if g.log, err = newTruthLog(*log); err != nil {
		return err
	}
	if *fault != "" {
		if err := json.Unmarshal([]byte(*fault), &g.fault); err != nil {
			return err
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+routeProducts, t.handle(routeProducts, g.products))
	mux.HandleFunc("POST "+routeCheckout, t.handle(routeCheckout, g.checkout))
	mux.HandleFunc("POST /fault", g.setFault)
	return t.serve(*fs.addr, mux)
}

// setFault breaks the new variation from now on.
func (g *gateway) setFault(w http.ResponseWriter, r *http.Request) {
	var s Scenario
	if err := json.NewDecoder(r.Body).Decode(&s); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.exposed.IsZero() {
		s.Onset += time.Since(g.exposed).Seconds()
	}
	g.fault = s
}

func (g *gateway) products(w *recorder, r *http.Request) {
	resp, err := call(r.Context(), http.MethodGet, g.catalog+routeProducts, nil)
	if err != nil {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	drain(resp)
	w.WriteHeader(resp.StatusCode)
}

func (g *gateway) bugOf(user, variation string) bug {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.exposed.IsZero() {
		if variation != variationNew {
			return bug{}
		}
		g.exposed = time.Now()
	}
	return g.fault.bugFor(user, variation, time.Since(g.exposed))
}

func (g *gateway) checkout(w *recorder, r *http.Request) {
	start, user := time.Now(), r.Header.Get(headerUser)
	variation, err := g.flags.evaluate(r.Context(), user)
	w.variation = variation
	if err != nil && !g.labelDefault {
		w.variation = notEvaluated // OpenFeature gives no variant with a default value
	}
	entry := truth{At: start.UnixMilli(), User: user, Variation: variation, NoFlag: err != nil}
	trace.SpanFromContext(r.Context()).AddEvent("feature_flag.evaluation", trace.WithAttributes(
		attribute.String("feature_flag.key", flagKey),
		attribute.String("feature_flag.result.variant", w.variation),
		attribute.String("feature_flag.context.id", user)))
	b := g.bugOf(user, variation)
	resp, err := g.forward(r, variation, w.variation, b)
	switch {
	case err != nil:
		entry.Status = http.StatusBadGateway
		if errors.Is(err, context.Canceled) {
			entry.Status = statusClientGone
		}
		if b.kind == faultHang || b.kind == faultCrash {
			entry.Harm = b.kind
		}
	default:
		drain(resp)
		entry.Status, entry.Harm = resp.StatusCode, resp.Header.Get(headerHarm)
		w.purchased = resp.Header.Get(headerSold) != ""
	}
	if !g.harmful(entry.Harm) {
		entry.Harm = ""
	}
	w.WriteHeader(entry.Status)
	entry.Purchased, entry.Duration = w.purchased, time.Since(start).Milliseconds()
	g.log.add(entry)
}

// harmful is false for what the release does not cause, like a machine so busy that the inventory is slow.
func (g *gateway) harmful(kind string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return kind == g.fault.Kind && !g.fault.Both
}

func (g *gateway) forward(r *http.Request, variation, label string, b bug) (*http.Response, error) {
	member, err := baggage.NewMember(baggageVariation, label)
	if err != nil {
		return nil, fmt.Errorf("invalid variation: %w", err)
	}
	bag, err := baggage.New(member)
	if err != nil {
		return nil, err
	}
	url := g.oldCode
	if variation == variationNew {
		url = g.newCode
	}
	return call(baggage.ContextWithBaggage(r.Context(), bag), http.MethodPost, url+routeCheckout, map[string]string{
		headerUser: r.Header.Get(headerUser), headerBuys: r.Header.Get(headerBuys), headerFault: b.String()})
}
