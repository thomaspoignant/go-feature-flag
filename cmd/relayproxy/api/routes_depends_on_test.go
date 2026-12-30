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
	dependsOnParent := []any{map[string]any{"flag": "parent", "variation": "enabled"}}
	dependsOnMissingParent := []any{map[string]any{"flag": "missing-parent", "variation": "enabled"}}

	tests := []struct {
		name string
		body string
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
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			status, body := postJSON(t, baseURL+"/v1/flag/configuration", tt.body)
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
}

// startDependsOnServer starts a relay proxy that serves dependsOnFlags and returns its base URL.
func startDependsOnServer(t *testing.T) string {
	t.Helper()
	flagFile := filepath.Join(t.TempDir(), "flags.yaml")
	require.NoError(t, os.WriteFile(flagFile, []byte(dependsOnFlags), 0o600))
	conf := testConfig(t)
	conf.Retrievers = &[]retrieverconf.RetrieverConf{{Kind: "file", Path: flagFile}}
	return startTestServer(t, conf)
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
