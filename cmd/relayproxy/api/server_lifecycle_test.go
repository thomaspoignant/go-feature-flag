package api_test

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/api"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/config"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/metric"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/service"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/service/stream"
	"github.com/thomaspoignant/go-feature-flag/testutils"
)

// Test_RequestHeaderLimit checks that every HTTP server of the relay proxy rejects a request whose
// headers are too large rather than parsing them: headers are read before any middleware, and
// thousands of small header fields cost far more memory once parsed than the bytes that were sent.
func Test_RequestHeaderLimit(t *testing.T) {
	type listener struct {
		name   string
		client *http.Client
		url    string
	}
	conf := testConfig(t)
	conf.Server.MonitoringPort = testutils.GetFreePort(t)
	baseURL := startTestServer(t, conf)
	listeners := []listener{
		{name: "api", client: http.DefaultClient, url: baseURL + "/v1/flag/change"},
		{
			name:   "monitoring",
			client: http.DefaultClient,
			url:    fmt.Sprintf("http://localhost:%d/health", conf.Server.MonitoringPort),
		},
	}
	if socketPath := startUnixSocketTestServer(t); socketPath != "" {
		listeners = append(listeners, listener{
			name:   "unix socket",
			client: newUnixSocketHTTPClient(socketPath),
			url:    "http://unix/health",
		})
	}

	tests := []struct {
		name       string
		setHeaders func(h http.Header)
		want       int
	}{
		{
			name: "usual headers",
			setHeaders: func(h http.Header) {
				// a big token and a big cookie, the kind a gateway or a browser sends, must still pass
				h.Set("Authorization", "Bearer "+strings.Repeat("a", 4<<10))
				h.Set("Cookie", "session="+strings.Repeat("b", 4<<10))
			},
			want: http.StatusOK,
		},
		{
			name: "one oversized header field",
			setHeaders: func(h http.Header) {
				h.Set("X-Field", strings.Repeat("a", 32<<10))
			},
			want: http.StatusRequestHeaderFieldsTooLarge,
		},
		{
			name: "many small header fields",
			setHeaders: func(h http.Header) {
				for i := range 4000 {
					h.Set("h"+strconv.Itoa(i), "")
				}
			},
			want: http.StatusRequestHeaderFieldsTooLarge,
		},
	}
	for _, l := range listeners {
		for _, tt := range tests {
			t.Run(l.name+"/"+tt.name, func(t *testing.T) {
				req, err := http.NewRequest(http.MethodGet, l.url, nil)
				require.NoError(t, err)
				tt.setHeaders(req.Header)
				resp, err := l.client.Do(req)
				require.NoError(t, err)
				defer func() { _ = resp.Body.Close() }()
				assert.Equal(t, tt.want, resp.StatusCode)
			})
		}
	}
}

// startUnixSocketTestServer runs a relay proxy listening on a unix socket for the duration of the
// test and returns the path of the socket. It returns an empty string on Windows, where the unix
// socket mode is not tested.
func startUnixSocketTestServer(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		return ""
	}
	// t.TempDir() is not used: its path can exceed the maximum length of a unix socket path.
	tempDir, err := os.MkdirTemp("", "goff-test-socket-*")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(tempDir) })
	socketPath := filepath.Join(tempDir, "goff.sock")

	conf := testConfig(t)
	conf.Server = config.Server{Mode: config.ServerModeUnixSocket, UnixSocketPath: socketPath}
	log := newTestLogger(t)
	metrics, err := metric.NewMetrics()
	require.NoError(t, err)
	wsService := stream.NewWebsocketService()
	t.Cleanup(wsService.Close)
	flagsetManager, err := service.NewFlagsetManager(conf, log.ZapLogger, nil, nil, nil)
	require.NoError(t, err)
	t.Cleanup(flagsetManager.Close)
	s := api.New(conf, service.Services{
		MonitoringService: service.NewMonitoring(flagsetManager),
		WebsocketService:  wsService,
		FlagsetManager:    flagsetManager,
		Metrics:           metrics,
	}, log.ZapLogger)
	go func() { s.StartWithContext(context.Background()) }()
	t.Cleanup(func() { s.Stop(context.Background()) })

	client := newUnixSocketHTTPClient(socketPath)
	require.Eventually(t, func() bool {
		resp, err := client.Get("http://unix/health")
		if err != nil {
			return false
		}
		_ = resp.Body.Close()
		return true
	}, 10*time.Second, 20*time.Millisecond, "unix socket server never became reachable")
	return socketPath
}
