package statsig_test

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
	reference "github.com/thomaspoignant/go-feature-flag/cmd/migration/reference/statsig"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/server"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors/statsig"
)

var (
	_ server.Watcher          = statsig.Vendor{}
	_ server.ContextConverter = statsig.Vendor{}
)

// full adds the fields that Statsig always writes in a condition.
func full(condition string) string {
	c := map[string]any{}
	if json.Unmarshal([]byte(condition), &c) != nil {
		return condition
	}
	out := strings.TrimSuffix(strings.TrimSpace(condition), "}")
	for _, f := range [][2]string{
		{"targetValue", "null"}, {"operator", "null"}, {"field", "null"}, {"additionalValues", "{}"},
		{"idType", `"userID"`},
	} {
		if _, ok := c[f[0]]; !ok {
			out += `,"` + f[0] + `":` + f[1]
		}
	}
	return out + "}"
}

// gate builds a document with the gate "g" that has one rule for everybody who meets the condition.
func gate(condition string) string {
	return `{"has_updates":true,"time":1,"dynamic_configs":[],"layer_configs":[],"layers":{},
		"feature_gates":[{"name":"g","type":"feature_gate","salt":"s","enabled":true,
		"defaultValue":false,"idType":"userID","entity":"feature_gate","rules":[{"name":"r","id":"r","salt":"r",
		"passPercentage":100,"returnValue":true,"idType":"userID","conditions":[` + full(condition) + `]}]}]}`
}

func config(spec string) string {
	return `{"has_updates":true,"time":1,"dynamic_configs":[{"name":"c","type":"dynamic_config","salt":"s",
		"enabled":true,"idType":"userID","entity":"experiment",` + spec + `}]}`
}

func TestImportConditions(t *testing.T) {
	tests := []struct {
		name, condition string
		want            *flagfile.Condition
		warning         string
	}{
		{"public", `{"type":"public"}`, nil, ""},
		{
			"user field", `{"type":"user_field","field":"email","operator":"any","targetValue":["a","b"]}`,
			&flagfile.Condition{Op: "any", Attribute: "email", Values: []any{"a", "b"}}, "",
		},
		{
			"gate", `{"type":"pass_gate","targetValue":"other"}`,
			&flagfile.Condition{Op: "pass_gate", Values: []any{"other"}}, "",
		},
		{
			"bucket", `{"type":"user_bucket","operator":"any","targetValue":[1,2],"idType":"companyID",
				"additionalValues":{"salt":"x"}}`,
			&flagfile.Condition{
				Op: "any", Kind: "user_bucket", Values: []any{1.0, 2.0},
				Split: &flagfile.Split{Method: "statsig-user-bucket", Attribute: "companyID", Salt: "x"},
			}, "other capital letters",
		},
		{
			"id list", `{"type":"unit_id","operator":"in_segment_list","targetValue":"vip","idType":"userID"}`,
			&flagfile.Condition{Op: "in_segment_list", Kind: "unit_id", Attribute: "userID", Values: []any{"vip"}}, "",
		},
		{
			"country of the address", `{"type":"ip_based","field":"country","operator":"any","targetValue":["FR"]}`,
			&flagfile.Condition{Op: "any", Kind: "ip_based", Attribute: "country", Values: []any{"FR"}}, "own table",
		},
		{
			"one value instead of a list", `{"type":"user_field","field":"email","operator":"any","targetValue":"a"}`,
			&flagfile.Condition{Op: "any", Attribute: "email", Values: []any{"a"}, Extra: map[string]any{"notAList": true}},
			"needs a list",
		},
		{
			"several gates", `{"type":"multi_pass_gate","operator":"any","targetValue":["a"]}`,
			&flagfile.Condition{Op: "any", Kind: "multi_pass_gate", Values: []any{"a"}}, `"multi_pass_gate" is not supported`,
		},
		{
			"unknown operator", `{"type":"user_field","field":"a","operator":"sounds_like","targetValue":"a"}`,
			&flagfile.Condition{Op: "sounds_like", Attribute: "a", Values: []any{"a"}}, `"sounds_like" is not supported`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			file, warnings, err := statsig.Vendor{}.Import([]byte(gate(tt.condition)))
			require.NoError(t, err)
			rule := file.Flags["gate:g"].Targeting[0]
			if rule.If != nil && rule.If.Extra != nil {
				if delete(rule.If.Extra, "asImported"); len(rule.If.Extra) == 0 {
					rule.If.Extra = nil
				}
			}
			assert.Equal(t, tt.want, rule.If)
			if tt.warning == "" {
				assert.Empty(t, warnings)
				return
			}
			require.Len(t, warnings, 1)
			assert.Contains(t, warnings[0].Message, tt.warning)
			if tt.name != "bucket" { // this warning is said once for the document
				assert.Equal(t, "gate:g", warnings[0].Flag)
			}
		})
	}
}

