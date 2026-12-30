package configcat

import (
	"encoding/json"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors"
)

const sample = `{
  "p": {"u": "https://cdn-global.configcat.com", "r": 0, "s": "c2FsdA=="},
  "s": [{"n": "Beta", "r": [{"a": "Email", "c": 32, "l": ["@corp.com"]}]}],
  "f": {
    "checkout": {"t": 0, "a": "Plan", "v": {"b": false}, "i": "off", "r": [
      {"c": [{"s": {"s": 0, "c": 0}}, {"u": {"a": "Age", "c": 15, "d": 18}}], "s": {"v": {"b": true}, "i": "beta"}},
      {"c": [{"p": {"f": "limit", "c": 0, "v": {"i": 10}}}], "p": [
        {"p": 30, "v": {"b": true}, "i": "share"}, {"p": 70, "v": {"b": false}, "i": "off"}]}],
      "p": [{"p": 50, "v": {"b": true}, "i": "half"}, {"p": 50, "v": {"b": false}, "i": "other"}]},
    "limit": {"t": 2, "v": {"i": 10}, "i": "ten"}
  }}`

func TestImport(t *testing.T) {
	file, warnings, err := Vendor{}.Import([]byte(sample))
	require.NoError(t, err)
	require.Len(t, warnings, 1)
	assert.Contains(t, warnings[0].Message, "config_v5.json")
	assert.Equal(t, map[string]any{
		"salt": "c2FsdA==", "envelope": []any{"p", "s", "f"}, "preferences": []any{"u", "r"},
	}, file.Extra)
	assert.Equal(t, &flagfile.Segment{Name: "Beta", Rules: []flagfile.SegmentRule{{If: &flagfile.Condition{All: []flagfile.Condition{
		{Op: "endsWithAnyOf", Attribute: "Email", Values: []any{"@corp.com"}},
	}}}}}, file.Segments["segment-0"])
	f := file.Flags["checkout"]
	assert.Equal(t, map[string]any{"false": false, "true": true, "true-2": true, "true-3": true, "false-2": false}, f.Variations)
	assert.Equal(t, map[string]any{"type": "boolean", "variationIds": map[string]any{
		"false": "off", "true": "beta", "true-2": "share", "true-3": "half", "false-2": "other",
	}}, f.Extra)
	assert.Equal(t, []flagfile.Rule{
		{Variation: flagfile.Ptr("true"), If: &flagfile.Condition{All: []flagfile.Condition{
			{Op: "isInSegment", Values: []any{"segment-0"}},
			{Op: "numberGreaterOrEquals", Attribute: "Age", Values: []any{18.0}},
		}}},
		{Split: &flagfile.Split{Method: "configcat-percentage", Attribute: "Plan", Buckets: []flagfile.Bucket{
			{Variation: "true-2", Weight: 30}, {Variation: "false", Weight: 70},
		}}, If: &flagfile.Condition{All: []flagfile.Condition{
			{Op: "flagEquals", Attribute: "limit", Values: []any{10.0}, Extra: map[string]any{}},
		}}},
		{Kind: "percentageOptions", Split: &flagfile.Split{Method: "configcat-percentage", Attribute: "Plan", Buckets: []flagfile.Bucket{
			{Variation: "true-3", Weight: 50}, {Variation: "false-2", Weight: 50},
		}}},
	}, f.Targeting)
	assert.Equal(t, "false", *f.DefaultRule.Variation)
}

