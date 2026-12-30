package unleash

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Masterminds/semver/v3"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors"
)

const (
	// maxContext bounds a context sent by a browser, maxUsage what an SDK sends about its usage.
	maxContext = 1 << 20
	maxUsage   = 10 << 20

	jsonType        = "application/json"
	eventConnected  = "unleash-connected"
	eventUpdated    = "unleash-updated"
	headerForwarded = "X-Forwarded-For"
)

type api struct {
	envs  vendors.Environments
	usage *usage
}

// Routes implements vendors.Vendor. The SDKs are configured with a URL that ends with /api; the same paths without it
// work too. /proxy is the path of the former Unleash Proxy.
func (v Vendor) Routes(mux *http.ServeMux, envs vendors.Environments) {
	a := &api{envs: envs, usage: newUsage(v.FlushInterval)}
	for _, base := range []string{apiSuffix, ""} {
		mux.HandleFunc("GET "+base+"/client/features", a.server(a.features))
		mux.HandleFunc("GET "+base+"/client/features/{name}", a.server(a.feature))
		mux.HandleFunc("GET "+base+"/client/delta", a.server(a.delta))
		mux.HandleFunc("GET "+base+"/client/streaming", a.server(a.stream))
		mux.HandleFunc("POST "+base+"/client/register", a.server(a.register))
		mux.HandleFunc("POST "+base+"/client/metrics", a.server(a.metrics))
		mux.HandleFunc("POST "+base+"/client/metrics/bulk", a.server(a.bulkMetrics))
		for _, front := range []string{base + "/frontend", base + "/proxy"} {
			mux.HandleFunc("OPTIONS "+front, preflight)
			mux.HandleFunc("OPTIONS "+front+"/", preflight)
			mux.HandleFunc("GET "+front, a.browser(a.evaluateQuery))
			mux.HandleFunc("POST "+front, a.browser(a.evaluateBody))
			mux.HandleFunc("POST "+front+"/client/metrics", a.browser(a.browserMetrics))
			mux.HandleFunc("POST "+front+"/client/register", a.browser(browserRegister))
		}
	}
}

type handler func(w http.ResponseWriter, r *http.Request, env vendors.Served)

// server protects a route that needs a server token.
func (a *api) server(h handler) http.HandlerFunc {
	return a.authorize(vendors.ServerKey, vendors.ClientKey, h)
}

// browser protects a route that needs a frontend token, and opens it to web pages of any origin.
func (a *api) browser(h handler) http.HandlerFunc {
	protected := a.authorize(vendors.ClientKey, vendors.ServerKey, h)
	return func(w http.ResponseWriter, r *http.Request) {
		allowBrowsers(w.Header())
		protected(w, r)
	}
}

func (a *api) authorize(kind, wrong vendors.KeyKind, h handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		token := r.Header.Get("Authorization")
		if len(token) > 7 && strings.EqualFold(token[:7], "Bearer ") {
			token = token[7:]
		}
		if env := a.envs.Find(VendorName, kind, token); env != nil {
			h(w, r, env)
			return
		}
		if a.envs.Find(VendorName, wrong, token) != nil {
			writeError(w, http.StatusForbidden, "invalid token: expected a different token type for this endpoint")
			return
		}
		writeError(w, http.StatusUnauthorized, "This endpoint requires an API token. "+
			"Please add an authorization header to your request with a valid token")
	}
}

func allowBrowsers(h http.Header) {
	h.Set("Access-Control-Allow-Origin", "*")
	h.Set("Access-Control-Expose-Headers", "ETag")
	h.Add("Vary", "Origin")
}