func TestImportWarnings(t *testing.T) {
	loop := func(next int) string {
		return `{"type":"pass_gate","targetValue":"g` + string(rune('0'+next)) + `"}`
	}
	tests := []struct {
		name, document, want string
	}{
		{"parameter stores", `{"has_updates":true,"param_stores":{"a":{}}}`, "parameter stores"},
		{"environment", `{"has_updates":true,"default_environment":"dev"}`, "gives an environment"},
		{"overrides", `{"has_updates":true,"overrides":{"a":[]}}`, "evaluate another flag"},
		{"list in another case", `{"has_updates":true,"Feature_gates":[{"name":"g"}]}`, "will see these flags"},
		{"autotunes in another case", `{"has_updates":true,"Cmab_configs":{"a":{}}}`, "will see these flags"},
		{"null rule", `{"has_updates":true,"feature_gates":[{"name":"g","rules":[null]}]}`, "a null value, a rule of gate:g"},
		{"override rule", `{"has_updates":true,"override_rules":{"r":{}}}`, `the override rule r has no "idType"`},
		{"wrong type", `{"has_updates":true,"feature_gates":[{"name":5}]}`, "refuses the whole document"},
		{"not a rule", config(`"rules":[5]`), "a rule is not an object"},
		{"disabled", strings.Replace(gate(""), `"enabled":true`, `"enabled":false`, 1), "disabled in Statsig and has rules"},
		{"default of a gate", strings.Replace(gate(""), `"defaultValue":false`, `"defaultValue":true`, 1), "default value"},
		{"rule giving false", strings.Replace(gate(""), `"returnValue":true`, `"returnValue":false`, 1), "gives false"},
		{"no type of id", strings.Replace(gate(""), `"idType":"userID"`, `"new":1`, 1), `has no "idType"`},
		{"other case", strings.Replace(gate(""), `"salt":"s"`, `"Salt":"s"`, 1), "case-sensitive"},
		{"other type", strings.Replace(config(`"rules":[]`), `"dynamic_config"`, `"other"`, 1), "an empty value"},
		{
			"large number in a condition",
			gate(`{"type":"user_field","field":"n","operator":"any","targetValue":[9007199254740993]}`), "2^53",
		},
		{"missing id list", `{"has_updates":true,"id_lists":{"vip":true}}`, "content of this id list is missing"},
		{"upper case", gate(`{"type":"PASS_GATE","targetValue":"x"}`), "lower case"},
		{"list as value", config(`"rules":[],"defaultValue":[1]`), "not an object"},
		{
			"empty salt", strings.NewReplacer(`"salt":"r"`, `"salt":""`, `Percentage":100`, `Percentage":50`).Replace(gate("")),
			"empty salt",
		},
		{"gate reading itself", gate(`{"type":"pass_gate","targetValue":"g"}`), "depends on itself"},
		{"gate reading another", gate(loop(1)), ""},
		{
			"two definitions", `{"has_updates":true,"feature_gates":[{"name":"g","type":"feature_gate"},
				{"name":"g","type":"feature_gate"}]}`, "several times",
		},
		{
			"trained autotune", `{"has_updates":true,"cmab_configs":{"a":{"enabled":true,"sampleRate":0.1,"config":{},
				"groups":[{"name":"A","id":"a","parameterValues":{}}]}}}`, "random",
		},
		{
			"hidden autotune", `{"has_updates":true,"dynamic_configs":[{"name":"a","type":"dynamic_config"}],
				"cmab_configs":{"a":{"enabled":true}}}`, "only sees the autotune",
		},
		{"gate serving a config", strings.Replace(gate(""), `"id":"r"`, `"id":"r","configDelegate":"x"`, 1), "not supported"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, warnings, err := statsig.Vendor{}.Import([]byte(tt.document))
			require.NoError(t, err)
			var all strings.Builder
			for _, w := range warnings {
				all.WriteString(w.Message + "\n")
			}
			if tt.want == "" {
				assert.Empty(t, warnings)
			}
			assert.Contains(t, all.String(), tt.want)
		})
	}
}

