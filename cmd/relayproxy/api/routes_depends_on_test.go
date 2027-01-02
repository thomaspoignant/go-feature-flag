package api_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmdhelpers/retrieverconf"
	"github.com/thomaspoignant/go-feature-flag/modules/core/flag"
)

// The parent is only enabled for the beta users.
const dependsOnFlags = `
parent:
  variations:
    enabled: true
    disabled: false
  targeting:
    - query: tier eq "beta"
      variation: enabled
  defaultRule:
    variation: disabled
child:
  dependsOn:
    - flag: parent
      variation: enabled
  variations:
    new: new-checkout
  defaultRule:
    variation: new
orphan:
  dependsOn:
    - flag: missing-parent
      variation: enabled
  variations:
    new: new-checkout
  defaultRule:
    variation: new
standalone:
  variations:
    new: new-checkout
  defaultRule:
    variation: new
`

// severalDependsOnFlags adds a child that shares its parent and a child that has two parents.
const severalDependsOnFlags = dependsOnFlags + `
sibling:
  dependsOn:
    - flag: parent
      variation: enabled
  variations:
    new: new-checkout
  defaultRule:
    variation: new
other-parent:
  variations:
    enabled: true
  defaultRule:
    variation: enabled
two-parents:
  dependsOn:
    - flag: parent
      variation: enabled
    - flag: other-parent
      variation: enabled
  variations:
    new: new-checkout
  defaultRule:
    variation: new
`

// evaluationResponse contains the fields shared by the evaluation endpoints,
// the variation is called variationType in the GO Feature Flag API and variant in OFREP.
type evaluationResponse struct {
	Key           string         `json:"key"`
	Value         any            `json:"value"`
	VariationType string         `json:"variationType"`
	Variant       string         `json:"variant"`
	Reason        string         `json:"reason"`
	Metadata      map[string]any `json:"metadata"`
}

