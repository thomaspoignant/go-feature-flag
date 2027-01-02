package api_test

import (
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/config"
	"github.com/thomaspoignant/go-feature-flag/cmdhelpers/retrieverconf"
)

// Test_FlagConfigurationEndpoint_NoMatch checks that a successful response without any flag contains an
// empty object: the providers treat a missing or null flags field as a failed refresh (GOFF-IP-009).
func Test_FlagConfigurationEndpoint_NoMatch(t *testing.T) {
	const noFlags = `{}`
	tests := []struct {
		name       string
		flags      string
		enrichment map[string]any
		query      string
		body       string
		// want is the complete response, JSONEq does not accept null or a missing key instead of {}.
		want string
	}{
		{
			name:  "unknown key",
			flags: dependsOnFlags,
			body:  `{"flags": ["unknown"]}`,
			want:  `{"flags": {}}`,
		},
		{
			name:  "unknown key with includeParents=true",
			flags: dependsOnFlags,
			query: "?includeParents=true",
			body:  `{"flags": ["unknown"]}`,
			want:  `{"flags": {}}`,
		},
		{
			name:       "unknown key with an evaluation context enrichment",
			flags:      dependsOnFlags,
			enrichment: map[string]any{"env": "production"},
			body:       `{"flags": ["unknown"]}`,
			want:       `{"flags": {}, "evaluationContextEnrichment": {"env": "production"}}`,
		},
		{
			name:  "empty flag set, no filter",
			flags: noFlags,
			body:  `{}`,
			want:  `{"flags": {}}`,
		},
		{
			name:  "empty flag set, empty list with includeParents=true",
			flags: noFlags,
			query: "?includeParents=true",
			body:  `{"flags": []}`,
			want:  `{"flags": {}}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			flagFile := filepath.Join(t.TempDir(), "flags.yaml")
			require.NoError(t, os.WriteFile(flagFile, []byte(tt.flags), 0o600))
			conf := testConfig(t)
			conf.Retrievers = &[]retrieverconf.RetrieverConf{{Kind: "file", Path: flagFile}}
			conf.CommonFlagSet.EvaluationContextEnrichment = tt.enrichment
			baseURL := startTestServer(t, conf)

			status, body := postJSON(t, baseURL+"/v1/flag/configuration"+tt.query, tt.body)
			require.Equal(t, http.StatusOK, status, string(body))
			assert.JSONEq(t, tt.want, string(body))
		})
	}
}

// Test_FlagConfigurationEndpoint_InvalidBody checks that the flags field stays out of the error responses.
func Test_FlagConfigurationEndpoint_InvalidBody(t *testing.T) {
	status, body := postJSON(t, startDependsOnServer(t)+"/v1/flag/configuration", `{"flags": "child"}`)
	require.Equal(t, http.StatusBadRequest, status, string(body))
	var res map[string]any
	require.NoError(t, json.Unmarshal(body, &res))
	assert.Equal(t, "INVALID_REQUEST", res["errorCode"])
	assert.ElementsMatch(t, []string{"errorCode", "errorDetails"}, slices.Collect(maps.Keys(res)))
}

// Test_FlagConfigurationEndpoint_LastListedFlagDeleted checks that a provider polling only a child is told
// that the child was deleted, even if its parent and other flags are still in the flag set.
func Test_FlagConfigurationEndpoint_LastListedFlagDeleted(t *testing.T) {
	const remainingFlags = `
parent:
  variations:
    enabled: true
  defaultRule:
    variation: enabled
standalone:
  variations:
    enabled: true
  defaultRule:
    variation: enabled
`
	const childFlag = `
child:
  dependsOn:
    - flag: parent
      variation: enabled
  variations:
    enabled: true
  defaultRule:
    variation: enabled
`
	baseURL, flagFile := startServerWithFlags(t, remainingFlags+childFlag)
	flagKeys := func(body string) []string {
		var res struct {
			Flags map[string]any `json:"flags"`
		}
		require.NoError(t, json.Unmarshal([]byte(body), &res))
		return slices.Collect(maps.Keys(res.Flags))
	}

	resp, body := pollChildWithParents(t, baseURL, "")
	require.Equal(t, http.StatusOK, resp.StatusCode, body)
	require.ElementsMatch(t, []string{"child", "parent"}, flagKeys(body))
	oldETag := resp.Header.Get("ETag")
	require.NotEmpty(t, oldETag)

	replaceFile(t, flagFile, remainingFlags)

	deadline := time.Now().Add(10 * time.Second)
	resp, body = pollChildWithParents(t, baseURL, oldETag)
	for resp.StatusCode == http.StatusNotModified && time.Now().Before(deadline) {
		time.Sleep(100 * time.Millisecond)
		resp, body = pollChildWithParents(t, baseURL, oldETag)
	}
	require.Equal(t, http.StatusOK, resp.StatusCode, "the deletion of the child was not detected")
	assert.JSONEq(t, `{"flags": {}}`, body)
	newETag := resp.Header.Get("ETag")
	require.NotEmpty(t, newETag)
	assert.NotEqual(t, oldETag, newETag)

	resp, body = pollChildWithParents(t, baseURL, newETag)
	assert.Equal(t, http.StatusNotModified, resp.StatusCode)
	assert.Empty(t, body)

	status, all := postJSON(t, baseURL+"/v1/flag/configuration", `{}`)
	require.Equal(t, http.StatusOK, status, string(all))
	assert.ElementsMatch(t, []string{"parent", "standalone"}, flagKeys(string(all)))
}

// Test_FlagConfigurationEndpoint_RestartWithoutSource follows a provider that already has a configuration while
// the relay proxy restarts without its source, recovers, loses the source again and finally loads an empty file.
func Test_FlagConfigurationEndpoint_RestartWithoutSource(t *testing.T) {
	tests := []struct {
		name  string
		query string
		body  string
	}{
		{name: "all the flags", body: `{}`},
		{name: "listed flags and their parents", query: "?includeParents=true", body: `{"flags": ["child"]}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			before := startDependsOnServer(t) + "/v1/flag/configuration" + tt.query
			resp, loaded := pollConfiguration(t, before, tt.body, nil)
			require.Equal(t, http.StatusOK, resp.StatusCode, loaded)
			etag := resp.Header.Get("ETag")
			require.NotEmpty(t, etag)

			flagFile := filepath.Join(t.TempDir(), "flags.yaml")
			conf := testConfig(t)
			conf.Retrievers = &[]retrieverconf.RetrieverConf{{Kind: "file", Path: flagFile}}
			conf.StartWithRetrieverError = true
			conf.PollingInterval = 1000
			baseURL, manager := startTestServerWithManager(t, conf)
			url := baseURL + "/v1/flag/configuration" + tt.query

			// Nothing was ever loaded: neither the version of the provider nor the one of an empty configuration
			// can be confirmed, and there is no validator to store.
			const emptyETag = `"13-8b9016fe9a531fec392aa5f3724ccd9f1c33851f"`
			for _, known := range []string{"", etag, emptyETag} {
				resp, body := pollConfiguration(t, url, tt.body, http.Header{"If-None-Match": {known}})
				assertNotLoaded(t, resp, body)
			}

			// The polling loads the flags once the source is back, and the provider is up to date.
			replaceFile(t, flagFile, dependsOnFlags)
			deadline := time.Now().Add(10 * time.Second)
			resp, body := pollConfiguration(t, url, tt.body, http.Header{"If-None-Match": {etag}})
			for resp.StatusCode == http.StatusServiceUnavailable && time.Now().Before(deadline) {
				time.Sleep(50 * time.Millisecond)
				resp, body = pollConfiguration(t, url, tt.body, http.Header{"If-None-Match": {etag}})
			}
			assert.Equal(t, http.StatusNotModified, resp.StatusCode, body)
			resp, body = pollConfiguration(t, url, tt.body, nil)
			require.Equal(t, http.StatusOK, resp.StatusCode, body)
			assert.Equal(t, loaded, body)
			assert.Equal(t, etag, resp.Header.Get("ETag"))

			// A failure after the first load does not change anything.
			flagset, err := manager.FlagSet("")
			require.NoError(t, err)
			require.NoError(t, os.Remove(flagFile))
			require.False(t, flagset.ForceRefresh())
			resp, body = pollConfiguration(t, url, tt.body, http.Header{"If-None-Match": {etag}})
			assert.Equal(t, http.StatusNotModified, resp.StatusCode)
			assert.Empty(t, body)
			resp, body = pollConfiguration(t, url, tt.body, nil)
			assert.Equal(t, http.StatusOK, resp.StatusCode)
			assert.Equal(t, loaded, body)

			// A source that is really empty replaces the configuration of the provider.
			replaceFile(t, flagFile, `{}`)
			require.True(t, flagset.ForceRefresh())
			resp, body = pollConfiguration(t, url, tt.body, http.Header{"If-None-Match": {etag}})
			require.Equal(t, http.StatusOK, resp.StatusCode, body)
			assert.JSONEq(t, `{"flags": {}}`, body)
			assert.Equal(t, emptyETag, resp.Header.Get("ETag"))
			resp, body = pollConfiguration(t, url, tt.body, http.Header{"If-None-Match": {emptyETag}})
			assert.Equal(t, http.StatusNotModified, resp.StatusCode)
			assert.Empty(t, body)
		})
	}
}

