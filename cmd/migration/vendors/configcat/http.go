package configcat

import (
	"net/http"
	"strings"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors"
)

const (
	pathPrefix = "/configuration-files/"
	pathSuffix = "/config_v6.json"
)

// Routes implements vendors.Vendor. The path is the one of the ConfigCat CDN. The SDK key is in the path, and is a
// public key in ConfigCat: the browser and mobile SDKs use the same one and get the same document as the server SDKs.
func (Vendor) Routes(mux *http.ServeMux, envs vendors.Environments) {
	mux.HandleFunc("GET "+pathPrefix, func(w http.ResponseWriter, r *http.Request) { serveConfig(w, r, envs) })
	mux.HandleFunc("OPTIONS "+pathPrefix, func(w http.ResponseWriter, _ *http.Request) {
		allowBrowsers(w.Header())
		w.WriteHeader(http.StatusNoContent)
	})
}

// allowBrowsers lets web pages read the answer, like the ConfigCat CDN.
func allowBrowsers(h http.Header) {
	h.Set("Access-Control-Allow-Origin", "*")
	h.Set("Access-Control-Allow-Methods", "GET, OPTIONS")
	h.Set("Access-Control-Allow-Headers", "If-None-Match, X-ConfigCat-UserAgent")
	h.Set("Access-Control-Expose-Headers", "ETag")
	h.Set("Access-Control-Max-Age", "86400")
}

func serveConfig(w http.ResponseWriter, r *http.Request, envs vendors.Environments) {
	h := w.Header()
	allowBrowsers(h)
	// An SDK key contains slashes.
	key, ok := strings.CutSuffix(strings.TrimPrefix(r.URL.Path, pathPrefix), pathSuffix)
	if !ok {
		http.Error(w, "only config_v6.json is served: older SDKs must be updated", http.StatusNotFound)
		return
	}
	env := envs.Find(Name, vendors.ServerKey, key)
	if env == nil {
		env = envs.Find(Name, vendors.ClientKey, key)
	}
	if env == nil {
		http.Error(w, "unknown SDK key", http.StatusUnauthorized)
		return
	}
	s := env.Current()
	if s == nil {
		http.Error(w, "flags are not loaded yet", http.StatusServiceUnavailable)
		return
	}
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