func TestImportErrors(t *testing.T) {
	for name, raw := range map[string]string{
		"empty": ``, "text": `hello`, "list": `[]`, "nothing": `{}`, "no update": `{"has_updates":false}`,
	} {
		t.Run(name, func(t *testing.T) {
			_, _, err := statsig.Vendor{}.Import([]byte(raw))
			assert.Error(t, err)
		})
	}
}

// TestSameNames checks that a gate, a config and a layer with the same name stay apart.
func TestSameNames(t *testing.T) {
	file, _, err := statsig.Vendor{}.Import([]byte(`{"has_updates":true,
		"feature_gates":[{"name":"home","type":"feature_gate"}],
		"dynamic_configs":[{"name":"home","type":"dynamic_config"}],
		"layer_configs":[{"name":"home","type":"dynamic_config"}]}`))
	require.NoError(t, err)
	assert.Len(t, file.Flags, 3)
	for _, key := range []string{"gate:home", "config:home", "layer:home"} {
		assert.Contains(t, file.Flags, key)
	}
}

func TestRoundTrip(t *testing.T) {
	for seed := range uint64(30) {
		raw := reference.Reference{}.RandomEnvironment(rand.New(rand.NewPCG(seed, 5)), 25)
		file, _, err := statsig.Vendor{}.Import(raw)
		require.NoError(t, err)
		first, err := statsig.Vendor{}.Render(file)
		require.NoError(t, err)

		data, err := file.Marshal("yaml")
		require.NoError(t, err)
		read, err := flagfile.Parse(data)
		require.NoError(t, err)
		again, err := statsig.Vendor{}.Render(read)
		require.NoError(t, err)
		require.JSONEq(t, string(first), string(again), "the YAML file loses something")

		file, _, err = statsig.Vendor{}.Import(first)
		require.NoError(t, err)
		again, err = statsig.Vendor{}.Render(file)
		require.NoError(t, err)
		require.JSONEq(t, string(first), string(again), "seed %d", seed)
	}
}

