package controller_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/labstack/echo/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	controller "github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/handler/goff"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/service/stream"
	"github.com/thomaspoignant/go-feature-flag/modules/core/flag"
	"github.com/thomaspoignant/go-feature-flag/modules/core/testutils/testconvert"
	"github.com/thomaspoignant/go-feature-flag/notifier"
	"go.uber.org/zap"
)

// defaultFlagsetMgr is a flagset manager in default mode (no flagsets configured).
var defaultFlagsetMgr = &mockFlagsetManagerSSE{flagsetName: "default", isDefault: true}

func Test_websocket_flag_change(t *testing.T) {
	tests := []struct {
		name       string
		flagChange notifier.DiffCache
	}{
		{
			name: "Update 1 flag",
			flagChange: notifier.DiffCache{
				Deleted: nil,
				Added:   nil,
				Updated: map[string]notifier.DiffUpdated{
					"my-flag": {
						Before: &flag.InternalFlag{
							Variations: &map[string]*any{
								"A": testconvert.Interface(true),
								"B": testconvert.Interface(false),
							},
							DefaultRule: &flag.Rule{
								VariationResult: testconvert.String("A"),
							},
						},
						After: &flag.InternalFlag{
							Variations: &map[string]*any{
								"A": testconvert.Interface(true),
								"B": testconvert.Interface(false),
							},
							DefaultRule: &flag.Rule{
								VariationResult: testconvert.String("B"),
							},
						},
					},
				},
			},
		},
		{
			name: "Update remove and add flag at the same time",
			flagChange: notifier.DiffCache{
				Deleted: map[string]flag.Flag{
					"flag-1": &flag.InternalFlag{
						Variations: &map[string]*any{
							"A": testconvert.Interface(true),
							"B": testconvert.Interface(false),
						},
						DefaultRule: &flag.Rule{
							VariationResult: testconvert.String("A"),
						},
					},
				},
				Added: map[string]flag.Flag{
					"flag-2": &flag.InternalFlag{
						Variations: &map[string]*any{
							"A": testconvert.Interface(true),
							"B": testconvert.Interface(false),
						},
						DefaultRule: &flag.Rule{
							VariationResult: testconvert.String("A"),
						},
					},
				},
				Updated: map[string]notifier.DiffUpdated{
					"my-flag": {
						Before: &flag.InternalFlag{
							Variations: &map[string]*any{
								"A": testconvert.Interface(true),
								"B": testconvert.Interface(false),
							},
							DefaultRule: &flag.Rule{
								VariationResult: testconvert.String("A"),
							},
						},
						After: &flag.InternalFlag{
							Variations: &map[string]*any{
								"A": testconvert.Interface(true),
								"B": testconvert.Interface(false),
							},
							DefaultRule: &flag.Rule{
								VariationResult: testconvert.String("B"),
							},
						},
					},
				},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Create context with timeout for the entire test
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()

			websocketService := stream.NewWebsocketService()
			defer func() {
				websocketService.Close()
				// Wait for cleanup to complete to avoid leaking goroutines in tests.
				if err := websocketService.WaitForCleanup(5 * time.Second); err != nil {
					t.Errorf("websocket service cleanup failed: %v", err)
				}
			}()

			log := zap.L()
			ctrl := controller.NewWsFlagChange(websocketService, defaultFlagsetMgr, log)

			e := echo.New()
			e.GET("/ws/v1/flag/change", ctrl.Handler)
			testServer := httptest.NewServer(e)
			defer testServer.Close()

			url := "ws" + strings.TrimPrefix(testServer.URL, "http") + "/ws/v1/flag/change"

			// Create websocket connection with timeout
			dialer := &websocket.Dialer{
				HandshakeTimeout: 10 * time.Second,
			}
			ws, _, err := dialer.DialContext(ctx, url, nil)
			if err != nil {
				t.Fatalf("Failed to connect to WebSocket: %v", err)
			}
			defer func() {
				ws.SetWriteDeadline(time.Now().Add(5 * time.Second))
				_ = ws.Close()
			}()

			// Set read deadline to prevent hanging
			err = ws.SetReadDeadline(time.Now().Add(10 * time.Second))
			require.NoError(t, err)

			// Wait a short time to ensure WebSocket registration is complete
			// This prevents the race condition where BroadcastFlagChanges is called
			// before the WebSocket connection is fully registered in the service
			time.Sleep(100 * time.Millisecond)

			// Broadcast the flag change
			websocketService.BroadcastFlagChanges("default", tt.flagChange)

			// Read message with timeout
			_, receivedMessage, err := ws.ReadMessage()
			require.NoError(t, err)

			expectedMessage, err := json.Marshal(tt.flagChange)
			require.NoError(t, err)
			assert.JSONEq(t, string(expectedMessage), string(receivedMessage))
		})
	}
}