func TestImportErrorsAndWarnings(t *testing.T) {
	tests := []struct {
		name, raw, wantErr, warning string
	}{
		{"not JSON", `<html>`, "invalid character", ""},
		{"nothing", `{}`, "none of", ""},
		{"redirection", `{"p":{"u":"https://cdn-eu.configcat.com","r":1}}`, "redirection", ""},
		{"no value", `{"f":{"a":{"t":0}}}`, "missing or null", ""},
		{"null flag", `{"f":{"a":null}}`, "missing or null", ""},
		{"null rule", `{"f":{"a":{"v":{"b":true},"r":[null]}}}`, "missing or null", ""},
		{"null condition", `{"f":{"a":{"v":{"b":true},"r":[{"c":[null],"s":{"v":{"b":true}}}]}}}`, "missing or null", ""},
		{"missing segment", `{"f":{"a":{"v":{"b":true},"r":[{"c":[{"s":{"s":3,"c":0}}],"s":{"v":{"b":true}}}]}}}`, "segment 3", ""},
		{"decimal in a whole number", `{"f":{"a":{"t":2,"v":{"i":1.5}}}}`, "cannot unmarshal", ""},
		{"negative percentage", `{"f":{"a":{"v":{"b":true},"p":[{"p":-1,"v":{"b":true}}]}}}`, "percentage", ""},
		{"empty value", `{"f":{"a":{"v":{}}}}`, "", "is empty"},
		{"several types", `{"f":{"a":{"v":{"b":true,"s":"x"}}}}`, "", "several types"},
		{"two results", `{"f":{"a":{"v":{"b":true},"r":[{"s":{"v":{"b":true}},"p":[{"p":100,"v":{"b":true}}]}]}}}`, "", "both"},
		{"other type", `{"f":{"a":{"t":1,"v":{"b":true}}}}`, "", "is of type boolean"},
		{"unknown comparator", `{"f":{"a":{"v":{"b":true},"r":[{"c":[{"u":{"a":"x","c":99}}],"s":{"v":{"b":true}}}]}}}`, "", "comparator 99"},
		{"no comparison value", `{"f":{"a":{"v":{"b":true},"r":[{"c":[{"u":{"a":"x","c":0}}],"s":{"v":{"b":true}}}]}}}`, "", "no comparison"},
		{"incomplete percentages", `{"f":{"a":{"v":{"b":true},"p":[{"p":10,"v":{"b":true}}]}}}`, "", "do not add up"},
		{"empty flags", `{"p":{"s":"x"}}`, "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, warnings, err := Vendor{}.Import([]byte(tt.raw))
			if tt.wantErr != "" {
				assert.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			warnings = slices.DeleteFunc(warnings, func(w vendors.Warning) bool { // see TestOlder
				return strings.Contains(w.Message, "config_v5.json")
			})
			if tt.warning == "" {
				assert.Empty(t, warnings)
				return
			}
			require.Len(t, warnings, 1)
			assert.Contains(t, warnings[0].Message, tt.warning)
		})
	}
}

func TestRenderRoundTrip(t *testing.T) {
	file, _, err := Vendor{}.Import([]byte(sample))
	require.NoError(t, err)
	got, err := Vendor{}.Render(file)
	require.NoError(t, err)
	var want map[string]any
	require.NoError(t, json.Unmarshal([]byte(sample), &want))
	want["p"] = map[string]any{"u": "", "r": 0, "s": "c2FsdA=="} // SDKs must not be sent back to ConfigCat
	data, err := json.Marshal(want)
	require.NoError(t, err)
	assert.JSONEq(t, string(data), string(got))
}