func preflight(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	allowBrowsers(h)
	h.Set("Access-Control-Allow-Methods", "GET, HEAD, POST, OPTIONS")
	if asked := r.Header.Get("Access-Control-Request-Headers"); asked != "" {
		// The name of the header with the token can be changed in the SDK, and applications add their own.
		h.Set("Access-Control-Allow-Headers", asked)
		h.Add("Vary", "Access-Control-Request-Headers")
	}
	h.Set("Access-Control-Max-Age", "86400")
	w.WriteHeader(http.StatusNoContent)
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", jsonType)
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, code int, message string) {
	writeJSON(w, code, map[string]string{"name": http.StatusText(code), "message": message})
}

// current answers 503 while nothing was loaded: the SDKs then keep their own backup, and try again.
func current(w http.ResponseWriter, env vendors.Served) *vendors.Snapshot {
	s := env.Current()
	if s == nil {
		writeError(w, http.StatusServiceUnavailable, "the flags are not loaded yet")
	}
	return s
}

// writeCached answers 304 when the client already has the data.
func writeCached(w http.ResponseWriter, r *http.Request, etag string, data []byte) {
	h := w.Header()
	h.Set("ETag", etag)
	h.Set("Cache-Control", "no-cache")
	for tag := range strings.SplitSeq(r.Header.Get("If-None-Match"), ",") {
		// A proxy that compresses the answers makes the tag weak.
		if strings.TrimPrefix(strings.TrimSpace(tag), "W/") == strings.TrimPrefix(etag, "W/") {
			w.WriteHeader(http.StatusNotModified)
			return
		}
	}
	h.Set("Content-Type", jsonType)
	_, _ = w.Write(data) // #nosec G705 -- JSON, not HTML
}

func tagOf(data []byte) string {
	sum := sha256.Sum256(data)
	return `"` + hex.EncodeToString(sum[:16]) + `"`
}

// payload is a document rendered by Render, with the features left as they are.
type payload struct {
	Version  int               `json:"version"`
	Features []json.RawMessage `json:"features"`
	Query    json.RawMessage   `json:"query"`
	Segments []json.RawMessage `json:"segments,omitempty"`
}

func (a *api) features(w http.ResponseWriter, r *http.Request, env vendors.Served) {
	s := current(w, env)
	if s == nil {
		return
	}
	q := r.URL.Query()
	projects, prefix := slices.Clone(q["project"]), q.Get("namePrefix")
	slices.Sort(projects)
	inline := !knowsSegments(r.Header.Get(headerClientSpec))
	if len(projects) == 0 && prefix == "" && !inline {
		writeCached(w, r, s.ETag, s.Payload)
		return
	}
	key := "features " + strconv.FormatBool(inline) + url.Values{"p": projects, "n": {prefix}}.Encode()
	data := s.Cached(key, func() []byte { return selectFeatures(s.Payload, projects, prefix, inline) })
	if data == nil {
		writeError(w, http.StatusInternalServerError, "the flags cannot be written for this SDK")
		return
	}
	writeCached(w, r, tagOf(data), data)
}

// knowsSegments tells if the SDK can read the segments from their own list, which appeared in version 4.2 of the
// client specification. The others need them inside each flag.
func knowsSegments(spec string) bool {
	v, err := semver.StrictNewVersion(spec)
	return err == nil && (v.Major() > 4 || v.Major() == 4 && v.Minor() >= 2)
}

// selectFeatures returns nil on error, which cannot happen on a document that we rendered.
func selectFeatures(raw []byte, projects []string, prefix string, inline bool) []byte {
	var doc payload
	if json.Unmarshal(raw, &doc) != nil {
		return nil
	}
	segments := map[int][]json.RawMessage{}
	if inline {
		for _, s := range doc.Segments {
			var seg struct {
				ID          int               `json:"id"`
				Constraints []json.RawMessage `json:"constraints"`
			}
			if json.Unmarshal(s, &seg) != nil {
				return nil
			}
			segments[seg.ID] = seg.Constraints
		}
		doc.Segments = nil
		doc.Query = bytes.Replace(doc.Query,
			[]byte(`"inlineSegmentConstraints":false`), []byte(`"inlineSegmentConstraints":true`), 1)
	}
	kept := make([]json.RawMessage, 0, len(doc.Features))
	for _, f := range doc.Features {
		var id struct {
			Name    string `json:"name"`
			Project string `json:"project"`
		}
		if json.Unmarshal(f, &id) != nil {
			return nil
		}
		if id.Project == "" {
			id.Project = "default"
		}
		if !strings.HasPrefix(id.Name, prefix) || len(projects) > 0 && !slices.Contains(projects, id.Project) {
			continue
		}
		if inline {
			if f = inlineSegments(f, segments); f == nil {
				return nil
			}
		}
		kept = append(kept, f)
	}
	doc.Features = kept
	data, err := json.Marshal(doc)
	if err != nil {
		return nil
	}
	return data
}

