package unleash_test

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors/unleash"
)

func call(t *testing.T, method, url, token, body string, headers ...string) (int, http.Header, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, url, strings.NewReader(body))
	require.NoError(t, err)
	if token != "" {
		req.Header.Set("Authorization", token)
	}
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp.StatusCode, resp.Header, string(data)
}

func TestTokens(t *testing.T) {
	url, _ := serveFile(t, simpleDocument)
	metrics := `{"appName":"a","bucket":{"toggles":{"search":{"yes":1,"no":0}}}}`
	tests := []struct {
		name, method, path, token, body string
		want                            int
	}{
		{"server token", "GET", "/api/client/features", serverToken, "", 200},
		{"with the Bearer scheme", "GET", "/api/client/features", "Bearer " + serverToken, "", 200},
		{"without /api", "GET", "/client/features", serverToken, "", 200},
		{"unknown token", "GET", "/api/client/features", "nope", "", 401},
		{"no token", "GET", "/api/client/features", "", "", 401},
		{"no token for a stream", "GET", "/api/client/streaming", "", "", 401},
		{"frontend token never gives the definitions", "GET", "/api/client/features", frontendToken, "", 403},
		{"nor one flag", "GET", "/api/client/features/search", frontendToken, "", 403},
		{"nor the delta", "GET", "/api/client/delta", frontendToken, "", 403},
		{"nor the stream", "GET", "/api/client/streaming", frontendToken, "", 403},
		{"server token in a browser", "GET", "/api/frontend", serverToken, "", 403},
		{"frontend without token", "GET", "/api/frontend", "", "", 401},
		{"one flag", "GET", "/api/client/features/search", serverToken, "", 200},
		{"one unknown flag", "GET", "/api/client/features/sear", serverToken, "", 404},
		{"register", "POST", "/api/client/register", serverToken, `{"appName":"a"}`, 202},
		{"register nothing", "POST", "/api/client/register", serverToken, `{}`, 400},
		{"metrics", "POST", "/api/client/metrics", serverToken, metrics, 202},
		{"metrics without token", "POST", "/api/client/metrics", "", metrics, 401},
		{"invalid metrics", "POST", "/api/client/metrics", serverToken, `{"appName":"a"}`, 400},
		{"negative metrics", "POST", "/api/client/metrics", serverToken, strings.Replace(metrics, "1", "-1", 1), 400},
		{"grouped metrics", "POST", "/api/client/metrics/bulk", serverToken, `{"applications":[],"metrics":[]}`, 202},
		{"invalid grouped metrics", "POST", "/api/client/metrics/bulk", serverToken, `[]`, 400},
		{"browser metrics", "POST", "/api/frontend/client/metrics", frontendToken, metrics, 200},
		{"browser register", "POST", "/api/frontend/client/register", frontendToken, `{}`, 200},
		{"former proxy", "GET", "/proxy", frontendToken, "", 200},
		{"context is not an object", "POST", "/api/frontend", frontendToken, `{"context":"x"}`, 400},
		{"invalid context", "POST", "/api/frontend", frontendToken, `{bad`, 400},
		{"no context", "POST", "/api/frontend", frontendToken, ``, 200},
		{"huge context", "POST", "/api/frontend", frontendToken, `{"a":"` + strings.Repeat("a", 2<<20) + `"}`, 413},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			status, _, _ := call(t, tt.method, url+tt.path, tt.token, tt.body)
			assert.Equal(t, tt.want, status)
		})
	}
}

