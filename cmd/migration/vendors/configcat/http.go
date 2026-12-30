package configcat

import (
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"net/http"
	"strings"
	"sync"

	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors"
)

const (
	pathPrefix = "/configuration-files/"
	pathSuffix = "/" + configV6
	configV6   = "config_v6.json"
	configV5   = "config_v5.json"
	configV4   = "config_v4.json"
)

// document is what the SDKs of one generation download.
type document struct {
	snapshot *vendors.Snapshot
	payload  []byte
	etag     string
}

// documents remembers the documents of the older SDKs. They are only made when an SDK asks for them.
type documents struct {
	mu    sync.Mutex
	byKey map[[2]string]document
}

// get makes the document again when the flags have changed. The key is a known one: the memory used is bounded.
func (d *documents) get(key, version string, s *vendors.Snapshot) (document, error) {
	if version == configV6 {
		return document{s, s.Payload, s.ETag}, nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	id := [2]string{key, version}
	if doc, ok := d.byKey[id]; ok && doc.snapshot == s {
		return doc, nil
	}
	c, err := parseNative(s.Payload)
	if err != nil {
		return document{}, err
	}
	flags, left := older(c)
	payload, err := olderDocument(c.Preferences, flags, version)
	if err != nil {
		return document{}, err
	}
	for flag, reason := range left {
		slog.Warn("flag not sent to the older ConfigCat SDKs", "document", version, "flag", flag, "reason", reason)
	}
	sum := sha256.Sum256(payload)
	doc := document{s, payload, `"` + hex.EncodeToString(sum[:16]) + `"`}
	d.byKey[id] = doc
	return doc, nil
}

// Routes implements vendors.Vendor. The path is the one of the ConfigCat CDN. The SDK key is in the path, and is a
// public key in ConfigCat: the browser and mobile SDKs use the same one and get the same document as the server SDKs.
func (Vendor) Routes(mux *http.ServeMux, envs vendors.Environments) {
	docs := &documents{byKey: map[[2]string]document{}}
	mux.HandleFunc("GET "+pathPrefix, func(w http.ResponseWriter, r *http.Request) { serveConfig(w, r, envs, docs) })
	mux.HandleFunc("OPTIONS "+pathPrefix, func(w http.ResponseWriter, _ *http.Request) {
		allowBrowsers(w.Header())
		w.WriteHeader(http.StatusNoContent)
	})
}

// allowBrowsers lets web pages read the answer, like the ConfigCat CDN.
func allowBrowsers(h http.Header) {
	h.Set("Access-Control-Allow-Origin", "*")
	h.Set("Access-Control-Allow-Methods", "GET, OPTIONS")
	h.Set("Access-Control-Allow-Headers", "Cache-Control, If-None-Match, X-ConfigCat-UserAgent")
	h.Set("Access-Control-Expose-Headers", "ETag")
	h.Set("Access-Control-Max-Age", "86400")
}

func serveConfig(w http.ResponseWriter, r *http.Request, envs vendors.Environments, docs *documents) {
	h := w.Header()
	allowBrowsers(h)
	// An SDK key contains slashes.
	key := strings.TrimPrefix(r.URL.Path, pathPrefix)
	slash := strings.LastIndex(key, "/")
	version := key[slash+1:]
	if slash < 0 || version != configV6 && version != configV5 && version != configV4 {
		http.Error(w, "only config_v4, config_v5 and config_v6.json are served: update this SDK", http.StatusNotFound)
		return
	}
	key = key[:slash]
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
	doc, err := docs.get(key, version, s)
	if err != nil {
		http.Error(w, "the flags cannot be written for this SDK", http.StatusInternalServerError)
		return
	}
	h.Set("ETag", doc.etag)
	h.Set("Cache-Control", "no-cache")
	h.Set("Content-Type", "application/json")
	if known(r, doc.etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	_, _ = w.Write(doc.payload) // #nosec G705 -- JSON, not HTML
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