func TestEditedFile(t *testing.T) {
	alice := map[string]any{"Identifier": "alice", "Email": "alice@corp.com", "Age": 30.0}
	tests := []struct {
		name    string
		edit    func(f *flagfile.File)
		want    any
		wantErr string
	}{
		{"unchanged", func(*flagfile.File) {}, true, ""},
		{"disabled", func(f *flagfile.File) {
			f.Flags["checkout"].Disable, f.Flags["checkout"].OffVariation = true, flagfile.Ptr("false")
		}, false, ""},
		{"disabled without variation", func(f *flagfile.File) { f.Flags["checkout"].Disable = true }, false, ""},
		{"disabled without false", func(f *flagfile.File) {
			c := f.Flags["checkout"]
			c.Disable, c.Targeting, c.Variations = true, nil, map[string]any{"on": true}
			c.DefaultRule = &flagfile.Rule{Variation: flagfile.Ptr("on")}
		}, false, ""},
		{"disabled number", func(f *flagfile.File) { f.Flags["limit"].Disable = true }, nil, "set offVariation"},
		{"segment", func(f *flagfile.File) {
			f.Segments["segment-0"].Rules[0].If.All[0].Values = []any{"@other.com"}
			f.Flags["checkout"].Targeting = f.Flags["checkout"].Targeting[:1]
		}, false, ""},
		{"unknown variation", func(f *flagfile.File) { f.Flags["checkout"].Targeting[0].Variation = flagfile.Ptr("x") }, nil, "does not exist"},
		{"two attributes", func(f *flagfile.File) { f.Flags["checkout"].Targeting[1].Split.Attribute = "Email" }, nil, "same attribute"},
		{"weight", func(f *flagfile.File) { f.Flags["checkout"].Targeting[1].Split.Buckets[0].Weight = 0.5 }, nil, "whole number"},
		{"any", func(f *flagfile.File) {
			f.Flags["checkout"].Targeting[0].If = &flagfile.Condition{Any: []flagfile.Condition{{Op: "always"}}}
		}, nil, "only supports"},
		{"requires", func(f *flagfile.File) { f.Flags["checkout"].Requires = []flagfile.Requirement{{Flag: "limit"}} }, nil, "requires"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			file, _, err := Vendor{}.Import([]byte(sample))
			require.NoError(t, err)
			tt.edit(file)
			raw, err := Vendor{}.Render(file)
			if tt.wantErr != "" {
				assert.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			again, _, err := Vendor{}.Import(raw)
			require.NoError(t, err)
			for _, f := range []*flagfile.File{file, again} {
				en, err := engine.New(f, dialect{})
				require.NoError(t, err)
				assert.Equal(t, tt.want, en.Evaluate("checkout", alice).Value)
			}
		})
	}
}

// TestMalformed breaks a valid document in many ways: nothing may crash, and what is imported can be served.
func TestMalformed(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 1))
	for range 20000 {
		var doc any
		require.NoError(t, json.Unmarshal([]byte(sample), &doc))
		for range 1 + r.IntN(3) {
			doc = damage(r, doc)
		}
		raw, err := json.Marshal(doc)
		require.NoError(t, err)
		file, _, err := Vendor{}.Import(raw)
		if err != nil {
			continue
		}
		en, err := engine.New(file, dialect{})
		require.NoError(t, err, "%s", raw)
		_, err = Vendor{}.Render(file)
		require.NoError(t, err, "%s", raw)
		for key := range file.Flags {
			en.Evaluate(key, map[string]any{"Identifier": "a", "Age": []any{1.0}, "Email": map[string]any{}})
		}
	}
}

func damage(r *rand.Rand, v any) any {
	if r.IntN(6) == 0 {
		return []any{nil, true, -1.0, 1.5, 300.0, "", "3_a", []any{}, []any{nil}, map[string]any{}}[r.IntN(10)]
	}
	switch t := v.(type) {
	case map[string]any:
		n := r.IntN(len(t) + 1)
		for k := range t {
			if n == 0 {
				if r.IntN(4) == 0 {
					delete(t, k)
				} else {
					t[k] = damage(r, t[k])
				}
				break
			}
			n--
		}
	case []any:
		if len(t) > 0 {
			i := r.IntN(len(t))
			t[i] = damage(r, t[i])
		}
	}
	return v
}

func TestVersions(t *testing.T) {
	ordered := []string{"0.9.0", "1.0.0-1", "1.0.0-2", "1.0.0-10", "1.0.0-alpha", "1.0.0-alpha.1", "1.0.0-alpha.beta", "1.0.0-rc.9",
		"1.0.0-rc.9.1", "1.0.0", " 1.0.1+build ", "18446744073709551615.0.0"}
	for i, a := range ordered {
		for j, b := range ordered {
			x, okX := parseVersion(a)
			y, okY := parseVersion(b)
			require.True(t, okX && okY, "%s %s", a, b)
			assert.Equal(t, max(-1, min(1, i-j)), x.compare(y), "%s %s", a, b)
		}
	}
	for _, s := range []string{"", "1", "1.0", "v1.0.0", "01.0.0", "1.0.0-", "1.0.0-01", "1.0.0+", "1.0.0.0", "1.0.0-a..b", "1.0.0-é"} {
		_, ok := parseVersion(s)
		assert.False(t, ok, s)
	}
}