func TestFeaturesDocument(t *testing.T) {
	url, _ := serveFile(t, simpleDocument)
	const spec = "Unleash-Client-Spec"
	tests := []struct {
		name, query, version string
		want                 []string
		inline               bool
	}{
		{"recent SDK", "", "5.2.0", []string{"checkout", "search", "stopped"}, false},
		{"first version with segments", "", "4.2.0", []string{"checkout", "search", "stopped"}, false},
		{"old SDK", "", "4.1.9", []string{"checkout", "search", "stopped"}, true},
		{"no version", "", "", []string{"checkout", "search", "stopped"}, true},
		{"one project", "?project=shop", "5.2.0", []string{"checkout"}, false},
		{"two projects", "?project=shop&project=default&namePrefix=s", "5.2.0", []string{"search", "stopped"}, false},
		{"nothing", "?namePrefix=x", "5.2.0", []string{}, false},
	}
	tags := map[string]string{}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			status, h, body := call(t, "GET", url+"/api/client/features"+tt.query, serverToken, "", spec, tt.version)
			require.Equal(t, http.StatusOK, status)
			var doc struct {
				Version  int `json:"version"`
				Features []struct {
					Name       string `json:"name"`
					Strategies []struct {
						Constraints []any `json:"constraints"`
						Segments    []int `json:"segments"`
					} `json:"strategies"`
				} `json:"features"`
				Segments []any `json:"segments"`
			}
			require.NoError(t, json.Unmarshal([]byte(body), &doc))
			names := []string{}
			for _, f := range doc.Features {
				names = append(names, f.Name)
				if f.Name != "checkout" {
					continue
				}
				if tt.inline {
					assert.Len(t, f.Strategies[0].Constraints, 2)
					assert.Empty(t, f.Strategies[0].Segments)
				} else {
					assert.Len(t, f.Strategies[0].Constraints, 1)
					assert.Equal(t, []int{1}, f.Strategies[0].Segments)
				}
			}
			assert.Equal(t, tt.want, names)
			assert.Equal(t, tt.inline, len(doc.Segments) == 0)
			assert.Equal(t, 2, doc.Version)

			etag := h.Get("ETag")
			if other, ok := tags[etag]; ok {
				assert.Equal(t, other, body, "two documents have the same ETag")
			}
			tags[etag] = body
			for _, known := range []string{etag, "W/" + etag, `"x", ` + etag} {
				status, _, body = call(t, "GET", url+"/api/client/features"+tt.query, serverToken, "",
					spec, tt.version, "If-None-Match", known)
				assert.Equal(t, http.StatusNotModified, status)
				assert.Empty(t, body)
			}
		})
	}
}

