package statsig

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors"
)

const (
	headerKey = "STATSIG-API-KEY"
	// maxEvents and maxUser bound the size of the requests, once decompressed.
	maxEvents = 20 << 20
	maxUser   = 1 << 20

	documentV1 = "statsig-v1"
	documentV2 = "statsig-v2"
)

type handler func(w http.ResponseWriter, r *http.Request, env vendors.Served, key string)

// Routes implements vendors.Vendor. The paths are the ones of the Statsig API and of its CDN: SDKs have an option for
// the URL of each, or for both.
func (Vendor) Routes(mux *http.ServeMux, envs vendors.Environments) {
	files := &lists{envs: map[vendors.Served]*envLists{}}
	with := func(h handler, kinds ...vendors.KeyKind) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			key := credential(r)
			for _, kind := range kinds {
				if env := envs.Find(Name, kind, key); key != "" && env != nil {
					h(w, r, env, key)
					return
				}
			}
			http.Error(w, `{"success":false,"message":"unknown Statsig key"}`, http.StatusUnauthorized)
		}
	}
	server := func(h handler) http.HandlerFunc { return with(h, vendors.ServerKey) }
	public := func(h handler) http.HandlerFunc {
		next := with(h, vendors.ClientKey, vendors.ServerKey)
		return func(w http.ResponseWriter, r *http.Request) { allowBrowsers(w); next(w, r) }
	}

	for _, v := range []struct{ prefix, document string }{{"/v1", documentV1}, {"/v2", documentV2}} {
		mux.HandleFunc("GET "+v.prefix+"/download_config_specs", server(specs(v.document)))
		mux.HandleFunc("GET "+v.prefix+"/download_config_specs/{file}", server(specs(v.document)))
	}
	mux.HandleFunc("POST /v1/get_id_lists", server(files.serve))
	mux.HandleFunc("GET /v1/get_id_lists/{file}", server(files.serve))
	mux.HandleFunc("GET "+pathList+"{token}", files.download)

	mux.HandleFunc("POST /v1/initialize", func(w http.ResponseWriter, r *http.Request) {
		allowBrowsers(w)
		with(initialize, vendors.ClientKey)(w, r)
	})
	// Browsers ask first if they can send a request with the headers of the SDK.
	for _, path := range []string{"/v1/initialize", "/v1/log_event", "/v1/rgstr", "/v1/sdk_exception"} {
		mux.HandleFunc("OPTIONS "+path, func(w http.ResponseWriter, _ *http.Request) {
			allowBrowsers(w)
			w.WriteHeader(http.StatusNoContent)
		})
	}
	mux.HandleFunc("POST /v1/log_event", public(events))
	mux.HandleFunc("POST /v1/rgstr", public(events))
	mux.HandleFunc("POST /v1/sdk_exception", public(ignored))
}

// allowBrowsers lets any site call the API, like Statsig does: a client key is public, and no cookie is used.
func allowBrowsers(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Access-Control-Allow-Origin", "*")
	h.Set("Access-Control-Allow-Methods", "POST, OPTIONS")
	h.Set("Access-Control-Allow-Headers", "*, Content-Type, Content-Encoding, "+headerKey+", STATSIG-CLIENT-TIME, "+
		"STATSIG-SDK-TYPE, STATSIG-SDK-VERSION, STATSIG-SERVER-SESSION-ID, STATSIG-EVENT-COUNT, STATSIG-ENCODED")
	h.Set("Access-Control-Max-Age", "86400")
}

// credential reads the key: in a header, in the name of the file ("secret-xxx.json"), or in the URL for browsers.
func credential(r *http.Request) string {
	if k := r.Header.Get(headerKey); k != "" {
		return k
	}
	if k, ok := strings.CutSuffix(r.PathValue("file"), ".json"); ok {
		return k
	}
	return r.URL.Query().Get("k")
}

func writeJSON(w http.ResponseWriter, code int, data []byte) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.WriteHeader(code)
	_, _ = w.Write(data)
}

func current(w http.ResponseWriter, env vendors.Served) *vendors.Snapshot {
	s := env.Current()
	if s == nil {
		http.Error(w, "flags are not loaded yet", http.StatusServiceUnavailable)
	}
	return s
}

// specs serves the definitions. Their time is the revision: the SDKs ignore a document older than theirs.
func specs(document string) handler {
	return func(w http.ResponseWriter, r *http.Request, env vendors.Served, _ string) {
		s := current(w, env)
		if s == nil {
			return
		}
		since, err := strconv.ParseInt(r.URL.Query().Get("sinceTime"), 10, 64)
		if err == nil && since >= s.Revision {
			writeJSON(w, http.StatusOK, []byte(`{"has_updates":false,"time":`+strconv.FormatInt(since, 10)+`}`))
			return
		}
		data := s.Cached(document, func() []byte { return serve(document, s) })
		if data == nil {
			http.Error(w, "the document cannot be built", http.StatusInternalServerError)
			return
		}
		writeJSON(w, http.StatusOK, data)
	}
}