// broadcastUntilRegistered broadcasts until the client confirms receipt of a
// message (signalled on firstMsg), which proves the connection is in the
// service's client map. This replaces a fixed sleep, which is fragile on loaded
// CI runners: if broadcasts fire before Register() completes they hit an empty
// map and the test passes vacuously without exercising the write path.
func broadcastUntilRegistered(
	t *testing.T,
	svc stream.WebsocketService,
	diff notifier.DiffCache,
	firstMsg <-chan struct{},
) {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		svc.BroadcastFlagChanges("default", diff)
		select {
		case <-firstMsg:
			return
		case <-deadline:
			t.Fatal("connection never registered: no broadcast reached the client")
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// Test_websocket_concurrent_writes is a regression test for issue #5463.
// The ping loop and the flag-change broadcast both write to the same websocket
// connection. Without synchronization gorilla/websocket panics with
// "concurrent write to websocket connection" and crashes the relay proxy.
// Run with -race to surface the data race if the writes are not serialized.
func Test_websocket_concurrent_writes(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	websocketService := stream.NewWebsocketService()
	defer func() {
		websocketService.Close()
		if err := websocketService.WaitForCleanup(5 * time.Second); err != nil {
			t.Errorf("websocket service cleanup failed: %v", err)
		}
	}()

	ctrl := controller.NewWsFlagChange(websocketService, defaultFlagsetMgr, zap.L())

	e := echo.New()
	e.GET("/ws/v1/flag/change", ctrl.Handler)
	testServer := httptest.NewServer(e)
	defer testServer.Close()

	url := "ws" + strings.TrimPrefix(testServer.URL, "http") + "/ws/v1/flag/change"

	dialer := &websocket.Dialer{HandshakeTimeout: 10 * time.Second}
	ws, _, err := dialer.DialContext(ctx, url, nil)
	if err != nil {
		t.Fatalf("Failed to connect to WebSocket: %v", err)
	}
	defer func() {
		_ = ws.SetWriteDeadline(time.Now().Add(5 * time.Second))
		_ = ws.Close()
	}()

	// Drain incoming messages so the server-side writes can make progress, and
	// signal the first one so we know the connection is registered.
	clientDone := make(chan struct{})
	firstMsg := make(chan struct{}, 1)
	go func() {
		defer close(clientDone)
		first := true
		for {
			if _, _, err := ws.ReadMessage(); err != nil {
				return
			}
			if first {
				first = false
				firstMsg <- struct{}{}
			}
		}
	}()

	diff := notifier.DiffCache{
		Updated: map[string]notifier.DiffUpdated{
			"my-flag": {
				Before: &flag.InternalFlag{
					DefaultRule: &flag.Rule{VariationResult: testconvert.String("A")},
				},
				After: &flag.InternalFlag{
					DefaultRule: &flag.Rule{VariationResult: testconvert.String("B")},
				},
			},
		},
	}

	// Confirm the connection is registered before the flood; a fixed sleep is
	// fragile on loaded CI runners (see broadcastUntilRegistered).
	broadcastUntilRegistered(t, websocketService, diff, firstMsg)

	// Fire many broadcasts concurrently while the 1s ping loop is running.
	// This reproduces both concurrency vectors: broadcast vs ping and
	// broadcast vs broadcast (BroadcastFlagChanges only holds an RLock).
	const broadcasters = 8
	const broadcastsEach = 50
	var wg sync.WaitGroup
	for range broadcasters {
		wg.Go(func() {
			for range broadcastsEach {
				websocketService.BroadcastFlagChanges("default", diff)
			}
		})
	}
	wg.Wait()

	// Close the connection and make sure the client goroutine stops.
	_ = ws.Close()
	select {
	case <-clientDone:
	case <-time.After(5 * time.Second):
		t.Fatal("client read loop did not stop")
	}
}

// Test_websocket_legacy_handler verifies the deprecated LegacyHandler endpoint
// still delegates to Handler and pushes flag changes to the client.
func Test_websocket_legacy_handler(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	websocketService := stream.NewWebsocketService()
	defer func() {
		websocketService.Close()
		if err := websocketService.WaitForCleanup(5 * time.Second); err != nil {
			t.Errorf("websocket service cleanup failed: %v", err)
		}
	}()

	ctrl := controller.NewWsFlagChange(websocketService, defaultFlagsetMgr, zap.L())

	e := echo.New()
	e.GET("/ws/v1/flag/change", ctrl.LegacyHandler)
	testServer := httptest.NewServer(e)
	defer testServer.Close()

	url := "ws" + strings.TrimPrefix(testServer.URL, "http") + "/ws/v1/flag/change"
	dialer := &websocket.Dialer{HandshakeTimeout: 10 * time.Second}
	ws, _, err := dialer.DialContext(ctx, url, nil)
	if err != nil {
		t.Fatalf("Failed to connect to WebSocket: %v", err)
	}
	defer func() { _ = ws.Close() }()
	require.NoError(t, ws.SetReadDeadline(time.Now().Add(10*time.Second)))

	time.Sleep(100 * time.Millisecond)

	diff := notifier.DiffCache{
		Updated: map[string]notifier.DiffUpdated{
			"my-flag": {
				Before: &flag.InternalFlag{
					DefaultRule: &flag.Rule{VariationResult: testconvert.String("A")},
				},
				After: &flag.InternalFlag{
					DefaultRule: &flag.Rule{VariationResult: testconvert.String("B")},
				},
			},
		},
	}
	websocketService.BroadcastFlagChanges("default", diff)

	_, received, err := ws.ReadMessage()
	require.NoError(t, err)
	expected, err := json.Marshal(diff)
	require.NoError(t, err)
	assert.JSONEq(t, string(expected), string(received))
}

// Test_websocket_flagset_scoping verifies that, with flagsets, a client is
// registered on the flagset of its API key and only receives its changes.
func Test_websocket_flagset_scoping(t *testing.T) {
	tests := []struct {
		name    string
		handler func(*controller.WSFlagChange) echo.HandlerFunc
	}{
		{
			name:    "handler",
			handler: func(c *controller.WSFlagChange) echo.HandlerFunc { return c.Handler },
		},
		{
			name:    "legacy handler",
			handler: func(c *controller.WSFlagChange) echo.HandlerFunc { return c.LegacyHandler },
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()

			websocketService := stream.NewWebsocketService()
			defer websocketService.Close()

			flagsetMgr := &mockFlagsetManagerSSE{flagsetName: "flagsetA", isDefault: false}
			ctrl := controller.NewWsFlagChange(websocketService, flagsetMgr, zap.NewNop())

			e := echo.New()
			e.GET("/ws", tt.handler(ctrl))
			testServer := httptest.NewServer(e)
			defer testServer.Close()

			url := "ws" + strings.TrimPrefix(testServer.URL, "http") + "/ws?apiKey=key-a"
			ws, _, err := websocket.DefaultDialer.DialContext(ctx, url, nil)
			require.NoError(t, err)
			defer func() { _ = ws.Close() }()

			msgs := make(chan string, 64)
			go func() {
				defer close(msgs)
				for {
					_, msg, err := ws.ReadMessage()
					if err != nil {
						return
					}
					msgs <- string(msg)
				}
			}()

			diff := func(flagName string) notifier.DiffCache {
				return notifier.DiffCache{Added: map[string]flag.Flag{flagName: &flag.InternalFlag{}}}
			}

			// Broadcast until a message is received, it proves the connection is registered.
			deadline := time.After(5 * time.Second)
			registered := false
			for !registered {
				websocketService.BroadcastFlagChanges("flagsetA", diff("probe-flag"))
				select {
				case <-msgs:
					registered = true
				case <-deadline:
					t.Fatal("connection never registered: no broadcast reached the client")
				case <-time.After(20 * time.Millisecond):
				}
			}

			// The connection is registered and the writes are ordered: if the flagsetB
			// broadcast reached the client, it would be read before the flagsetA one.
			websocketService.BroadcastFlagChanges("flagsetB", diff("wrong-flag"))
			websocketService.BroadcastFlagChanges("flagsetA", diff("right-flag"))
			for {
				select {
				case msg, ok := <-msgs:
					require.True(t, ok, "websocket connection closed before receiving the flag change")
					require.NotContains(t, msg, "wrong-flag")
					if strings.Contains(msg, "right-flag") {
						return
					}
				case <-deadline:
					t.Fatal("the flagsetA broadcast never reached the client")
				}
			}
		})
	}
}

// Test_websocket_flagset_not_resolved verifies that the connection is rejected
// before the websocket upgrade when no flagset can be resolved from the API key.
func Test_websocket_flagset_not_resolved(t *testing.T) {
	tests := []struct {
		name    string
		handler func(*controller.WSFlagChange) echo.HandlerFunc
		query   string
	}{
		{
			name:    "handler: no apiKey",
			handler: func(c *controller.WSFlagChange) echo.HandlerFunc { return c.Handler },
		},
		{
			name:    "handler: apiKey not associated to a flagset",
			handler: func(c *controller.WSFlagChange) echo.HandlerFunc { return c.Handler },
			query:   "?apiKey=unknown",
		},
		{
			name:    "legacy handler: no apiKey",
			handler: func(c *controller.WSFlagChange) echo.HandlerFunc { return c.LegacyHandler },
		},
		{
			name:    "legacy handler: apiKey not associated to a flagset",
			handler: func(c *controller.WSFlagChange) echo.HandlerFunc { return c.LegacyHandler },
			query:   "?apiKey=unknown",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			websocketService := stream.NewWebsocketService()
			defer websocketService.Close()

			flagsetMgr := &mockFlagsetManagerSSE{
				isDefault: false,
				err:       errors.New("no flag set associated to the API key"),
			}
			ctrl := controller.NewWsFlagChange(websocketService, flagsetMgr, zap.NewNop())

			e := echo.New()
			e.GET("/ws", tt.handler(ctrl))
			testServer := httptest.NewServer(e)
			defer testServer.Close()

			url := "ws" + strings.TrimPrefix(testServer.URL, "http") + "/ws" + tt.query
			ws, resp, err := websocket.DefaultDialer.Dial(url, nil)
			if ws != nil {
				_ = ws.Close()
			}
			require.ErrorIs(t, err, websocket.ErrBadHandshake)
			defer func() { _ = resp.Body.Close() }()
			assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
		})
	}
}

