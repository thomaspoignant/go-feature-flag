package growthbook

import (
	"encoding/json"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
)

const sample = `{
  "status": 200, "dateUpdated": "2026-01-02T03:04:05Z",
  "savedGroups": {"staff": {"type": "list", "attributeKey": "email", "values": ["ann@corp.com"]}, "old": ["a", 1]},
  "contextualBandits": {},
  "features": {
    "beta": {"defaultValue": true},
    "checkout": {"defaultValue": "blue", "rules": [
      {"id": "gate", "parentConditions": [{"id": "beta", "condition": {"value": true}, "gate": true}]},
      {"id": "staff", "condition": {"$savedGroup": {"id": "staff"}, "age": {"$gte": 18, "$lt": 65}}, "force": "green"},
      {"id": "share", "force": "red", "coverage": 0.3, "hashAttribute": "company", "hashVersion": 2, "seed": "s1"},
      {"id": "test", "key": "exp-1", "name": "Button", "phase": "1", "hashAttribute": "id", "hashVersion": 2,
       "variations": ["blue", "blue", "red"], "weights": [0.2, 0.3, 0.5], "coverage": 0.8,
       "namespace": ["pricing", 0, 0.5], "meta": [{"key": "c", "passthrough": true}, {"key": "1"}, {"key": "2"}],
       "condition": {"$or": [{"country": {"$in": ["FR", "BE"]}}, {"$not": {"tags": {"$elemMatch": {"$eq": "x"}}}}]}},
      {"id": "last", "hashVersion": 1, "ranges": [[0, 0.1], [0.5, 0.6]], "variations": [{"a": 1}, null],
       "filters": [{"seed": "f", "hashVersion": 2, "ranges": [[0, 0.5], [0.7, 1]]}]}
    ]}
  }}`

func TestImport(t *testing.T) {
	file, warnings, err := Vendor{}.Import([]byte(sample))
	require.NoError(t, err)
	assert.Empty(t, warnings)
	f := file.Flags["checkout"]
	assert.Equal(t, map[string]any{
		"blue": "blue", "blue-2": "blue", "green": "green", "red": "red", "json": map[string]any{"a": 1.0}, "null": nil,
	}, f.Variations)
	assert.Equal(t, "blue", *f.DefaultRule.Variation)
	beta := flagfile.Condition{Op: "prerequisite", Attribute: "beta", All: []flagfile.Condition{
		{Op: "is", Attribute: "value", Values: []any{true}},
	}}
	assert.Equal(t, []flagfile.Rule{
		{Name: "gate", Kind: "gate", If: &flagfile.Condition{Not: &beta}},
		{Name: "staff", Variation: flagfile.Ptr("green"), If: &flagfile.Condition{All: []flagfile.Condition{
			{Op: "savedGroup", Values: []any{"staff"}},
			{All: []flagfile.Condition{
				{Op: "gte", Attribute: "age", Values: []any{18.0}}, {Op: "lt", Attribute: "age", Values: []any{65.0}},
			}},
		}}},
		{Name: "share", Split: &flagfile.Split{Method: "fnv32a-v2", Attribute: "company", Salt: "s1", Buckets: []flagfile.Bucket{
			{Variation: "red", Weight: 0.3},
		}}},
		{
			Name: "test", Kind: "experiment", Extra: map[string]any{"key": "exp-1", "name": "Button", "phase": "1"},
			If: &flagfile.Condition{All: []flagfile.Condition{
				{Op: "inRange", Values: []any{[]any{0.0, 0.5}}, Split: &flagfile.Split{
					Method: "fnv32a-v1", Attribute: "id", Salt: "__pricing",
				}},
				{Any: []flagfile.Condition{
					{Op: "in", Attribute: "country", Values: []any{"FR", "BE"}},
					{Not: &flagfile.Condition{Op: "elemMatch", Attribute: "tags", All: []flagfile.Condition{{Op: "eq", Values: []any{"x"}}}}},
				}},
			}},
			Split: &flagfile.Split{
				Method: "fnv32a-v2", Attribute: "id", Salt: "exp-1", Extra: map[string]any{"coverage": 0.8},
				Buckets: []flagfile.Bucket{
					{Variation: "blue", Weight: 0.2, Extra: map[string]any{"key": "c", "passthrough": true}},
					{Variation: "blue-2", Weight: 0.3, Extra: map[string]any{"key": "1"}},
					{Variation: "red", Weight: 0.5, Extra: map[string]any{"key": "2"}},
				},
			},
		},
		{
			Name: "last", Kind: "experiment",
			If: &flagfile.Condition{Op: "inRange", Values: []any{[]any{0.0, 0.5}, []any{0.7, 1.0}}, Split: &flagfile.Split{
				Method: "fnv32a-v2", Salt: "f",
			}},
			Split: &flagfile.Split{Method: "fnv32a-v1", Salt: "checkout", Buckets: []flagfile.Bucket{
				{Variation: "json", Extra: map[string]any{"range": []any{0.0, 0.1}}},
				{Variation: "null", Extra: map[string]any{"range": []any{0.5, 0.6}}},
			}},
		},
	}, f.Targeting)
	assert.Equal(t, map[string]*flagfile.Segment{
		"staff": {Extra: map[string]any{"type": "list"}, Rules: []flagfile.SegmentRule{
			{If: &flagfile.Condition{Op: "in", Attribute: "email", Values: []any{"ann@corp.com"}}},
		}},
		"old": {Extra: map[string]any{"type": "values"}, Rules: []flagfile.SegmentRule{
			{If: &flagfile.Condition{Op: "in", Values: []any{"a", 1.0}}},
		}},
	}, file.Segments)
}