func inlineSegments(feature json.RawMessage, segments map[int][]json.RawMessage) json.RawMessage {
	// A list without any value never matches: this is what an unknown segment does.
	never := marshal(renderedConstraint{ContextName: fieldUserID, Operator: opIn, Values: []string{}})
	var f, s map[string]json.RawMessage
	var strategies []json.RawMessage
	if json.Unmarshal(feature, &f) != nil || json.Unmarshal(f["strategies"], &strategies) != nil {
		return nil
	}
	for i, raw := range strategies {
		s = nil
		if json.Unmarshal(raw, &s) != nil {
			return nil
		}
		var ids []int
		if s["segments"] == nil || json.Unmarshal(s["segments"], &ids) != nil || len(ids) == 0 {
			continue
		}
		var all []json.RawMessage
		if s["constraints"] != nil && json.Unmarshal(s["constraints"], &all) != nil {
			return nil
		}
		for _, id := range ids {
			constraints, known := segments[id]
			if !known {
				constraints = []json.RawMessage{never}
			}
			all = append(all, constraints...)
		}
		delete(s, "segments")
		s["constraints"] = marshal(all)
		strategies[i] = marshal(s)
	}
	f["strategies"] = marshal(strategies)
	return marshal(f)
}

// marshal is used on values that were decoded from JSON.
func marshal(v any) json.RawMessage {
	data, _ := json.Marshal(v)
	return data
}

func (a *api) feature(w http.ResponseWriter, r *http.Request, env vendors.Served) {
	s := current(w, env)
	if s == nil {
		return
	}
	data := selectFeatures(s.Payload, nil, r.PathValue("name"), !knowsSegments(r.Header.Get(headerClientSpec)))
	var doc payload
	_ = json.Unmarshal(data, &doc)
	for _, f := range doc.Features {
		var id struct {
			Name string `json:"name"`
		}
		if json.Unmarshal(f, &id) == nil && id.Name == r.PathValue("name") {
			writeCached(w, r, tagOf(f), f)
			return
		}
	}
	writeError(w, http.StatusNotFound, "Could not find feature flag "+r.PathValue("name"))
}

// hydration is the event that replaces everything the SDK knows. We always send this one: an SDK that missed a change
// can then never drift from the flags of the service.
func hydration(s *vendors.Snapshot) []byte {
	return s.Cached("hydration", func() []byte {
		var doc payload
		if json.Unmarshal(s.Payload, &doc) != nil {
			return nil
		}
		if doc.Segments == nil {
			doc.Segments = []json.RawMessage{}
		}
		return marshal(map[string]any{"events": []any{map[string]any{
			// The SDKs read this number with 32 bits.
			"type": "hydration", "eventId": s.Revision / 1000, "features": doc.Features, "segments": doc.Segments,
		}}})
	})
}

func (a *api) delta(w http.ResponseWriter, r *http.Request, env vendors.Served) {
	if s := current(w, env); s != nil {
		writeCached(w, r, s.ETag, hydration(s))
	}
}