// Observe the handler's deferred Deregister when its read loop exits after a failed write.
type observedWebsocketService struct {
	stream.WebsocketService
	deregistered chan struct{}
}

func (s *observedWebsocketService) Deregister(c stream.WebsocketConnector) {
	s.WebsocketService.Deregister(c)
	close(s.deregistered)
}

// Test_websocket_write_timeout_from_service checks that a blocked broadcast returns
// and the handler drops the client using the service's write timeout.
func Test_websocket_write_timeout_from_service(t *testing.T) {
	tests := []struct {
		name         string
		writeTimeout time.Duration
		maxDuration  time.Duration
	}{
		{name: "a client that does not read is dropped after the write timeout", writeTimeout: 200 * time.Millisecond, maxDuration: 5 * time.Second},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			websocketService := &observedWebsocketService{
				WebsocketService: stream.NewWebsocketService(stream.WithWriteTimeout(tt.writeTimeout)),
				deregistered:     make(chan struct{}),
			}
			defer websocketService.Close()
			ctrl := controller.NewWsFlagChange(websocketService, defaultFlagsetMgr, zap.NewNop())

			e := echo.New()
			e.GET("/ws", ctrl.Handler)
			testServer := httptest.NewServer(e)
			defer testServer.Close()

			url := "ws" + strings.TrimPrefix(testServer.URL, "http") + "/ws"
			ws, _, err := websocket.DefaultDialer.Dial(url, nil)
			require.NoError(t, err)
			defer func() { _ = ws.Close() }()
			// The client reads one message, which proves the connection is registered, then stops reading.
			firstMsg := make(chan struct{})
			go func() {
				if _, _, err := ws.ReadMessage(); err == nil {
					close(firstMsg)
				}
			}()
			broadcastUntilRegistered(t, websocketService, notifier.DiffCache{}, firstMsg)

			// The change is larger than what the socket buffers can hold.
			large := testconvert.Interface(strings.Repeat("x", 32<<20))
			diff := notifier.DiffCache{Added: map[string]flag.Flag{
				"large": &flag.InternalFlag{Variations: &map[string]*any{"value": large}},
			}}
			done := make(chan struct{})
			go func() {
				websocketService.BroadcastFlagChanges("default", diff)
				close(done)
			}()
			deadline := time.After(tt.maxDuration)
			select {
			case <-done:
			case <-deadline:
				t.Fatal("the broadcast to a client that does not read was not bounded by the write timeout")
			}
			select {
			case <-websocketService.deregistered:
			case <-deadline:
				t.Fatal("the handler did not deregister the client after the write timeout")
			}
		})
	}
}