func TestRenderRoundTrip(t *testing.T) {
	file, _, err := Vendor{}.Import([]byte(sample))
	require.NoError(t, err)
	got, err := Vendor{}.Render(file)
	require.NoError(t, err)
	var want map[string]any
	require.NoError(t, json.Unmarshal([]byte(sample), &want))
	delete(want, "status")
	delete(want, "dateUpdated")
	data, err := json.Marshal(want)
	require.NoError(t, err)
	assert.JSONEq(t, string(data), string(got))
}

// The gates are rules of the flag file, and go back in one rule: the SDKs then evaluate each prerequisite once.
func TestGates(t *testing.T) {
	const doc = `{"savedGroups":{},"contextualBandits":{},"features":{"a":{"defaultValue":1},"b":{"defaultValue":1},"c":{
		"defaultValue":1,"rules":[
			{"id":"r","force":2,"condition":{"x":1},"parentConditions":[
				{"id":"a","condition":{"value":1}},{"id":"b","condition":{"value":1},"gate":true},
				{"id":"a","condition":{"value":2},"gate":true},{"id":"b","condition":{}}]},
			{"id":"only","parentConditions":[{"id":"a","condition":{"value":1},"gate":true}]},
			{"id":"other","force":3,"parentConditions":[{"id":"a","condition":{"value":1}}]}]}}}`
	file, warnings, err := Vendor{}.Import([]byte(doc))
	require.NoError(t, err)
	assert.Empty(t, warnings)
	kinds := []string{}
	for _, r := range file.Flags["c"].Targeting {
		kinds = append(kinds, r.Name+" "+r.Kind)
	}
	assert.Equal(t, []string{"r gate", "r gate", "r ", "only gate", "other "}, kinds)
	got, err := Vendor{}.Render(file)
	require.NoError(t, err)
	assert.JSONEq(t, doc, string(got))
}