func (a *api) stream(w http.ResponseWriter, r *http.Request, env vendors.Served) {
	send := func(name string) func(*vendors.Snapshot) []byte {
		return func(s *vendors.Snapshot) []byte {
			data := hydration(s) // not inside Cached, which holds a lock
			return s.Cached(name, func() []byte { return vendors.Event(name, "", data) })
		}
	}
	vendors.Stream(w, r, env, send(eventConnected), send(eventUpdated))
}

// readBody has already answered when ok is false.
func readBody(w http.ResponseWriter, r *http.Request, limit int64) (body []byte, ok bool) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	if err == nil {
		return body, true
	}
	if _, tooLarge := errors.AsType[*http.MaxBytesError](err); tooLarge {
		writeError(w, http.StatusRequestEntityTooLarge, "the body is too large")
	} else {
		writeError(w, http.StatusBadRequest, "the body cannot be read")
	}
	return nil, false
}

func (a *api) register(w http.ResponseWriter, r *http.Request, env vendors.Served) {
	body, ok := readBody(w, r, maxContext)
	if !ok {
		return
	}
	var app struct {
		AppName string `json:"appName"`
	}
	if json.Unmarshal(body, &app) != nil || app.AppName == "" {
		writeError(w, http.StatusBadRequest, "appName is required")
		return
	}
	env.Forward("/api/client/register", usageHeaders(r), body)
	w.WriteHeader(http.StatusAccepted)
}

func browserRegister(w http.ResponseWriter, r *http.Request, _ vendors.Served) {
	if _, ok := readBody(w, r, maxContext); ok {
		w.WriteHeader(http.StatusOK)
	}
}

// evaluateQuery reads the context the way browser SDKs send it by default: userId=1&properties[plan]=pro.
func (a *api) evaluateQuery(w http.ResponseWriter, r *http.Request, env vendors.Served) {
	top, props := map[string]any{}, map[string]any{}
	for k, values := range r.URL.Query() {
		value := strings.Join(values, ",")
		if inner, ok := strings.CutPrefix(k, "properties["); ok && strings.HasSuffix(inner, "]") {
			props[strings.TrimSuffix(inner, "]")] = value
			continue
		}
		top[k] = value
	}
	top["properties"] = props
	evaluate(w, r, env, top)
}

func (a *api) evaluateBody(w http.ResponseWriter, r *http.Request, env vendors.Served) {
	body, ok := readBody(w, r, maxContext)
	if !ok {
		return
	}
	var in struct {
		Context map[string]any `json:"context"`
	}
	if len(bytes.TrimSpace(body)) > 0 && json.Unmarshal(body, &in) != nil {
		writeError(w, http.StatusBadRequest, "the body must be an object, with the context in an object")
		return
	}
	evaluate(w, r, env, in.Context)
}

type evaluatedFlag struct {
	Name           string           `json:"name"`
	Enabled        bool             `json:"enabled"`
	Variant        evaluatedVariant `json:"variant"`
	ImpressionData bool             `json:"impressionData"`
}

// evaluatedVariant has the state of the flag twice, for the old and the new SDKs.
type evaluatedVariant struct {
	Name            string         `json:"name"`
	Enabled         bool           `json:"enabled"`
	Payload         *nativePayload `json:"payload,omitempty"`
	FeatureEnabled  bool           `json:"feature_enabled"`
	FeatureEnabled2 bool           `json:"featureEnabled"`
}

// evaluate answers with the flags that are on, like the frontend API of Unleash.
func evaluate(w http.ResponseWriter, r *http.Request, env vendors.Served, given map[string]any) {
	s := current(w, env)
	if s == nil {
		return
	}
	ctx := browserContext(given, r)
	names := s.Engine.File.Flags
	list := make([]evaluatedFlag, 0, len(names))
	for name, flag := range names {
		on, v := answerOf(s.Engine.Evaluate(name, ctx))
		if !on {
			continue
		}
		out := evaluatedFlag{Name: name, Enabled: true, Variant: evaluatedVariant{
			Name: variationDisabled, FeatureEnabled: true, FeatureEnabled2: true,
		}}
		if v != nil {
			out.Variant.Name, out.Variant.Payload, out.Variant.Enabled = v.Name, v.Payload, true
		}
		out.ImpressionData, _ = flag.Extra[extraImpression].(bool)
		list = append(list, out)
	}
	slices.SortFunc(list, func(a, b evaluatedFlag) int { return strings.Compare(a.Name, b.Name) })
	data := marshal(map[string]any{"toggles": list})
	writeCached(w, r, "W/"+tagOf(data), data)
}