// Test_DependsOn_EvaluationEndpoints checks that every evaluation endpoint applies the parents of a flag.
func Test_DependsOn_EvaluationEndpoints(t *testing.T) {
	baseURL := startDependsOnServer(t)

	single := func(t *testing.T, body []byte, _ string) evaluationResponse {
		var res evaluationResponse
		require.NoError(t, json.Unmarshal(body, &res))
		return res
	}
	goffBulk := func(t *testing.T, body []byte, flagKey string) evaluationResponse {
		var res struct {
			Flags map[string]evaluationResponse `json:"flags"`
		}
		require.NoError(t, json.Unmarshal(body, &res))
		require.Contains(t, res.Flags, flagKey)
		return res.Flags[flagKey]
	}
	ofrepBulk := func(t *testing.T, body []byte, flagKey string) evaluationResponse {
		var res struct {
			Flags []evaluationResponse `json:"flags"`
		}
		require.NoError(t, json.Unmarshal(body, &res))
		for _, f := range res.Flags {
			if f.Key == flagKey {
				return f
			}
		}
		require.Failf(t, "flag not found in the response", "%s: %s", flagKey, body)
		return evaluationResponse{}
	}

	// In path and body, FLAG and TIER are replaced by the values of the test case.
	// When a dependency is not met, the response is the same as for a disabled flag:
	// the bulk endpoints do not have a default value and leave the variant empty.
	endpoints := []struct {
		name         string
		path         string
		body         string
		read         func(t *testing.T, body []byte, flagKey string) evaluationResponse
		unmetValue   any
		unmetVariant string
	}{
		{
			name:         "single flag",
			path:         "/v1/feature/FLAG/eval",
			body:         `{"evaluationContext": {"key": "user", "custom": {"tier": "TIER"}}, "defaultValue": "sdk-default"}`,
			read:         single,
			unmetValue:   "sdk-default",
			unmetVariant: flag.VariationSDKDefault,
		},
		{
			name: "all flags",
			path: "/v1/allflags",
			body: `{"evaluationContext": {"key": "user", "custom": {"tier": "TIER"}}}`,
			read: goffBulk,
		},
		{
			name: "all flags, parent not requested",
			path: "/v1/allflags",
			body: `{"evaluationContext": {"key": "user", "custom": {"tier": "TIER", "gofeatureflag": {"flagList": ["FLAG"]}}}}`,
			read: goffBulk,
		},
		{
			name:         "OFREP single flag",
			path:         "/ofrep/v1/evaluate/flags/FLAG",
			body:         `{"context": {"targetingKey": "user", "tier": "TIER"}}`,
			read:         single,
			unmetVariant: flag.VariationSDKDefault,
		},
		{
			name: "OFREP bulk",
			path: "/ofrep/v1/evaluate/flags",
			body: `{"context": {"targetingKey": "user", "tier": "TIER"}}`,
			read: ofrepBulk,
		},
		{
			name: "OFREP bulk, parent not requested",
			path: "/ofrep/v1/evaluate/flags",
			body: `{"context": {"targetingKey": "user", "tier": "TIER", "gofeatureflag": {"flagList": ["FLAG"]}}}`,
			read: ofrepBulk,
		},
	}

	tests := []struct {
		name    string
		flagKey string
		tier    string
		// unmet is the expected metadata when the dependency is not met, nil if the flag is served.
		unmet map[string]any
	}{
		{name: "served when the parent serves the expected variation", flagKey: "child", tier: "beta"},
		{
			name:    "disabled when the parent serves another variation",
			flagKey: "child",
			tier:    "free",
			unmet: map[string]any{
				"unmetDependsOnFlagName": "parent",
				"unmetDependsOnReason":   "variation not met",
			},
		},
		{
			name:    "disabled when the parent does not exist",
			flagKey: "orphan",
			tier:    "beta",
			unmet: map[string]any{
				"unmetDependsOnFlagName": "missing-parent",
				"unmetDependsOnReason":   "parent not found",
			},
		},
	}

	for _, endpoint := range endpoints {
		for _, tt := range tests {
			t.Run(fmt.Sprintf("%s: %s", endpoint.name, tt.name), func(t *testing.T) {
				replacer := strings.NewReplacer("FLAG", tt.flagKey, "TIER", tt.tier)
				status, body := postJSON(t, baseURL+replacer.Replace(endpoint.path), replacer.Replace(endpoint.body))
				require.Equal(t, http.StatusOK, status, string(body))

				got := endpoint.read(t, body, tt.flagKey)
				assert.NotContains(t, got.Metadata, "gofeatureflag_cacheable")
				variant := got.VariationType + got.Variant
				if tt.unmet == nil {
					assert.Equal(t, "new-checkout", got.Value)
					assert.Equal(t, "new", variant)
					assert.NotContains(t, got.Metadata, "unmetDependsOnFlagName")
					return
				}
				assert.Equal(t, endpoint.unmetValue, got.Value)
				assert.Equal(t, endpoint.unmetVariant, variant)
				assert.Equal(t, flag.ReasonDisabled, got.Reason)
				assert.Equal(t, tt.unmet, got.Metadata)
			})
		}
	}

	t.Run("OFREP single flag: the same variation without a dependency remains cacheable", func(t *testing.T) {
		status, body := postJSON(t, baseURL+"/ofrep/v1/evaluate/flags/standalone",
			`{"context": {"targetingKey": "user", "tier": "beta"}}`)
		require.Equal(t, http.StatusOK, status, string(body))
		got := single(t, body, "standalone")
		assert.Equal(t, "new-checkout", got.Value)
		assert.Equal(t, true, got.Metadata["gofeatureflag_cacheable"])
	})
}

