package api_test

import (
	"fmt"
	"io"
	"net/http"
	"regexp"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/config"
)

// Test_HTTPMetrics_LabelsAreNotChosenByTheClient checks that the labels of the HTTP metrics only take
// values from a fixed set: a series is never deleted, so the path of a request that matches no route,
// the Host header and the method cannot be used as label values.
func Test_HTTPMetrics_LabelsAreNotChosenByTheClient(t *testing.T) {
	const requests = 5
	tests := []struct {
		name string
		// request returns the method, the path and the Host header of the i-th request.
		request    func(i int) (method, path, host string)
		wantStatus int
		wantSeries string
	}{
		{
			name: "path matching no route",
			request: func(i int) (string, string, string) {
				return http.MethodGet, fmt.Sprintf("/unknown-path-%d", i), ""
			},
			wantStatus: http.StatusNotFound,
			wantSeries: `gofeatureflag_requests_total{code="404",host="",method="GET",url=""} 5`,
		},
		{
			name: "path matching no route next to a registered one",
			request: func(i int) (string, string, string) {
				return http.MethodGet, fmt.Sprintf("/ws/v1/unknown-path-%d", i), ""
			},
			wantStatus: http.StatusNotFound,
			wantSeries: `gofeatureflag_requests_total{code="404",host="",method="GET",url=""} 5`,
		},
		{
			name: "host header on a request refused by the authentication",
			request: func(i int) (string, string, string) {
				return http.MethodGet, "/v1/flag/change", fmt.Sprintf("unknown-host-%d", i)
			},
			wantStatus: http.StatusUnauthorized,
			wantSeries: `gofeatureflag_requests_total{code="401",host="",method="GET",url="/v1/flag/change"} 5`,
		},
		{
			name: "non standard method",
			request: func(i int) (string, string, string) {
				return fmt.Sprintf("UNKNOWNMETHOD%d", i), "/health", ""
			},
			wantStatus: http.StatusMethodNotAllowed,
			wantSeries: `gofeatureflag_requests_total{code="405",host="",method="_OTHER",url="/health"} 5`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			conf := testConfig(t)
			conf.AuthorizedKeys = config.APIKeys{Evaluation: []string{"my-key"}}
			conf.ForceReloadAPIKeys()
			baseURL := startTestServer(t, conf)

			for i := range requests {
				method, path, host := tt.request(i)
				req, err := http.NewRequest(method, baseURL+path, nil)
				require.NoError(t, err)
				req.Host = host
				resp, err := http.DefaultClient.Do(req)
				require.NoError(t, err)
				require.NoError(t, drainAndCloseResponse(resp))
				require.Equal(t, tt.wantStatus, resp.StatusCode)
			}

			resp, err := http.Get(baseURL + "/metrics")
			require.NoError(t, err)
			defer func() { _ = resp.Body.Close() }()
			body, err := io.ReadAll(resp.Body)
			require.NoError(t, err)
			series := regexp.MustCompile(`(?m)^gofeatureflag_requests_total\{.*$`).FindAllString(string(body), -1)

			// one series for the requests of the test, and one for the GET /health that startTestServer
			// sends to wait for the server.
			assert.Len(t, series, 2)
			assert.Contains(t, series, tt.wantSeries)
		})
	}
}