func TestImportErrorsAndWarnings(t *testing.T) {
	rule := func(r string) string { return `{"features":{"a":{"defaultValue":1,"rules":[` + r + `]}}}` }
	tests := []struct {
		name, raw, wantErr, warning string
	}{
		{"not JSON", `<html>`, "invalid character", ""},
		{"error of the server", `{"status":400,"error":"Invalid key"}`, "no \"features\"", ""},
		{"encrypted", `{"features":{},"encryptedFeatures":"abc.def"}`, "decryption key", ""},
		{"encrypted groups", `{"features":{},"encryptedSavedGroups":"abc.def"}`, "decryption key", ""},
		{"wrong type", rule(`{"force":1,"coverage":"x"}`), "cannot unmarshal", ""},
		{"wrong namespace", rule(`{"variations":[1,2],"namespace":["x"]}`), "namespace", ""},
		{"wrong namespace type", rule(`{"variations":[1,2],"namespace":["x",1,"y"]}`), "namespace", ""},
		{"empty", `{"features":{},"savedGroups":null,"experiments":[],"interleavings":{}}`, "", ""},
		{"null feature", `{"features":{"a":null}}`, "", "is null"},
		{"visual editor", `{"features":{},"experiments":[{"key":"x"}]}`, "", "not feature flags"},
		{"no value", rule(`{"id":"x"}`), "", "no value"},
		{"one variation", rule(`{"variations":[1]}`), "", "two variations"},
		{"both variations", rule(`{"variations":[1,2],"contextualVariations":[1,2]}`), "", "two lists"},
		{"hash version", rule(`{"variations":[1,2],"hashVersion":3}`), "", "hash version 3"},
		{"filter version", rule(`{"force":1,"filters":[{"hashVersion":3}]}`), "", "hash version 3"},
		{"useless version", rule(`{"force":1,"hashVersion":3}`), "", ""},
		{"tracks", rule(`{"force":1,"tracks":[]}`), "", "remote evaluation"},
		{"sticky", rule(`{"variations":[1,2],"fallbackAttribute":"x"}`), "", "sticky"},
		{"sticky version", rule(`{"variations":[1,2],"minBucketVersion":1}`), "", "only once"},
		{"weights", rule(`{"variations":[1,2],"weights":[1,2]}`), "", "equal weights"},
		{"negative weights", rule(`{"variations":[1,2],"weights":[-0.5,1.5]}`), "", "equal weights"},
		{"meta", rule(`{"variations":[1,2],"meta":[{"key":"x"}]}`), "", "meta"},
		{"too much meta", rule(`{"variations":[1,2],"meta":[{},{},{}]}`), "", "do not exist"},
		{"empty filters", rule(`{"variations":[1,2],"filters":[],"namespace":["a",0,1]}`), "", "ignores the namespace"},
		{"empty ranges", rule(`{"variations":[1,2],"ranges":[]}`), "", "includes nobody"},
		{"unknown operator", rule(`{"force":1,"condition":{"a":{"$future":1}}}`), "", `"$future" is unknown`},
		{"malformed", rule(`{"force":1,"condition":{"$or":4}}`), "", "malformed"},
		{"not a condition", rule(`{"force":1,"condition":4}`), "", "malformed"},
		{"list", rule(`{"force":1,"condition":{"a":{"$in":4}}}`), "", `"$in" is invalid`},
		{"regex", rule(`{"force":1,"condition":{"a":{"$regex":"(?=x)"}}}`), "", "not supported by the Go SDK"},
		{"list equality", rule(`{"force":1,"condition":{"a":{"$eq":[1]}}}`), "", "never equal"},
		{"remote group", `{"features":{},"savedGroups":{"x":{"type":"remote","attributeKey":"id"}}}`, "", "remote"},
		{"new group", `{"features":{},"savedGroups":{"x":{"type":"future"}}}`, "", `type "future"`},
		{"invalid group", `{"features":{},"savedGroups":{"x":4}}`, "", "invalid"},
		{"invalid bandit", `{"features":{},"contextualBandits":{"x":true}}`, "", "invalid"},
		{"missing bandit", `{"features":{},"contextualBandits":{"x":null}}`, "", ""},
		{"invalid context", `{"features":{},"contextualBandits":{"x":{"contexts":[4]}}}`, "", "a context is invalid"},
		{"no leaf", `{"features":{},"contextualBandits":{"x":{"contexts":[{"weights":[1]}]}}}`, "", "leafId"},
		{"leaf", `{"contextualBandits":{"x":{"contexts":[{"leafId":1,"weights":[1]}]}},
			"features":{"a":{"rules":[{"contextualBanditRef":"x","contextualVariations":[1,2]}]}}}`, "", "one valid weight per variation"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			file, warnings, err := Vendor{}.Import([]byte(tt.raw))
			if tt.wantErr != "" {
				assert.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			_, err = Vendor{}.Render(file)
			require.NoError(t, err)
			if tt.warning == "" {
				assert.Empty(t, warnings)
				return
			}
			require.Len(t, warnings, 1)
			assert.Contains(t, warnings[0].Message, tt.warning)
		})
	}
}

