package flipt

import (
	"bytes"
	"cmp"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors"
)

// maxBody bounds the size of what an SDK sends.
const maxBody = 10 << 20

// noToken is what to write in a key for the SDKs of a Flipt server without authentication: <namespace>/no-token. The
// environment is then open to everybody, whatever the token. In clientKeys, only the evaluation API is.
const noToken = "no-token"

// clientPath starts the paths of Flipt 2 for the SDKs that evaluate locally.
const clientPath = "/client/v2/environments/{environment}/namespaces/{namespace}/"

// heartbeat keeps the streams open through proxies. An empty line is not a message.
const heartbeat = 25 * time.Second

// Codes of the errors.
const (
	codeInvalid     = 3
	codeNotFound    = 5
	codeForbidden   = 7
	codeUnavailable = 14
	codeUnknownUser = 16
)

const (
	reasonMatch    = "MATCH_EVALUATION_REASON"
	reasonDefault  = "DEFAULT_EVALUATION_REASON"
	reasonDisabled = "FLAG_DISABLED_EVALUATION_REASON"
	reasonUnknown  = "UNKNOWN_EVALUATION_REASON"

	reasonErrorNotFound = "NOT_FOUND_ERROR_EVALUATION_REASON"
)

type failure struct {
	status, code int
	message      string
}

func (f *failure) Error() string { return f.message }

func notFound(format string, args ...any) *failure {
	return &failure{http.StatusNotFound, codeNotFound, fmt.Sprintf(format, args...)}
}

func invalid(format string, args ...any) *failure {
	return &failure{http.StatusBadRequest, codeInvalid, fmt.Sprintf(format, args...)}
}

// Routes implements vendors.Vendor.
func (Vendor) Routes(mux *http.ServeMux, envs vendors.Environments) {
	route := func(pattern string, h func(*request) *failure) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			allowBrowsers(w)
			q := &request{w: w, r: r, envs: envs, start: time.Now()}
			if f := h(q); f != nil {
				q.json(f.status, map[string]any{"code": f.code, "message": f.message, "details": []any{}})
			}
		})
	}
	route("GET "+snapshotPath+"{namespace}", document)
	route("GET "+clientPath+"snapshot", document)
	route("GET "+clientPath+"stream", stream)
	route("POST /evaluate/v1/variant", evaluateVariant)
	route("POST /evaluate/v1/boolean", evaluateBoolean)
	route("POST /evaluate/v1/batch", evaluateBatch)
	route("GET /api/v1/namespaces/{namespace}/flags", listFlags)
	route("GET /api/v1/namespaces/{namespace}/flags/{flag}", getFlag)
	for _, path := range []string{
		snapshotPath + "{namespace}", clientPath + "snapshot", clientPath + "stream",
		"/evaluate/v1/variant", "/evaluate/v1/boolean", "/evaluate/v1/batch",
		"/api/v1/namespaces/{namespace}/flags", "/api/v1/namespaces/{namespace}/flags/{flag}",
	} {
		mux.HandleFunc("OPTIONS "+path, preflight)
	}
}

// allowBrowsers lets web pages of any origin read the answers: no cookie is used.
func allowBrowsers(w http.ResponseWriter) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Expose-Headers", "ETag")
}

func preflight(w http.ResponseWriter, r *http.Request) {
	allowBrowsers(w)
	h := w.Header()
	h.Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
	h.Set("Access-Control-Allow-Headers", "Authorization, Content-Type, If-None-Match, "+environmentHeader+", "+
		versionHeader)
	if asked := r.Header.Get("Access-Control-Request-Headers"); asked != "" {
		h.Set("Access-Control-Allow-Headers", asked)
		h.Set("Vary", "Access-Control-Request-Headers")
	}
	h.Set("Access-Control-Max-Age", "86400")
	w.WriteHeader(http.StatusNoContent)
}

type request struct {
	w     http.ResponseWriter
	r     *http.Request
	envs  vendors.Environments
	start time.Time
}

func (q *request) json(status int, v any) {
	q.w.Header().Set("Content-Type", "application/json")
	q.w.WriteHeader(status)
	_ = json.NewEncoder(q.w).Encode(v)
}

