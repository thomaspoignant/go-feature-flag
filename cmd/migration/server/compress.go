package server

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
)

const (
	// minCompressed is about one network packet: compressing less saves nothing.
	minCompressed = 1400
	// minCached is the size above which a compressed answer is kept, because every application asks for the same one.
	minCached = 64 << 10
	maxCached = 16
)

// compressor compresses the large JSON answers for the clients that accept it.
type compressor struct {
	next http.Handler

	mu     sync.Mutex
	cached []compressed // the last used at the end
}

type compressed struct {
	sum  [sha256.Size]byte
	data []byte
}

func (c *compressor) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !acceptsGzip(r.Header.Values("Accept-Encoding")) {
		c.next.ServeHTTP(w, r)
		return
	}
	cw := &compressWriter{ResponseWriter: w}
	c.next.ServeHTTP(cw, r)
	if cw.body == nil {
		return // already sent, or there was no body
	}
	w.Header().Add("Vary", "Accept-Encoding")
	data := cw.body.Bytes()
	if len(data) >= minCompressed {
		data = c.compress(data)
		w.Header().Set("Content-Encoding", "gzip")
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

func (c *compressor) compress(data []byte) []byte {
	if len(data) < minCached {
		return gzipped(data)
	}
	sum := sha256.Sum256(data)
	c.mu.Lock()
	defer c.mu.Unlock() // one compression at a time: the other clients want the same answer
	if i := slices.IndexFunc(c.cached, func(e compressed) bool { return e.sum == sum }); i >= 0 {
		e := c.cached[i]
		c.cached = append(slices.Delete(c.cached, i, i+1), e)
		return e.data
	}
	e := compressed{sum, gzipped(data)}
	if len(c.cached) == maxCached {
		c.cached = slices.Delete(c.cached, 0, 1)
	}
	c.cached = append(c.cached, e)
	return e.data
}

func gzipped(data []byte) []byte {
	var out bytes.Buffer
	z, _ := gzip.NewWriterLevel(&out, gzip.BestSpeed) // the level is valid
	_, _ = z.Write(data)                              // a buffer never fails
	_ = z.Close()
	return out.Bytes()
}

func acceptsGzip(values []string) bool {
	for _, v := range strings.Split(strings.Join(values, ","), ",") {
		name, params, _ := strings.Cut(strings.TrimSpace(v), ";")
		if !strings.EqualFold(strings.TrimSpace(name), "gzip") {
			continue
		}
		q, ok := strings.CutPrefix(strings.ReplaceAll(params, " ", ""), "q=")
		weight, err := strconv.ParseFloat(q, 64)
		return !ok || (err == nil && weight > 0)
	}
	return false
}

// compressWriter keeps the JSON answers until they are complete. Everything else goes through, streams in particular.
type compressWriter struct {
	http.ResponseWriter
	decided bool
	body    *bytes.Buffer
}

func (w *compressWriter) WriteHeader(status int) {
	if w.decided {
		return
	}
	if status < http.StatusOK {
		w.ResponseWriter.WriteHeader(status) // informational: the real one follows
		return
	}
	w.decided = true
	h := w.Header()
	if status == http.StatusOK && strings.HasPrefix(h.Get("Content-Type"), "application/json") &&
		h.Get("Content-Encoding") == "" {
		w.body = &bytes.Buffer{}
		return
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *compressWriter) Write(p []byte) (int, error) {
	w.WriteHeader(http.StatusOK)
	if w.body != nil {
		return w.body.Write(p)
	}
	return w.ResponseWriter.Write(p)
}

// FlushError sends what is kept: an answer sent in several parts is not compressed.
func (w *compressWriter) FlushError() error {
	w.WriteHeader(http.StatusOK)
	if body := w.body; body != nil {
		w.body = nil
		w.ResponseWriter.WriteHeader(http.StatusOK)
		if _, err := w.ResponseWriter.Write(body.Bytes()); err != nil {
			return err
		}
	}
	return http.NewResponseController(w.ResponseWriter).Flush()
}

// Unwrap lets the handlers set deadlines.
func (w *compressWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