// Test_DependsOn_FlagConfigurationEndpoint checks that the in-process providers receive the dependencies:
// without them they would evaluate a child flag as if it had no parent.
func Test_DependsOn_FlagConfigurationEndpoint(t *testing.T) {
	baseURL := startDependsOnServer(t)
	severalURL, _ := startServerWithFlags(t, severalDependsOnFlags)
	dependsOnParent := []any{map[string]any{"flag": "parent", "variation": "enabled"}}
	dependsOnMissingParent := []any{map[string]any{"flag": "missing-parent", "variation": "enabled"}}
	dependsOnTwoParents := []any{
		map[string]any{"flag": "parent", "variation": "enabled"},
		map[string]any{"flag": "other-parent", "variation": "enabled"},
	}

	tests := []struct {
		name string
		// baseURL is the server to call, the one serving dependsOnFlags if empty.
		baseURL string
		query   string
		body    string
		// want is the expected dependsOn of every returned flag, nil if the field is absent.
		want map[string]any
	}{
		{
			name: "all the flags",
			body: `{}`,
			want: map[string]any{
				"parent":     nil,
				"child":      dependsOnParent,
				"orphan":     dependsOnMissingParent,
				"standalone": nil,
			},
		},
		{
			name: "only the child, the parent has to be requested explicitly",
			body: `{"flags": ["child"]}`,
			want: map[string]any{"child": dependsOnParent},
		},
		{
			name: "the child and its parent",
			body: `{"flags": ["child", "parent"]}`,
			want: map[string]any{"parent": nil, "child": dependsOnParent},
		},
		{
			name:  "includeParents=false: only the child",
			query: "?includeParents=false",
			body:  `{"flags": ["child"]}`,
			want:  map[string]any{"child": dependsOnParent},
		},
		{
			name:  "includeParents=true: the parent is added to the child",
			query: "?includeParents=true",
			body:  `{"flags": ["child"]}`,
			want:  map[string]any{"parent": nil, "child": dependsOnParent},
		},
		{
			name:  "includeParents=true: the parent is also listed",
			query: "?includeParents=true",
			body:  `{"flags": ["child", "parent"]}`,
			want:  map[string]any{"parent": nil, "child": dependsOnParent},
		},
		{
			name:  "includeParents=true: a parent that does not exist is left out",
			query: "?includeParents=true",
			body:  `{"flags": ["orphan"]}`,
			want:  map[string]any{"orphan": dependsOnMissingParent},
		},
		{
			name:  "includeParents=true: a requested flag that does not exist is left out",
			query: "?includeParents=true",
			body:  `{"flags": ["child", "unknown"]}`,
			want:  map[string]any{"parent": nil, "child": dependsOnParent},
		},
		{
			name:  "includeParents=true: the children of a listed parent are not added",
			query: "?includeParents=true",
			body:  `{"flags": ["parent"]}`,
			want:  map[string]any{"parent": nil},
		},
		{
			name:  "includeParents=true: a flag without parents",
			query: "?includeParents=true",
			body:  `{"flags": ["standalone"]}`,
			want:  map[string]any{"standalone": nil},
		},
		{
			name:    "includeParents=true: two children sharing a parent",
			baseURL: severalURL,
			query:   "?includeParents=true",
			body:    `{"flags": ["child", "sibling"]}`,
			want:    map[string]any{"parent": nil, "child": dependsOnParent, "sibling": dependsOnParent},
		},
		{
			name:    "includeParents=true: a child with two parents",
			baseURL: severalURL,
			query:   "?includeParents=true",
			body:    `{"flags": ["two-parents"]}`,
			want:    map[string]any{"parent": nil, "other-parent": nil, "two-parents": dependsOnTwoParents},
		},
		{
			name:  "includeParents=true: an empty list returns all the flags",
			query: "?includeParents=true",
			body:  `{"flags": []}`,
			want: map[string]any{
				"parent":     nil,
				"child":      dependsOnParent,
				"orphan":     dependsOnMissingParent,
				"standalone": nil,
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			url := baseURL
			if tt.baseURL != "" {
				url = tt.baseURL
			}
			status, body := postJSON(t, url+"/v1/flag/configuration"+tt.query, tt.body)
			require.Equal(t, http.StatusOK, status, string(body))

			var res struct {
				Flags map[string]map[string]any `json:"flags"`
			}
			require.NoError(t, json.Unmarshal(body, &res))
			got := make(map[string]any, len(res.Flags))
			for name, definition := range res.Flags {
				got[name] = definition["dependsOn"]
			}
			assert.Equal(t, tt.want, got)
		})
	}

	t.Run("includeParents=true: same response as listing the parent explicitly", func(t *testing.T) {
		_, explicit := postJSON(t, baseURL+"/v1/flag/configuration", `{"flags": ["child", "parent"]}`)
		_, included := postJSON(t, baseURL+"/v1/flag/configuration?includeParents=true", `{"flags": ["child"]}`)
		assert.Equal(t, string(explicit), string(included))
	})

	for _, body := range []string{`{"flags": ["child"]}`, `{}`} {
		t.Run("includeParents is not a boolean: "+body, func(t *testing.T) {
			status, content := postJSON(t, baseURL+"/v1/flag/configuration?includeParents=abc", body)
			require.Equal(t, http.StatusBadRequest, status, string(content))
			var res map[string]any
			require.NoError(t, json.Unmarshal(content, &res))
			assert.Equal(t, "INVALID_REQUEST", res["errorCode"])
			assert.Equal(t, "includeParents must be a boolean (true or false)", res["errorDetails"])
			assert.NotContains(t, res, "flags")
		})
	}
}