// browserContext completes the context like the frontend API of Unleash does: properties win over unknown fields of
// the first level, the address is the one of the connection when it is not given, the time is always the one of the
// server, and a request without session gets a new random one. The browser SDK always sends one.
func browserContext(given map[string]any, r *http.Request) map[string]any {
	ctx := make(map[string]any, len(given)+1)
	for k, v := range given {
		if s, ok := text(v); ok {
			ctx[k] = s
		}
	}
	if props, ok := given["properties"].(map[string]any); ok {
		for k, v := range props {
			s, ok := text(v)
			if _, exists := ctx[k]; !ok || exists && slices.Contains(standardFields, k) {
				continue
			}
			ctx[k] = s
		}
	}
	delete(ctx, fieldCurrentTime)
	if ctx[fieldSessionID] == nil {
		ctx[fieldSessionID] = strconv.Itoa(rand.IntN(1e9)) // #nosec G404 -- not a secret
	}
	if ctx[fieldRemoteAddress] == nil {
		ctx[fieldRemoteAddress] = clientAddress(r)
	}
	return ctx
}

// clientAddress trusts the proxies in front of the service, as Unleash does ("trust proxy" of Express): it is the first
// address that they give, exactly as written. The Unleash server does not convert ::ffff:10.0.0.1 to 10.0.0.1, so the
// range 10.0.0.0/8 does not match it. A browser can give any address in its context anyway: it is not a protection.
//
// Without a proxy, Go gives 10.0.0.1 for an IPv4 connection. So does the Unleash server when it listens on IPv4 only;
// Node.js gives ::ffff:10.0.0.1 when the server listens on IPv6 too.
func clientAddress(r *http.Request) string {
	first, _, _ := strings.Cut(r.Header.Get(headerForwarded), ",")
	if first = strings.TrimSpace(first); first != "" {
		return first
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	if ip := net.ParseIP(host); ip != nil {
		return ip.String()
	}
	return host
}

func (a *api) metrics(w http.ResponseWriter, r *http.Request, env vendors.Served) {
	body, ok := readBody(w, r, maxUsage)
	if !ok {
		return
	}
	m, err := parseMetrics(body)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if len(m.ImpactMetrics) > 0 {
		// They have no place in the grouped format.
		env.Forward("/api/client/metrics", usageHeaders(r), body)
	} else {
		a.usage.add(env, m, time.Now())
	}
	w.WriteHeader(http.StatusAccepted)
}

func (a *api) browserMetrics(w http.ResponseWriter, r *http.Request, env vendors.Served) {
	body, ok := readBody(w, r, maxContext)
	if !ok {
		return
	}
	m, err := parseMetrics(body)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	a.usage.add(env, m, time.Now())
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, "OK")
}

// bulkMetrics receives usage already grouped by another proxy.
func (a *api) bulkMetrics(w http.ResponseWriter, r *http.Request, env vendors.Served) {
	body, ok := readBody(w, r, maxUsage)
	if !ok {
		return
	}
	var bulk map[string]json.RawMessage
	if json.Unmarshal(body, &bulk) != nil || bulk["metrics"] == nil && bulk["applications"] == nil {
		writeError(w, http.StatusBadRequest, "applications or metrics are required")
		return
	}
	env.Forward(pathBulk, usageHeaders(r), body)
	w.WriteHeader(http.StatusAccepted)
}
