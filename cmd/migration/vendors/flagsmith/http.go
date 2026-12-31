package flagsmith

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors"
)

// maxBody bounds the size of what an SDK sends.
const maxBody = 10 << 20

const prefix = "/api/v1/"

// notice is sent with the answers, because this service does not remember the traits of the users like Flagsmith does.
const (
	noticeHeader = "X-Migration-Notice"
	notice       = "traits are not stored: send with each request every trait used by a segment"
)

// Routes implements vendors.Vendor. Every path works with and without the slash at the end.
func (Vendor) Routes(mux *http.ServeMux, envs vendors.Environments) {
	route := func(method, path string, server bool, h func(*request)) {
		handler := func(w http.ResponseWriter, r *http.Request) {
			key := r.Header.Get(keyHeader)
			q := &request{w: w, r: r}
			if q.env = envs.Find(Name, vendors.ServerKey, key); q.env == nil {
				q.client = true
				if !server {
					q.env = envs.Find(Name, vendors.ClientKey, key)
				}
			}
			q.serve(h)
		}
		mux.HandleFunc(method+" "+prefix+path, handler)
		mux.HandleFunc(method+" "+prefix+path+"/{$}", handler)
	}
	route(http.MethodGet, "environment-document", true, document)
	route(http.MethodGet, "flags", false, environmentFlags)
	route(http.MethodGet, "identities", false, identityFlags)
	route(http.MethodPost, "identities", false, identityFlags)
	route(http.MethodPost, "traits", false, ignoredTraits)
	route(http.MethodPut, "traits/bulk", false, ignoredTraits)
	route(http.MethodPost, "bulk-identities", false, ignoredTraits)
	route(http.MethodPost, "analytics/flags", false, analytics)

	//nolint:goconst // the paths of the API, listed as they are above
	for _, path := range []string{"flags", "identities", "traits", "traits/bulk", "bulk-identities", "analytics/flags"} {
		mux.HandleFunc("OPTIONS "+prefix+path, preflight)
		mux.HandleFunc("OPTIONS "+prefix+path+"/{$}", preflight)
	}
	// SDKs open this stream without a header: the key in the path is the client-side key of the environment.
	mux.HandleFunc("GET /sse/environments/{key}/stream", func(w http.ResponseWriter, r *http.Request) {
		allowBrowsers(w)
		env := envs.Find(Name, vendors.ClientKey, r.PathValue("key"))
		if env == nil {
			http.Error(w, "unknown environment key", http.StatusUnauthorized)
			return
		}
		updated := func(s *vendors.Snapshot) []byte {
			at := strconv.FormatFloat(float64(s.Revision)/1000, 'f', 3, 64)
			return vendors.Event("environment_updated", "", []byte(`{"updated_at": `+at+`}`))
		}
		vendors.Stream(w, r, env, updated, updated)
	})
}

// allowBrowsers lets web pages of any origin read the answers: the client-side keys are public, and no cookie is used.
func allowBrowsers(w http.ResponseWriter) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Expose-Headers", noticeHeader)
}

func preflight(w http.ResponseWriter, r *http.Request) {
	allowBrowsers(w)
	h := w.Header()
	h.Set("Access-Control-Allow-Methods", "GET, POST, PUT, OPTIONS")
	h.Set("Access-Control-Allow-Headers", "Content-Type, "+keyHeader)
	if asked := r.Header.Get("Access-Control-Request-Headers"); asked != "" {
		h.Set("Access-Control-Allow-Headers", asked)
		h.Set("Vary", "Access-Control-Request-Headers")
	}
	h.Set("Access-Control-Max-Age", "86400")
	w.WriteHeader(http.StatusNoContent)
}

type request struct {
	w      http.ResponseWriter
	r      *http.Request
	env    vendors.Served
	snap   *vendors.Snapshot
	client bool
}

func (q *request) serve(h func(*request)) {
	allowBrowsers(q.w)
	if q.env == nil {
		q.fail(http.StatusUnauthorized, "Invalid or missing Environment Key")
		return
	}
	if q.snap = q.env.Current(); q.snap == nil {
		q.fail(http.StatusServiceUnavailable, "flags are not loaded yet")
		return
	}
	h(q)
}

func (q *request) fail(status int, detail string) {
	q.json(status, map[string]string{"detail": detail})
}

func (q *request) json(status int, v any) {
	q.w.Header().Set("Content-Type", "application/json")
	q.w.WriteHeader(status)
	_ = json.NewEncoder(q.w).Encode(v)
}

func (q *request) body() ([]byte, bool) {
	data, err := io.ReadAll(http.MaxBytesReader(q.w, q.r.Body, maxBody))
	if err == nil {
		return data, true
	}
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		q.fail(http.StatusRequestEntityTooLarge, "the request is too large")
	} else {
		q.fail(http.StatusBadRequest, "the request cannot be read")
	}
	return nil, false
}

func document(q *request) {
	h := q.w.Header()
	h.Set("ETag", q.snap.ETag)
	h.Set("Content-Type", "application/json")
	if q.r.Header.Get("If-None-Match") == q.snap.ETag {
		q.w.WriteHeader(http.StatusNotModified)
		return
	}
	_, _ = q.w.Write(q.snap.Payload)
}

type sentFeature struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
	Type string `json:"type"`
}

type sentFlag struct {
	Feature sentFeature `json:"feature"`
	Enabled bool        `json:"enabled"`
	Value   nativeValue `json:"feature_state_value"`
	Reason  string      `json:"reason,omitempty"`
	Variant *string     `json:"variant"`
	// Metadata is only sent for the flags of an experiment.
	Metadata map[string]any `json:"metadata,omitempty"`
}