func TestFromOpenFeature(t *testing.T) {
	assert.Nil(t, Vendor{}.FromOpenFeature(map[string]any{}))
	assert.Equal(t, map[string]any{"Identifier": "a", "Email": "e", "Country": "FR", "Plan": 1.0},
		Vendor{}.FromOpenFeature(map[string]any{"targetingKey": "a", "email": "e", "country": "FR", "Plan": 1.0}))
}

// TestKept checks what only some SDKs see: it must be sent as it was, unless it was edited.
func TestKept(t *testing.T) {
	const large = "9007199254740993"
	rule := func(condition string) string {
		return `{"f":{"g":{"t":2,"v":{"i":` + large + `}},"a":{"t":0,"r":[{"c":[` + condition +
			`],"s":{"v":{"b":true}}}],"v":{"b":false}}}}`
	}
	tests := []struct{ name, raw string }{
		{"whole number", `{"f":{"a":{"t":2,"v":{"i":` + large + `}}}}`},
		{"decimal number", `{"f":{"a":{"t":3,"v":{"d":` + large + `}}}}`},
		{"compared flag", rule(`{"p":{"f":"g","c":0,"v":{"i":` + large + `}}}`)},
		{"compared number", rule(`{"u":{"a":"Age","c":10,"d":` + large + `}}`)},
		{"empty attribute", `{"f":{"a":{"t":0,"a":"","v":{"b":true},"p":[{"p":100,"v":{"b":true}}]}}}`},
		{"several types", `{"f":{"a":{"t":0,"v":{"b":true,"s":"x"}}}}`},
		{"unknown comparator", rule(`{"p":{"f":"g","c":2,"v":{"i":1}}}`)},
		{"compared with several types", rule(`{"p":{"f":"g","c":0,"v":{"i":1,"s":"x"}}}`)},
		{"value and percentages", `{"f":{"a":{"t":0,"v":{"b":true},"r":[{"s":{"v":{"b":true}},"p":[{"p":100,"v":{"b":true}}]}]}}}`},
		{"value and no percentage", `{"f":{"a":{"t":0,"v":{"b":true},"r":[{"s":{"v":{"b":true}},"p":[]}]}}}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			file, _, err := Vendor{}.Import([]byte(tt.raw))
			require.NoError(t, err)
			data, err := file.Marshal("yaml")
			require.NoError(t, err)
			file, err = flagfile.Parse(data)
			require.NoError(t, err)
			got, err := Vendor{}.Render(file)
			require.NoError(t, err)
			// Not JSONEq: it would round the numbers.
			assert.Equal(t, exact(t, []byte(tt.raw)), exact(t, got))
		})
	}
	t.Run("edited", func(t *testing.T) {
		file, _, err := Vendor{}.Import([]byte(rule(`{"p":{"f":"g","c":0,"v":{"i":` + large + `}}}`)))
		require.NoError(t, err)
		file.Flags["a"].Targeting[0].If.All[0].Values[0] = 5.0
		got, err := Vendor{}.Render(file)
		require.NoError(t, err)
		assert.Contains(t, string(got), `"c":0,"v":{"i":5}`)
	})
	t.Run("whole numbers are compared with every digit", func(t *testing.T) {
		file, _, err := Vendor{}.Import([]byte(rule(`{"p":{"f":"g","c":0,"v":{"i":9007199254740992}}}`)))
		require.NoError(t, err)
		en, err := engine.New(file, Vendor{}.Dialect())
		require.NoError(t, err)
		assert.Equal(t, false, en.Evaluate("a", nil).Value)
	})
}

func exact(t *testing.T, raw []byte) any {
	t.Helper()
	v, err := flagfile.DecodeValue(raw)
	require.NoError(t, err)
	return v
}
