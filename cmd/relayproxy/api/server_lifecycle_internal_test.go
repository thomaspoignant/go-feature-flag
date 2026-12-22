package api

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/config"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/metric"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/service"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/service/stream"
	"github.com/thomaspoignant/go-feature-flag/cmdhelpers/retrieverconf"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

func Test_configureServer(t *testing.T) {
	server := &http.Server{}
	require.NoError(t, configureServer(server))
	assert.Equal(t, 45*time.Second, server.WriteTimeout)
	assert.Equal(t, 16<<10, server.MaxHeaderBytes)
}

// Test_SSEStream_OutlivesServerWriteTimeout checks that the write timeout of the HTTP servers does not
// cut the SSE streams, whatever middlewares wrap the response writer.
func Test_SSEStream_OutlivesServerWriteTimeout(t *testing.T) {
	tests := []struct {
		name     string
		logLevel zapcore.Level
	}{
		{name: "default middlewares", logLevel: zap.InfoLevel},
		{name: "with the body dump middleware (debug)", logLevel: zap.DebugLevel},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sseService := stream.NewSSEService(stream.WithSSEHeartbeatInterval(50 * time.Millisecond))
			defer sseService.Close()
			// same server as the one started by the relay proxy, with a write timeout short enough for a test.
			writeTimeout := 200 * time.Millisecond
			srv := newSSETestServer(t, tt.logLevel, sseService, writeTimeout)

			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			start := time.Now()
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/stream/v1/sse/flag/change", nil)
			require.NoError(t, err)
			resp, err := http.DefaultClient.Do(req)
			require.NoError(t, err)
			defer func() { _ = resp.Body.Close() }()
			require.Equal(t, http.StatusOK, resp.StatusCode)

			// reading stops at the first heartbeat received well after the write timeout of the server,
			// or earlier if the server closes the stream.
			heartbeatAfterTimeout := false
			scanner := bufio.NewScanner(resp.Body)
			for !heartbeatAfterTimeout && scanner.Scan() {
				heartbeatAfterTimeout = scanner.Text() == ": heartbeat" && time.Since(start) > 2*writeTimeout
			}
			require.NoError(t, scanner.Err())
			assert.True(t, heartbeatAfterTimeout, "should receive heartbeats after the write timeout")
		})
	}
}

// Test_SSEStream_EndsWhenClientIsGone checks that an SSE stream ends once its client has closed the
// connection, even when net/http no longer reads the connection, whatever middlewares wrap the
// response writer.
func Test_SSEStream_EndsWhenClientIsGone(t *testing.T) {
	tests := []struct {
		name     string
		logLevel zapcore.Level
	}{
		{name: "default middlewares", logLevel: zap.InfoLevel},
		{name: "with the body dump middleware (debug)", logLevel: zap.DebugLevel},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sseService := servedSSEService{
				SSEService: stream.NewSSEService(stream.WithSSEHeartbeatInterval(0)),
				served:     make(chan struct{}, 1),
			}
			defer sseService.Close()
			srv := newSSETestServer(t, tt.logLevel, sseService, writeTimeout)

			conn, err := net.Dial("tcp", srv.Listener.Addr().String())
			require.NoError(t, err)
			defer func() { _ = conn.Close() }()
			require.NoError(t, conn.SetDeadline(time.Now().Add(5*time.Second)))
			_, err = io.WriteString(conn, "GET /stream/v1/sse/flag/change HTTP/1.1\r\nHost: localhost\r\n\r\n")
			require.NoError(t, err)
			reader := bufio.NewReader(conn)
			for line := ""; line != ": connected\n"; {
				line, err = reader.ReadString('\n')
				require.NoError(t, err)
			}
			// net/http stops reading the connection once a byte follows the request.
			_, err = io.WriteString(conn, "X")
			require.NoError(t, err)

			select {
			case <-sseService.served:
				t.Fatal("the stream should stay open while its client is connected")
			case <-time.After(100 * time.Millisecond):
			}
			require.NoError(t, conn.Close())
			select {
			case <-sseService.served:
			case <-time.After(5 * time.Second):
				t.Fatal("the stream is still open after its client is gone")
			}
		})
	}
}

// servedSSEService signals each time it has finished serving an SSE request.
type servedSSEService struct {
	stream.SSEService
	served chan struct{}
}

func (s servedSSEService) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	defer func() { s.served <- struct{}{} }()
	s.SSEService.ServeHTTP(w, r)
}

// newSSETestServer starts the API server of the relay proxy, with all its middlewares, around
// sseService. Debug logs turn on the body dump middleware.
func newSSETestServer(
	t *testing.T, logLevel zapcore.Level, sseService stream.SSEService, writeTimeout time.Duration,
) *httptest.Server {
	t.Helper()
	logger := zap.New(zapcore.NewCore(
		zapcore.NewJSONEncoder(zap.NewProductionEncoderConfig()), zapcore.AddSync(io.Discard), logLevel))
	conf := &config.Config{
		CommonFlagSet: config.CommonFlagSet{
			Retrievers: &[]retrieverconf.RetrieverConf{
				{Kind: "file", Path: "../../../testdata/flag-config.yaml"},
			},
		},
	}
	metrics, err := metric.NewMetrics()
	require.NoError(t, err)
	wsService := stream.NewWebsocketService()
	t.Cleanup(wsService.Close)
	flagsetManager, err := service.NewFlagsetManager(conf, logger, nil, sseService, wsService)
	require.NoError(t, err)
	t.Cleanup(flagsetManager.Close)
	s := New(conf, service.Services{
		MonitoringService: service.NewMonitoring(flagsetManager),
		WebsocketService:  wsService,
		SSEService:        sseService,
		FlagsetManager:    flagsetManager,
		Metrics:           metrics,
	}, logger)

	srv := httptest.NewUnstartedServer(s.apiEcho)
	require.NoError(t, configureServer(srv.Config))
	srv.Config.WriteTimeout = writeTimeout
	srv.Start()
	t.Cleanup(srv.Close)
	return srv
}
