package api

import (
	"bufio"
	"context"
	"io"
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
			logger := zap.New(zapcore.NewCore(
				zapcore.NewJSONEncoder(zap.NewProductionEncoderConfig()), zapcore.AddSync(io.Discard), tt.logLevel))
			conf := &config.Config{
				CommonFlagSet: config.CommonFlagSet{
					Retrievers: &[]retrieverconf.RetrieverConf{
						{Kind: "file", Path: "../../../testdata/flag-config.yaml"},
					},
				},
			}
			metrics, err := metric.NewMetrics()
			require.NoError(t, err)
			sseService := stream.NewSSEService(stream.WithSSEHeartbeatInterval(50 * time.Millisecond))
			defer sseService.Close()
			wsService := stream.NewWebsocketService()
			defer wsService.Close()
			flagsetManager, err := service.NewFlagsetManager(conf, logger, nil, sseService, wsService)
			require.NoError(t, err)
			defer flagsetManager.Close()
			s := New(conf, service.Services{
				MonitoringService: service.NewMonitoring(flagsetManager),
				WebsocketService:  wsService,
				SSEService:        sseService,
				FlagsetManager:    flagsetManager,
				Metrics:           metrics,
			}, logger)

			// same server as the one started by the relay proxy, with a write timeout short enough for a test.
			writeTimeout := 200 * time.Millisecond
			srv := httptest.NewUnstartedServer(s.apiEcho)
			require.NoError(t, configureServer(srv.Config))
			srv.Config.WriteTimeout = writeTimeout
			srv.Start()
			defer srv.Close()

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