// Test_websocket_client_message_size_limit checks that the size of a message coming from a client
// is bounded: a small message is ignored and the connection stays open, while a message whose
// fragments add up to more than the read limit ends the connection with a "message too big" close.
func Test_websocket_client_message_size_limit(t *testing.T) {
	const fragmentSize = 1024
	// Windows error codes of a read on a connection closed by the other side, the same two as in
	// net/http. The syscall package only defines them on Windows.
	const wsaConnAborted, wsaConnReset = syscall.Errno(10053), syscall.Errno(10054)
	tests := []struct {
		name      string
		size      int
		wantClose bool
		// mayReset also accepts a connection reset as the end of the connection.
		mayReset bool
	}{
		{name: "small message is ignored", size: fragmentSize, wantClose: false},
		{name: "message at the limit (4 KiB) is accepted", size: 4 * fragmentSize, wantClose: false},
		// One byte over the limit, so the server has read the whole message when it closes. Unlike in
		// the next case, no reset can discard the close message.
		{name: "message just over the limit closes the connection", size: 4*fragmentSize + 1, wantClose: true},
		// The server closes without reading the rest of this message, which resets the connection.
		// On Windows the reset can discard the close message before the client reads it.
		{name: "fragmented message over the limit closes the connection", size: 64 * fragmentSize, wantClose: true, mayReset: runtime.GOOS == "windows"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()

			websocketService := stream.NewWebsocketService()
			defer websocketService.Close()
			ctrl := controller.NewWsFlagChange(websocketService, defaultFlagsetMgr, zap.NewNop())

			e := echo.New()
			e.GET("/ws", ctrl.Handler)
			testServer := httptest.NewServer(e)
			defer testServer.Close()

			url := "ws" + strings.TrimPrefix(testServer.URL, "http") + "/ws"
			// The client flushes a frame each time its write buffer is full, so a buffer of the
			// fragment size sends one frame per fragment.
			dialer := &websocket.Dialer{HandshakeTimeout: 10 * time.Second, WriteBufferSize: fragmentSize}
			ws, _, err := dialer.DialContext(ctx, url, nil)
			require.NoError(t, err)
			defer func() { _ = ws.Close() }()

			readErr := make(chan error, 1)
			go func() {
				for {
					if _, _, err := ws.ReadMessage(); err != nil {
						readErr <- err
						return
					}
				}
			}()

			// Past the limit the server stops reading, so the end of the message may not be
			// written: write errors are not checked.
			_ = ws.SetWriteDeadline(time.Now().Add(5 * time.Second))
			_ = ws.WriteMessage(websocket.BinaryMessage, make([]byte, tt.size))

			if !tt.wantClose {
				select {
				case err := <-readErr:
					t.Fatalf("connection closed after a small message: %v", err)
				case <-time.After(500 * time.Millisecond):
				}
				return
			}
			select {
			case err := <-readErr:
				if tt.mayReset && (errors.Is(err, wsaConnReset) || errors.Is(err, wsaConnAborted)) {
					return
				}
				assert.True(t, websocket.IsCloseError(err, websocket.CloseMessageTooBig),
					"expected a message too big close error, got: %v", err)
			case <-time.After(5 * time.Second):
				t.Fatal("connection still open after a message over the read limit")
			}
		})
	}
}