func TestDelta(t *testing.T) {
	url, _ := serveFile(t, simpleDocument)
	status, h, body := call(t, "GET", url+"/api/client/delta", serverToken, "")
	require.Equal(t, http.StatusOK, status)
	var doc struct {
		Events []struct {
			Type     string `json:"type"`
			EventID  uint32 `json:"eventId"`
			Features []any  `json:"features"`
			Segments []any  `json:"segments"`
		} `json:"events"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &doc))
	require.Len(t, doc.Events, 1)
	assert.Equal(t, "hydration", doc.Events[0].Type)
	assert.Len(t, doc.Events[0].Features, 3)
	assert.Len(t, doc.Events[0].Segments, 1)
	status, _, _ = call(t, "GET", url+"/api/client/delta", serverToken, "", "If-None-Match", h.Get("ETag"))
	assert.Equal(t, http.StatusNotModified, status)
}

func TestFrontend(t *testing.T) {
	strategy := func(field, operator, value string) string {
		return `[{"name":"default","constraints":[{"contextName":"` + field + `","operator":"` + operator +
			`","value":"` + value + `","values":["` + value + `"]}]}]`
	}
	url, _ := serveFile(t, `{"version":2,"features":[
		{"name":"address","enabled":true,"strategies":[{"name":"remoteAddress","parameters":{"IPs":"127.0.0.1"}}]},
		{"name":"forwarded","enabled":true,"strategies":[{"name":"remoteAddress","parameters":{"IPs":"9.9.9.9"}}]},
		{"name":"pro","enabled":true,"impressionData":true,"strategies":`+strategy("plan", "IN", "pro")+`},
		{"name":"time","enabled":true,"strategies":`+strategy("currentTime", "DATE_AFTER", "2001-01-01T00:00:00Z")+`},
		{"name":"user2","enabled":true,"strategies":`+strategy("userId", "IN", "2")+`},
		{"name":"variant","enabled":true,"strategies":`+strategy("userId", "IN", "v")+`,
			"variants":[{"name":"a","weight":1000,"payload":{"type":"json","value":"{}"}}]}]}`)
	tests := []struct {
		name, method, query, body string
		headers                   []string
		want                      []string
	}{
		{"nothing", "GET", "", "", nil, []string{"address", "time"}},
		{"address of the proxy", "GET", "", "", []string{"X-Forwarded-For", "9.9.9.9, 10.0.0.1"},
			[]string{"forwarded", "time"}},
		{"IPv4 address written as an IPv6 one by the proxy", "GET", "", "", []string{"X-Forwarded-For", "::ffff:9.9.9.9"},
			[]string{"time"}},
		{"address with a port, that Unleash does not read either", "GET", "", "", []string{"X-Forwarded-For", "9.9.9.9:80"},
			[]string{"time"}},
		{"given address", "GET", "?remoteAddress=9.9.9.9", "", nil, []string{"forwarded", "time"}},
		{"the time is the one of the server", "GET", "?currentTime=2000-01-01T00:00:00Z", "", nil,
			[]string{"address", "time"}},
		{"unknown field", "GET", "?plan=pro", "", nil, []string{"address", "pro", "time"}},
		{"property", "GET", "?properties[plan]=pro&plan=free", "", nil, []string{"address", "pro", "time"}},
		{"numbers", "POST", "", `{"context":{"userId":2,"properties":{"plan":"pro","userId":"3"}}}`, nil,
			[]string{"address", "pro", "time", "user2"}},
		{"variant", "POST", "", `{"context":{"userId":"v"},"toggles":["x"]}`, nil, []string{"address", "time", "variant"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			status, h, body := call(t, tt.method, url+"/api/frontend"+tt.query, frontendToken, tt.body, tt.headers...)
			require.Equal(t, http.StatusOK, status, body)
			assert.Equal(t, "*", h.Get("Access-Control-Allow-Origin"))
			var doc struct {
				Toggles []struct {
					Name           string          `json:"name"`
					Enabled        bool            `json:"enabled"`
					ImpressionData bool            `json:"impressionData"`
					Variant        json.RawMessage `json:"variant"`
				} `json:"toggles"`
			}
			require.NoError(t, json.Unmarshal([]byte(body), &doc))
			names := []string{} //nolint:prealloc // a test
			for _, f := range doc.Toggles {
				names = append(names, f.Name)
				assert.True(t, f.Enabled)
				assert.Equal(t, f.Name == "pro", f.ImpressionData)
				variant := `{"name":"disabled","enabled":false,"feature_enabled":true,"featureEnabled":true}`
				if f.Name == "variant" {
					variant = `{"name":"a","enabled":true,"payload":{"type":"json","value":"{}"},
						"feature_enabled":true,"featureEnabled":true}`
				}
				assert.JSONEq(t, variant, string(f.Variant))
			}
			assert.Equal(t, tt.want, names)
			headers := append([]string{"If-None-Match", h.Get("ETag")}, tt.headers...)
			status, _, _ = call(t, tt.method, url+"/api/frontend"+tt.query, frontendToken, tt.body, headers...)
			assert.Equal(t, http.StatusNotModified, status)
		})
	}
	t.Run("a request without session gets a random one", func(t *testing.T) {
		url, _ := serveFile(t, doc(`{"name":"flexibleRollout",
			"parameters":{"rollout":"50","stickiness":"sessionId","groupId":"g"}}`))
		on := 0
		for range 100 {
			if _, _, body := call(t, "GET", url+"/api/frontend", frontendToken, ""); strings.Contains(body, `"f"`) {
				on++
			}
		}
		assert.InDelta(t, 50, on, 30)
	})
	status, h, _ := call(t, "OPTIONS", url+"/api/frontend/client/metrics", "", "",
		"Origin", "https://shop.example.com", "Access-Control-Request-Headers", "authorization,x-team")
	assert.Equal(t, http.StatusNoContent, status)
	assert.Equal(t, "authorization,x-team", h.Get("Access-Control-Allow-Headers"))
	assert.Contains(t, h.Get("Access-Control-Allow-Methods"), "POST")
}

func TestFetch(t *testing.T) {
	up := newUpstream(t, simpleDocument)
	tests := []struct {
		name    string
		options vendors.FetchOptions
		want    string
		err     string
	}{
		{"named token", vendors.FetchOptions{URL: up.URL, Keys: []string{"prod=" + upstreamToken}}, "prod", ""},
		{"token alone", vendors.FetchOptions{URL: up.URL + "/api/", Keys: []string{upstreamToken}}, "development", ""},
		{"--token", vendors.FetchOptions{URL: up.URL + "/api", Token: upstreamToken}, "development", ""},
		{"snapshot", vendors.FetchOptions{Snapshot: []byte(simpleDocument)}, "development", ""},
		{"wrong token", vendors.FetchOptions{URL: up.URL, Keys: []string{"prod=secret"}}, "", "401"},
		{"no token", vendors.FetchOptions{URL: up.URL}, "", "token"},
		{"no URL", vendors.FetchOptions{Token: "x"}, "", "URL"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			envs, err := unleash.Vendor{}.Fetch(t.Context(), tt.options)
			if tt.err != "" {
				require.ErrorContains(t, err, tt.err)
				assert.NotContains(t, err.Error(), "secret")
				return
			}
			require.NoError(t, err)
			require.Len(t, envs, 1)
			assert.Equal(t, tt.want, envs[0].Name)
			assert.JSONEq(t, simpleDocument, string(envs[0].Raw))
		})
	}
	up.document = "<html>login</html>"
	_, err := unleash.Vendor{}.Fetch(t.Context(), vendors.FetchOptions{URL: up.URL, Token: upstreamToken})
	assert.ErrorContains(t, err, "invalid Unleash document")
}
