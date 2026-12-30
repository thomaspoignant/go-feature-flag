package growthbook

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors"
)

const (
	pathFeatures = "/api/features/"
	pathStream   = "/sub/"
	pathEval     = "/api/eval/"
)

// Routes implements vendors.Vendor. The client key is in the path, and is public in GrowthBook: the browser and mobile
// SDKs use the same one and get the same document as the server SDKs.
func (Vendor) Routes(mux *http.ServeMux, envs vendors.Environments) {
	mux.HandleFunc("GET "+pathFeatures+"{key}", func(w http.ResponseWriter, r *http.Request) {
		if s := current(w, r, envs); s != nil {
			serveFeatures(w, r, s)
		}
	})
	mux.HandleFunc("GET "+pathStream+"{key}", func(w http.ResponseWriter, r *http.Request) {
		env := find(r, envs)
		allowBrowsers(w.Header())
		if env == nil {
			http.Error(w, "unknown client key", http.StatusUnauthorized)
			return
		}
		event := func(s *vendors.Snapshot) []byte {
			return vendors.Event("features", strconv.FormatInt(s.Revision, 10), s.Payload)
		}
		// The first event covers a change made between the download of the features and this connection.
		vendors.Stream(w, r, env, event, event)
	})
	// Remote evaluation hides the rules from the browser. Its answer must also tell which experiments to track.
	mux.HandleFunc("POST "+pathEval+"{key}", func(w http.ResponseWriter, _ *http.Request) {
		allowBrowsers(w.Header())
		http.Error(w, "remote evaluation is not supported: remove remoteEval from the SDK", http.StatusNotImplemented)
	})
	for _, path := range []string{pathFeatures, pathStream, pathEval} {
		mux.HandleFunc("OPTIONS "+path+"{key}", func(w http.ResponseWriter, _ *http.Request) {
			allowBrowsers(w.Header())
			w.WriteHeader(http.StatusNoContent)
		})
	}
}

// allowBrowsers lets web pages read the answer, like the GrowthBook CDN.
func allowBrowsers(h http.Header) {
	h.Set("Access-Control-Allow-Origin", "*")
	h.Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
	h.Set("Access-Control-Allow-Headers", "Content-Type, Cache-Control, If-None-Match, Last-Event-ID")
	h.Set("Access-Control-Expose-Headers", "ETag, x-sse-support")
	h.Set("Access-Control-Max-Age", "86400")
}

func find(r *http.Request, envs vendors.Environments) vendors.Served {
	key := r.PathValue("key")
	if env := envs.Find(Name, vendors.ClientKey, key); env != nil {
		return env
	}
	return envs.Find(Name, vendors.ServerKey, key)
}

func current(w http.ResponseWriter, r *http.Request, envs vendors.Environments) *vendors.Snapshot {
	allowBrowsers(w.Header())
	env := find(r, envs)
	if env == nil {
		http.Error(w, "unknown client key", http.StatusUnauthorized)
		return nil
	}
	s := env.Current()
	if s == nil {
		http.Error(w, "flags are not loaded yet", http.StatusServiceUnavailable)
	}
	return s
}

func serveFeatures(w http.ResponseWriter, r *http.Request, s *vendors.Snapshot) {
	h := w.Header()
	h.Set("X-Sse-Support", "enabled")
	h.Set("ETag", s.ETag)
	h.Set("Cache-Control", "no-cache")
	h.Set("Content-Type", "application/json")
	if known(r, s.ETag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	_, _ = w.Write(s.Payload) // #nosec G705 -- JSON, not HTML
}

// known tells if the SDK already has this version. A proxy that compresses the answers makes the tag weak.
func known(r *http.Request, etag string) bool {
	for tag := range strings.SplitSeq(r.Header.Get("If-None-Match"), ",") {
		if strings.TrimPrefix(strings.TrimSpace(tag), "W/") == etag {
			return true
		}
	}
	return false
}
