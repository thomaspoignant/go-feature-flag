package launchdarkly

import (
	"crypto/sha256"
	"encoding/hex"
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
	mux.HandleFunc("GET /sdk/stream", server(streamTransfer))
	mux.HandleFunc("GET /sdk/poll", server(pollTransfer))
	// The PHP SDK keeps nothing between two requests: it asks for the flags and segments it needs one by one.
	mux.HandleFunc("GET /sdk/flags", server(pollAllFlags))
	mux.HandleFunc("GET /sdk/flags/{key}", server(pollItem(kindFlags)))
	mux.HandleFunc("GET /sdk/segments/{key}", server(pollItem(kindSegments)))
	mux.HandleFunc("POST /bulk", server(events))
	mux.HandleFunc("POST /diagnostic", server(events))
	clientRoutes(mux, envs)
}

// credential reads the SDK key. Some SDKs add the "api_key" scheme.
func credential(r *http.Request) string {
	h := r.Header.Get("Authorization")
	if rest, ok := strings.CutPrefix(h, "api_key "); ok {
		return rest
	}
	return h
}

// current gives the snapshot to answer a polling request with. It is nil when the answer is already written: the
// flags are not loaded, or the SDK already has them.
func current(w http.ResponseWriter, r *http.Request, env vendors.Served) *vendors.Snapshot {
	s := env.Current()
	if s == nil {
		http.Error(w, "flags are not loaded yet", http.StatusServiceUnavailable)
		return nil
	}
	w.Header().Set("ETag", s.ETag)
	w.Header().Set("Content-Type", "application/json")
	if r.Header.Get("If-None-Match") == s.ETag {
		w.WriteHeader(http.StatusNotModified)
		return nil
	}
	return s
}

func pollAll(w http.ResponseWriter, r *http.Request, env vendors.Served) {
	if s := current(w, r, env); s != nil {
		_, _ = w.Write(s.Payload)
	}
}

func pollAllFlags(w http.ResponseWriter, r *http.Request, env vendors.Served) {
	if s := current(w, r, env); s != nil {
		var flags []byte
		members(s.Payload, func(kind string, body []byte) bool {
			flags = body
			return kind != kindFlags
		})
		_, _ = w.Write(flags)
	}
}

func pollItem(kind string) func(http.ResponseWriter, *http.Request, vendors.Served) {
	return func(w http.ResponseWriter, r *http.Request, env vendors.Served) {
		s := env.Current()
		if s == nil {
			http.Error(w, "flags are not loaded yet", http.StatusServiceUnavailable)
			return
		}
		item, ok := snapshotItems(s)[kind][r.PathValue("key")]
		if !ok {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		sum := sha256.Sum256(item)
		etag := `"` + hex.EncodeToString(sum[:16]) + `"`
		w.Header().Set("ETag", etag)
		w.Header().Set("Content-Type", "application/json")
		if r.Header.Get("If-None-Match") == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		_, _ = w.Write(item) // #nosec G705 -- JSON, served as application/json
	}
}

// events accepts the usage data of the SDKs. They are not stored yet.
func events(w http.ResponseWriter, r *http.Request, _ vendors.Served) {
	_, _ = io.Copy(io.Discard, http.MaxBytesReader(w, r.Body, maxEvents))
	w.WriteHeader(http.StatusAccepted)
}
