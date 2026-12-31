package statsig_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors/statsig"
)

// TestCoreDifferences has the smallest condition for each case where the official SDKs disagree.
func TestCoreDifferences(t *testing.T) {
	field := func(name, op, target string) string {
		return fmt.Sprintf(`{"type":"user_field","field":%q,"operator":%q,"targetValue":%s,"idType":"userID"}`,
			name, op, target)
	}
	tests := []struct{ name, condition, want string }{
		{"missing date", field("signup", "before", `1600000000000`), `always "before"`},
		{"seconds", field("signup", "after", `1600000000`), "is in seconds"},
		{"seconds as a text", field("signup", "after", `"1600000000"`), "is in seconds"},
		{"not a date", field("signup", "after", `"never"`), "cannot be read"},
		{"no date", field("signup", "after", `null`), "a date is missing"},
		{"day", field("signup", "on", `1600000000000`), "days of UTC"},
		{"current time", `{"type":"current_time","operator":"gt","targetValue":1600000000000}`, "current time in seconds"},
		{"id list", field("company", "in_segment_list", `"vip"`), "give up on the whole flag"},
		{"no id type", `{"type":"unit_id","operator":"any","targetValue":["a"],"idType":""}`, "without a type of id"},
		{"environment", `{"type":"environment_field","field":"Tier","operator":"any","targetValue":["a"]}`, "lower case"},
		{"user_id", field("user_id", "any", `["a"]`), "a custom attribute before"},
		{"ip_address", field("ip_address", "any", `["a"]`), "is the IP address"},
		{"regular expression", field("plan", "str_matches", `"["`), "that Go cannot read"},
		{"number in a text", field("plan", "eq", `"42"`), "only equal for the shared core"},
		{"null in a list", field("plan", "array_contains_any", `["a",null]`), "a list has a null"},
		{"empty text in a list", field("plan", "any", `["a",""]`), "a list has an empty text"},
		{
			"bucket", `{"type":"user_bucket","operator":"neq","targetValue":249,"additionalValues":{"salt":"s"},` +
				`"idType":"userID"}`, "never equal to a number",
		},
		{"version", field("appVersion", "version_gt", `"1.2.3"`), "a version given as a number"},
		{"version as a number", field("appVersion", "version_gt", `2`), "is not a text"},
		{"date as a text", field("signup", "after", `"2020-09-13T12:26:40Z"`), "legacy Python SDK fails"},
		{"number in an array", field("tags", "array_contains_any", `["a",2.5]`), "not a text"},
		{"boolean", field("age", "gt", `5`), "a boolean and an empty text"},
		{
			"other case", `{"type":"unit_id","operator":"any","targetValue":["a"],"idType":"stableID"}`,
			"other capital letters",
		},
		{"nothing", field("plan", "any", `["a","b"]`), ""},
		{"nothing with ids", `{"type":"unit_id","operator":"in_segment_list","targetValue":"vip","idType":"userID"}`, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, warnings, err := statsig.Vendor{}.Import([]byte(gate(tt.condition)))
			require.NoError(t, err)
			if tt.want == "" {
				assert.Empty(t, warnings)
				return
			}
			assert.Contains(t, fmt.Sprint(warnings), tt.want)
		})
	}
}

func get(t *testing.T, url string) []byte {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
	require.NoError(t, err)
	req.Header.Set("STATSIG-API-KEY", serverKey)
	res, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = res.Body.Close() }()
	require.Equal(t, http.StatusOK, res.StatusCode)
	body, err := io.ReadAll(res.Body)
	require.NoError(t, err)
	return body
}

// TestV2Required has a document that the Go SDK accepts without what the core needs to read an autotune.
func TestV2Required(t *testing.T) {
	url, _ := service(t, []byte(`{"has_updates":true,"time":1,"cmab_configs":{"a":{"enabled":true,"idType":"userID",
		"salt":"s","sampleRate":0,"defaultValue":{},"groups":[{"name":"A","id":"a","parameterValues":{"v":1}}],
		"config":{"a":{"alpha":1,"intercept":1,"records":3}}},"b":{"enabled":true,"idType":"userID","salt":"s",
		"defaultValue":{},"groups":[{"name":"A","id":"a","parameterValues":{"v":1}}],"config":{}}}}`))
	var d struct {
		Autotunes map[string]struct {
			Version *int           `json:"version"`
			Config  map[string]any `json:"config"`
		} `json:"cmab_configs"`
	}
	require.NoError(t, json.Unmarshal(get(t, url+"/v2/download_config_specs"), &d))
	assert.NotNil(t, d.Autotunes["a"].Version)
	stats, _ := d.Autotunes["a"].Config["a"].(map[string]any)
	assert.NotNil(t, stats["weightsNumerical"])
	assert.NotNil(t, stats["weightsCategorical"])
	assert.NotNil(t, d.Autotunes["b"].Config, "a training without results is not the same as no training")
}

// TestV2NewLayerEval keeps a field that only the shared core reads.
func TestV2NewLayerEval(t *testing.T) {
	raw := []byte(`{"has_updates":true,"time":1,"layer_configs":[{"name":"l","type":"dynamic_config","salt":"s",
		"enabled":true,"idType":"userID","entity":"layer","defaultValue":{},"rules":[],"useNewLayerEval":true}]}`)
	_, warnings, err := statsig.Vendor{}.Import(raw)
	require.NoError(t, err)
	assert.Contains(t, fmt.Sprint(warnings), "useNewLayerEval")
	url, _ := service(t, raw)
	assert.Contains(t, string(get(t, url+"/v2/download_config_specs")), `"useNewLayerEval":true`)
}