func serve(document string, s *vendors.Snapshot) []byte {
	if document == documentV2 {
		data, err := renderV2(s.Engine.File, s.Revision)
		if err != nil {
			return nil
		}
		return data
	}
	d, err := render(s.Engine.File)
	if err != nil {
		return nil
	}
	d.Time, d.IDListContents = s.Revision, nil
	data, err := json.Marshal(d)
	if err != nil {
		return nil
	}
	return data
}

func (l *lists) serve(w http.ResponseWriter, r *http.Request, env vendors.Served, key string) {
	s := current(w, env)
	if s == nil {
		return
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	if p := r.Header.Get("X-Forwarded-Proto"); p == "http" || p == "https" {
		scheme = p
	}
	data, err := json.Marshal(l.index(env, s, key, scheme+"://"+r.Host))
	if err != nil {
		http.Error(w, "the index cannot be built", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, data)
}

// events receives the exposures. They are only kept when there is an upstream, which receives them.
func events(w http.ResponseWriter, r *http.Request, env vendors.Served, _ string) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxEvents))
	if err != nil {
		refuse(w, err)
		return
	}
	if env.HasUpstream() {
		header := http.Header{}
		for name, values := range r.Header {
			if strings.HasPrefix(strings.ToUpper(name), "STATSIG-") || strings.HasPrefix(name, "Content-") {
				header[name] = slices.Clone(values)
			}
		}
		header.Del("Content-Length")
		env.Forward(r.URL.RequestURI(), header, body)
	}
	writeJSON(w, http.StatusAccepted, []byte(`{"success":true}`))
}

func ignored(w http.ResponseWriter, r *http.Request, _ vendors.Served, _ string) {
	_, _ = io.Copy(io.Discard, http.MaxBytesReader(w, r.Body, maxUser))
	writeJSON(w, http.StatusAccepted, []byte(`{"success":true}`))
}

func refuse(w http.ResponseWriter, err error) {
	if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
		http.Error(w, "the request is too large", http.StatusRequestEntityTooLarge)
		return
	}
	http.Error(w, "the request is not valid", http.StatusBadRequest)
}

// initialize evaluates everything for one user of a browser or mobile application.
func initialize(w http.ResponseWriter, r *http.Request, env vendors.Served, key string) {
	s := current(w, env)
	if s == nil {
		return
	}
	body, err := decode(w, r)
	if err != nil {
		refuse(w, err)
		return
	}
	var q struct {
		User     map[string]any `json:"user"`
		Metadata struct {
			StableID string `json:"stableID"`
		} `json:"statsigMetadata"`
		Hash string `json:"hash"`
	}
	if err := json.Unmarshal(body, &q); err != nil {
		refuse(w, err)
		return
	}
	data, err := json.Marshal(initializeResponse(s, completeUser(q.User, q.Metadata.StableID, r), key, q.Hash))
	if err != nil {
		http.Error(w, "the answer cannot be built", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, data)
}

// decode reads a body that the browser SDK may have compressed (gz=1) or written backwards in base64 (se=1).
func decode(w http.ResponseWriter, r *http.Request) ([]byte, error) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxUser))
	if err != nil {
		return nil, err
	}
	if r.URL.Query().Get("gz") == "1" || r.Header.Get("Content-Encoding") == "gzip" {
		z, err := gzip.NewReader(bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		if body, err = io.ReadAll(http.MaxBytesReader(w, z, maxUser)); err != nil {
			return nil, err
		}
	}
	if r.URL.Query().Get("se") == "1" || r.Header.Get("STATSIG-ENCODED") == "1" {
		slices.Reverse(body)
		return base64.StdEncoding.DecodeString(string(body))
	}
	return body, nil
}

// completeUser adds what only the server knows about the user: the address and the browser. The id of the device is
// sent next to the user.
func completeUser(user map[string]any, stableID string, r *http.Request) map[string]any {
	if user == nil {
		user = map[string]any{}
	}
	delete(user, appKey)
	if text(user, "ip") == "" {
		ip, _, _ := strings.Cut(r.Header.Get("X-Forwarded-For"), ",")
		if ip = strings.TrimSpace(ip); ip == "" {
			ip, _, _ = net.SplitHostPort(r.RemoteAddr)
		}
		user["ip"] = ip
	}
	if ua := r.UserAgent(); text(user, "userAgent") == "" && ua != "" {
		user["userAgent"] = ua
	}
	if stableID != "" {
		ids, _ := user["customIDs"].(map[string]any)
		if ids == nil {
			ids = map[string]any{}
		}
		if ids["stableID"] == nil && ids["stableid"] == nil {
			ids["stableID"] = stableID
		}
		user["customIDs"] = ids
	}
	return user
}
