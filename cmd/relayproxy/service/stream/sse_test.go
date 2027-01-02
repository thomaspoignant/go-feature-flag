package stream_test

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/model"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/service/stream"
	"github.com/thomaspoignant/go-feature-flag/modules/core/flag"
	"github.com/thomaspoignant/go-feature-flag/modules/core/testutils/testconvert"
	"github.com/thomaspoignant/go-feature-flag/notifier"
)

func TestSSEService_BroadcastAndReceive(t *testing.T) {
	tests := []struct {
		name             string
		subscribeFlagset string
		broadcastFlagset string
		diff             notifier.DiffCache
		expectReceive    bool
	}{
		{
			name:             "client receives event from its own stream",
			subscribeFlagset: "flagsetA",
			broadcastFlagset: "flagsetA",
			diff: notifier.DiffCache{
				Added: map[string]flag.Flag{
					"flag-1": &flag.InternalFlag{
						Variations: &map[string]*any{
							"A": testconvert.Interface(true),
						},
						DefaultRule: &flag.Rule{VariationResult: testconvert.String("A")},
					},
				},
			},
			expectReceive: true,
		},
		{
			name:             "client does not receive event from a different stream",
			subscribeFlagset: "flagsetA",
			broadcastFlagset: "flagsetB",
			diff: notifier.DiffCache{
				Deleted: map[string]flag.Flag{
					"flag-2": &flag.InternalFlag{},
				},
			},
			expectReceive: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()

			sseService := stream.NewSSEService()
			defer sseService.Close()

			srv := httptest.NewServer(http.HandlerFunc(sseService.ServeHTTP))
			defer srv.Close()

			req, err := http.NewRequestWithContext(ctx, http.MethodGet,
				srv.URL+"?stream="+tt.subscribeFlagset, nil)
			require.NoError(t, err)

			subscribed := make(chan struct{}, 1)
			sseService.SetOnSubscribe(func(_ string) {
				select {
				case subscribed <- struct{}{}:
				default:
				}
			})

			resp, err := http.DefaultClient.Do(req)
			require.NoError(t, err)
			defer resp.Body.Close()
			assert.Equal(t, http.StatusOK, resp.StatusCode)

			select {
			case <-subscribed:
			case <-ctx.Done():
				t.Fatal("timed out waiting for SSE client to subscribe")
			}
			before := time.Now()
			require.NoError(t, sseService.BroadcastFlagChanges(tt.broadcastFlagset, tt.diff))
			if !tt.expectReceive {
				// Broadcast the correct stream so the client unblocks after.
				before = time.Now()
				require.NoError(t, sseService.BroadcastFlagChanges(tt.subscribeFlagset, notifier.DiffCache{}))
			}

			fields := map[string]string{}
			scanner := bufio.NewScanner(resp.Body)
			for scanner.Scan() {
				line := scanner.Text()
				if strings.HasPrefix(line, ":") {
					continue // SSE comment (connection comment or heartbeat), ignored by clients
				}
				if line == "" && len(fields) > 0 {
					break
				}
				if key, value, ok := strings.Cut(line, ": "); ok {
					fields[key] = value
				}
			}

			// The event id is a timestamp, it tells us which broadcast was received.
			id, err := strconv.ParseInt(fields["id"], 10, 64)
			require.NoError(t, err)
			assert.GreaterOrEqual(t, id, before.UnixNano(),
				"client should only receive the events of its own stream")
			assert.Equal(t, "message", fields["event"])
			var got model.OFREPSSEEvent
			require.NoError(t, json.Unmarshal([]byte(fields["data"]), &got))
			assert.Equal(t, model.OFREPSSEEvent{
				Type:         model.OFREPSSEEventTypeRefetchEvaluation,
				LastModified: got.LastModified,
			}, got)
			assert.GreaterOrEqual(t, got.LastModified, before.Unix())
			assert.NotContains(t, fields["data"], "flag-", "the flag diff must not be sent")
		})
	}
}

func TestSSEService_Close(t *testing.T) {
	sseService := stream.NewSSEService()
	sseService.Close()
}

