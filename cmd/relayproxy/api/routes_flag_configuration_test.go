package api_test

import (
	"encoding/json"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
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

	// Replace the file in one step: a file read while it is written has no flags at all,
	// and the response would be the same as the one expected after the deletion.
	newFile := flagFile + ".new"
	require.NoError(t, os.WriteFile(newFile, []byte(remainingFlags), 0o600))
	require.NoError(t, os.Rename(newFile, flagFile))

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
