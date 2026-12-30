package launchdarkly

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors"
)

const (
	// maxContext bounds the size of a context.
	maxContext = 1 << 20
	// mobilePrefix starts every mobile key. Other client keys are the public identifiers of environments.
	mobilePrefix = "mob-"
	// methodReport is what the SDKs use to send a context in a body when it must not be in the URL.
	methodReport = "REPORT"
)

// clientRequest is a request of the SDK of a browser or of a phone.
type clientRequest struct {
	env    vendors.Served
	mobile bool
}

type clientHandler func(w http.ResponseWriter, r *http.Request, c clientRequest)

// clientRoutes registers the API of the SDKs that receive evaluated flags. They only have a public key.
func clientRoutes(mux *http.ServeMux, envs vendors.Environments) {
	preflights := map[string]bool{}
	handle := func(key func(*http.Request) (string, bool), h clientHandler, patterns ...string) {
		for _, p := range patterns {
			mux.HandleFunc(p, func(w http.ResponseWriter, r *http.Request) {
				allowOrigin(w, r)
				value, ok := key(r)
				var env vendors.Served
				if ok {
					env = envs.Find(Name, vendors.ClientKey, value)
				}
				if env == nil {
					http.Error(w, "unknown environment", http.StatusUnauthorized)
					return
				}
				h(w, r, clientRequest{env, strings.HasPrefix(value, mobilePrefix)})
			})
			_, path, _ := strings.Cut(p, " ")
			preflights[path] = true
		}
	}
	handle(pathKey, clientPoll,
		"GET /sdk/evalx/{env}/contexts/{context}", methodReport+" /sdk/evalx/{env}/context",
		"GET /sdk/evalx/{env}/users/{context}", methodReport+" /sdk/evalx/{env}/user")
	handle(mobileKey, clientPoll,
		"GET /msdk/evalx/contexts/{context}", methodReport+" /msdk/evalx/context",
		"GET /msdk/evalx/users/{context}", methodReport+" /msdk/evalx/user")
	handle(pathKey, clientStream, "GET /eval/{env}/{context}", methodReport+" /eval/{env}")
	handle(mobileKey, clientStream, "GET /meval/{context}", methodReport+" /meval")
	handle(pathKey, clientPing, "GET /ping/{env}")
	handle(mobileKey, clientPing, "GET /mping")
	handle(anyKey, clientPollTransfer, "GET /sdk/poll/eval/{context}", "POST /sdk/poll/eval")
	handle(anyKey, clientStreamTransfer, "GET /sdk/stream/eval/{context}", "POST /sdk/stream/eval")

	accept := func(w http.ResponseWriter, r *http.Request, c clientRequest) { events(w, r, c.env) }
	handle(pathKey, accept, "POST /events/bulk/{env}", "POST /events/diagnostic/{env}")
	handle(mobileKey, accept, "POST /mobile", "POST /mobile/events", "POST /mobile/events/bulk",
		"POST /mobile/events/diagnostic")
	handle(pathKey, func(w http.ResponseWriter, _ *http.Request, _ clientRequest) {
		w.WriteHeader(http.StatusNoContent)
	}, "GET /a/{env}")
	// Goals are the clicks and pages followed by an experiment. This service has none.
	handle(pathKey, func(w http.ResponseWriter, _ *http.Request, _ clientRequest) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, "[]")
	}, "GET /sdk/goals/{env}")

	for path := range preflights {
		mux.HandleFunc("OPTIONS "+path, func(w http.ResponseWriter, r *http.Request) {
			allowOrigin(w, r)
			w.WriteHeader(http.StatusNoContent)
		})
	}
}

func pathKey(r *http.Request) (string, bool) {
	key := strings.TrimSuffix(r.PathValue("env"), ".gif")
	return key, !strings.HasPrefix(key, mobilePrefix) // a mobile key is never in a path
}

func mobileKey(r *http.Request) (string, bool) {
	key := credential(r)
	return key, strings.HasPrefix(key, mobilePrefix)
}

// anyKey reads the key from the headers, or from the URL because browsers cannot add a header to a stream.
func anyKey(r *http.Request) (string, bool) {
	if key := credential(r); key != "" {
		return key, true
	}
	return r.URL.Query().Get("auth"), true
}

// allowOrigin lets the pages of any site call the API, like LaunchDarkly: it uses no cookie and only has a public key.
func allowOrigin(w http.ResponseWriter, r *http.Request) {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return
	}
	h := w.Header()
	h.Set("Access-Control-Allow-Origin", origin)
	h.Add("Vary", "Origin")
	h.Set("Access-Control-Expose-Headers", "Date, ETag")
	if r.Method != http.MethodOptions {
		return
	}
	h.Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS, "+methodReport)
	h.Set("Access-Control-Allow-Headers", r.Header.Get("Access-Control-Request-Headers"))
	h.Add("Vary", "Access-Control-Request-Headers")
	h.Set("Access-Control-Max-Age", "300")
}

