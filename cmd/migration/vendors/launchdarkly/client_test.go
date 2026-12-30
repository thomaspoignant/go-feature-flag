package launchdarkly_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"math/rand/v2"
	"net/http"
	"os"
	"strconv"
	"testing"

	"github.com/launchdarkly/go-sdk-common/v3/ldcontext"
	"github.com/launchdarkly/go-server-sdk/v7/interfaces/flagstate"
	"github.com/launchdarkly/go-server-sdk/v7/ldcomponents"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	reference "github.com/thomaspoignant/go-feature-flag/cmd/migration/reference/launchdarkly"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/server"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors/launchdarkly"
)

const clientID = "client-side-id"

func request(t *testing.T, method, url string, body []byte, header map[string]string) (int, http.Header, []byte) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, url, bytes.NewReader(body))
	require.NoError(t, err)
	for k, v := range header {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp.StatusCode, resp.Header, data
}

// expectedFlags converts what the official server SDK computes for the client-side SDKs ("bootstrap" data) to the
// format of the API they use.
func expectedFlags(t *testing.T, state flagstate.AllFlags) map[string]any {
	t.Helper()
	data, err := json.Marshal(state)
	require.NoError(t, err)
	var all map[string]any
	require.NoError(t, json.Unmarshal(data, &all))
	meta, _ := all["$flagsState"].(map[string]any)
	out := map[string]any{}
	for key, m := range meta {
		flag, _ := m.(map[string]any)
		flag["value"] = all[key]
		if flag["trackEvents"] == nil {
			flag["trackEvents"] = false
		}
		if reason, ok := flag["reason"].(map[string]any); ok {
			delete(reason, "bigSegmentsStatus") // about a database of the application, that this service does not have
		}
		out[key] = flag
	}
	return out
}

// TestClientAnswers compares the evaluated flags with the ones of the official server SDK, for browsers.
func TestClientAnswers(t *testing.T) {
	environments, err := strconv.Atoi(os.Getenv("MIGRATION_ENVIRONMENTS"))
	if err != nil {
		environments = 15
	}
	answers := 0
	for i := range environments {
		raw := reference.Reference{}.RandomEnvironment(rand.New(rand.NewPCG(uint64(i), 99)), 15)
		url, _ := service(t, raw)
		official := client(t, ldcomponents.PollingDataSource(), url)
		users, err := reference.Reference{}.Contexts(raw)
		require.NoError(t, err)
		r := rand.New(rand.NewPCG(uint64(i), 2))
		for u := range 40 {
			data, err := json.Marshal(users(r))
			require.NoError(t, err)
			// The Go SDK misreads this number when a JSON text has all its digits.
			data = bytes.ReplaceAll(data, []byte("30000000000000000000"), []byte("3e19"))
			var ctx ldcontext.Context
			if json.Unmarshal(data, &ctx) != nil {
				status, _, _ := request(t, "REPORT", url+"/sdk/evalx/"+clientID+"/context", data, nil)
				require.Equal(t, http.StatusBadRequest, status, "%s", data)
				continue
			}
			options := []flagstate.Option{flagstate.OptionClientSideOnly()}
			query := ""
			if u%2 == 0 {
				options, query = append(options, flagstate.OptionWithReasons()), "?withReasons=true"
			}
			want := expectedFlags(t, official.AllFlagsState(ctx, options...))
			path := "/sdk/evalx/" + clientID + "/contexts/" + base64.URLEncoding.EncodeToString(data)
			status, _, body := request(t, http.MethodGet, url+path+query, nil, nil)
			require.Equal(t, http.StatusOK, status)
			var got map[string]any
			require.NoError(t, json.Unmarshal(body, &got))
			for _, flag := range got {
				f, _ := flag.(map[string]any)
				require.Equal(t, f["version"], f["flagVersion"])
				delete(f, "flagVersion")
			}
			require.Equal(t, want, got, "environment %d: %s", i, data)
			answers += len(got)
		}
	}
	t.Logf("%d identical answers", answers)
	assert.Positive(t, answers)
}