// flags evaluates every flag the key gives access to.
func (q *request) flags(ctx map[string]any) ([]sentFlag, error) {
	file := q.snap.Engine.File
	prepared, err := dialect{}.Prepare(ctx)
	if err != nil {
		return nil, err
	}
	st := prepared.(*state) //nolint:forcetypeassert // set by Prepare
	ids, hide := featureIDs(file), flagged(file.Extra, extraHide)
	out := make([]sentFlag, 0, len(file.Flags))
	for _, name := range flagOrder(file) {
		def := file.Flags[name]
		if q.client && flagged(def.Extra, extraServerOnly) {
			continue
		}
		a := q.snap.Engine.Evaluate(name, ctx)
		if a.Error != "" {
			return nil, fmt.Errorf("flag %q: %s", name, a.Error)
		}
		v, ok := a.Value.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("flag %q: invalid variation %q", name, a.Variation)
		}
		enabled, _ := v[fieldEnabled].(bool)
		if hide && !enabled {
			continue
		}
		f := sentFlag{
			Feature: sentFeature{ID: ids[name], Name: name, Type: text(def.Extra, "type")}, Enabled: enabled, Value: valueOf(v),
		}
		var variant string
		if f.Reason, variant = st.describe(file, name, a); variant != "" {
			f.Variant = &variant
		}
		rule := def.DefaultRule
		if a.Rule >= 0 {
			rule = &def.Targeting[a.Rule]
		}
		if e, ok := rule.Extra[extraExperiment]; ok && st.hasIdentity {
			f.Metadata = map[string]any{extraExperiment: e}
		}
		out = append(out, f)
	}
	return out, nil
}

func environmentFlags(q *request) {
	flags, err := q.flags(map[string]any{})
	if err != nil {
		q.fail(http.StatusInternalServerError, err.Error())
		return
	}
	if name := q.r.URL.Query().Get("feature"); name != "" {
		i := slices.IndexFunc(flags, func(f sentFlag) bool { return f.Feature.Name == name })
		if i < 0 {
			q.fail(http.StatusNotFound, "Given feature not found")
			return
		}
		q.json(http.StatusOK, flags[i])
		return
	}
	q.json(http.StatusOK, flags)
}

type sentTrait struct {
	Key       string `json:"trait_key"`
	Value     any    `json:"trait_value"`
	Transient bool   `json:"transient,omitempty"`
}

func identityFlags(q *request) {
	var in struct {
		Identifier *string     `json:"identifier"`
		Traits     []sentTrait `json:"traits"`
	}
	if q.r.Method == http.MethodPost {
		data, ok := q.body()
		if !ok {
			return
		}
		dec := json.NewDecoder(strings.NewReader(string(data)))
		dec.UseNumber() // 5 and 5.0 are not the same for Flagsmith
		if err := dec.Decode(&in); err != nil {
			q.fail(http.StatusBadRequest, "invalid JSON")
			return
		}
		if len(in.Traits) > 0 && q.env.HasUpstream() {
			q.env.Forward(prefix+"identities/", q.r.Header, data)
		}
	} else if v := q.r.URL.Query(); v.Has(contextIdentifier) {
		id := v.Get(contextIdentifier)
		in.Identifier = &id
	}
	ctx := map[string]any{contextTraits: map[string]any{}}
	kept := make([]sentTrait, 0, len(in.Traits))
	traits := map[string]any{}
	for _, t := range in.Traits {
		if t.Value != nil { // null removes a trait
			traits[t.Key] = t.Value
			kept = append(kept, t)
		}
	}
	ctx[contextTraits] = traits
	switch {
	case in.Identifier != nil && *in.Identifier != "":
		ctx[contextIdentifier] = *in.Identifier
	case len(kept) > 0:
		ctx[contextIdentifier] = anonymous(kept)
	default:
		q.fail(http.StatusBadRequest, "identifier: this field is required")
		return
	}
	if composite, ok := q.snap.Engine.File.Extra[extraComposite].(bool); ok && !composite {
		ctx[contextKey] = ctx[contextIdentifier]
	}
	flags, err := q.flags(ctx)
	if err != nil {
		q.fail(http.StatusInternalServerError, err.Error())
		return
	}
	q.w.Header().Set(noticeHeader, notice)
	q.json(http.StatusOK, map[string]any{contextIdentifier: ctx[contextIdentifier], "flags": flags, contextTraits: kept})
}

// anonymous gives a stable identifier to a user known by its traits only.
func anonymous(traits []sentTrait) string {
	parts := make([]string, len(traits))
	for i, t := range traits {
		parts[i] = t.Key + serverValue(t.Value).String()
	}
	slices.Sort(parts)
	sum := sha256.Sum256([]byte(strings.Join(parts, "")))
	return hex.EncodeToString(sum[:])
}

// ignoredTraits accepts traits set without asking for flags. Nothing is stored here; with an upstream they are sent
// to it.
func ignoredTraits(q *request) {
	data, ok := q.body()
	if !ok {
		return
	}
	q.env.Forward(strings.TrimSuffix(q.r.URL.Path, "/")+"/", q.r.Header, data)
	q.w.Header().Set(noticeHeader, notice)
	if !json.Valid(data) {
		q.fail(http.StatusBadRequest, "invalid JSON")
		return
	}
	q.json(http.StatusOK, json.RawMessage(data))
}

func analytics(q *request) {
	data, ok := q.body()
	if !ok {
		return
	}
	q.env.Forward(prefix+"analytics/flags/", q.r.Header, data)
	q.w.WriteHeader(http.StatusOK)
}