// TestEdit changes the flag file by hand: the engine and the document must both follow, or the edit is refused.
func TestEdit(t *testing.T) {
	doc := `{"has_updates":true,"time":1,"feature_gates":[],"dynamic_configs":[{"name":"button","type":"dynamic_config",
		"salt":"s","enabled":true,"idType":"userID","entity":"experiment","defaultValue":{"color":"grey"},"rules":[
		{"name":"Control","groupName":"Control","id":"1","salt":"1","passPercentage":100,"returnValue":{"color":"red"},
		"idType":"userID","conditions":[{"type":"user_field","field":"country","operator":"any","targetValue":["FR"],
		"additionalValues":{},"idType":"userID"}]}]}],"layer_configs":[]}`
	tests := []struct {
		name  string
		edit  func(f *flagfile.Flag)
		color string
		err   string
	}{
		{"nothing", func(*flagfile.Flag) {}, "red", ""},
		{"value", func(f *flagfile.Flag) { f.Variations["Control"] = map[string]any{"color": "blue"} }, "blue", ""},
		{"condition", func(f *flagfile.Flag) { f.Targeting[0].If.Values = []any{"US"} }, "grey", ""},
		{"percentage", func(f *flagfile.Flag) { f.Targeting[0].Split.Buckets[0].Weight = 0 }, "grey", ""},
		{"kill switch", func(f *flagfile.Flag) { f.Disable = true }, "grey", ""},
		{"everybody", func(f *flagfile.Flag) { f.Targeting[0].If = nil }, "red", ""},
		{"negate", func(f *flagfile.Flag) { f.Targeting[0].If.Negate = true }, "", "negate"},
		{"any", func(f *flagfile.Flag) {
			f.Targeting[0].If = &flagfile.Condition{Any: []flagfile.Condition{*f.Targeting[0].If}}
		}, "", `"all"`},
		{"other default", func(f *flagfile.Flag) {
			f.Targeting, f.DefaultRule.Variation = nil, flagfile.Ptr("Control")
		}, "red", ""},
		{"other default, switched off", func(f *flagfile.Flag) {
			f.Disable, f.DefaultRule.Variation = true, flagfile.Ptr("Control")
		}, "grey", ""},
		{"percentage for the others", func(f *flagfile.Flag) {
			f.DefaultRule, f.Targeting = &flagfile.Rule{Split: f.Targeting[0].Split}, nil
		}, "red", ""},
		{"default with a condition", func(f *flagfile.Flag) {
			f.DefaultRule = &flagfile.Rule{Variation: flagfile.Ptr("Control"), Name: "x", OnMiss: flagfile.OnMissOff}
		}, "", "defaultRule only has"},
		{"no split", func(f *flagfile.Flag) {
			f.Targeting[0].Split, f.Targeting[0].Variation = nil, flagfile.Ptr("Control")
		}, "red", ""},
		{"no salt", func(f *flagfile.Flag) { f.Targeting[0].Split.Salt = "" }, "", "salt"},
		{"two buckets", func(f *flagfile.Flag) {
			s := f.Targeting[0].Split
			s.Buckets = append(s.Buckets, s.Buckets[0])
		}, "", "one bucket"},
		{"text value", func(f *flagfile.Flag) { f.Variations["Control"] = "blue" }, "", "object"},
		{"unknown variation", func(f *flagfile.Flag) { f.Targeting[0].Split.Buckets[0].Variation = "x" }, "", "exist"},
		{"requirement", func(f *flagfile.Flag) { f.Requires = []flagfile.Requirement{{Flag: "x"}} }, "", "requires"},
	}
	user := map[string]any{"userID": "a", "country": "FR"}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			file, _, err := statsig.Vendor{}.Import([]byte(doc))
			require.NoError(t, err)
			tt.edit(file.Flags["config:button"])
			raw, err := statsig.Vendor{}.Render(file)
			if tt.err != "" {
				require.ErrorContains(t, err, tt.err)
				return
			}
			require.NoError(t, err)
			en, err := engine.New(file, statsig.Vendor{}.Dialect())
			require.NoError(t, err)
			assert.Equal(t, map[string]any{"color": tt.color}, en.Evaluate("config:button", user).Value)
			official, err := reference.Reference{}.New(raw)
			require.NoError(t, err)
			defer official.Close()
			assert.Equal(t, map[string]any{"color": tt.color}, official.Evaluate("config:button", user).Value)
		})
	}
}

// TestExploration compares proportions: an autotune gives random answers to a part of the users.
func TestExploration(t *testing.T) {
	raw := []byte(`{"has_updates":true,"time":1,"cmab_configs":{"a":{"enabled":true,"idType":"userID","sampleRate":0.6,
		"higherIsBetter":true,"defaultValue":{},"groups":[{"name":"A","id":"a","parameterValues":{"v":1}},
		{"name":"B","id":"b","parameterValues":{"v":2}}],"config":{
		"a":{"alpha":1,"intercept":1,"records":2,"weightsNumerical":{"age":1},"weightsCategorical":{}},
		"b":{"alpha":2,"intercept":1,"records":3,"weightsNumerical":{"age":1},"weightsCategorical":{}}}}}}`)
	file, _, err := statsig.Vendor{}.Import(raw)
	require.NoError(t, err)
	en, err := engine.New(file, statsig.Vendor{}.Dialect())
	require.NoError(t, err)
	official, err := reference.Reference{}.New(raw)
	require.NoError(t, err)
	defer official.Close()
	const users = 8000
	want, got := map[string]float64{}, map[string]float64{}
	for i := range users {
		user := map[string]any{"userID": strconv.Itoa(i)}
		o := official.Evaluate("autotune:a", user)
		want[o.Variation+o.Reason] += 1.0 / users
		o = reference.Reference{}.Normalize(file, "autotune:a", en.Evaluate("autotune:a", user))
		got[o.Variation+o.Reason] += 1.0 / users
	}
	assert.Len(t, want, 3)
	assert.InDeltaMapValues(t, want, got, 0.04)
}