// Test_DependsOn_FlagConfigurationEndpoint_ETag checks that a provider polling only a child
// receives the changes of its parent.
func Test_DependsOn_FlagConfigurationEndpoint_ETag(t *testing.T) {
	baseURL, flagFile := startServerWithFlags(t, dependsOnFlags)

	resp, body := pollChildWithParents(t, baseURL, "")
	require.Equal(t, http.StatusOK, resp.StatusCode, body)
	etag := resp.Header.Get("ETag")
	require.NotEmpty(t, etag)

	resp, body = pollChildWithParents(t, baseURL, etag)
	require.Equal(t, http.StatusNotModified, resp.StatusCode, body)

	updated := strings.Replace(dependsOnFlags, `tier eq "beta"`, `tier eq "gold"`, 1)
	require.NoError(t, os.WriteFile(flagFile, []byte(updated), 0o600))

	// Wait for the new targeting and not only for a 200: the file can be read while it is written.
	deadline := time.Now().Add(10 * time.Second)
	for !strings.Contains(body, "gold") && time.Now().Before(deadline) {
		time.Sleep(100 * time.Millisecond)
		resp, body = pollChildWithParents(t, baseURL, etag)
	}
	require.Equal(t, http.StatusOK, resp.StatusCode, "the change of the parent was not detected")
	assert.Contains(t, body, "gold")
	assert.NotEmpty(t, resp.Header.Get("ETag"))
	assert.NotEqual(t, etag, resp.Header.Get("ETag"))
}

// startDependsOnServer starts a relay proxy that serves dependsOnFlags and returns its base URL.
func startDependsOnServer(t *testing.T) string {
	t.Helper()
	baseURL, _ := startServerWithFlags(t, dependsOnFlags)
	return baseURL
}

// startServerWithFlags starts a relay proxy that serves flags, and returns its base URL and
// the flag file, which is read again every second.
func startServerWithFlags(t *testing.T, flags string) (baseURL, flagFile string) {
	t.Helper()
	flagFile = filepath.Join(t.TempDir(), "flags.yaml")
	require.NoError(t, os.WriteFile(flagFile, []byte(flags), 0o600))
	conf := testConfig(t)
	conf.Retrievers = &[]retrieverconf.RetrieverConf{{Kind: "file", Path: flagFile}}
	conf.PollingInterval = 1000
	return startTestServer(t, conf), flagFile
}

// pollChildWithParents requests the configuration of the flag child and its parents like a provider
// that already has the version etag, and returns the response with its body.
func pollChildWithParents(t *testing.T, baseURL, etag string) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, baseURL+"/v1/flag/configuration?includeParents=true",
		strings.NewReader(`{"flags": ["child"]}`))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("If-None-Match", etag)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp, string(body)
}

// postJSON sends the body and returns the status code and the body of the response.
func postJSON(t *testing.T, url, body string) (int, []byte) {
	t.Helper()
	resp, err := http.Post(url, "application/json", strings.NewReader(body))
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	content, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp.StatusCode, content
}
