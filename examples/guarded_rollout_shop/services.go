package main

import (
	"cmp"
	"flag"
	"io"
	"math"
	"math/rand/v2"
	"net/http"
	"os"
	"time"
)

const (
	headerUser = "X-User"
	headerBuys = "X-Buys" // the user buys if the checkout works
	headerHarm = "X-Harm" // ground truth, only read by the gateway to write its log
	headerSold = "X-Sold"

	routeCheckout = "/checkout"
	routeProducts = "/products"

	brokenUsers    = 0.005 // share of the users with a client that often fails, whatever the variation
	brokenFailures = 0.3
	checkoutErrors = 0.003
	paymentErrors  = 0.005

	inventoryPool = 20 // connections to the database of the inventory
	poolTimeout   = time.Second
	leakTime      = 2 * time.Second
	noticeable    = 100 * time.Millisecond
)

type serviceFlags struct {
	*flag.FlagSet
	addr   *string
	traces *string
}

func newServiceFlags(name string) serviceFlags {
	fs := flag.NewFlagSet(name, flag.ExitOnError)
	return serviceFlags{FlagSet: fs, addr: fs.String("addr", "127.0.0.1:0", "address of the service"),
		traces: fs.String("traces", "", "comma separated OTLP/HTTP endpoints for the traces")}
}

// work takes a random time around a median, like a service that computes something and calls a database.
func work(median time.Duration) {
	time.Sleep(time.Duration(float64(median) * math.Exp(0.35*rand.NormFloat64()))) //nolint:gosec // not a secret
}

func chance(p float64) bool { return rand.Float64() < p } //nolint:gosec // not a secret

func drain(resp *http.Response) {
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
}

func runCatalog(args []string) error {
	fs := newServiceFlags("catalog")
	_ = fs.Parse(args)
	t, err := newTelemetry("catalog", *fs.traces)
	if err != nil {
		return err
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+routeProducts, t.handle(routeProducts, func(w *recorder, _ *http.Request) {
		work(6 * time.Millisecond)
		_, _ = w.Write([]byte(`["socks","mug"]`))
	}))
	return t.serve(*fs.addr, mux)
}

func runPayment(args []string) error {
	fs := newServiceFlags("payment")
	_ = fs.Parse(args)
	t, err := newTelemetry("payment", *fs.traces)
	if err != nil {
		return err
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /charge", t.handle("/charge", func(w *recorder, r *http.Request) {
		work(20 * time.Millisecond)
		if b := parseBug(r.Header.Get(headerFault)); b.kind == faultDependency && chance(b.size) {
			w.Header().Set(headerHarm, b.kind)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		if chance(paymentErrors) {
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	return t.serve(*fs.addr, mux)
}

func runInventory(args []string) error {
	fs := newServiceFlags("inventory")
	_ = fs.Parse(args)
	t, err := newTelemetry("inventory", *fs.traces)
	if err != nil {
		return err
	}
	pool := make(chan struct{}, inventoryPool)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /stock", t.handle("/stock", func(w *recorder, r *http.Request) {
		start := time.Now()
		select {
		case pool <- struct{}{}:
		case <-time.After(poolTimeout):
			w.Header().Set(headerHarm, faultShared)
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if time.Since(start) > noticeable {
			w.Header().Set(headerHarm, faultShared)
		}
		work(4 * time.Millisecond)
		if b := parseBug(r.Header.Get(headerFault)); b.kind == faultShared {
			time.AfterFunc(time.Duration(b.size*float64(leakTime)), func() { <-pool })
			return
		}
		<-pool
	}))
	return t.serve(*fs.addr, mux)
}

type checkout struct {
	*telemetry
	inventory, payment string
}

// runCheckout serves the checkout. The new one is another deployment of the same service: it can die alone.
func runCheckout(args []string) error {
	fs := newServiceFlags("checkout")
	inventory := fs.String("inventory", "", "URL of the inventory")
	payment := fs.String("payment", "", "URL of the payment")
	_ = fs.Parse(args)
	t, err := newTelemetry("checkout", *fs.traces)
	if err != nil {
		return err
	}
	c := &checkout{telemetry: t, inventory: *inventory, payment: *payment}
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+routeCheckout, t.handle(routeCheckout, c.serveCheckout))
	return t.serve(*fs.addr, mux)
}

func (c *checkout) serveCheckout(w *recorder, r *http.Request) {
	start := time.Now()
	b := parseBug(r.Header.Get(headerFault))
	hit := b.kind != "" && chance(b.size)
	switch {
	case b.kind == faultCrash && b.size >= 1:
		os.Exit(3)
	case b.kind == faultCrash && hit:
		panic(http.ErrAbortHandler)
	case b.kind == faultHang && hit:
		<-r.Context().Done()
		return
	}
	status, harm := c.process(w, r, b, hit)
	if b.kind == faultLatency {
		time.Sleep(time.Duration(float64(time.Since(start)) * (b.size - 1)))
		harm = b.kind
	}
	if harm != "" {
		w.Header().Set(headerHarm, harm)
	}
	w.WriteHeader(status)
}

// process returns the status and the harm made by the fault.
func (c *checkout) process(w *recorder, r *http.Request, b bug, hit bool) (int, string) {
	work(12 * time.Millisecond)
	user := r.Header.Get(headerUser)
	if b.kind == faultError && hit {
		return http.StatusInternalServerError, b.kind
	}
	if chance(checkoutErrors) || (draw(user, "broken") < brokenUsers && chance(brokenFailures)) {
		return http.StatusInternalServerError, ""
	}
	forward := map[string]string{headerFault: r.Header.Get(headerFault)}
	resp, err := call(r.Context(), http.MethodGet, c.inventory+"/stock", forward)
	if err != nil {
		return http.StatusBadGateway, ""
	}
	drain(resp)
	harm := resp.Header.Get(headerHarm)
	if resp.StatusCode != http.StatusOK {
		return http.StatusBadGateway, harm
	}
	if r.Header.Get(headerBuys) == "" {
		return http.StatusOK, harm
	}
	if b.kind == faultConversion && hit {
		return http.StatusOK, b.kind // the button of the new page does nothing
	}
	resp, err = call(r.Context(), http.MethodPost, c.payment+"/charge", forward)
	if err != nil {
		return http.StatusBadGateway, harm
	}
	drain(resp)
	if resp.StatusCode != http.StatusOK {
		return http.StatusBadGateway, cmp.Or(resp.Header.Get(headerHarm), harm)
	}
	w.purchased = true
	w.Header().Set(headerSold, "1")
	return http.StatusOK, harm
}