func TestSSEService_Comments(t *testing.T) {
	tests := []struct {
		name              string
		query             string
		heartbeatInterval time.Duration
		wantStatus        int
		wantConnected     bool
		wantHeartbeat     bool
	}{
		{
			name:              "connected comment is the first bytes of the body",
			query:             "?stream=flagsetA",
			heartbeatInterval: 0,
			wantStatus:        http.StatusOK,
			wantConnected:     true,
			wantHeartbeat:     false,
		},
		{
			name:              "heartbeat comments are sent periodically",
			query:             "?stream=flagsetA",
			heartbeatInterval: 50 * time.Millisecond,
			wantStatus:        http.StatusOK,
			wantConnected:     true,
			wantHeartbeat:     true,
		},
		{
			name:              "negative interval disables the heartbeat",
			query:             "?stream=flagsetA",
			heartbeatInterval: -1,
			wantStatus:        http.StatusOK,
			wantConnected:     true,
			wantHeartbeat:     false,
		},
		{
			name:              "no connected comment on an error response",
			query:             "",
			heartbeatInterval: 50 * time.Millisecond,
			wantStatus:        http.StatusInternalServerError,
			wantConnected:     false,
			wantHeartbeat:     false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// The body is read until this timeout, it leaves time for several heartbeats.
			ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
			defer cancel()
			sseService := stream.NewSSEService(stream.WithSSEHeartbeatInterval(tt.heartbeatInterval))
			defer sseService.Close()

			srv := httptest.NewServer(http.HandlerFunc(sseService.ServeHTTP))
			defer srv.Close()
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+tt.query, nil)
			require.NoError(t, err)
			resp, err := http.DefaultClient.Do(req)
			require.NoError(t, err)
			defer resp.Body.Close()
			require.Equal(t, tt.wantStatus, resp.StatusCode)

			lines := readLines(resp.Body)
			if tt.wantConnected {
				// No event is broadcast: the first bytes of the body must be the connection comment,
				// otherwise some browsers (e.g. Firefox) never fire the EventSource "open" event.
				require.GreaterOrEqual(t, len(lines), 2)
				assert.Equal(t, ": connected\n", lines[0])
				assert.Equal(t, "\n", lines[1], "the comment must be terminated by a blank line")
			} else {
				assert.NotContains(t, lines, ": connected\n")
			}
			heartbeats := countLine(lines, ": heartbeat\n")
			if tt.wantHeartbeat {
				assert.GreaterOrEqual(t, heartbeats, 2, "should receive heartbeats before the timeout")
			} else {
				assert.Zero(t, heartbeats)
			}
		})
	}
}

// deadlineRecorder records the write deadlines set on an SSE response.
type deadlineRecorder struct {
	*httptest.ResponseRecorder
	mu        sync.Mutex
	deadlines []time.Duration
}

func (w *deadlineRecorder) SetWriteDeadline(deadline time.Time) error {
	if !deadline.IsZero() {
		w.mu.Lock()
		defer w.mu.Unlock()
		w.deadlines = append(w.deadlines, time.Until(deadline))
	}
	return nil
}

func TestSSEService_WriteTimeout(t *testing.T) {
	tests := []struct {
		name string
		opts []stream.Option
		want time.Duration
	}{
		{name: "default", want: 10 * time.Second},
		{name: "set", opts: []stream.Option{stream.WithWriteTimeout(3 * time.Second)}, want: 3 * time.Second},
		{name: "zero keeps the default", opts: []stream.Option{stream.WithWriteTimeout(0)}, want: 10 * time.Second},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sseService := stream.NewSSEService(append(tt.opts, stream.WithSSEHeartbeatInterval(0))...)
			defer sseService.Close()

			ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
			defer cancel()
			w := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
			req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/?stream=flagsetA", nil)
			sseService.ServeHTTP(w, req)

			w.mu.Lock()
			defer w.mu.Unlock()
			require.NotEmpty(t, w.deadlines, "a write deadline should be set")
			for _, d := range w.deadlines {
				assert.InDelta(t, tt.want, d, float64(time.Second))
			}
		})
	}
}

// noHijackWriter exposes Flush and SetWriteDeadline, but not Hijack.
type noHijackWriter struct{ http.ResponseWriter }

