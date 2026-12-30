package growthbook_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors/growthbook"
)

// saved writes a file and reads it back, like the import command and the server do.
func saved(t *testing.T, file *flagfile.File) *flagfile.File {
	t.Helper()
	data, err := file.Marshal("yaml")
	require.NoError(t, err)
	back, err := flagfile.Parse(data)
	require.NoError(t, err, string(data))
	return back
}

func served(t *testing.T, file *flagfile.File) map[string]any {
	t.Helper()
	raw, err := growthbook.Vendor{}.Render(file)
	require.NoError(t, err)
	var out map[string]any
	require.NoError(t, json.Unmarshal(raw, &out), string(raw))
	// The order of the keys must be checked in the text.
	out["text"] = string(raw)
	return out
}

func text(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	require.NoError(t, err)
	return string(raw)
}

// TestOriginalText checks the parts that the JS SDK reads with more details than the flag file: they must be sent as
// they were.
func TestOriginalText(t *testing.T) {
	const address = `{"zip":1,"city":"x"}`
	tests := []struct{ name, document, want string }{
		{"object", `{"f":{"rules":[{"condition":{"address":` + address + `},"force":1}]}}`, address},
		{"object in $in", `{"f":{"rules":[{"condition":{"a":{"$in":[2,` + address + `]}},"force":1}]}}`, address},
		{"object in $all", `{"f":{"rules":[{"condition":{"a":{"$all":[2,` + address + `]}},"force":1}]}}`, address},
		{"object in a list", `{"f":{"rules":[{"condition":{"a":[2,` + address + `]},"force":1}]}}`, address},
		{"object in $not", `{"f":{"rules":[{"condition":{"a":{"$not":` + address + `}},"force":1}]}}`, address},
		{"object in $or", `{"f":{"rules":[{"condition":{"$or":[{"a":` + address + `}]},"force":1}]}}`, address},
		{"object in $elemMatch", `{"f":{"rules":[{"condition":{"a":{"$elemMatch":{"b":` + address + `}}},"force":1}]}}`,
			address},
		{"object in a prerequisite", `{"f":{"rules":[{"parentConditions":[{"id":"g","condition":{"value":` + address +
			`}}],"force":1}]}}`, address},
		{"value", `{"f":{"defaultValue":` + address + `}}`, address},
		{"forced value", `{"f":{"rules":[{"force":` + address + `}]}}`, address},
		{"variations", `{"f":{"rules":[{"variations":[` + address + `,2]}]}}`, address},
		{"half of a surrogate pair", `{"f":{"defaultValue":"\ud83d"}}`, `"\ud83d"`},
		{"digits of a value", `{"f":{"defaultValue":9007199254740993}}`, `:9007199254740993`},
		{"digits of a forced value", `{"f":{"rules":[{"force":[9007199254740993]}]}}`, `[9007199254740993]`},
		{"digits of a variation", `{"f":{"rules":[{"variations":[18446744073709551615,2]}]}}`, `18446744073709551615`},
		{"digits in a condition", `{"f":{"rules":[{"condition":{"a":{"$gt":9007199254740993}},"force":1}]}}`,
			`9007199254740993`},

		{"filter without range", `{"f":{"rules":[{"filters":[{"seed":"s","hashVersion":2,"ranges":[]}],"force":1}]}}`,
			`"ranges":[]`},
		{"coverage null", `{"f":{"rules":[{"coverage":null,"force":1}]}}`, `"coverage":null`},
		{"weights", `{"f":{"rules":[{"weights":[0.9,-0.4,0.5],"variations":[1,2,3]}]}}`, `"weights":[0.9,-0.4,0.5]`},
		{"no range", `{"f":{"rules":[{"ranges":[],"variations":[1,2,3]}]}}`, `"ranges":[]`},
		{"filters and namespace", `{"f":{"rules":[{"filters":[],"namespace":["n",0,0.5],"variations":[1,2]}]}}`,
			`"filters":[]`},
		{"meta", `{"f":{"rules":[{"meta":[{"key":"a"}],"variations":[1,2]}]}}`, `"meta":[{"key":"a"}]`},
		{"other name", `{"f":{"rules":[{"Force":1}]}}`, `{"Force":1}`},
		{"two names", `{"f":{"rules":[{"condition":{"a":1},"Condition":{"a":2},"force":1}]}}`,
			`"condition":{"a":1},"Condition":{"a":2}`},
		{"gate", `{"f":{"rules":[{"later":1,"parentConditions":[{"id":"g","condition":{"value":1},"gate":true}]},` +
			`{"parentConditions":[{"id":"g","condition":{"value":1}}],"force":1}]}}`, `"later":1`},
		{"unknown field", `{"f":{"rules":[{"force":1,"later":{"b":1,"a":2}}]}}`, `"later":{"b":1,"a":2}`},
		{"rule without value", `{"f":{"rules":[{"variations":[1],"id":"r"}]}}`, `{"id":"r","variations":[1]}`},
		{"malformed condition", `{"f":{"rules":[{"condition":{"$not":{"id":{"$all":"x"}}},"force":1}]}}`,
			`{"$not":{"id":{"$all":"x"}}}`},
		{"malformed condition of a prerequisite", `{"f":{"rules":[{"parentConditions":[{"id":"g","gate":true,` +
			`"condition":{"$and":4}}],"force":1}]}}`, `{"$and":4}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			file, _, err := growthbook.Vendor{}.Import([]byte(`{"features":` + tt.document + `}`))
			require.NoError(t, err)
			assert.Contains(t, served(t, file)["text"], tt.want)
			assert.Contains(t, served(t, saved(t, file))["text"], tt.want, "saved")
		})
	}
}

func TestOriginalTextOfGroups(t *testing.T) {
	const address = `{"zip":1,"city":"x"}`
	tests := []struct{ name, section, original string }{
		{"list", "savedGroups", `{"type":"list","attributeKey":"a","values":[` + address + `]}`},
		{"values", "savedGroups", `[2,` + address + `]`},
		{"condition", "savedGroups", `{"condition":{"a":` + address + `},"type":"condition"}`},
		{"malformed condition", "savedGroups", `{"condition":{"$not":{"a":{"$all":"x"}}},"type":"condition"}`},
		{"invalid", "savedGroups", `{"type":"condition","condition":4}`},
		{"null", "savedGroups", `null`},
		{"unknown", "savedGroups", `{"type":"later","b":1,"a":2}`},
		{"digits", "savedGroups", `[9007199254740993]`},
		{"bandit", "contextualBandits", `{"banditVersion":1,"contexts":[{"leafId":1,"weights":[1,0],"condition":{"a":` +
			address + `}}]}`},
		{"malformed bandit condition", "contextualBandits",
			`{"banditVersion":1,"contexts":[{"leafId":1,"weights":[1,0],"condition":{"$not":{"id":{"$all":"x"}}}}]}`},
		{"bandit weights", "contextualBandits", `{"banditVersion":1,"contexts":[{"leafId":"x","weights":[1,"y"]}]}`},
		{"not a bandit", "contextualBandits", `4`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			file, _, err := growthbook.Vendor{}.Import([]byte(`{"features":{},"` + tt.section + `":{"g":` + tt.original + `}}`))
			require.NoError(t, err)
			for _, f := range []*flagfile.File{file, saved(t, file)} {
				out := served(t, f)
				group := out[tt.section].(map[string]any)["g"] //nolint:forcetypeassert // a test
				assert.JSONEq(t, tt.original, text(t, group))
				for _, part := range []string{address, "9007199254740993"} {
					if strings.Contains(tt.original, part) {
						assert.Contains(t, out["text"], part)
					}
				}
			}
		})
	}
}

// TestUsualDocumentsHaveNoOriginal keeps the flag files readable.
func TestUsualDocumentsHaveNoOriginal(t *testing.T) {
	file, _, err := growthbook.Vendor{}.Import([]byte(`{"features":{"f":{"defaultValue":{"a":1,"b":[2]},"rules":[
		{"id":"r1","condition":{"id":{"$in":["a","b"]},"country":"FR","$or":[{"b":1},{"a":{"$gt":3,"$lt":5}}]},"force":2},
		{"condition":{},"coverage":0.5,"hashAttribute":"id","hashVersion":2,"seed":"s","force":2},
		{"key":"exp","coverage":1,"weights":[0.5,0.5],"variations":[1,2],"hashVersion":2,"hashAttribute":"id",
		 "meta":[{"key":"0","name":"Control"},{"key":"1","name":"B"}],"phase":"1","name":"Exp","seed":"exp"},
		{"key":"old","variations":["\ud83d\ude00",2],"namespace":["n",0,0.5]},
		{"parentConditions":[{"id":"g","condition":{"value":true},"gate":true}],"force":1}]}},
		"savedGroups":{"g":{"values":[2,1],"attributeKey":"id","type":"list"},"h":{"type":"condition","condition":{"b":1,"a":2}}}}`))
	require.NoError(t, err)
	data, err := file.Marshal("yaml")
	require.NoError(t, err)
	assert.NotContains(t, string(data), "original")
}

// TestEditedPartWins edits a part that has an original text.
func TestEditedPartWins(t *testing.T) {
	const document = `{"features":{"f":{"defaultValue":{"b":1,"a":2},"rules":[
		{"id":"object","condition":{"a":{"z":1,"y":2},"b":{"z":1,"y":2}},"force":{"b":1,"a":2}},
		{"id":"filters","filters":[{"hashVersion":2,"ranges":[]}],"condition":{"$not":{"id":{"$all":"x"}}},"force":1},
		{"id":"weights","weights":[0.9,-0.4,0.5],"variations":[1,2,3]}]}},
		"savedGroups":{"g":[{"z":1,"y":2},3]},
		"interleavings":[{"id":9007199254740993,"b":{"z":1,"y":2}}],
		"contextualBandits":{"b":{"contexts":[{"condition":{"$not":4},"leafId":1,"weights":[1]},{"leafId":"x"}]}}}`
	tests := []struct {
		name          string
		edit          func(*flagfile.File)
		with, without []string
	}{
		{"nothing", func(*flagfile.File) {}, []string{`"a":{"z":1,"y":2}`, `"b":{"z":1,"y":2}`, `"force":{"b":1,"a":2}`,
			`{"$not":{"id":{"$all":"x"}}}`, `{"hashVersion":2,"ranges":[]}`, "-0.4", `[{"z":1,"y":2},3]`, "9007199254740993",
			`{"$not":4}`, `{"leafId":"x"}`}, nil},
		{"object of a condition", func(f *flagfile.File) {
			f.Flags["f"].Targeting[0].If.All[0].Values = []any{map[string]any{"z": 7, "y": 2}}
		}, []string{`"a":{"y":2,"z":7}`, `"b":{"z":1,"y":2}`}, []string{`"a":{"z":1,"y":2}`}},
		{"value", func(f *flagfile.File) {
			for name := range f.Flags["f"].Variations {
				if name == "json" {
					f.Flags["f"].Variations[name] = map[string]any{"b": 1, "a": 3}
				}
			}
		}, []string{`{"a":3,"b":1}`}, []string{`"a":2`}},
		{"malformed condition", func(f *flagfile.File) {
			f.Flags["f"].Targeting[1].If.All[1] = flagfile.Condition{Op: "eq", Attribute: "id", Values: []any{"q"}}
		}, []string{`{"id":{"$eq":"q"}}`, `{"hashVersion":2,"ranges":[]}`}, []string{`"$all"`}},
		{"filter", func(f *flagfile.File) {
			f.Flags["f"].Targeting[1].If.All[0].Values = []any{[]any{0.0, 0.5}}
		}, []string{`{"hashVersion":2,"ranges":[[0,0.5]]}`, `{"$not":{"id":{"$all":"x"}}}`}, []string{`"ranges":[]`}},
		{"weights", func(f *flagfile.File) {
			f.Flags["f"].Targeting[2].Split.Buckets[0].Weight = 0.2
			f.Flags["f"].Targeting[2].Split.Buckets[1].Weight = 0.4
			f.Flags["f"].Targeting[2].Split.Buckets[2].Weight = 0.4
		}, []string{`"weights":[0.2,0.4,0.4]`}, []string{"-0.4"}},
		{"empty filter", func(f *flagfile.File) {
			f.Flags["f"].Targeting[1].If.All[0].Values = nil
			f.Flags["f"].Targeting[1].If.All[0].Split.Salt = "s"
		}, []string{`{"seed":"s","hashVersion":2,"ranges":[]}`}, nil},
		{"group", func(f *flagfile.File) { f.Segments["g"].Rules[0].If.Values[1] = 4 },
			[]string{`[{"y":2,"z":1},4]`}, []string{`},3]`}},
		{"interleaving", func(f *flagfile.File) {
			f.Extra["interleavings"] = []any{map[string]any{"id": 5}}
		}, []string{`"interleavings":[{"id":5}]`}, []string{"9007199254740993"}},
		{"bandit", func(f *flagfile.File) {
			f.Segments["contextualBandit:b"].Rules[0].If = &flagfile.Condition{Op: "eq", Attribute: "id", Values: []any{"q"}}
		}, []string{`{"id":{"$eq":"q"}}`, `{"leafId":"x"}`}, []string{`{"$not":4}`}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			file, _, err := growthbook.Vendor{}.Import([]byte(document))
			require.NoError(t, err)
			file = saved(t, file)
			tt.edit(file)
			got := served(t, file)["text"]
			for _, part := range tt.with {
				assert.Contains(t, got, part)
			}
			for _, part := range tt.without {
				assert.NotContains(t, got, part)
			}
		})
	}
}

func TestEditedDigitsAndWeights(t *testing.T) {
	file, _, err := growthbook.Vendor{}.Import([]byte(`{"features":{"f":{"defaultValue":{"b":9007199254740993,"a":2},
		"rules":[{"ranges":[],"variations":[1,2]}]}}}`))
	require.NoError(t, err)
	got := served(t, file)["text"]
	assert.Contains(t, got, `{"b":9007199254740993,"a":2}`)
	assert.Contains(t, got, `"ranges":[]`)
	file.Flags["f"].Variations["json"] = map[string]any{"b": 9007199254740992.0, "a": 2}
	buckets := file.Flags["f"].Targeting[0].Split.Buckets
	buckets[0].Weight, buckets[1].Weight = 0.2, 0.8
	got = served(t, file)["text"]
	assert.Contains(t, got, `{"a":2,"b":9007199254740992}`)
	assert.Contains(t, got, `"weights":[0.2,0.8]`)
	assert.NotContains(t, got, `"ranges"`, "the new weights would not be used")
}

// TestImportChecksRender imports conditions that are hard to write back.
func TestImportChecksRender(t *testing.T) {
	for i, condition := range []string{
		`{"t":{"$elemMatch":{"$all":[],"$alli":[]}}}`,
		`{"t":{"$elemMatch":{"$all":[1],"$alli":["x"]}}}`,
		`{"t":{"$elemMatch":{"$all":["x"],"$alli":[1]}}}`,
		`{"t":{"$size":{"$and":1,"$or":1,"$nor":1,"$in":1,"$nin":1,"$ini":[1],"$nini":[2]}}}`,
		`{"t":{"$size":{"$and":1,"$or":1,"$nor":1,"$in":[1],"$nin":[2],"$ini":[3],"$nini":[4]}}}`,
	} {
		file, _, err := growthbook.Vendor{}.Import([]byte(`{"features":{"f":{"rules":[{"condition":` + condition +
			`,"force":1}]}}}`))
		if i == 4 { // too many lists for the operators that GrowthBook has
			assert.ErrorContains(t, err, `flag "f": rule 1`)
			continue
		}
		require.NoError(t, err)
		assert.Contains(t, served(t, file)["text"], condition)
	}
}