// audienceOf reads the context and the options of a request. The answer is already written when ok is false.
func audienceOf(w http.ResponseWriter, r *http.Request, c clientRequest) (a audience, ok bool) {
	data, err := contextData(w, r)
	if err == nil {
		a.context, err = readContext(data)
	}
	if err != nil {
		http.Error(w, "invalid context", http.StatusBadRequest)
		return a, false
	}
	query := r.URL.Query()
	a.mobile, a.reasons = c.mobile, query.Get("withReasons") == "true"
	if !c.mobile && !signed(c.env, a.context, query.Get("h")) {
		http.Error(w, "secure mode: missing or wrong hash", http.StatusBadRequest)
		return a, false
	}
	return a, true
}

func contextData(w http.ResponseWriter, r *http.Request) ([]byte, error) {
	encoded := r.PathValue("context")
	if encoded == "" {
		return io.ReadAll(http.MaxBytesReader(w, r.Body, maxContext))
	}
	encoded = strings.NewReplacer("+", "-", "/", "_").Replace(strings.TrimRight(encoded, "="))
	return base64.RawURLEncoding.DecodeString(encoded)
}

// secured is implemented by the environments that can be in secure mode: the hash of the context, made by the
// application with its SDK key, is then required, so that nobody can ask for the flags of someone else.
type secured interface {
	// SecureKeys returns the SDK keys that can sign, and nothing when the secure mode is off.
	SecureKeys() []string
}

func signed(env vendors.Served, attrs map[string]any, hash string) bool {
	s, ok := env.(secured)
	if !ok || len(s.SecureKeys()) == 0 {
		return true
	}
	ctx, err := parseContext(attrs)
	if err != nil {
		return false
	}
	valid := false
	for _, key := range s.SecureKeys() {
		mac := hmac.New(sha256.New, []byte(key))
		_, _ = io.WriteString(mac, fullKey(ctx))
		valid = hmac.Equal([]byte(hex.EncodeToString(mac.Sum(nil))), []byte(hash)) || valid
	}
	return valid
}

// evaluate answers a request: the evaluated flags, or nil when an error is already written.
func evaluate(w http.ResponseWriter, r *http.Request, c clientRequest) (*vendors.Snapshot, *answers) {
	a, ok := audienceOf(w, r, c)
	if !ok {
		return nil, nil
	}
	s := c.env.Current()
	if s == nil {
		http.Error(w, "flags are not loaded yet", http.StatusServiceUnavailable)
		return nil, nil
	}
	list, err := evaluateAll(s, a)
	if err != nil {
		http.Error(w, "invalid context", http.StatusBadRequest)
		return nil, nil
	}
	return s, list
}

func digest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:16])
}

func clientPoll(w http.ResponseWriter, r *http.Request, c clientRequest) {
	s, flags := evaluate(w, r, c)
	if s == nil {
		return
	}
	body := flags.document
	etag := `"` + digest(body) + `"`
	w.Header().Set("ETag", etag)
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-cache") // flags must not stay in the cache of a browser
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	_, _ = w.Write(body)
}

func clientPollTransfer(w http.ResponseWriter, r *http.Request, c clientRequest) {
	if s, list := evaluate(w, r, c); s != nil {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-cache")
		writeMessages(w, clientTransfer(s, list, r.URL.Query().Get("basis")).messages)
	}
}

// clientStream sends the answers that changed, or every flag when the SDK would not take them one by one.
func clientStream(w http.ResponseWriter, r *http.Request, c clientRequest) {
	a, ok := audienceOf(w, r, c)
	if !ok {
		return
	}
	vendors.StreamChanges(w, r, c.env, func(previous, current *vendors.Snapshot) [][]byte {
		if previous != nil {
			// The context was already checked, so there is no error.
			if list, complete, err := changedAnswers(previous, current, a); err == nil && complete {
				out := make([][]byte, 0, 5*len(list))
				for _, e := range list {
					// The patch is the answer with the key of the flag as its first member.
					out = append(out, []byte("event: patch\ndata: {\"key\":"), quote(e.flag.key), []byte(","), e.json[1:],
						[]byte("\n\n"))
				}
				return out
			}
		}
		flags, err := evaluateAll(current, a)
		if err != nil {
			return nil
		}
		return [][]byte{[]byte("event: put\ndata: "), flags.document, []byte("\n\n")}
	})
}

func clientStreamTransfer(w http.ResponseWriter, r *http.Request, c clientRequest) {
	a, ok := audienceOf(w, r, c)
	if !ok {
		return
	}
	basis := r.URL.Query().Get("basis")
	vendors.StreamChanges(w, r, c.env, func(previous, current *vendors.Snapshot) [][]byte {
		if previous != nil {
			if list, complete, err := changedAnswers(previous, current, a); err == nil && complete {
				if len(list) == 0 {
					return nil
				}
				// Not the digest of all the flags, that are not evaluated: an SDK that connects again gets them all.
				state := digest([]byte("changes-" + strconv.FormatInt(current.Revision, 10)))
				return newBatch(clientObjects(current, list, intentChanges, state)).events
			}
			basis = "" // it was true for the previous flags only
		}
		flags, err := evaluateAll(current, a)
		if err != nil {
			return nil
		}
		return clientTransfer(current, flags, basis).events
	})
}

// clientPing tells the SDKs that cannot put their context in a stream when to ask for the flags again.
func clientPing(w http.ResponseWriter, r *http.Request, c clientRequest) {
	vendors.StreamChanges(w, r, c.env, func(_, _ *vendors.Snapshot) [][]byte {
		return [][]byte{[]byte("event: ping\ndata: ping\n\n")}
	})
}