func (w noHijackWriter) Flush() { _ = http.NewResponseController(w.ResponseWriter).Flush() }

func (w noHijackWriter) SetWriteDeadline(deadline time.Time) error {
	return http.NewResponseController(w.ResponseWriter).SetWriteDeadline(deadline)
}

func TestSSEService_StreamOutlivesServerWriteTimeout(t *testing.T) {
	tests := []struct {
		name       string
		protoMajor int
		noHijack   bool
	}{
		{name: "HTTP/1.1", protoMajor: 1},
		{name: "HTTP/1.1 writer that cannot be taken over", protoMajor: 1, noHijack: true},
		{name: "HTTP/2", protoMajor: 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			sseService := stream.NewSSEService(
				stream.WithSSEHeartbeatInterval(300*time.Millisecond),
				stream.WithWriteTimeout(100*time.Millisecond),
			)
			defer sseService.Close()

			handler := sseService.ServeHTTP
			if tt.noHijack {
				handler = func(w http.ResponseWriter, r *http.Request) {
					sseService.ServeHTTP(noHijackWriter{w}, r)
				}
			}
			srv := httptest.NewUnstartedServer(http.HandlerFunc(handler))
			srv.Config.WriteTimeout = 200 * time.Millisecond
			srv.EnableHTTP2 = tt.protoMajor == 2
			srv.StartTLS()
			defer srv.Close()

			req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"?stream=flagsetA", nil)
			require.NoError(t, err)
			resp, err := srv.Client().Do(req)
			require.NoError(t, err)
			defer resp.Body.Close()
			require.Equal(t, tt.protoMajor, resp.ProtoMajor)
			require.Equal(t, http.StatusOK, resp.StatusCode)

			// A full interval between heartbeats exceeds both write timeouts.
			// HTTP/2 resets the stream if a deadline is left active while idle.
			reader := bufio.NewReader(resp.Body)
			for _, want := range []string{": connected\n", "\n", ": heartbeat\n", "\n", ": heartbeat\n", "\n"} {
				line, err := reader.ReadString('\n')
				require.NoError(t, err)
				require.Equal(t, want, line)
			}
		})
	}
}

// readLines reads the body line by line until it ends or the request times out.
func readLines(body io.Reader) []string {
	var lines []string
	reader := bufio.NewReader(body)
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return lines
		}
		lines = append(lines, line)
	}
}

func countLine(lines []string, want string) int {
	count := 0
	for _, line := range lines {
		if line == want {
			count++
		}
	}
	return count
}

// TestSSEService_SubscriberNotReading checks that a client that stops reading its stream does not
// hold back the other clients of the same stream, even once more events are published than a
// subscriber can queue: the other clients still receive every event and new clients can connect.
func TestSSEService_SubscriberNotReading(t *testing.T) {
	tests := []struct {
		name   string
		events int
	}{
		{name: "fewer events than a subscriber can queue", events: 10},
		{name: "more events than a subscriber can queue", events: 200},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sseService := stream.NewSSEService(
				stream.WithSSEHeartbeatInterval(0),
				stream.WithWriteTimeout(100*time.Millisecond),
			)
			defer sseService.Close()
			l := &pipeListener{conns: make(chan net.Conn), closed: make(chan struct{})}
			srv := &http.Server{Handler: http.HandlerFunc(sseService.ServeHTTP), ReadHeaderTimeout: 5 * time.Second}
			go func() { _ = srv.Serve(l) }()
			defer func() { _ = srv.Close() }()
			deadline := time.Now().Add(5 * time.Second)

			// The client that stops reading subscribes first, so each event is sent to it first.
			stuck := l.dial(t)
			require.NoError(t, stuck.SetDeadline(deadline))
			_, err := subscribe(stuck, "flagsetA")
			require.NoError(t, err)

			other := l.dial(t)
			require.NoError(t, other.SetDeadline(deadline))
			reader, err := subscribe(other, "flagsetA")
			require.NoError(t, err)

			for range tt.events {
				require.NoError(t, sseService.BroadcastFlagChanges("flagsetA", notifier.DiffCache{}))
			}
			for received := 0; received < tt.events; {
				line, err := reader.ReadString('\n')
				require.NoError(t, err, "the other client received %d of %d events", received, tt.events)
				if line == "event: message\n" {
					received++
				}
			}

			newClient := l.dial(t)
			require.NoError(t, newClient.SetDeadline(time.Now().Add(2*time.Second)))
			_, err = subscribe(newClient, "flagsetA")
			require.NoError(t, err, "a new client should be able to subscribe")
		})
	}
}