// find gives the environment of a namespace. A token of Flipt opens several namespaces, and an environment served here
// is only one: a key is a token, or <namespace>/<token>, or <environment>/<namespace>/<token> for the environments of
// Flipt v2 other than the default one.
func (q *request) find(environment, namespace string, kinds ...vendors.KeyKind) (*vendors.Snapshot, *failure) {
	served, f := q.served(environment, namespace, kinds...)
	if f != nil {
		return nil, f
	}
	snap := served.Current()
	if snap == nil {
		return nil, &failure{http.StatusServiceUnavailable, codeUnavailable, "flags are not loaded yet"}
	}
	if actual := snap.Engine.File; actual != nil && namespaceOf(actual) != namespace {
		return nil, notFound("namespace %q not found", namespace)
	}
	return snap, nil
}

func (q *request) served(environment, namespace string, kinds ...vendors.KeyKind) (vendors.Served, *failure) {
	token := q.token()
	lookup := func(key string, kinds []vendors.KeyKind) vendors.Served {
		for _, kind := range kinds {
			if env := q.envs.Find(Name, kind, key); env != nil {
				return env
			}
		}
		return nil
	}
	all := []vendors.KeyKind{vendors.ServerKey, vendors.ClientKey}
	var keys []string
	for _, t := range slices.Compact([]string{token, noToken}) { // without authentication, Flipt accepts any token
		keys = append(keys, environment+"/"+namespace+"/"+t)
		if environment == defaultNamespace {
			keys = append(keys, namespace+"/"+t, t)
		}
	}
	for _, key := range keys {
		if env := lookup(key, kinds); env != nil {
			return env, nil
		}
		if lookup(key, all) != nil {
			return nil, &failure{http.StatusForbidden, codeForbidden,
				"this token is declared as a client key, it does not give access to the definition of the flags"}
		}
	}
	if environment != defaultNamespace && (lookup(token, all) != nil || lookup(namespace+"/"+token, all) != nil) {
		return nil, notFound("environment %q not found: it needs a key written %s/%s/<token>", environment, environment,
			namespace)
	}
	return nil, &failure{http.StatusUnauthorized, codeUnknownUser, "request was not authenticated"}
}

func (q *request) token() string {
	scheme, token, _ := strings.Cut(q.r.Header.Get("Authorization"), " ")
	if token = strings.TrimSpace(token); token != "" && (strings.EqualFold(scheme, "Bearer") || scheme == "JWT") {
		return token
	}
	return noToken
}

func (q *request) environment() string {
	return cmp.Or(q.r.Header.Get(environmentHeader), defaultNamespace)
}

// checkReference refuses the flags of another branch or commit: only one version of the flags exists here.
func checkReference(reference string) *failure {
	if reference != "" {
		return invalid("reference %q: only the current flags are served, remove the reference", reference)
	}
	return nil
}

func document(q *request) *failure {
	if f := checkReference(q.r.URL.Query().Get("reference")); f != nil {
		return f
	}
	environment := cmp.Or(q.r.PathValue("environment"), q.environment())
	snap, f := q.find(environment, q.r.PathValue("namespace"), vendors.ServerKey)
	if f != nil {
		return f
	}
	h := q.w.Header()
	digest := digestOf(snap)
	h.Set("ETag", digest) // without quotes, like Flipt
	h.Set("Content-Type", "application/json")
	if strings.Trim(strings.TrimPrefix(q.r.Header.Get("If-None-Match"), "W/"), `"`) == digest {
		q.w.WriteHeader(http.StatusNotModified)
		return nil
	}
	_, _ = q.w.Write(snap.Payload)
	return nil
}

// stream tells when the flags change. The browsers get server-sent events asking them to download the snapshot again,
// the other SDKs get the snapshots themselves, one by line.
func stream(q *request) *failure {
	if f := checkReference(q.r.URL.Query().Get("reference")); f != nil {
		return f
	}
	environment, namespace := q.r.PathValue("environment"), q.r.PathValue("namespace")
	if _, f := q.find(environment, namespace, vendors.ServerKey); f != nil {
		return f
	}
	env, f := q.served(environment, namespace, vendors.ServerKey)
	if f != nil {
		return f
	}
	if strings.Contains(q.r.Header.Get("Accept"), "text/event-stream") {
		refetch := func(snap *vendors.Snapshot) []byte {
			digest := digestOf(snap)
			return vendors.Event("", digest[:min(9, len(digest))],
				[]byte(`{"etag":"`+digest+`","type":"refetchEvaluation"}`))
		}
		vendors.Stream(q.w, q.r, env, refetch, refetch)
		return nil
	}
	q.lines(env)
	return nil
}

