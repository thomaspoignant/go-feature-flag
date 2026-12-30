package statsig_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	reference "github.com/thomaspoignant/go-feature-flag/cmd/migration/reference/statsig"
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
		{"nothing", field("plan", "any", `["a","b"]`), ""},
		{"nothing with ids", `{"type":"unit_id","operator":"in_segment_list","targetValue":"vip","idType":"stableID"}`, ""},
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

// meaning removes what the shared core does not read from a /v2 document, and puts the conditions back in the rules.
func meaning(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var d map[string]any
	require.NoError(t, json.Unmarshal(raw, &d))
	table, _ := d["condition_map"].(map[string]any)
	for _, k := range []string{"condition_map", "time", "hashed_sdk_key_used", "layers", "id_lists"} {
		delete(d, k)
	}
	for _, group := range []string{"feature_gates", "dynamic_configs", "layer_configs"} {
		specs, _ := d[group].(map[string]any)
		for _, s := range specs {
			spec, _ := s.(map[string]any)
			delete(spec, "name")
			if group == "feature_gates" {
				delete(spec, "type") // no SDK reads it for a gate
			}
			rules, _ := spec["rules"].([]any)
			for _, r := range rules {
				rule, _ := r.(map[string]any)
				keys, _ := rule["conditions"].([]any)
				conditions := []any{}
				for _, k := range keys {
					c, ok := table[fmt.Sprint(k)].(map[string]any)
					require.True(t, ok, "condition %v is missing", k)
					if c["type"] == "public" {
						continue // always true
					}
					if c["type"] != "unit_id" && c["type"] != "user_bucket" {
						delete(c, "idType")
					}
					conditions = append(conditions, c)
				}
				rule["conditions"] = conditions
			}
		}
	}
	autotunes, _ := d["cmab_configs"].(map[string]any)
	for _, a := range autotunes {
		one, _ := a.(map[string]any)
		delete(one, "name")
		if groups, _ := one["groups"].([]any); len(groups) == 0 {
			// It never starts, whatever its settings are.
			for _, k := range []string{"enabled", "higherIsBetter", "sampleRate", "config"} {
				delete(one, k)
			}
		}
	}
	return withoutEmpty(d)
}

// withoutEmpty removes what is null or empty, that the core reads like a missing field.
func withoutEmpty(m map[string]any) map[string]any {
	for k, v := range m {
		switch x := v.(type) {
		case nil:
			delete(m, k)
		case string:
			if x == "" && k != "salt" {
				delete(m, k)
			}
		case map[string]any:
			if len(withoutEmpty(x)) == 0 && k != "config" {
				delete(m, k)
			}
		case []any:
			for _, one := range x {
				if o, ok := one.(map[string]any); ok {
					withoutEmpty(o)
				}
			}
		}
	}
	return m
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

// canonical writes a random document with the names that Statsig uses: the import does it too, with a warning.
func canonical(raw []byte) []byte {
	for _, op := range []string{"ANY", "Any"} {
		raw = bytes.ReplaceAll(raw, []byte(`"operator":"`+op+`"`), []byte(`"operator":"any"`))
	}
	return bytes.ReplaceAll(raw, []byte(`"salt":7`), []byte(`"salt":"seven"`))
}

// TestV2 compares our document for the SDKs built on the shared core with one written without our code.
func TestV2(t *testing.T) {
	for seed := range uint64(20) {
		raw := canonical(reference.Reference{}.RandomEnvironment(rand.New(rand.NewPCG(seed, 5)), 30))
		raw = objects(t, raw)
		url, _ := service(t, raw)
		want, err := reference.OriginalV2(raw)
		require.NoError(t, err)
		require.Equal(t, meaning(t, want), meaning(t, get(t, url+"/v2/download_config_specs")), "seed %d", seed)
	}
}

// objects replaces the values that are not objects. The import changes them, and says so.
func objects(t *testing.T, raw []byte) []byte {
	t.Helper()
	var d map[string]any
	require.NoError(t, json.Unmarshal(raw, &d))
	fix := func(o map[string]any, k string) {
		if _, ok := o[k].(map[string]any); !ok {
			o[k] = map[string]any{}
		}
	}
	for _, group := range []string{"dynamic_configs", "layer_configs"} {
		for _, s := range d[group].([]any) {
			s := s.(map[string]any)
			s["type"] = "dynamic_config"
			fix(s, "defaultValue")
			for _, r := range s["rules"].([]any) {
				fix(r.(map[string]any), "returnValue")
			}
		}
	}
	autotunes, _ := d["cmab_configs"].(map[string]any)
	for _, c := range autotunes {
		c := c.(map[string]any)
		fix(c, "defaultValue")
		groups, _ := c["groups"].([]any)
		for _, g := range groups {
			fix(g.(map[string]any), "parameterValues")
		}
	}
	raw, err := json.Marshal(d)
	require.NoError(t, err)
	return raw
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