// Test_FlagConfigurationEndpoint_NotLoadedFlagSet checks that a flag set without configuration does not change
// the responses of the others, and that the request is still validated first.
func Test_FlagConfigurationEndpoint_NotLoadedFlagSet(t *testing.T) {
	flagFile := filepath.Join(t.TempDir(), "flags.yaml")
	replaceFile(t, flagFile, dependsOnFlags)
	flagSet := func(name, path string) config.FlagSet {
		return config.FlagSet{
			Name:    name,
			APIKeys: []string{name + "-key"},
			CommonFlagSet: config.CommonFlagSet{
				Retriever:               &retrieverconf.RetrieverConf{Kind: "file", Path: path},
				StartWithRetrieverError: true,
			},
		}
	}
	conf := testConfig(t)
	conf.Retrievers = nil
	conf.FlagSets = []config.FlagSet{flagSet("loaded", flagFile), flagSet("missing", flagFile+".missing")}
	conf.ForceReloadAPIKeys()
	baseURL := startTestServer(t, conf)

	tests := []struct {
		name   string
		apiKey string
		query  string
		body   string
		want   int
	}{
		{name: "loaded flag set", apiKey: "loaded-key", body: `{}`, want: http.StatusOK},
		{name: "missing flag set", apiKey: "missing-key", body: `{}`, want: http.StatusServiceUnavailable},
		{name: "unknown API key", apiKey: "unknown-key", body: `{}`, want: http.StatusUnauthorized},
		{name: "invalid body", apiKey: "missing-key", body: `{"flags": "child"}`, want: http.StatusBadRequest},
		{
			name: "invalid parameter", apiKey: "missing-key", query: "?includeParents=abc",
			body: `{}`, want: http.StatusBadRequest,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp, body := pollConfiguration(t, baseURL+"/v1/flag/configuration"+tt.query, tt.body,
				http.Header{"X-Api-Key": {tt.apiKey}})
			assert.Equal(t, tt.want, resp.StatusCode, body)
			if tt.want == http.StatusServiceUnavailable {
				assertNotLoaded(t, resp, body)
			}
		})
	}
}

