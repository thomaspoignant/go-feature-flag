package launchdarkly

import (
	"io"
	"net/http"
	"strings"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors"
)

// maxEvents bounds the size of the events sent by an SDK.
const maxEvents = 10 << 20

// Routes implements vendors.Vendor. The paths are those of the LaunchDarkly services, all on the same URL like with
// the LaunchDarkly Relay Proxy.
func (Vendor) Routes(mux *http.ServeMux, envs vendors.Environments) {
	server := func(h func(http.ResponseWriter, *http.Request, vendors.Served)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			env := envs.Find(Name, vendors.ServerKey, credential(r))
			if env == nil {
				http.Error(w, "unknown SDK key", http.StatusUnauthorized)
				return
			}
			h(w, r, env)
		}
	}
	mux.HandleFunc("GET /all", server(streamAll))
	mux.HandleFunc("GET /sdk/latest-all", server(pollAll))
	mux.HandleFunc("POST /bulk", server(events))
	mux.HandleFunc("POST /diagnostic", server(events))
}

// credential reads the SDK key. Some SDKs add the "api_key" scheme.
func credential(r *http.Request) string {
	h := r.Header.Get("Authorization")
	if rest, ok := strings.CutPrefix(h, "api_key "); ok {
		return rest
	}
	return h
}

func streamAll(w http.ResponseWriter, r *http.Request, env vendors.Served) {
	put := func(s *vendors.Snapshot) []byte {
		return s.Cached("put", func() []byte {
			data := make([]byte, 0, len(s.Payload)+24)
			data = append(data, `{"path":"/","data":`...)
			data = append(data, s.Payload...)
			data = append(data, '}')
			return vendors.Event("put", "", data)
		})
	}
	vendors.Stream(w, r, env, put, put)
}

func pollAll(w http.ResponseWriter, r *http.Request, env vendors.Served) {
	s := env.Current()
	if s == nil {
		http.Error(w, "flags are not loaded yet", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("ETag", s.ETag)
	w.Header().Set("Content-Type", "application/json")
	if r.Header.Get("If-None-Match") == s.ETag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	_, _ = w.Write(s.Payload)
}

// events accepts the usage data of the SDKs. They are not stored yet.
func events(w http.ResponseWriter, r *http.Request, _ vendors.Served) {
	_, _ = io.Copy(io.Discard, http.MaxBytesReader(w, r.Body, maxEvents))
	w.WriteHeader(http.StatusAccepted)
}