func (q *request) lines(env vendors.Served) {
	rc := http.NewResponseController(q.w)
	h := q.w.Header()
	h.Set("Content-Type", "application/json")
	h.Set("Cache-Control", "no-cache")
	h.Set("X-Accel-Buffering", "no")
	ticker := time.NewTicker(heartbeat)
	defer ticker.Stop()
	var sent int64
	for first := true; ; first = false {
		changed := env.Changed()
		if snap := env.Current(); snap != nil && (first || snap.Revision != sent) {
			sent = snap.Revision
			line := snap.Cached("flipt-stream", func() []byte {
				return slices.Concat([]byte(`{"result":`), bytes.TrimSpace(snap.Payload), []byte("}\n"))
			})
			if _, err := q.w.Write(line); err != nil || rc.Flush() != nil {
				return
			}
		}
		select {
		case <-q.r.Context().Done():
			return
		case <-changed:
		case <-ticker.C:
			if _, err := io.WriteString(q.w, "\n"); err != nil || rc.Flush() != nil {
				return
			}
		}
	}
}

type evaluation struct {
	RequestID string            `json:"requestId"`
	Namespace string            `json:"namespaceKey"`
	Flag      string            `json:"flagKey"`
	Entity    string            `json:"entityId"`
	Context   map[string]string `json:"context"`
	Reference string            `json:"reference"`

	second bool // the answer is the one of Flipt 2
}

// UnmarshalJSON also accepts the names of the Protocol Buffers definition, like Flipt.
func (e *evaluation) UnmarshalJSON(data []byte) error {
	type plain evaluation
	var other struct {
		RequestID string `json:"request_id"`
		Namespace string `json:"namespace_key"`
		Flag      string `json:"flag_key"`
		Entity    string `json:"entity_id"`
	}
	if err := json.Unmarshal(data, (*plain)(e)); err != nil {
		return err
	}
	if err := json.Unmarshal(data, &other); err != nil {
		return err
	}
	e.RequestID, e.Namespace = cmp.Or(e.RequestID, other.RequestID), cmp.Or(e.Namespace, other.Namespace)
	e.Flag, e.Entity = cmp.Or(e.Flag, other.Flag), cmp.Or(e.Entity, other.Entity)
	return nil
}

func (q *request) read(v any) *failure {
	data, err := io.ReadAll(http.MaxBytesReader(q.w, q.r.Body, maxBody))
	var tooLarge *http.MaxBytesError
	switch {
	case errors.As(err, &tooLarge):
		return &failure{http.StatusRequestEntityTooLarge, codeInvalid, "the request is too large"}
	case err != nil:
		return invalid("the request cannot be read")
	case json.Unmarshal(data, v) != nil:
		return invalid("invalid values for key(s) in json body")
	}
	return nil
}

type booleanAnswer struct {
	Enabled   bool     `json:"enabled"`
	Segments  []string `json:"segmentKeys"`
	Reason    string   `json:"reason"`
	RequestID string   `json:"requestId"`
	Duration  float64  `json:"requestDurationMillis"`
	Timestamp string   `json:"timestamp"`
	Flag      string   `json:"flagKey"`
}

type variantAnswer struct {
	Match      bool     `json:"match"`
	Segments   []string `json:"segmentKeys"`
	Reason     string   `json:"reason"`
	Variant    string   `json:"variantKey"`
	Attachment string   `json:"variantAttachment"`
	RequestID  string   `json:"requestId"`
	Duration   float64  `json:"requestDurationMillis"`
	Timestamp  string   `json:"timestamp"`
	Flag       string   `json:"flagKey"`
}

