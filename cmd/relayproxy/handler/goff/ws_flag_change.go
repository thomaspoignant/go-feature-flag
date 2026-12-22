package controller

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"github.com/labstack/echo/v5"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/service"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/service/stream"
	"go.uber.org/zap"
)

// threadSafeConn serializes all writes to a single websocket connection.
// gorilla/websocket only supports one concurrent writer, and both the ping
// loop and the flag-change broadcast write to the same connection. Without
// this guard the relay proxy panics with "concurrent write to websocket
// connection" (see issue #5463).
type threadSafeConn struct {
	conn *websocket.Conn
	mu   sync.Mutex
	// writeTimeout bounds each write; stream.DefaultWriteTimeout when <= 0.
	writeTimeout time.Duration
}

// WriteJSON satisfies stream.WebsocketConnector (used by BroadcastFlagChanges).
func (c *threadSafeConn) WriteJSON(v any) error {
	return c.write(func() error { return c.conn.WriteJSON(v) })
}

// ping sends a ping control message to the client.
func (c *threadSafeConn) ping() error {
	return c.write(func() error { return c.conn.WriteMessage(websocket.PingMessage, nil) })
}

// write runs fn with a write deadline, so that a client that does not read its socket
// cannot block the writer. A failed write closes the connection, which also ends the
// handler's read loop.
func (c *threadSafeConn) write(fn func() error) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	timeout := c.writeTimeout
	if timeout <= 0 {
		timeout = stream.DefaultWriteTimeout
	}
	_ = c.conn.SetWriteDeadline(time.Now().Add(timeout))
	err := fn()
	if err != nil {
		_ = c.conn.Close()
	}
	return err
}

// NewWsFlagChange is the constructor to create a new controller to handle websocket
// request to be notified about flag changes.
func NewWsFlagChange(
	websocketService stream.WebsocketService,
	flagsetManager service.FlagsetManager,
	logger *zap.Logger,
) *WSFlagChange {
	return &WSFlagChange{
		websocketService: websocketService,
		flagsetManager:   flagsetManager,
		upgrader: websocket.Upgrader{
			CheckOrigin: func(_ *http.Request) bool {
				return true
			},
		},
		logger:       logger,
		pingInterval: defaultPingInterval,
	}
}

// defaultPingInterval is how often a keep-alive ping is sent to the client.
const defaultPingInterval = 1 * time.Second

// maxClientMessageSize caps, in bytes, a message received from a client (all its fragments).
// Clients have nothing to send on this endpoint but control frames (125 bytes at most).
const maxClientMessageSize = 4096

// WSFlagChange is the implementation of the controller
type WSFlagChange struct {
	websocketService stream.WebsocketService
	flagsetManager   service.FlagsetManager
	upgrader         websocket.Upgrader
	logger           *zap.Logger
	// pingInterval is the keep-alive ping period; defaults to defaultPingInterval.
	pingInterval time.Duration
}

// Handler is the entry point for the websocket endpoint to get notified when a flag has been edited
// @Summary      Websocket endpoint to be notified about flag changes
// @Tags         GO Feature Flag Evaluation Stream API
// @Deprecated
// @Description  Deprecated: use /stream/v1/ws/flag/change instead. This endpoint
// @Description  is a websocket endpoint to be notified about flag changes; every
// @Description  change pushes a notifier.DiffCache message to the client.
// @Description  When disableFlagDetailsInStream is true, values are empty objects.
// @Produce      json
// @Accept       json
// @Param        apiKey query string false "apiKey to authorize the connection to the relay proxy"
// @Success      200  {object} notifier.DiffCache "Success"
// @Failure      400  {object} modeldocs.HTTPErrorDoc "Bad Request"
// @Failure      401  {object} modeldocs.HTTPErrorDoc "Unauthorized"
// @Failure      500  {object} modeldocs.HTTPErrorDoc "Internal server error"
// @Router       /ws/v1/flag/change [get]
func (f *WSFlagChange) LegacyHandler(c *echo.Context) error {
	// This handler is deprecated and we keep it for the documentation.
	return f.Handler(c)
}

// Handler is the entry point for the websocket endpoint to get notified when a flag has been edited
// @Summary      Websocket endpoint to be notified about flag changes
// @Tags         GO Feature Flag Evaluation Stream API
// @Description  This endpoint is a websocket endpoint to be notified about flag changes;
// @Description  every change pushes a notifier.DiffCache message to the client.
// @Description  When disableFlagDetailsInStream is true, values are empty objects.
// @Produce      json
// @Accept       json
// @Param        apiKey query string false "apiKey to authorize the connection to the relay proxy"
// @Success      200  {object} notifier.DiffCache "Success"
// @Failure      400  {object} modeldocs.HTTPErrorDoc "Bad Request"
// @Failure      401  {object} modeldocs.HTTPErrorDoc "Unauthorized"
// @Failure      500  {object} modeldocs.HTTPErrorDoc "Internal server error"
// @Router       /stream/v1/ws/flag/change [get]
func (f *WSFlagChange) Handler(c *echo.Context) error {
	// The flagset is resolved before the upgrade, so a failure is a plain HTTP error.
	flagsetName, err := f.flagsetManager.FlagSetName(c.QueryParam("apiKey"))
	if err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, err.Error())
	}

	conn, err := f.upgrader.Upgrade(c.Response(), c.Request(), nil)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()

	// Wrap the connection so that all writes (ping loop + flag-change broadcast)
	// are serialized through a single mutex. gorilla/websocket only supports one
	// concurrent writer.
	safeConn := &threadSafeConn{conn: conn, writeTimeout: f.websocketService.WriteTimeout()}

	f.websocketService.Register(safeConn, flagsetName)
	defer f.websocketService.Deregister(safeConn)
	f.logger.Debug("registering new websocket connection", zap.Any("connection", conn))

	// Create context for cancellation
	ctx, cancel := context.WithCancel(c.Request().Context())
	defer cancel()

	// Start the ping pong loop
	go f.pingPongLoop(ctx, safeConn)

	const readDeadline = 60 * time.Second

	// ReadMessage holds a whole message in memory: past the limit the read fails and the
	// connection is closed.
	conn.SetReadLimit(maxClientMessageSize)

	conn.SetPongHandler(func(string) error {
		_ = conn.SetReadDeadline(time.Now().Add(readDeadline))
		return nil
	})

	_ = conn.SetReadDeadline(time.Now().Add(readDeadline))
	for {
		// ReadMessage is needed to process control messages like pongs and close messages.
		if _, _, err := conn.ReadMessage(); err != nil {
			f.logger.Debug(
				"closing websocket connection",
				zap.Error(err),
				zap.Any("connection", conn),
			)
			return nil
		}
	}
}

// pingPongLoop is a keep-alive call to the client.
// It calls the client to ensure that the connection is still active.
// If the ping is not working we are closing the session.
func (f *WSFlagChange) pingPongLoop(ctx context.Context, conn *threadSafeConn) {
	// Ping interval duration (fall back to the default for a zero-valued struct
	// so time.NewTicker never panics on a non-positive duration).
	pingInterval := f.pingInterval
	if pingInterval <= 0 {
		pingInterval = defaultPingInterval
	}
	// Create a ticker to send pings at regular intervals
	ticker := time.NewTicker(pingInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			// Send a ping message to the client
			err := conn.ping()
			if err != nil {
				f.logger.Debug(
					"closing websocket connection",
					zap.Error(err),
					zap.Any("connection", conn),
				)
				return
			}
		case <-ctx.Done():
			f.logger.Debug("stopping ping pong loop")
			return
		}
	}
}