// An edited file must change both our answers and the document of the SDKs, or be refused.
func TestEditedFile(t *testing.T) {
	ann := map[string]any{"id": "u1", "email": "ann@corp.com", "age": 30.0, "pets": []any{map[string]any{"name": "rex", "age": 3.0}}}
	staff := func(f *flagfile.File) *flagfile.Rule { return &f.Flags["checkout"].Targeting[1] }
	leafOf := func(c flagfile.Condition) func(*flagfile.File) {
		return func(f *flagfile.File) { staff(f).If = &c }
	}
	tests := []struct {
		name    string
		edit    func(f *flagfile.File)
		want    any
		wantErr string
	}{
		{"unchanged", func(*flagfile.File) {}, "green", ""},
		{"segment", func(f *flagfile.File) {
			f.Segments["staff"].Rules[0].If.Values = nil
			f.Flags["checkout"].Targeting = f.Flags["checkout"].Targeting[:2]
		}, "blue", ""},
		{"segment with several rules", func(f *flagfile.File) {
			f.Segments["staff"] = &flagfile.Segment{Rules: []flagfile.SegmentRule{
				{If: &flagfile.Condition{Op: "gt", Attribute: "age", Values: []any{50.0}}, Exclude: true}, {},
			}}
		}, "green", ""},
		{"segment excluding", func(f *flagfile.File) {
			f.Segments["staff"] = &flagfile.Segment{Rules: []flagfile.SegmentRule{
				{If: &flagfile.Condition{Op: "gt", Attribute: "age", Values: []any{20.0}}, Exclude: true},
				{If: &flagfile.Condition{Op: "exists", Attribute: "id", Values: []any{true}}}, {},
			}}
			f.Flags["checkout"].Targeting = f.Flags["checkout"].Targeting[:2]
		}, "blue", ""},
		{"gate closed", func(f *flagfile.File) { f.Flags["beta"].DefaultRule.Variation = nil }, nil, ""},
		{"disabled", func(f *flagfile.File) { f.Flags["checkout"].Disable = true }, nil, "set offVariation"},
		{"disabled boolean", func(f *flagfile.File) {
			f.Flags["checkout"] = &flagfile.Flag{
				Disable: true, Variations: map[string]any{"on": true}, DefaultRule: &flagfile.Rule{Variation: flagfile.Ptr("on")},
			}
		}, false, ""},
		{"disabled with a value", func(f *flagfile.File) {
			f.Flags["checkout"].Disable, f.Flags["checkout"].OffVariation = true, flagfile.Ptr("red")
		}, "red", ""},
		{"default rule with a split", func(f *flagfile.File) {
			c := f.Flags["checkout"]
			c.Targeting, c.OffVariation = nil, flagfile.Ptr("red")
			c.DefaultRule = &flagfile.Rule{Split: &flagfile.Split{Method: "fnv32a-v2", Salt: "x", Buckets: []flagfile.Bucket{{Variation: "green"}}}}
		}, "red", ""},
		{"rule without value", func(f *flagfile.File) { staff(f).Variation = nil }, nil, ""},
		{"nested any", leafOf(flagfile.Condition{Any: []flagfile.Condition{
			{Op: "eq", Attribute: "age", Values: []any{1.0}}, {Op: "eq", Attribute: "age", Values: []any{30.0}},
		}}), "green", ""},
		{"same operator twice", leafOf(flagfile.Condition{All: []flagfile.Condition{
			{Op: "ne", Attribute: "age", Values: []any{1.0}}, {Op: "ne", Attribute: "age", Values: []any{2.0}},
		}}), "green", ""},
		{"element without a property", func(f *flagfile.File) {
			staff(f).If = &flagfile.Condition{Op: "elemMatch", Attribute: "pets", All: []flagfile.Condition{
				{Not: &flagfile.Condition{Op: "is", Attribute: "name", Values: []any{"rex"}}},
			}}
			f.Flags["checkout"].Targeting = f.Flags["checkout"].Targeting[:2]
		}, "blue", ""},
		{"no default rule", func(f *flagfile.File) { f.Flags["checkout"].DefaultRule = nil }, "green", ""},

		{"unknown variation", func(f *flagfile.File) { staff(f).Variation = flagfile.Ptr("x") }, nil, "does not exist"},
		{"requires", func(f *flagfile.File) { f.Flags["beta"].Requires = []flagfile.Requirement{{Flag: "x"}} }, nil, "requires"},
		{"on miss", func(f *flagfile.File) { staff(f).OnMiss = "off" }, nil, "onMiss"},
		{"weights", func(f *flagfile.File) { f.Flags["checkout"].Targeting[3].Split.Buckets[0].Weight = 0.9 }, nil, "sum must be 1"},
		{"range and weight", func(f *flagfile.File) { f.Flags["checkout"].Targeting[4].Split.Buckets[0].Weight = 0.9 }, nil, "not both"},
		{"invalid range", func(f *flagfile.File) {
			f.Flags["checkout"].Targeting[4].Split.Buckets[0].Extra["range"] = 3.0
		}, nil, "two numbers"},
		{"invalid coverage", func(f *flagfile.File) { f.Flags["checkout"].Targeting[3].Split.Extra["coverage"] = 3.0 }, nil, "coverage"},
		{"experiment of one", func(f *flagfile.File) {
			s := f.Flags["checkout"].Targeting[3].Split
			s.Buckets = s.Buckets[1:2]
		}, nil, "two variations"},
		{"no salt", func(f *flagfile.File) { f.Flags["checkout"].Targeting[3].Split.Salt = "" }, nil, "salt"},
		{"method", func(f *flagfile.File) { f.Flags["checkout"].Targeting[3].Split.Method = "x" }, nil, "unknown method"},
		{"unknown segment type", func(f *flagfile.File) { f.Segments["staff"].Extra["type"] = "x" }, nil, "unknown type"},
		{"negate", leafOf(flagfile.Condition{Op: "eq", Attribute: "a", Values: []any{1.0}, Negate: true}), nil, "negate"},
		{"no value", leafOf(flagfile.Condition{Op: "eq", Attribute: "a"}), nil, "exactly one value"},
		{"no operator", leafOf(flagfile.Condition{Op: "x", Attribute: "a", Values: []any{1.0}}), nil, "does not exist"},
		{"no attribute", leafOf(flagfile.Condition{Op: "eq", Values: []any{1.0}}), nil, "attribute is missing"},
		{"object of operators", leafOf(flagfile.Condition{Op: "is", Attribute: "a", Values: []any{map[string]any{"$x": 1.0}}}), nil, "operators"},
		{"prerequisite not at the top", leafOf(flagfile.Condition{Any: []flagfile.Condition{{Op: "prerequisite", Attribute: "beta"}}}), nil,
			"first level"},
		{"negated prerequisite", leafOf(flagfile.Condition{Not: &flagfile.Condition{Op: "prerequisite", Attribute: "beta"}}), nil,
			"serves nothing"},
		{"any on an element", leafOf(flagfile.Condition{Op: "elemMatch", Attribute: "a", All: []flagfile.Condition{
			{Any: []flagfile.Condition{{Op: "eq", Values: []any{1.0}}}},
		}}), nil, `"any" cannot`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			file, _, err := Vendor{}.Import([]byte(sample))
			require.NoError(t, err)
			tt.edit(file)
			en, err := engine.New(file, Vendor{}.Dialect())
			doc, renderErr := Vendor{}.Render(file)
			if tt.wantErr != "" {
				// The service loads a file only when both work.
				text := ""
				for _, e := range []error{err, renderErr} {
					if e != nil {
						text += e.Error()
					}
				}
				assert.Contains(t, text, tt.wantErr)
				return
			}
			require.NoError(t, err)
			require.NoError(t, renderErr)
			assert.Equal(t, tt.want, en.Evaluate("checkout", ann).Value)
			// The document gives the same answer.
			again, _, err := Vendor{}.Import(doc)
			require.NoError(t, err)
			en, err = engine.New(again, Vendor{}.Dialect())
			require.NoError(t, err)
			assert.Equal(t, tt.want, en.Evaluate("checkout", ann).Value)
		})
	}
}

