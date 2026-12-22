package stream

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/r3labs/sse/v2"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/model"
	"github.com/thomaspoignant/go-feature-flag/notifier"
)

// SSEService is the service interface that handles SSE connections.
// It dispatches OFREP flag change events (OpenFeature ADR-0008) scoped to specific
// flagset names so that only clients connected with an API key belonging to a given
// flagset receive the corresponding events.
type SSEService interface {
	// BroadcastFlagChanges sends an OFREP refetchEvaluation event to all clients
	// subscribed to the given flagset stream.
	BroadcastFlagChanges(flagsetName string, diff notifier.DiffCache) error
	// ServeHTTP handles incoming SSE client connections. The request must
	// carry a "stream" query parameter set to the target flagset name.
	ServeHTTP(w http.ResponseWriter, r *http.Request)
	// SetOnSubscribe registers a callback invoked when a client subscribes to
	// any stream. The streamID matches the flagset name used in BroadcastFlagChanges.
	SetOnSubscribe(fn func(streamID string))
	// Close shuts down the SSE server and disconnects all clients.
	Close()
}

// NewSSEService creates a new SSEService backed by r3labs/sse.
func NewSSEService(opts ...Option) SSEService {
	server := sse.New()
	server.AutoReplay = false
	server.AutoStream = true
	options := newOptions(opts...)
	s := &sseServiceImpl{
		server:        server,
		writeTimeout:  options.writeTimeout,
		activeStreams: map[string]int{},
		done:          make(chan struct{}),
	}
	if interval := options.sseHeartbeatInterval; interval > 0 {
		go s.sendHeartbeats(interval)
	}
	return s
}

type sseServiceImpl struct {
	server *sse.Server
	// writeTimeout is the time given to a client to accept what is written to it.
	writeTimeout time.Duration
	// activeStreams counts the connected clients per stream, used to send the heartbeats.
	activeStreams   map[string]int
	muActiveStreams sync.Mutex
	done            chan struct{}
	closeOnce       sync.Once
}

// BroadcastFlagChanges only notifies that the flags changed, the diff is not sent:
// providers re-fetch their evaluations when they receive the event.
func (s *sseServiceImpl) BroadcastFlagChanges(flagsetName string, _ notifier.DiffCache) error {
	now := time.Now()
	data, err := json.Marshal(model.OFREPSSEEvent{
		Type:         model.OFREPSSEEventTypeRefetchEvaluation,
		LastModified: now.Unix(),
	})
	if err != nil {
		return fmt.Errorf("sse: failed to marshal OFREP event for stream %q: %w", flagsetName, err)
	}
	s.server.Publish(flagsetName, &sse.Event{
		ID:    []byte(strconv.FormatInt(now.UnixNano(), 10)),
		Event: []byte("message"),
		Data:  data,
	})
	return nil
}

func (s *sseServiceImpl) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	streamID := r.URL.Query().Get("stream")
	s.trackStream(streamID, 1)
	defer s.trackStream(streamID, -1)

	if _, ok := w.(http.Flusher); ok {
		// r3labs/sse ends a stream only when the request context is done.
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		r = r.WithContext(ctx)
		streamWriter := &connectedCommentWriter{
			ResponseWriter: w,
			controller:     http.NewResponseController(w),
			writeTimeout:   s.writeTimeout,
			http1:          r.ProtoMajor == 1,
			clientGone:     cancel,
		}
		defer streamWriter.close()
		w = streamWriter
	}
	s.server.ServeHTTP(w, r)
}

func (s *sseServiceImpl) SetOnSubscribe(fn func(streamID string)) {
	s.server.OnSubscribe = func(streamID string, _ *sse.Subscriber) {
		fn(streamID)
	}
}

func (s *sseServiceImpl) Close() {
	s.closeOnce.Do(func() { close(s.done) })
	s.server.Close()
}

func (s *sseServiceImpl) trackStream(streamID string, delta int) {
	s.muActiveStreams.Lock()
	defer s.muActiveStreams.Unlock()
	s.activeStreams[streamID] += delta
	if s.activeStreams[streamID] <= 0 {
		delete(s.activeStreams, streamID)
	}
}

