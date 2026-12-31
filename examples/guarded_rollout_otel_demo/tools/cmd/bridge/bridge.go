package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"connectrpc.com/connect"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/baggage"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

// defaultKeySources is where the targeting key comes from, first match first. The user of the baggage goes before the
// key given by the service, because two services of the demo give another identity than the user (the ad service gives
// the session, the email service the order): a user would then have one variation per service.
const defaultKeySources = "baggage:enduser.id,baggage:session.id,context,trace"

const providerName = "GO Feature Flag"

// result is the answer of the relay proxy for one flag.
type result struct {
	Key       string         `json:"key"`
	Value     any            `json:"value"`
	Reason    string         `json:"reason"`
	Variant   string         `json:"variant"`
	Metadata  map[string]any `json:"metadata"`
	ErrorCode string         `json:"errorCode"`
	Details   string         `json:"errorDetails"`
}

type bridge struct {
	relayURL   string
	keySources []string
	tracer     trace.Tracer
	client     *http.Client

	mu        sync.Mutex
	listeners map[chan []string]struct{}
	stats     map[string]*flagStats
}

// flagStats tells, for one flag, where the targeting keys came from and which variants were served.
type flagStats struct {
	Evaluations int            `json:"evaluations"`
	Errors      int            `json:"errors"`
	KeySources  map[string]int `json:"keySources"`
	Variants    map[string]int `json:"variants"`
}

func newBridge(relayURL string, keySources []string, tracer trace.Tracer) *bridge {
	return &bridge{
		relayURL:   relayURL,
		keySources: keySources,
		tracer:     tracer,
		client: &http.Client{
			Timeout:   2 * time.Second,
			Transport: &http.Transport{MaxIdleConns: 128, MaxIdleConnsPerHost: 128, IdleConnTimeout: time.Minute},
		},
		listeners: map[chan []string]struct{}{},
		stats:     map[string]*flagStats{},
	}
}

var propagator = propagation.NewCompositeTextMapPropagator(propagation.TraceContext{}, propagation.Baggage{})

// targetingKey returns the key used for the percentages, and where it was found. Without a user, the trace ID gives one
// variation per request; without a trace either, a new key is made for each call.
func (b *bridge) targetingKey(ctx context.Context, evalCtx map[string]any) (key, source string) {
	bag := baggage.FromContext(ctx)
	for _, source := range b.keySources {
		source = strings.TrimSpace(source)
		var key string
		if member, ok := strings.CutPrefix(source, "baggage:"); ok {
			key = bag.Member(member).Value()
		} else if source == "context" {
			key, _ = evalCtx["targetingKey"].(string)
		} else if source == "trace" {
			if sc := trace.SpanContextFromContext(ctx); sc.HasTraceID() {
				key = sc.TraceID().String()
			}
		}
		if key != "" {
			return key, source
		}
	}
	return fmt.Sprintf("no-user-%d", time.Now().UnixNano()), "none"
}

// evaluate resolves one flag for the caller described by the headers of its request. The evaluation is recorded on a
// span of the caller's trace, with the event of the OpenTelemetry conventions for feature flags.
func (b *bridge) evaluate(
	ctx context.Context, header http.Header, flagKey string, evalCtx map[string]any,
) (result, error) {
	ctx = propagator.Extract(ctx, propagation.HeaderCarrier(header))
	key, source := b.targetingKey(ctx, evalCtx)
	attributes := []attribute.KeyValue{
		attribute.String("feature_flag.key", flagKey),
		attribute.String("feature_flag.provider.name", providerName),
		attribute.String("feature_flag.context.id", key),
	}
	ctx, span := b.tracer.Start(ctx, "resolve "+flagKey,
		trace.WithSpanKind(trace.SpanKindServer),
		trace.WithAttributes(attribute.String("bridge.key_source", source)))
	defer span.End()

	res, err := b.callRelay(ctx, "/"+url.PathEscape(flagKey), withKey(evalCtx, key))
	b.count(flagKey, source, res.Variant, err)
	if err != nil {
		attributes = append(attributes, attribute.String("error.type", errorType(res)))
		span.AddEvent("feature_flag.evaluation", trace.WithAttributes(attributes...))
		span.SetStatus(codes.Error, err.Error())
		return res, err
	}
	attributes = append(attributes,
		attribute.String("feature_flag.result.variant", res.Variant),
		attribute.String("feature_flag.result.reason", strings.ToLower(res.Reason)))
	span.AddEvent("feature_flag.evaluation", trace.WithAttributes(attributes...))
	return res, nil
}

