package main

import (
	"context"
	"flag"
	"fmt"
	"math"
	"math/rand/v2"
	"net/http"
	"sort"
	"time"
)

const (
	sessionLength = 3.0 // checkouts, on average
	browseShare   = 0.25
	swingPeriod   = time.Minute
	buyerRate     = 0.4
)

type loadGenerator struct {
	target  string
	rps     float64
	swing   float64
	timeout time.Duration
	think   time.Duration
	weights []float64 // cumulative activity of the users
}

// runLoad simulates stable users. A few of them do most of the requests.
func runLoad(args []string) error {
	fs := flag.NewFlagSet("load", flag.ExitOnError)
	target := fs.String("target", "", "URL of the gateway")
	rps := fs.Float64("rps", 60, "average checkouts per second")
	users := fs.Int("users", 0, "number of users, 30 per rps by default")
	tail := fs.Float64("tail", 1.2, "sigma of the log-normal activity of the users")
	swing := fs.Float64("swing", 0, "amplitude of the traffic over a minute")
	timeout := fs.Duration("timeout", 3*time.Second, "how long a client waits")
	think := fs.Duration("think", 2*time.Second, "average time between two requests of a session")
	_ = fs.Parse(args)
	if *users == 0 {
		*users = int(30 * *rps)
	}
	l := &loadGenerator{target: *target, rps: *rps, swing: *swing, timeout: *timeout, think: *think}
	random := rand.New(rand.NewPCG(uint64(*users), 7)) //nolint:gosec // not a secret
	total := 0.0
	for range *users {
		total += math.Exp(*tail * random.NormFloat64())
		l.weights = append(l.weights, total)
	}
	l.run()
	return nil
}

func (l *loadGenerator) run() {
	start := time.Now()
	next := start
	for {
		phase := 2 * math.Pi * time.Since(start).Seconds() / swingPeriod.Seconds()
		rate := l.rps / sessionLength * (1 + l.swing*math.Sin(phase))
		next = next.Add(time.Duration(rand.ExpFloat64() / max(rate, 0.1) * float64(time.Second))) //nolint:gosec // no secret
		time.Sleep(time.Until(next))
		go l.session(l.user())
	}
}

func (l *loadGenerator) user() string {
	x := rand.Float64() * l.weights[len(l.weights)-1] //nolint:gosec // not a secret
	return fmt.Sprintf("user-%d", sort.SearchFloat64s(l.weights, x))
}

func (l *loadGenerator) session(user string) {
	buys := min(0.95, buyerRate*math.Exp(0.5*(2*draw(user, "buys")-1)))
	for {
		if chance(browseShare) {
			l.send(http.MethodGet, routeProducts, user, false)
		}
		l.send(http.MethodPost, routeCheckout, user, chance(buys))
		if chance(1 / sessionLength) {
			return
		}
		time.Sleep(time.Duration(rand.ExpFloat64() * float64(l.think))) //nolint:gosec // not a secret
	}
}

func (l *loadGenerator) send(method, path, user string, buys bool) {
	ctx, cancel := context.WithTimeout(context.Background(), l.timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, l.target+path, http.NoBody)
	if err != nil {
		return
	}
	req.Header.Set(headerUser, user)
	if buys {
		req.Header.Set(headerBuys, "1")
	}
	if resp, err := client.Do(req); err == nil {
		drain(resp)
	}
}
