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
	StreamChanges(w, r, env, func(previous, current *Snapshot) [][]byte {
		if previous == nil {
			return [][]byte{first(current)}
		}
		return [][]byte{next(current)}
	})
}

// StreamChanges is Stream for the vendors that only send what changed: events gives what to write to a client that
// already has previous, nil on connection. It is given in pieces, so that large ones are shared between clients.
func StreamChanges(
	w http.ResponseWriter, r *http.Request, env Served, events func(previous, current *Snapshot) [][]byte,
) {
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
	var sent *Snapshot
	for {
		changed := env.Changed()
		if snap := env.Current(); snap != nil && (sent == nil || snap.Revision != sent.Revision) {
			for _, piece := range events(sent, snap) {
				if _, err := w.Write(piece); err != nil {
					return
				}
			}
			if rc.Flush() != nil {
				return
			}
			sent = snap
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