func TestClientVisibility(t *testing.T) {
	flag := func(rest string) string {
		return `{"on":true,"variations":[1],"fallthrough":{"variation":0}` + rest + `}`
	}
	raw := []byte(`{"flags":{
		"server-only":` + flag(`,"clientSideAvailability":{"usingEnvironmentId":false,"usingMobileKey":false}`) + `,
		"empty":` + flag(`,"clientSideAvailability":{}`) + `,
		"browser":` + flag(`,"clientSide":true,
			"clientSideAvailability":{"usingEnvironmentId":true,"usingMobileKey":false}`) + `,
		"phone":` + flag(`,"clientSideAvailability":{"usingEnvironmentId":false,"usingMobileKey":true}`) + `,
		"old-browser":` + flag(`,"clientSide":true`) + `,"old":` + flag("") + `},"segments":{}}`)
	url, _ := service(t, raw)
	user := []byte(`{"kind":"user","key":"é?>~u"}`)
	inPath, padded := base64.RawURLEncoding.EncodeToString(user), base64.URLEncoding.EncodeToString(user)
	mobile := map[string]string{"Authorization": "mob-key"}
	apiKey := map[string]string{"Authorization": "api_key mob-key"}
	browserKey := map[string]string{"Authorization": clientID}
	forBrowser, forPhone := []string{"browser", "old-browser"}, []string{"old", "old-browser", "phone"}
	tests := []struct {
		name, method, path string
		header             map[string]string
		status             int
		want               []string
	}{
		{"browser", "GET", "/sdk/evalx/" + clientID + "/contexts/" + inPath, nil, 200, forBrowser},
		{"browser, base64 with padding", "GET", "/sdk/evalx/" + clientID + "/contexts/" + padded, nil, 200, forBrowser},
		{"browser, context in the body", "REPORT", "/sdk/evalx/" + clientID + "/context", nil, 200, forBrowser},
		{"old browser SDK", "GET", "/sdk/evalx/" + clientID + "/users/" + inPath, nil, 200, forBrowser},
		{"old browser SDK, body", "REPORT", "/sdk/evalx/" + clientID + "/user", nil, 200, forBrowser},
		{"phone", "GET", "/msdk/evalx/contexts/" + inPath, mobile, 200, forPhone},
		{"phone, other scheme", "GET", "/msdk/evalx/contexts/" + inPath, apiKey, 200, forPhone},
		{"phone, body", "REPORT", "/msdk/evalx/context", mobile, 200, forPhone},
		{"old phone SDK", "GET", "/msdk/evalx/users/" + inPath, mobile, 200, forPhone},
		{"unknown environment", "GET", "/sdk/evalx/unknown/contexts/" + inPath, nil, 401, nil},
		{"server key in a path", "GET", "/sdk/evalx/" + sdkKey + "/contexts/" + inPath, nil, 401, nil},
		{"mobile key in a path", "GET", "/sdk/evalx/mob-key/contexts/" + inPath, nil, 401, nil},
		{"browser key for a phone", "GET", "/msdk/evalx/contexts/" + inPath, browserKey, 401, nil},
		{"mobile key asking for the definitions", "GET", "/sdk/latest-all", mobile, 401, nil},
		{"browser key asking for the definitions", "GET", "/all", browserKey, 401, nil},
		{"not base64", "GET", "/sdk/evalx/" + clientID + "/contexts/%25%25", nil, 400, nil},
		{"context without key", "GET", "/sdk/evalx/" + clientID + "/contexts/e30", nil, 400, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var body []byte
			if tt.method == "REPORT" {
				body = user
			}
			status, _, data := request(t, tt.method, url+tt.path, body, tt.header)
			assert.Equal(t, tt.status, status)
			if status != http.StatusOK {
				return
			}
			var got map[string]any
			require.NoError(t, json.Unmarshal(data, &got))
			keys := make([]string, 0, len(got))
			for k := range got {
				keys = append(keys, k)
			}
			assert.ElementsMatch(t, tt.want, keys)
		})
	}
}

func TestCrossOrigin(t *testing.T) {
	url, _ := service(t, []byte(`{"flags":{}}`))
	header := map[string]string{
		"Origin": "https://shop.example", "Access-Control-Request-Method": "REPORT",
		"Access-Control-Request-Headers": "content-type,x-launchdarkly-user-agent",
	}
	status, got, _ := request(t, http.MethodOptions, url+"/sdk/evalx/"+clientID+"/context", nil, header)
	assert.Equal(t, http.StatusNoContent, status)
	assert.Equal(t, "https://shop.example", got.Get("Access-Control-Allow-Origin"))
	assert.Contains(t, got.Get("Access-Control-Allow-Methods"), "REPORT")
	assert.Equal(t, "content-type,x-launchdarkly-user-agent", got.Get("Access-Control-Allow-Headers"))
	assert.Empty(t, got.Get("Access-Control-Allow-Credentials"))

	_, got, _ = request(t, http.MethodGet, url+"/sdk/latest-all", nil, header)
	assert.Empty(t, got.Get("Access-Control-Allow-Origin"), "the definitions are never for a web page")
}

func TestSecureMode(t *testing.T) {
	file, _, err := launchdarkly.Vendor{}.Import([]byte(`{"flags":{}}`))
	require.NoError(t, err)
	path := t.TempDir() + "/production.yaml"
	require.NoError(t, file.Save(path))
	s := newRestartable(t, path)
	s.halt()
	s.config.Environments = []server.EnvironmentConfig{{
		Name: "production", Vendor: launchdarkly.Name, File: path, ServerKeys: []string{"sdk-new", sdkKey},
		ClientKeys: []string{clientID, "mob-key"}, SecureMode: true,
	}}
	s.start()
	official := client(t, ldcomponents.PollingDataSource(), s.srv.URL)
	for _, context := range []string{
		`{"kind":"user","key":"a:b%"}`, `{"key":"old"}`, `{"kind":"org","key":"a:b%"}`,
		`{"kind":"multi","user":{"key":"a:b%"},"org":{"key":"o"},"device":{"key":"d"}}`,
	} {
		t.Run(context, func(t *testing.T) {
			var ctx ldcontext.Context
			require.NoError(t, json.Unmarshal([]byte(context), &ctx))
			url := s.srv.URL + "/sdk/evalx/" + clientID + "/contexts/" + base64.URLEncoding.EncodeToString([]byte(context))
			status, _, _ := request(t, http.MethodGet, url+"?h="+official.SecureModeHash(ctx), nil, nil)
			assert.Equal(t, http.StatusOK, status)
			status, _, _ = request(t, http.MethodGet, url+"?h="+official.SecureModeHash(ldcontext.New("other")), nil, nil)
			assert.Equal(t, http.StatusBadRequest, status)
			status, _, _ = request(t, http.MethodGet, url, nil, nil)
			assert.Equal(t, http.StatusBadRequest, status)
		})
	}
}
