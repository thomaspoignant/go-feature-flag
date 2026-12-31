package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/baggage"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

type generator struct {
	baseURL string
	think   time.Duration
	client  *http.Client
	tracer  trace.Tracer
	stats   *stats

	mu   sync.Mutex
	cfg  config
	busy []bool
}

// products and pictures of the catalogue of the demo (src/postgresql/init.sql), and the categories of its ads.
var (
	products = []struct{ id, picture string }{
		{"OLJCESPC7Z", "NationalParkFoundationExplorascope.jpg"},
		{"66VCHSJNUP", "StarsenseExplorer.jpg"},
		{"1YMWWN1N4O", "EclipsmartTravelRefractorTelescope.jpg"},
		{"L9ECAV7KIM", "LensCleaningKit.jpg"},
		{"2ZYFJ3GM2N", "RoofBinoculars.jpg"},
		{"0PUK6V6EV0", "SolarSystemColorImager.jpg"},
		{"LS4PSXUNUM", "RedFlashlight.jpg"},
		{"9SIQT8TOJO", "OpticalTubeAssembly.jpg"},
		{"6E92ZMYYFZ", "SolarFilter.jpg"},
		{"HQTGWGPNH4", "TheCometBook.jpg"},
	}
	categories = []string{"binoculars", "telescopes", "accessories", "assembly", "travel", "books"}
	countries  = []struct{ country, state, city, zip, currency string }{
		{"United States", "CA", "Mountain View", "94043", "USD"},
		{"United States", "WA", "Redmond", "98052", "USD"},
		{"United States", "NY", "New York", "10001", "USD"},
		{"France", "IDF", "Paris", "75002", "EUR"},
		{"Canada", "ON", "Ottawa", "K1A 0B1", "CAD"},
	}
)

// visitor is one user during one journey. Everything but the session comes from the number of the user, so the same
// person comes back in the next journey, and also in the next run.
type visitor struct {
	id, session string
	number      int
}

func newVisitor(number int) visitor {
	return visitor{id: stableUUID(fmt.Sprintf("user-%d", number)), session: stableUUID(strconv.FormatUint(rand.Uint64(), 36)), number: number}
}