// pipeListener hands the server end of in-memory pipes to an http.Server. A pipe has no buffer:
// a write blocks until the client reads it, whatever the OS socket buffers are.
type pipeListener struct {
	conns  chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *pipeListener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

func (l *pipeListener) Addr() net.Addr { return &net.UnixAddr{Name: "pipe", Net: "pipe"} }

// dial returns the client end of a new connection to the server.
func (l *pipeListener) dial(t *testing.T) net.Conn {
	t.Helper()
	client, server := net.Pipe()
	l.conns <- server
	t.Cleanup(func() { _ = client.Close() })
	return client
}

// subscribe sends an SSE request on conn and reads the response until the connected comment,
// which is sent once the client is subscribed to the stream.
func subscribe(conn net.Conn, streamID string) (*bufio.Reader, error) {
	request := "GET /?stream=" + streamID + " HTTP/1.1\r\nHost: pipe\r\n\r\n"
	if _, err := io.WriteString(conn, request); err != nil {
		return nil, err
	}
	reader := bufio.NewReader(conn)
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return nil, err
		}
		if line == ": connected\n" {
			return reader, nil
		}
	}
}

// TestSSEService_StreamEndsWhenClientIsGone checks that a stream ends as soon as its client closes
// the connection, whatever the request announced or the client sent after it.
func TestSSEService_StreamEndsWhenClientIsGone(t *testing.T) {
	tests := []struct {
		name         string
		protocol     string
		headers      string
		afterHeaders string
	}{
		{name: "no body", protocol: "HTTP/1.1"},
		{name: "HTTP/1.0", protocol: "HTTP/1.0"},
		{name: "body that is never sent", protocol: "HTTP/1.1", headers: "Content-Length: 300000\r\n"},
		{
			name:     "body waiting for a 100 Continue",
			protocol: "HTTP/1.1",
			headers:  "Content-Length: 10\r\nExpect: 100-continue\r\n",
		},
		{name: "byte sent after the request", protocol: "HTTP/1.1", afterHeaders: "X"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Without heartbeats nothing is written once the stream is open, so no failed write ends it.
			sseService := stream.NewSSEService(stream.WithSSEHeartbeatInterval(0))
			served := make(chan struct{})
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				defer close(served)
				sseService.ServeHTTP(w, r)
			}))
			defer srv.Close()
			// Runs first: closing the server waits for the streams still open.
			defer sseService.Close()

			conn, err := net.Dial("tcp", srv.Listener.Addr().String())
			require.NoError(t, err)
			defer func() { _ = conn.Close() }()
			require.NoError(t, conn.SetDeadline(time.Now().Add(5*time.Second)))
			_, err = io.WriteString(conn, "GET /?stream=flagsetA "+tt.protocol+"\r\nHost: localhost\r\n"+tt.headers+"\r\n")
			require.NoError(t, err)
			reader := bufio.NewReader(conn)
			statusLine, err := reader.ReadString('\n')
			require.NoError(t, err)
			assert.Equal(t, tt.protocol+" 200 OK\r\n", statusLine)
			for line := ""; line != ": connected\n"; {
				line, err = reader.ReadString('\n')
				require.NoError(t, err)
			}
			_, err = io.WriteString(conn, tt.afterHeaders)
			require.NoError(t, err)

			select {
			case <-served:
				t.Fatal("the stream should stay open while its client is connected")
			case <-time.After(100 * time.Millisecond):
			}
			require.NoError(t, conn.Close())
			select {
			case <-served:
			case <-time.After(5 * time.Second):
				t.Fatal("the stream is still open after its client is gone")
			}
		})
	}
}