// sendHeartbeats periodically sends an SSE comment on every stream with connected clients,
// so that proxies and load balancers do not close the connections while no flag changes.
func (s *sseServiceImpl) sendHeartbeats(interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-s.done:
			return
		case <-ticker.C:
			s.muActiveStreams.Lock()
			streamIDs := make([]string, 0, len(s.activeStreams))
			for streamID := range s.activeStreams {
				streamIDs = append(streamIDs, streamID)
			}
			s.muActiveStreams.Unlock()
			for _, streamID := range streamIDs {
				s.server.TryPublish(streamID, &sse.Event{Comment: []byte("heartbeat")})
			}
		}
	}
}

// connectedCommentWriter sends an SSE comment right after the response headers.
// Some browsers (e.g. Firefox) fire the EventSource "open" event only once the first
// bytes of the body are received: without it, clients stay "connecting" until the first event.
//
// It limits the time spent writing each event and clears the deadline while the stream is idle.
//
// For an HTTP/1 request it takes the connection over once the stream is open, so that the
// stream ends when the client closes the connection (see watchClient).
type connectedCommentWriter struct {
	http.ResponseWriter
	controller   *http.ResponseController
	writeTimeout time.Duration
	status       int
	sent         bool
	// http1 is true for an HTTP/1 request: its connection carries only this stream.
	http1 bool
	// clientGone ends the stream.
	clientGone context.CancelFunc
	// conn and buf are set once watchClient has taken the connection over: the stream is
	// then written to them instead of the embedded writer.
	conn net.Conn
	buf  *bufio.Writer
}

func (w *connectedCommentWriter) WriteHeader(statusCode int) {
	w.status = statusCode
	if w.http1 && statusCode == http.StatusOK {
		// net/http does not chunk the body and ends it by closing the connection (the header
		// itself is not sent), so what is written to the hijacked connection stays valid.
		w.Header().Set("Transfer-Encoding", "identity")
	}
	w.ResponseWriter.WriteHeader(statusCode)
}

func (w *connectedCommentWriter) Write(data []byte) (int, error) {
	w.setWriteDeadline()
	if w.conn == nil {
		return w.ResponseWriter.Write(data)
	}
	n, err := w.buf.Write(data)
	if err != nil {
		w.clientGone()
	}
	return n, err
}

func (w *connectedCommentWriter) setWriteDeadline() {
	deadline := time.Now().Add(w.writeTimeout)
	if w.conn != nil {
		_ = w.conn.SetWriteDeadline(deadline)
		return
	}
	// Writers without deadline support keep the HTTP server's timeout.
	_ = w.controller.SetWriteDeadline(deadline)
}

func (w *connectedCommentWriter) Flush() {
	w.setWriteDeadline()
	if w.conn != nil {
		if err := w.buf.Flush(); err != nil {
			w.clientGone()
			return
		}
		_ = w.conn.SetWriteDeadline(time.Time{})
		return
	}
	opened := !w.sent && w.status == http.StatusOK
	if opened {
		w.sent = true
		_, _ = io.WriteString(w.ResponseWriter, ": connected\n\n")
	}
	if err := w.controller.Flush(); err != nil {
		return
	}
	// HTTP/2 resets the stream when the deadline expires, even if no write is
	// pending. The next heartbeat can be further away than writeTimeout.
	_ = w.controller.SetWriteDeadline(time.Time{})
	if opened && w.http1 {
		w.watchClient()
	}
}

// watchClient takes the HTTP/1 connection over and reads it until the client is gone.
//
// net/http does not always notice that the client closed the connection during a long-lived
// response, and the stream would then stay open until a write fails.
//
// If the connection cannot be taken over (HTTP/2, or a writer without a connection) the stream
// goes on unchanged.
func (w *connectedCommentWriter) watchClient() {
	conn, buf, err := w.controller.Hijack()
	if err != nil {
		return
	}
	w.conn, w.buf = conn, buf.Writer
	go func() {
		// An SSE client has nothing to send after its request: whatever comes is dropped.
		dropped := make([]byte, 512)
		for {
			if _, err := conn.Read(dropped); err != nil {
				w.clientGone()
				return
			}
		}
	}()
}

// close closes the connection taken over by watchClient: net/http no longer manages it.
func (w *connectedCommentWriter) close() {
	if w.conn != nil {
		_ = w.conn.Close()
	}
}