func stableUUID(seed string) string {
	h := sha256.Sum256([]byte(seed))
	h[6], h[8] = h[6]&0x0f|0x40, h[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", h[0:4], h[4:6], h[6:8], h[8:10], h[10:16])
}

// call is one request of the browser.
type call struct {
	name, method, path string
	query              url.Values
	body               any
	header             http.Header
	attributes         []attribute.KeyValue
}

// journey is what a visitor does: look at the home page and some products, fill the cart, and often pay.
func (g *generator) journey(ctx context.Context, v visitor) {
	place := countries[v.number%len(countries)]
	currency := url.Values{"currencyCode": {place.currency}}

	imageDelay, imageVariant := g.imageFlag(ctx, v)
	g.do(ctx, v, call{name: "home", method: http.MethodGet, path: "/"})
	g.do(ctx, v, call{name: "products", method: http.MethodGet, path: "/api/products", query: currency})
	added := false
	for range 1 + rand.IntN(3) {
		product := products[rand.IntN(len(products))]
		if !g.pause(ctx) {
			return
		}
		g.do(ctx, v, call{name: "product", method: http.MethodGet, path: "/api/products/" + product.id, query: currency})
		image := call{name: "image", method: http.MethodGet, path: "/images/products/" + product.picture}
		if imageVariant != "" {
			// The browser evaluates imageSlowLoad and asks Envoy for the delay (src/frontend/components/ProductCard).
			image.header = http.Header{"X-Envoy-Fault-Delay-Request": {strconv.Itoa(imageDelay)}}
			image.attributes = evaluationEvent("imageSlowLoad", imageVariant, v.id)
		}
		g.do(ctx, v, image)
		g.do(ctx, v, call{
			name: "ads", method: http.MethodGet, path: "/api/data",
			query: url.Values{"contextKeys": {categories[rand.IntN(len(categories))]}},
		})
		g.do(ctx, v, call{
			name: "recommendations", method: http.MethodGet, path: "/api/recommendations",
			query: url.Values{"productIds": {product.id}, "sessionId": {v.id}, "currencyCode": {place.currency}},
		})
		if rand.Float64() < 0.8 {
			if g.do(ctx, v, call{
				name: "add to cart", method: http.MethodPost, path: "/api/cart", query: currency,
				body: map[string]any{
					"userId": v.id, "item": map[string]any{"productId": product.id, "quantity": 1 + rand.IntN(3)},
				},
			}) {
				added = true
			}
		}
	}
	if !added || !g.pause(ctx) {
		return
	}
	g.do(ctx, v, call{
		name: "cart", method: http.MethodGet, path: "/api/cart",
		query: url.Values{"sessionId": {v.id}, "currencyCode": {place.currency}},
	})
	if rand.Float64() < 0.05 {
		g.do(ctx, v, call{name: "empty cart", method: http.MethodDelete, path: "/api/cart", body: map[string]any{"userId": v.id}})
		return
	}
	if rand.Float64() >= g.config().Checkout || !g.pause(ctx) {
		return
	}
	paid := g.do(ctx, v, call{
		name: "checkout", method: http.MethodPost, path: "/api/checkout", query: currency,
		body: map[string]any{
			"userId": v.id, "userCurrency": place.currency, "email": fmt.Sprintf("user-%d@example.com", v.number),
			"address": map[string]any{
				"streetAddress": "1 Example Street", "city": place.city, "state": place.state,
				"zipCode": place.zip, "country": place.country,
			},
			"creditCard": map[string]any{
				"creditCardNumber": "4432-8015-6152-0454", "creditCardCvv": 672,
				"creditCardExpirationYear": 2039, "creditCardExpirationMonth": 1,
			},
		},
	})
	if ctx.Err() == nil {
		g.stats.checkout(v.id, paid)
	}
}

// imageFlag asks for the flags like the web SDK of the browser does. The variant is empty when the flag is not there.
func (g *generator) imageFlag(ctx context.Context, v visitor) (delayMs int, variant string) {
	raw, _ := json.Marshal(map[string]any{"context": map[string]any{"targetingKey": v.id, "userId": v.id}})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		g.baseURL+"/flagservice/flagd.evaluation.v1.Service/ResolveAll", bytes.NewReader(raw))
	if err != nil {
		return 0, ""
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Connect-Protocol-Version", "1")
	resp, err := g.client.Do(req)
	if err != nil {
		return 0, ""
	}
	defer func() { _ = resp.Body.Close() }()
	var body struct {
		Flags map[string]struct {
			Variant     string  `json:"variant"`
			DoubleValue float64 `json:"doubleValue"`
		} `json:"flags"`
	}
	if json.NewDecoder(resp.Body).Decode(&body) != nil {
		return 0, ""
	}
	f := body.Flags["imageSlowLoad"]
	return int(f.DoubleValue), f.Variant
}

func evaluationEvent(key, variant, user string) []attribute.KeyValue {
	return []attribute.KeyValue{
		attribute.String("feature_flag.key", key),
		attribute.String("feature_flag.provider.name", "GO Feature Flag"),
		attribute.String("feature_flag.context.id", user),
		attribute.String("feature_flag.result.variant", variant),
	}
}

// do sends one request in its own trace, as the instrumentation of the browser does, and tells if it worked.
func (g *generator) do(ctx context.Context, v visitor, c call) bool {
	spanCtx, span := g.tracer.Start(ctx, c.method+" "+c.path, trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(
			attribute.String("enduser.id", v.id), attribute.String("session.id", v.session),
			attribute.String("http.request.method", c.method), attribute.String("url.path", c.path)))
	defer span.End()
	if len(c.attributes) > 0 {
		span.AddEvent("feature_flag.evaluation", trace.WithAttributes(c.attributes...))
	}

	var body io.Reader
	if c.body != nil {
		raw, _ := json.Marshal(c.body)
		body = bytes.NewReader(raw)
	}
	target := g.baseURL + c.path
	if len(c.query) > 0 {
		target += "?" + c.query.Encode()
	}
	req, err := http.NewRequestWithContext(spanCtx, c.method, target, body)
	if err != nil {
		return false
	}
	if c.header != nil {
		req.Header = c.header.Clone()
	}
	req.Header.Set("Content-Type", "application/json")
	user, _ := baggage.NewMember("enduser.id", v.id)
	session, _ := baggage.NewMember("session.id", v.session)
	bag, _ := baggage.New(user, session)
	propagation.NewCompositeTextMapPropagator(propagation.TraceContext{}, propagation.Baggage{}).
		Inject(baggage.ContextWithBaggage(spanCtx, bag), propagation.HeaderCarrier(req.Header))

	start := time.Now()
	status := 0
	resp, err := g.client.Do(req)
	if err == nil {
		status = resp.StatusCode
		_, err = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}
	if ctx.Err() != nil {
		return false // the program stops
	}
	ok := err == nil && status < http.StatusBadRequest
	g.stats.record(c.name, status, ok, time.Since(start))
	span.SetAttributes(attribute.Int("http.response.status_code", status))
	if !ok {
		span.SetStatus(codes.Error, http.StatusText(status))
	}
	return ok
}

// pause waits like a person between two steps. It is false when the program stops.
func (g *generator) pause(ctx context.Context) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(time.Duration(rand.Float64() * 2 * float64(g.think))):
		return true
	}
}