func TestFromOpenFeature(t *testing.T) {
	got := statsig.Vendor{}.FromOpenFeature(map[string]any{
		"targetingKey": "a", "Email": "a@b.c", "plan": "pro", "Custom": map[string]any{"age": 5.0}, "AppVersion": 2.0,
		"CustomIDs": map[string]any{"companyID": "x"},
	})
	assert.Equal(t, map[string]any{
		"userID": "a", "email": "a@b.c", "custom": map[string]any{"plan": "pro", "age": 5.0}, "appVersion": "2",
		"customIDs": map[string]any{"companyID": "x"},
	}, got)
}

func TestFetch(t *testing.T) {
	raw := reference.Reference{}.RandomEnvironment(rand.New(rand.NewPCG(4, 4)), 20)
	url, _ := service(t, raw)
	envs, err := statsig.Vendor{}.Fetch(t.Context(), vendors.FetchOptions{
		URL: url + "/v1", Keys: []string{"prod=" + serverKey},
	})
	require.NoError(t, err)
	require.Len(t, envs, 1)
	assert.Equal(t, "prod", envs[0].Name)
	without := func(data []byte) string {
		file, _, err := statsig.Vendor{}.Import(data)
		require.NoError(t, err)
		data, err = statsig.Vendor{}.Render(file)
		require.NoError(t, err)
		return string(data)
	}
	assert.JSONEq(t, without(raw), without(envs[0].Raw))

	_, err = statsig.Vendor{}.Fetch(t.Context(), vendors.FetchOptions{URL: url, Keys: []string{"secret-wrong"}})
	require.ErrorContains(t, err, "401")
	assert.NotContains(t, err.Error(), "secret-wrong")
}

func FuzzImport(f *testing.F) {
	f.Add(reference.Reference{}.RandomEnvironment(rand.New(rand.NewPCG(1, 5)), 9))
	f.Add([]byte(gate(`{"type":"user_bucket","operator":"any","targetValue":[1,null,"x"]}`)))
	malformed := reference.Reference{}.MalformedEnvironment(rand.New(rand.NewPCG(3, 5)), 9)
	f.Add(malformed)
	if v2, err := reference.OriginalV2(malformed); err == nil {
		f.Add(v2)
	}
	f.Add([]byte(`{"has_updates":true,"feature_gates":[null],"override_rules":{"a":null},"layers":null}`))
	f.Add([]byte(`{"has_updates":true,"cmab_configs":{"a":{"enabled":true,"groups":[{"id":"x"}],"config":{"x":{}}}}}`))
	users := []map[string]any{
		nil, {"userID": 5}, {"userID": "a", "custom": map[string]any{"a": []any{nil}}},
		{"customIDs": map[string]any{"x": nil, "stableID": "b"}, "ip": "::", "userAgent": "Mozilla"},
	}
	f.Fuzz(func(t *testing.T, raw []byte) {
		file, _, err := statsig.Vendor{}.Import(raw)
		if err != nil {
			return
		}
		en, err := engine.New(file, statsig.Vendor{}.Dialect())
		if err != nil {
			t.Fatalf("an imported file must be valid: %v", err)
		}
		for key := range file.Flags {
			for _, u := range users {
				en.Evaluate(key, u)
			}
		}
		out, err := statsig.Vendor{}.Render(file)
		if err != nil {
			t.Fatalf("an imported file must have a document: %v", err)
		}
		if !json.Valid(out) {
			t.Fatal("not a JSON document")
		}
		v2, _, err := statsig.ServedDocuments(en, users)
		if err != nil || !json.Valid(v2) {
			t.Fatalf("an imported file must be served: %v", err)
		}
	})
}