// Damaged documents are refused or imported, but never make the service panic.
func TestMalformed(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	parts := []string{
		"null", "4", `"x"`, "[]", "{}", "[4]", `{"$not":4}`, `{"a":{"$size":{"$gt":null}}}`, "true", "-1", "1e300",
		`{"a":{"$elemMatch":{"$not":{"b":1}}}}`, `[[1]]`, `{"$and":[null]}`, `[null,null]`,
	}
	for range 5_000 {
		doc := sample
		for range 1 + r.IntN(3) {
			// Replace a value by another one.
			at := r.IntN(len(doc))
			colon := strings.IndexAny(doc[at:], ":[,")
			if colon < 0 {
				continue
			}
			from := at + colon + 1
			to := from
			depth := 0
			for ; to < len(doc); to++ {
				c := doc[to]
				if depth == 0 && strings.ContainsRune(",]}", rune(c)) {
					break
				}
				if c == '[' || c == '{' {
					depth++
				}
				if c == ']' || c == '}' {
					depth--
				}
			}
			doc = doc[:from] + parts[r.IntN(len(parts))] + doc[to:]
		}
		file, _, err := Vendor{}.Import([]byte(doc))
		if err != nil {
			continue
		}
		en, err := engine.New(file, Vendor{}.Dialect())
		require.NoError(t, err, doc)
		sent, err := Vendor{}.Render(file)
		require.NoError(t, err, doc)
		again, _, err := Vendor{}.Import(sent)
		require.NoError(t, err, doc)
		same, err := Vendor{}.Render(again)
		require.NoError(t, err, doc)
		require.JSONEq(t, string(sent), string(same), doc)
		for key := range file.Flags {
			en.Evaluate(key, map[string]any{"id": "u", "a": []any{1.0, map[string]any{"b": 1.0}}, "tags": []any{nil}})
		}
	}
}

