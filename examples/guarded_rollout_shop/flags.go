package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	ffclient "github.com/thomaspoignant/go-feature-flag"
	"github.com/thomaspoignant/go-feature-flag/ffcontext"
	"github.com/thomaspoignant/go-feature-flag/retriever/fileretriever"
)

const (
	evalRelay     = "relay"
	evalInProcess = "inprocess"

	relayTimeout  = time.Second
	relayBackOff  = 3 * time.Second
	flagsInterval = time.Second
)

// evaluator returns the variation of a user. With an error the variation is the default one.
type evaluator interface {
	evaluate(ctx context.Context, user string) (string, error)
}

func newEvaluator(kind string, relays []string, file string) (evaluator, error) {
	switch kind {
	case evalRelay:
		out := &relayEvaluator{}
		for _, url := range relays {
			out.relays = append(out.relays, &relay{url: url})
		}
		return out, nil
	case evalInProcess:
		c, err := ffclient.New(ffclient.Config{PollingInterval: flagsInterval, LeveledLogger: slog.Default(),
			Retriever: &fileretriever.Retriever{Path: file}})
		return moduleEvaluator{c}, err
	}
	return nil, fmt.Errorf("unknown evaluation %q", kind)
}

type moduleEvaluator struct{ client *ffclient.GoFeatureFlag }

func (m moduleEvaluator) evaluate(_ context.Context, user string) (string, error) {
	v, err := m.client.BoolVariationDetails(flagKey, ffcontext.NewEvaluationContext(user), false)
	if err != nil || v.Failed || v.VariationType == "" {
		return variationOld, errors.Join(errors.New("the flag was not evaluated"), err)
	}
	return v.VariationType, nil
}

type relay struct {
	url  string
	down time.Time // not used before this time
}

// relayEvaluator calls the relay proxies in turn, and leaves alone the ones that do not answer.
type relayEvaluator struct {
	mu     sync.Mutex
	next   int
	relays []*relay
}

func (e *relayEvaluator) evaluate(ctx context.Context, user string) (string, error) {
	body, err := json.Marshal(map[string]any{"context": map[string]string{"targetingKey": user}})
	if err != nil {
		return variationOld, err
	}
	err = errors.New("no relay proxy is available")
	for range e.relays {
		r := e.pick()
		if r == nil {
			break
		}
		variation, callErr := r.evaluate(ctx, body)
		if callErr == nil {
			e.mu.Lock()
			r.down = time.Time{}
			e.mu.Unlock()
			return variation, nil
		}
		err = errors.Join(err, callErr)
		if ctx.Err() != nil {
			break
		}
		e.mu.Lock()
		r.down = time.Now().Add(relayBackOff)
		e.mu.Unlock()
	}
	return variationOld, err
}

// pick returns the next relay proxy that is not down. Only one request finds out if a relay is back.
func (e *relayEvaluator) pick() *relay {
	e.mu.Lock()
	defer e.mu.Unlock()
	now := time.Now()
	for range e.relays {
		e.next = (e.next + 1) % len(e.relays)
		r := e.relays[e.next]
		if r.down.IsZero() {
			return r
		}
		if now.After(r.down) {
			r.down = now.Add(relayBackOff)
			return r
		}
	}
	return nil
}

func (r *relay) evaluate(ctx context.Context, body []byte) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, relayTimeout)
	defer cancel()
	url := strings.TrimSuffix(r.url, "/") + "/ofrep/v1/evaluate/flags/" + flagKey
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	var out struct {
		Variant string `json:"variant"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return "", err
	}
	if resp.StatusCode != http.StatusOK || out.Variant == "" {
		return "", fmt.Errorf("the relay proxy answered with the status %d", resp.StatusCode)
	}
	return out.Variant, nil
}