// evaluateAll resolves every flag. It records no evaluation: the browser asks for all the flags at once and uses few of
// them, so they do not tell what the user was exposed to.
func (b *bridge) evaluateAll(ctx context.Context, header http.Header, evalCtx map[string]any) ([]result, error) {
	ctx = propagator.Extract(ctx, propagation.HeaderCarrier(header))
	key, source := b.targetingKey(ctx, evalCtx)
	raw, status, err := b.post(ctx, "", withKey(evalCtx, key))
	b.count("(all flags)", source, "", err)
	if err != nil {
		return nil, connect.NewError(connect.CodeUnavailable, err)
	}
	if status != http.StatusOK {
		return nil, connect.NewError(connect.CodeInternal, fmt.Errorf("the relay proxy answered %d: %s", status, raw))
	}
	var body struct {
		Flags []result `json:"flags"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	return body.Flags, nil
}

func (b *bridge) callRelay(ctx context.Context, path string, evalCtx map[string]any) (result, error) {
	raw, status, err := b.post(ctx, path, evalCtx)
	if err != nil {
		return result{}, connect.NewError(connect.CodeUnavailable, err)
	}
	var res result
	if err := json.Unmarshal(raw, &res); err != nil {
		return result{}, connect.NewError(connect.CodeInternal, fmt.Errorf("the relay proxy answered %d: %w", status, err))
	}
	if status != http.StatusOK {
		code := connect.CodeInternal
		if status == http.StatusNotFound {
			code = connect.CodeNotFound
		}
		return res, connect.NewError(code, fmt.Errorf("%s: %s", res.ErrorCode, res.Details))
	}
	return res, nil
}

func (b *bridge) post(ctx context.Context, path string, evalCtx map[string]any) ([]byte, int, error) {
	body, err := json.Marshal(map[string]any{"context": evalCtx})
	if err != nil {
		return nil, 0, err
	}
	req, err := http.NewRequestWithContext(
		ctx, http.MethodPost, b.relayURL+"/ofrep/v1/evaluate/flags"+path, bytes.NewReader(body))
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := b.client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	return raw, resp.StatusCode, err
}

// ofrepEvaluate forwards an OFREP call to the relay proxy after it set the targeting key.
func (b *bridge) ofrepEvaluate(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Context map[string]any `json:"context"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, `{"errorCode":"PARSE_ERROR"}`, http.StatusBadRequest)
		return
	}
	var answer any
	var err error
	if flagKey := r.PathValue("key"); flagKey != "" {
		answer, err = b.evaluate(r.Context(), r.Header, flagKey, body.Context)
	} else {
		var flags []result
		flags, err = b.evaluateAll(r.Context(), r.Header, body.Context)
		answer = map[string]any{"flags": flags}
	}
	w.Header().Set("Content-Type", "application/json")
	switch connect.CodeOf(err) {
	case connect.CodeNotFound:
		w.WriteHeader(http.StatusNotFound)
	case connect.CodeUnknown: // also the code of a nil error
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
		}
	default:
		w.WriteHeader(http.StatusInternalServerError)
	}
	_ = json.NewEncoder(w).Encode(answer)
}

// watchChanges polls the hashes of the flags and tells the open event streams which flags changed.
func (b *bridge) watchChanges(ctx context.Context, every time.Duration) {
	var last map[string]uint32
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		if current, err := b.flagHashes(ctx); err == nil {
			if last != nil {
				if changed := diff(last, current); len(changed) > 0 {
					slog.Info("flags changed", "flags", changed)
					b.broadcast(changed)
				}
			}
			last = current
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (b *bridge) flagHashes(ctx context.Context) (map[string]uint32, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, b.relayURL+"/v1/flag/change", http.NoBody)
	if err != nil {
		return nil, err
	}
	resp, err := b.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, errors.New(resp.Status)
	}
	var body struct {
		Flags map[string]uint32 `json:"flags"`
	}
	err = json.NewDecoder(resp.Body).Decode(&body)
	return body.Flags, err
}

func diff(before, after map[string]uint32) []string {
	var changed []string
	for key, hash := range after {
		if old, ok := before[key]; !ok || old != hash {
			changed = append(changed, key)
		}
	}
	for key := range before {
		if _, ok := after[key]; !ok {
			changed = append(changed, key)
		}
	}
	return changed
}

func (b *bridge) broadcast(changed []string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for listener := range b.listeners {
		select {
		case listener <- changed:
		default: // the client does not read its stream
		}
	}
}

// stream sends the events of flagd (provider_ready, configuration_change, keep_alive) until the client leaves.
func (b *bridge) stream(ctx context.Context, send func(event string, data map[string]any) error) error {
	changes := make(chan []string, 16)
	b.mu.Lock()
	b.listeners[changes] = struct{}{}
	b.mu.Unlock()
	defer func() {
		b.mu.Lock()
		delete(b.listeners, changes)
		b.mu.Unlock()
	}()
	if err := send("provider_ready", nil); err != nil {
		return err
	}
	keepAlive := time.NewTicker(20 * time.Second)
	defer keepAlive.Stop()
	for {
		var err error
		select {
		case <-ctx.Done():
			return nil
		case <-keepAlive.C:
			err = send("keep_alive", nil)
		case changed := <-changes:
			flags := make(map[string]any, len(changed))
			for _, key := range changed {
				flags[key] = map[string]any{"type": "write", "source": "relay", "flagKey": key}
			}
			err = send("configuration_change", map[string]any{"flags": flags})
		}
		if err != nil {
			return err
		}
	}
}

func (b *bridge) count(flagKey, source, variant string, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.stats[flagKey]
	if s == nil {
		s = &flagStats{KeySources: map[string]int{}, Variants: map[string]int{}}
		b.stats[flagKey] = s
	}
	s.Evaluations++
	s.KeySources[source]++
	if err != nil {
		s.Errors++
	}
	if variant != "" {
		s.Variants[variant]++
	}
}

func (b *bridge) serveStats(w http.ResponseWriter, _ *http.Request) {
	b.mu.Lock()
	raw, err := json.MarshalIndent(b.stats, "", "  ")
	b.mu.Unlock()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(append(raw, '\n'))
}

func withKey(evalCtx map[string]any, key string) map[string]any {
	out := make(map[string]any, len(evalCtx)+1)
	maps.Copy(out, evalCtx)
	out["targetingKey"] = key
	return out
}

func errorType(res result) string {
	if res.ErrorCode == "" {
		return "general"
	}
	return strings.ToLower(res.ErrorCode)
}