func TestDecrypt(t *testing.T) {
	const key = "MDEyMzQ1Njc4OWFiY2RlZg==" // 0123456789abcdef
	encrypted := encrypt(t, key, `{"a":{"defaultValue":1}}`)
	raw, err := decryptPayload([]byte(`{"features":{},"encryptedFeatures":"`+encrypted+`","encryptedSavedGroups":""}`), key)
	require.NoError(t, err)
	assert.JSONEq(t, `{"features":{"a":{"defaultValue":1}},"encryptedSavedGroups":""}`, string(raw))
	for _, tt := range []struct{ name, data, key string }{
		{"key", encrypted, "%"}, {"short key", encrypted, "AAAA"}, {"other key", encrypted, "AAAAAAAAAAAAAAAAAAAAAA=="},
		{"no iv", "AAAA", key}, {"empty", ".", key}, {"cut", encrypted[:len(encrypted)-4], key},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := decryptPayload([]byte(`{"encryptedFeatures":"`+tt.data+`"}`), tt.key)
			require.Error(t, err)
		})
	}
	_, err = decryptPayload([]byte("x"), key)
	require.Error(t, err)
}

func TestVersionsAndHash(t *testing.T) {
	assert.Negative(t, strings.Compare(versionText("1.9.0"), versionText("1.10.0")))
	assert.Negative(t, strings.Compare(versionText("1.0.0-beta"), versionText("v1.0.0+build")))
	assert.Equal(t, versionText("0"), versionText(""))
	assert.Equal(t, uint32(0xe40c292c), fnv("a"))
	assert.Equal(t, fnv("ab"), fnv("a", "b"))
	assert.Negative(t, compareText("🙂", "！"), "UTF-16 order")
}

func TestFromOpenFeature(t *testing.T) {
	v := Vendor{}
	assert.Equal(t, map[string]any{"targetingKey": "u", "id": "u", "a": 1}, v.FromOpenFeature(map[string]any{"targetingKey": "u", "a": 1}))
	assert.Equal(t, map[string]any{"targetingKey": "u", "id": "x"}, v.FromOpenFeature(map[string]any{"targetingKey": "u", "id": "x"}))
	assert.Nil(t, v.FromOpenFeature(nil))
}