// evaluate gives the answer to one question. asked is the expected type of flag, or empty for any.
func (q *request) evaluate(e *evaluation, asked string) (*booleanAnswer, *variantAnswer, *failure) {
	if f := checkReference(e.Reference); f != nil {
		return nil, nil, f
	}
	e.Namespace = cmp.Or(e.Namespace, defaultNamespace)
	snap, f := q.find(q.environment(), e.Namespace, vendors.ServerKey, vendors.ClientKey)
	if f != nil {
		return nil, nil, f
	}
	file := snap.Engine.File
	e.second = answersOf(file).second
	if e.Flag == "" { // a flag can have an empty key in a document, but no question can reach it
		return nil, nil, notFound("flag %q not found", e.Namespace)
	}
	def := file.Flags[e.Flag]
	if def == nil {
		return nil, nil, notFound("flag %q not found", e.Namespace+"/"+e.Flag)
	}
	kind := typeVariant
	if isBoolean(def) {
		kind = typeBoolean
	}
	if asked != "" && kind != asked {
		return nil, nil, invalid("flag type %s invalid", kind)
	}
	answer, tr := evaluate(snap.Engine, e.Flag, map[string]any{contextEntity: e.Entity, contextContext: e.Context})
	if answer.Reason == engine.ReasonError {
		return nil, nil, invalid("%s", answer.Error)
	}
	duration := float64(time.Since(q.start).Microseconds()) / 1000
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if kind == typeBoolean {
		out := toBoolean(def, answer, tr, answersOf(file))
		out.RequestID, out.Duration, out.Timestamp, out.Flag = e.RequestID, duration, now, e.Flag
		return out, nil, nil
	}
	out := toVariant(def, answer, tr, answersOf(file))
	out.RequestID, out.Duration, out.Timestamp, out.Flag = e.RequestID, duration, now, e.Flag
	return nil, out, nil
}

func evaluate(en *engine.Engine, flag string, ctx map[string]any) (engine.Answer, *trace) {
	tr := &trace{}
	ctx[contextTrace] = tr
	return en.Evaluate(flag, ctx), tr
}

func toBoolean(def *flagfile.Flag, a engine.Answer, tr *trace, b behaviour) *booleanAnswer {
	out := &booleanAnswer{Segments: []string{}, Reason: reasonDefault}
	out.Enabled, _ = a.Value.(bool)
	if b.second && !out.Enabled && len(def.Targeting) == 0 {
		out.Reason = reasonDisabled
	}
	if a.Reason == engine.ReasonRule {
		out.Reason = reasonMatch
		out.Segments = append(out.Segments, tr.segments...)
	}
	return out
}

func toVariant(def *flagfile.Flag, a engine.Answer, tr *trace, b behaviour) *variantAnswer {
	out := &variantAnswer{Segments: []string{}, Reason: reasonUnknown}
	switch {
	case a.Reason == engine.ReasonOff:
		out.Reason = reasonDisabled
	case a.Reason == engine.ReasonRule:
		out.Match, out.Reason = true, reasonMatch
		out.Segments = append(out.Segments, tr.segments...)
	case tr.missed: // a rule matched, but the user is in none of its shares
		out.Segments = append(out.Segments, tr.segments...)
	}
	if a.Variation != "" {
		if a.Reason == engine.ReasonDefault {
			out.Reason = reasonDefault
		}
		out.Variant, out.Attachment, _ = variantOf(def, a.Variation)
		if b.second {
			out.Attachment = plainJSON(out.Attachment)
		}
	}
	return out
}

func evaluateBoolean(q *request) *failure {
	var e evaluation
	if f := q.read(&e); f != nil {
		return f
	}
	e.RequestID = cmp.Or(e.RequestID, newID())
	out, _, f := q.evaluate(&e, typeBoolean)
	if f == nil {
		q.json(http.StatusOK, out)
	}
	return f
}

func evaluateVariant(q *request) *failure {
	var e evaluation
	if f := q.read(&e); f != nil {
		return f
	}
	e.RequestID = cmp.Or(e.RequestID, newID())
	_, out, f := q.evaluate(&e, typeVariant)
	if f == nil {
		q.json(http.StatusOK, out)
	}
	return f
}

type errorAnswer struct {
	Flag      string `json:"flagKey"`
	Namespace string `json:"namespaceKey"`
	Reason    string `json:"reason"`
}

type batchItem struct {
	Type    string         `json:"type"`
	Boolean *booleanAnswer `json:"booleanResponse,omitempty"`
	Variant *variantAnswer `json:"variantResponse,omitempty"`
	Error   *errorAnswer   `json:"errorResponse,omitempty"`
}