// TestLargeNumbers checks that values keep every digit. Go cannot see the difference, but Python, Java or Ruby can.
func TestLargeNumbers(t *testing.T) {
	const large = "9007199254740993" // 2^53 + 1
	config := `{"name":"c","type":"dynamic_config","enabled":true,"defaultValue":%s,"rules":[` +
		`{"id":"r","passPercentage":100,"returnValue":%s,"conditions":[{"type":"public"}]}]}`
	const small, big = `{"n":1}`, `{"list":[{"n":` + large + `}]}`
	tests := []struct{ name, field string }{
		{"default value", `"dynamic_configs":[` + fmt.Sprintf(config, big, small) + `]`},
		{"value of a rule", `"dynamic_configs":[` + fmt.Sprintf(config, small, big) + `]`},
		{"layer", `"layer_configs":[` + fmt.Sprintf(config, small, big) + `]`},
		{"autotune group", `"cmab_configs":{"a":{"enabled":true,"defaultValue":{},"groups":[` +
			`{"name":"A","id":"a","parameterValues":` + big + `}]}}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			file, warnings, err := statsig.Vendor{}.Import([]byte(`{"has_updates":true,` + tt.field + `}`))
			require.NoError(t, err)
			for _, w := range warnings {
				assert.NotContains(t, w.Message, "2^53")
			}
			data, err := file.Marshal("yaml")
			require.NoError(t, err)
			assert.Contains(t, string(data), large)
			back, err := flagfile.Parse(data)
			require.NoError(t, err)
			sent, err := statsig.Vendor{}.Render(back)
			require.NoError(t, err)
			assert.Contains(t, string(sent), large)
		})
	}
	t.Run("example", func(t *testing.T) {
		raw, err := os.ReadFile(filepath.Join("..", "..", "examples", "statsig", "production.original.json"))
		require.NoError(t, err)
		const old = `{"maxUploads":100}`
		require.Contains(t, string(raw), old)
		file, _, err := statsig.Vendor{}.Import(
			[]byte(strings.Replace(string(raw), old, `{"maxUploads":`+large+`}`, 1)))
		require.NoError(t, err)
		sent, err := statsig.Vendor{}.Render(file)
		require.NoError(t, err)
		url, _ := service(t, sent)
		assert.Contains(t, string(get(t, url+"/v1/download_config_specs")), large)
		assert.Contains(t, string(get(t, url+"/v2/download_config_specs")), large)
		code, body, _ := do(t, "POST", url+"/v1/initialize?k="+clientKey, nil,
			[]byte(`{"user":{"userID":"u","custom":{"plan":"pro"}}}`))
		assert.Equal(t, 200, code)
		assert.Contains(t, string(body), large)
	})
}

// TestImportBuckets has lists of buckets that the SDKs do not read alike. The values are the ones that can match.
func TestImportBuckets(t *testing.T) {
	const python, golang = "the legacy Python SDK refuses the whole document", "the Go SDK refuses the whole document"
	tests := []struct {
		name, operator, target string
		values                 []any
		warnings, not          []string
	}{
		{"numbers", "any", `[335, 336]`, []any{335.0, 336.0}, nil, []string{python, golang}},
		{"empty", "any", `[]`, []any{}, nil, []string{python, golang}},
		{"one number", "none", `335`, []any{335.0}, []string{"needs a list", python}, []string{golang}},
		{"a text with numbers", "none", `"335"`, []any{"335"}, []string{"needs a list"}, []string{python, golang}},
		{"not an integer", "any", `[5.5]`, []any{5.5}, []string{"read 5, others never find it"}, []string{python, golang}},
		{"capital letters", "ANY", `[5, 5.5]`, []any{5.0}, []string{"not an integer"}, []string{"read 5"}},
		{"texts", "any", `["x"]`, []any{"x"}, []string{python, golang}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			raw := gate(`{"type":"user_bucket","operator":"` + tt.operator + `","targetValue":` + tt.target + `}`)
			file, warnings, err := statsig.Vendor{}.Import([]byte(raw))
			require.NoError(t, err)
			assert.Equal(t, tt.values, file.Flags["gate:g"].Targeting[0].If.Values)
			all := fmt.Sprint(warnings)
			for _, text := range tt.warnings {
				assert.Contains(t, all, text)
			}
			for _, text := range tt.not {
				assert.NotContains(t, all, text)
			}
		})
	}
}
