package vendors

import (
	"bytes"
	"io"
	"net/http"
	"time"
)

// heartbeat keeps the connection open through proxies, and lets SDKs notice a dead one.
const heartbeat = 25 * time.Second

// Stream serves an environment as server-sent events until the client leaves. first gives the event sent on
// connection and next the one sent at each change; an empty result sends nothing.
func Stream(w http.ResponseWriter, r *http.Request, env Served, first, next func(*Snapshot) []byte) {
	rc := http.NewResponseController(w)
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	if rc.Flush() != nil {
		return
	}
	ticker := time.NewTicker(heartbeat)
	defer ticker.Stop()
	build, sent := first, int64(0)
	for {
		changed := env.Changed()
		if snap := env.Current(); snap != nil && snap.Revision != sent {
			if _, err := w.Write(build(snap)); err != nil || rc.Flush() != nil {
				return
			}
			build, sent = next, snap.Revision
		}
		select {
		case <-r.Context().Done():
			return
		case <-changed:
		case <-ticker.C:
			if _, err := io.WriteString(w, ":\n\n"); err != nil || rc.Flush() != nil {
				return
			}
		}
	}
}

// Event formats a server-sent event.
func Event(name, id string, data []byte) []byte {
	var b bytes.Buffer
	b.Grow(len(data) + len(name) + len(id) + 32)
	if id != "" {
		b.WriteString("id: " + id + "\n")
	}
	if name != "" {
		b.WriteString("event: " + name + "\n")
	}
	for line := range bytes.SplitSeq(data, []byte("\n")) {
		b.WriteString("data: ")
		b.Write(line)
		b.WriteByte('\n')
	}
	b.WriteByte('\n')
	return b.Bytes()
}