func evaluateBatch(q *request) *failure {
	var in struct {
		RequestID string       `json:"requestId"`
		Reference string       `json:"reference"`
		Requests  []evaluation `json:"requests"`
	}
	if f := q.read(&in); f != nil {
		return f
	}
	if f := checkReference(in.Reference); f != nil {
		return f
	}
	if len(in.Requests) == 0 { // the token is checked with each question
		if _, f := q.find(q.environment(), defaultNamespace, vendors.ServerKey, vendors.ClientKey); f != nil &&
			f.status == http.StatusUnauthorized {
			return f
		}
	}
	out := make([]batchItem, len(in.Requests))
	for i := range in.Requests {
		e := &in.Requests[i]
		namespace := e.Namespace
		b, v, f := q.evaluate(e, "")
		if e.second {
			namespace = e.Namespace
		}
		switch {
		case f != nil && f.status == http.StatusNotFound:
			out[i] = batchItem{Type: "ERROR_EVALUATION_RESPONSE_TYPE", Error: &errorAnswer{e.Flag, namespace,
				reasonErrorNotFound}}
		case f != nil:
			return f
		case b != nil:
			out[i] = batchItem{Type: "BOOLEAN_EVALUATION_RESPONSE_TYPE", Boolean: b}
		default:
			out[i] = batchItem{Type: "VARIANT_EVALUATION_RESPONSE_TYPE", Variant: v}
		}
	}
	q.json(http.StatusOK, map[string]any{
		"requestId": cmp.Or(in.RequestID, newID()), "responses": out,
		"requestDurationMillis": float64(time.Since(q.start).Microseconds()) / 1000,
	})
	return nil
}

func newID() string {
	var b [16]byte
	_, _ = rand.Read(b[:]) // never fails
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}

type listedVariant struct {
	ID          string `json:"id"`
	Flag        string `json:"flagKey"`
	Key         string `json:"key"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Attachment  string `json:"attachment"`
	Namespace   string `json:"namespaceKey"`
}

type listedFlag struct {
	Key         string          `json:"key"`
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Enabled     bool            `json:"enabled"`
	Variants    []listedVariant `json:"variants"`
	Namespace   string          `json:"namespaceKey"`
	Type        string          `json:"type"`
}

func list(file *flagfile.File, key string) (listedFlag, *failure) {
	n, err := renderFlag(file, key)
	if err != nil {
		return listedFlag{}, &failure{http.StatusInternalServerError, codeInvalid, fmt.Sprintf("flag %q: %s", key, err)}
	}
	ns := namespaceOf(file)
	description := text(file.Flags[key].Extra, extraDescription)
	out := listedFlag{key, *n.Name, description, *n.Enabled, []listedVariant{}, ns, n.Type}
	if n.Type == typeBoolean {
		return out, nil
	}
	f := file.Flags[key]
	for _, name := range slices.Sorted(maps.Keys(f.Variations)) {
		if v, attachment, err := variantOf(f, name); err == nil {
			out.Variants = append(out.Variants, listedVariant{key + "/" + name, key, v, v, "", attachment, ns})
		}
	}
	return out, nil
}

func listFlags(q *request) *failure {
	params := q.r.URL.Query()
	if f := checkReference(params.Get("reference")); f != nil {
		return f
	}
	snap, f := q.find(q.environment(), q.r.PathValue("namespace"), vendors.ServerKey)
	if f != nil {
		return f
	}
	file := snap.Engine.File
	keys := slices.Sorted(maps.Keys(file.Flags))
	total, next := len(keys), ""
	start, limit := 0, total
	for name, target := range map[string]*int{"offset": &start, "pageToken": &start, "limit": &limit} {
		if v := params.Get(name); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil || n < 0 {
				return invalid("%s is not valid: %q", name, v)
			}
			if name != "offset" || params.Get("pageToken") == "" {
				*target = n
			}
		}
	}
	keys = keys[min(start, total):]
	if limit > 0 && limit < len(keys) {
		keys, next = keys[:limit], strconv.Itoa(start+limit)
	}
	out := make([]listedFlag, len(keys))
	for i, key := range keys {
		if out[i], f = list(file, key); f != nil {
			return f
		}
	}
	q.json(http.StatusOK, map[string]any{"flags": out, "nextPageToken": next, "totalCount": total})
	return nil
}

func getFlag(q *request) *failure {
	if f := checkReference(q.r.URL.Query().Get("reference")); f != nil {
		return f
	}
	ns := q.r.PathValue("namespace")
	snap, f := q.find(q.environment(), ns, vendors.ServerKey)
	if f != nil {
		return f
	}
	key := q.r.PathValue("flag")
	if snap.Engine.File.Flags[key] == nil {
		return notFound("flag %q not found", ns+"/"+key)
	}
	out, f := list(snap.Engine.File, key)
	if f == nil {
		q.json(http.StatusOK, out)
	}
	return f
}
