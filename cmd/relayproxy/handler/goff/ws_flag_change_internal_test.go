package controller

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/service/stream"
	"go.uber.org/zap"
)

// newWSConnPair stands up a throwaway websocket server and returns the
// server-side and client-side *websocket.Conn so the unexported write paths
// (threadSafeConn / pingPongLoop) can be tested directly.
func newWSConnPair(t *testing.T) (server, client *websocket.Conn) {
	t.Helper()
	upgrader := websocket.Upgrader{}
	serverConnCh := make(chan *websocket.Conn, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		serverConnCh <- c
	}))
	t.Cleanup(srv.Close)

	url := "ws" + strings.TrimPrefix(srv.URL, "http")
	client, _, err := websocket.DefaultDialer.Dial(url, nil)
	require.NoError(t, err)
	server = <-serverConnCh
	t.Cleanup(func() {
		_ = client.Close()
		_ = server.Close()
	})
	return server, client
}

func Test_threadSafeConn_ping(t *testing.T) {
	server, client := newWSConnPair(t)

	pinged := make(chan struct{}, 1)
	client.SetPingHandler(func(string) error {
		select {
		case pinged <- struct{}{}:
		default:
		}
		return nil
	})
	// A reader is required for the client to process incoming control frames.
	go func() {
		for {
			if _, _, err := client.ReadMessage(); err != nil {
				return
			}
		}
	}()

	tc := &threadSafeConn{conn: server}

	// Happy path: the ping reaches the client.
	require.NoError(t, tc.ping())
	select {
	case <-pinged:
	case <-time.After(2 * time.Second):
		t.Fatal("client never received the ping")
	}

	// Error path: writing to a closed connection returns an error.
	_ = server.Close()
	assert.Error(t, tc.ping())
}

func Test_pingPongLoop_pings_then_stops_on_context(t *testing.T) {
	server, client := newWSConnPair(t)

	pinged := make(chan struct{}, 8)
	client.SetPingHandler(func(string) error {
		select {
		case pinged <- struct{}{}:
		default:
		}
		return nil
	})
	go func() {
		for {
			if _, _, err := client.ReadMessage(); err != nil {
				return
			}
		}
	}()

	f := NewWsFlagChange(stream.NewWebsocketService(), nil, zap.NewNop())
	f.pingInterval = 10 * time.Millisecond

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		f.pingPongLoop(ctx, &threadSafeConn{conn: server})
		close(done)
	}()

	select {
	case <-pinged:
	case <-time.After(2 * time.Second):
		t.Fatal("ping loop never sent a ping")
	}

	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("ping loop did not stop when the context was cancelled")
	}
}

func Test_pingPongLoop_stops_on_write_error(t *testing.T) {
	server, client := newWSConnPair(t)
	// Close both ends so the next write fails immediately.
	_ = client.Close()
	_ = server.Close()

	f := NewWsFlagChange(stream.NewWebsocketService(), nil, zap.NewNop())
	f.pingInterval = 5 * time.Millisecond

	done := make(chan struct{})
	go func() {
		f.pingPongLoop(context.Background(), &threadSafeConn{conn: server})
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("ping loop did not stop after a write error")
	}
}

// Test_pingPongLoop_zero_interval_uses_default ensures a zero-valued interval
// falls back to the default rather than panicking time.NewTicker.
func Test_pingPongLoop_zero_interval_uses_default(t *testing.T) {
	server, _ := newWSConnPair(t)

	f := NewWsFlagChange(stream.NewWebsocketService(), nil, zap.NewNop())
	f.pingInterval = 0 // force the fallback branch

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		f.pingPongLoop(ctx, &threadSafeConn{conn: server})
		close(done)
	}()

	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("ping loop did not start/stop with a zero interval")
	}
}

// pipeListener hands the server end of in-memory pipes to an http.Server.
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

// newWSPipePair is newWSConnPair over net.Pipe: the connection has no buffer, so a write blocks
// until the client reads, whatever the OS socket buffers are.
func newWSPipePair(t *testing.T) (server, client *websocket.Conn) {
	t.Helper()
	l := &pipeListener{conns: make(chan net.Conn), closed: make(chan struct{})}
	serverConnCh := make(chan *websocket.Conn, 1)
	srv := &http.Server{
		ReadHeaderTimeout: 5 * time.Second,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
			if err != nil {
				return
			}
			serverConnCh <- c
		}),
	}
	go func() { _ = srv.Serve(l) }()
	t.Cleanup(func() { _ = srv.Close() })

	dialer := websocket.Dialer{NetDialContext: func(context.Context, string, string) (net.Conn, error) {
		clientEnd, serverEnd := net.Pipe()
		l.conns <- serverEnd
		return clientEnd, nil
	}}
	client, resp, err := dialer.Dial("ws://pipe/", nil)
	require.NoError(t, err)
	_ = resp.Body.Close()
	server = <-serverConnCh
	t.Cleanup(func() {
		_ = client.Close()
		_ = server.Close()
	})
	return server, client
}

// Test_threadSafeConn_write_to_client_not_reading checks that a write to a client that does not
// read its socket fails after the write timeout instead of blocking, and that the connection is
// then closed so that the handler stops reading it.
func Test_threadSafeConn_write_to_client_not_reading(t *testing.T) {
	tests := []struct {
		name  string
		write func(tc *threadSafeConn) error
	}{
		{name: "WriteJSON", write: func(tc *threadSafeConn) error { return tc.WriteJSON("change") }},
		{name: "ping", write: func(tc *threadSafeConn) error { return tc.ping() }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server, _ := newWSPipePair(t) // the client never reads
			tc := &threadSafeConn{conn: server, writeTimeout: 200 * time.Millisecond}

			errCh := make(chan error, 1)
			go func() { errCh <- tt.write(tc) }()
			select {
			case err := <-errCh:
				assert.ErrorIs(t, err, os.ErrDeadlineExceeded)
			case <-time.After(5 * time.Second):
				_ = server.Close()
				t.Fatal("the write to a client that does not read never ended")
			}

			_ = server.NetConn().SetReadDeadline(time.Now().Add(100 * time.Millisecond))
			_, err := server.NetConn().Read(make([]byte, 1))
			assert.True(t, errors.Is(err, io.ErrClosedPipe), "the connection should be closed, got: %v", err)
		})
	}
}