// Test_FlagConfigurationEndpoint_PersistedFile checks that the persisted configuration is served when the source
// is missing, even if it has no flags, and that an unusable file is not an empty configuration.
func Test_FlagConfigurationEndpoint_PersistedFile(t *testing.T) {
	tests := []struct {
		name string
		// persisted is the content of the file, which does not exist if nil.
		persisted []byte
		wantFlags []string
	}{
		{
			name:      "persisted flags",
			persisted: []byte(dependsOnFlags),
			wantFlags: []string{"parent", "child", "orphan", "standalone"},
		},
		{name: "persisted empty configuration", persisted: []byte(`{}`), wantFlags: []string{}},
		{name: "no persisted file"},
		{name: "unreadable persisted file", persisted: []byte(`{`)},
		{name: "persisted file of 0 bytes, after an interrupted write", persisted: []byte{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			persistedFile := filepath.Join(dir, "persisted.yaml")
			if tt.persisted != nil {
				require.NoError(t, os.WriteFile(persistedFile, tt.persisted, 0o600))
			}
			conf := testConfig(t)
			conf.Retrievers = &[]retrieverconf.RetrieverConf{{Kind: "file", Path: filepath.Join(dir, "missing.yaml")}}
			conf.StartWithRetrieverError = true
			conf.CommonFlagSet.PersistentFlagConfigurationFile = persistedFile

			resp, body := pollConfiguration(t, startTestServer(t, conf)+"/v1/flag/configuration", `{}`, nil)
			if tt.wantFlags == nil {
				assertNotLoaded(t, resp, body)
				return
			}
			require.Equal(t, http.StatusOK, resp.StatusCode, body)
			assert.NotEmpty(t, resp.Header.Get("ETag"))
			var res struct {
				Flags map[string]any `json:"flags"`
			}
			require.NoError(t, json.Unmarshal([]byte(body), &res))
			require.NotNil(t, res.Flags)
			assert.ElementsMatch(t, tt.wantFlags, slices.Collect(maps.Keys(res.Flags)))
		})
	}
}

// pollConfiguration sends the body with the headers and returns the response with its body.
func pollConfiguration(t *testing.T, url, body string, headers http.Header) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, url, strings.NewReader(body))
	require.NoError(t, err)
	maps.Copy(req.Header, headers)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	content, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp, string(content)
}

// assertNotLoaded checks the response of a flag set that never loaded a configuration: an error without anything
// that a provider could store.
func assertNotLoaded(t *testing.T, resp *http.Response, body string) {
	t.Helper()
	require.Equal(t, http.StatusServiceUnavailable, resp.StatusCode, body)
	assert.Empty(t, resp.Header.Get("ETag"))
	assert.Empty(t, resp.Header.Get("Last-Modified"))
	var res map[string]any
	require.NoError(t, json.Unmarshal([]byte(body), &res))
	assert.Equal(t, "RETRIEVING_FLAGS_ERROR", res["errorCode"])
	assert.ElementsMatch(t, []string{"errorCode", "errorDetails"}, slices.Collect(maps.Keys(res)))
}

// replaceFile writes the file in one step: a file read while it is written has no flags at all.
func replaceFile(t *testing.T, path, content string) {
	t.Helper()
	require.NoError(t, os.WriteFile(path+".new", []byte(content), 0o600))
	require.NoError(t, os.Rename(path+".new", path))
}
