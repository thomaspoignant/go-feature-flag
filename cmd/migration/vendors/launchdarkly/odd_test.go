package launchdarkly

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors"
)

// The definitions are short: the warnings about what they leave out do not count.
func imported(t *testing.T, raw string) (*flagfile.File, int) {
	t.Helper()
	file, warnings, err := Vendor{}.Import([]byte(raw))
	require.NoError(t, err)
	data, err := file.Marshal("yaml")
	require.NoError(t, err)
	file, err = flagfile.Parse(data)
	require.NoError(t, err)
	warnings = slices.DeleteFunc(warnings, func(w vendors.Warning) bool {
		return strings.Contains(w.Message, "incomplete")
	})
	return file, len(warnings)
}

// TestOddDefinitions checks what is sent to the SDKs for definitions that LaunchDarkly rarely or never writes.
func TestOddDefinitions(t *testing.T) {
	const flag = `{"flags":{"f":{"key":"f","on":true,"variations":[true,false],"fallthrough":{"variation":0},%s}}}`
	tests := []struct {
		name, fields string
		warnings     int
		sent         []string
	}{
		{"big numbers with an exponent", `"rules":[{"variation":0,"clauses":[
			{"attribute":"a","op":"in","values":[3e19,-1e20,5e18]}]}]`, 0,
			[]string{`"values":[3e+19,-1e+20,5000000000000000000]`}},
		{"big number with all its digits", `"rules":[{"variation":0,"clauses":[
			{"attribute":"a","op":"in","values":[30000000000000000000]}]}]`, 1, []string{`"values":[30000000000000000000]`}},
		{"both", `"rules":[{"variation":0,"clauses":[{"attribute":"a","op":"in","values":[30000000000000000000,1e19]}]}]`, 1,
			[]string{`"values":[30000000000000000000,1e+19]`}},
		{"last digits of a condition", `"rules":[{"variation":0,"clauses":[{"attribute":"a","op":"in",
			"values":[1,9007199254740993,9007199254740992,-12345678901234567890,18446744073709551615]}]}]`, 1,
			[]string{`"values":[1,9007199254740993,9007199254740992,-12345678901234567890,18446744073709551615]`}},
		{"availability without anything", `"clientSideAvailability":{}`, 0, []string{`"clientSideAvailability":{}`}},
		{"no availability", `"salt":"x"`, 0, []string{`"salt":"x","clientSide":false`}},
		{"names with other cases", `"On":false,"Fallthrough":{"variation":1},"VERSION":9`, 0,
			[]string{`"on":true`, `"fallthrough":{"variation":0}`, `"version":0`}},
		{"the last value wins", `"salt":"a","salt":"b"`, 0, []string{`"salt":"b"`}},
		{"other key", `"key":"g"`, 1, []string{`{"f":{"key":"g"`}},
		{"user lists around another kind", `"targets":[{"values":["a"],"variation":1}],"contextTargets":[
			{"contextKind":"user","values":["b"],"variation":1},{"contextKind":"org","values":["o"],"variation":0},
			{"contextKind":"user","values":[],"variation":1}]`, 1,
			[]string{`"targets":[{"contextKind":"user","values":["b"],"variation":1}]`,
				`{"contextKind":"org","values":["o"],"variation":0},{"contextKind":"user","values":["a"],"variation":1}]`}},
		{"two user lists for a variation", `"targets":[{"values":["a"],"variation":1},{"values":["b"],"variation":1}],
			"contextTargets":[{"contextKind":"user","values":[],"variation":1},
			{"contextKind":"org","values":["o"],"variation":0}]`, 1,
			[]string{`"targets":[{"values":["a"],"variation":1}]`}},
		{"user lists side by side", `"contextTargets":[{"contextKind":"org","values":["o"],"variation":0},
			{"contextKind":"user","values":["b"],"variation":1},{"contextKind":"user","values":["b","c"],"variation":1}]`, 1,
			[]string{`"targets":[{"contextKind":"user","values":["b","c"],"variation":1}]`,
				`"variation":0},{"contextKind":"user","values":[],"variation":1}]`}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			file, warnings := imported(t, fmt.Sprintf(flag, tt.fields))
			assert.Equal(t, tt.warnings, warnings)
			doc, err := Vendor{}.Render(file)
			require.NoError(t, err)
			for _, want := range tt.sent {
				assert.Contains(t, string(doc), want)
			}
			again, _ := imported(t, string(doc))
			twice, err := Vendor{}.Render(again)
			require.NoError(t, err)
			assert.JSONEq(t, string(doc), string(twice))
		})
	}
}

// TestBigValues checks that the applications receive the values with every digit, and in the same form.
func TestBigValues(t *testing.T) {
	const values = `[9007199254740993,-9007199254740993,18446744073709551615,{"a":[9007199254740993]},100]`
	for _, tt := range []struct {
		name, values, sent string
		warnings           int
	}{
		{"digits", values, values, 1},
		{"digits, not rounded", `[30000000000000000000]`, `[30000000000000000000]`, 1},
		{"more than 64 bits", `[123456789012345678901,{"a":[-123456789012345678901]}]`,
			`[123456789012345678901,{"a":[-123456789012345678901]}]`, 1},
		{"exponents", `[3e19,{"a":[-1e20]},9007199254740993]`, `[3e+19,{"a":[-1e+20]},9007199254740993]`, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			file, warnings := imported(t, `{"flags":{"f":{"key":"f","clientSide":true,"on":true,"variations":`+tt.values+`}}}`)
			assert.Equal(t, tt.warnings, warnings)
			doc, err := Vendor{}.Render(file)
			require.NoError(t, err)
			assert.Contains(t, string(doc), `"variations":`+tt.sent)
		})
	}
}

// TestEditedDigits checks that the original digits are only used for the numbers that are still there.
func TestEditedDigits(t *testing.T) {
	file, _ := imported(t, `{"flags":{"f":{"key":"f","on":true,"variations":[1,2],"rules":[{"variation":0,"clauses":[
		{"attribute":"a","op":"in","values":[9007199254740993,9007199254740995]}]}]}}}`)
	leaf := &file.Flags["f"].Targeting[0].If.All[0]
	assert.Equal(t, []any{9007199254740992.0, 9007199254740996.0}, leaf.Values, "as the Go SDK reads them")
	leaf.Values = []any{5.0, leaf.Values[1], "x"}
	doc, err := Vendor{}.Render(file)
	require.NoError(t, err)
	assert.Contains(t, string(doc), `"values":[5,9007199254740995,"x"]`)
}

func TestOddContexts(t *testing.T) {
	file, _ := imported(t, `{"flags":{"f":{"key":"f","on":true,"variations":["match","no"],"fallthrough":{"variation":1},
		"rules":[{"variation":0,"clauses":[{"contextKind":"user","attribute":"key","op":"in","values":["u"]}]}]}}}`)
	en, err := engine.New(file, &dialect{})
	require.NoError(t, err)
	tests := []struct {
		name, context string
		want          any
	}{
		{"meta is a text", `{"kind":"user","key":"u","_meta":"x"}`, nil},
		{"meta is null", `{"kind":"user","key":"u","_meta":null}`, "match"},
		{"private attributes", `{"kind":"user","key":"u","_meta":{"privateAttributes":["email"]}}`, "match"},
		{"private attribute that is a number", `{"kind":"user","key":"u","_meta":{"privateAttributes":[1]}}`, nil},
		{"private attributes that are not a list", `{"kind":"user","key":"u","_meta":{"privateAttributes":"email"}}`, nil},
		{"old user", `{"key":"u","secondary":"s","privateAttributeNames":["email"]}`, "match"},
		{"old user, secondary is null", `{"key":"u","secondary":null}`, "match"},
		{"old user, secondary is a number", `{"key":"u","secondary":3}`, nil},
		{"old user, private name that is a number", `{"key":"u","privateAttributeNames":[3]}`, nil},
		{"empty kind is user", `{"kind":"multi","":{"key":"u"}}`, "match"},
		{"empty kind and user", `{"kind":"multi","":{"key":"u"},"user":{"key":"u"}}`, nil},
		{"kind written inside", `{"kind":"multi","org":{"kind":"user","key":"u"}}`, "match"},
		{"wrong kind inside", `{"kind":"multi","org":{"kind":3,"key":"u"}}`, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var ctx map[string]any
			require.NoError(t, json.Unmarshal([]byte(tt.context), &ctx))
			assert.Equal(t, tt.want, en.Evaluate("f", ctx).Value)
		})
	}
}

// TestDefinedKeys checks that the key written in a definition is the one that matters for circular references.
func TestDefinedKeys(t *testing.T) {
	file, _ := imported(t, `{"flags":{
		"a":{"key":"x","on":true,"variations":[1],"fallthrough":{"variation":0},"prerequisites":[{"key":"b","variation":0}]},
		"b":{"key":"x","on":true,"variations":[1],"fallthrough":{"variation":0}},
		"c":{"key":"c","on":true,"variations":[1,2],"fallthrough":{"variation":0},
			"rules":[{"variation":1,"clauses":[{"op":"segmentMatch","values":["s"]}]}]}},
		"segments":{"s":{"key":"y","rules":[{"clauses":[{"op":"segmentMatch","values":["t"]}]}]},"t":{"key":"y"}}}`)
	en, err := engine.New(file, &dialect{})
	require.NoError(t, err)
	user := map[string]any{"key": "u"}
	assert.Equal(t, engine.ReasonError, en.Evaluate("a", user).Reason)
	assert.Equal(t, engine.ReasonDefault, en.Evaluate("b", user).Reason)
	assert.Equal(t, engine.ReasonError, en.Evaluate("c", user).Reason)
}

func TestReadItems(t *testing.T) {
	doc := `{"flags":{"a\"b":{"version":3,"x":[1,{"y":"}]"}]},"c":{}},"segments":{}}`
	it := readItems([]byte(doc))
	assert.Equal(t, `{"version":3,"x":[1,{"y":"}]"}]}`, string(it[kindFlags][`a"b`]))
	assert.Equal(t, int64(3), itemVersion(it[kindFlags][`a"b`]))
	assert.Equal(t, `{}`, string(it[kindFlags]["c"]))
	assert.Empty(t, it[kindSegments])
}

// FuzzImport checks that nothing can make the importer or the renderer panic.
func FuzzImport(f *testing.F) {
	for _, s := range []string{
		`{"flags":{"a":{"on":true,"variations":[1,1e19],"rules":[{"clauses":[{"values":[-1]}]}]}}}`,
		`{"flags":{"a":null}}`, `{"flags":[]}`, `{"flags":{"a":{"targets":[null],"fallthrough":3}}}`,
		`{`, ``, `null`, `{"flags":{},"segments":{"s":{"rules":[]}}}`,
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(_ *testing.T, raw []byte) {
		if file, _, err := (Vendor{}).Import(raw); err == nil {
			_, _ = Vendor{}.Render(file)
		}
		_ = readItems(raw)
	})
}

func TestIncompleteDefinitions(t *testing.T) {
	const flag = `"key":"f","version":1,"on":true,"salt":"","fallthrough":{"variation":0},"variations":[null,1]`
	tests := []struct{ name, flag, segment, want string }{
		{"complete", `{` + flag + `}`, `{"key":"s","version":1,"salt":"x","included":[]}`, ""},
		{"unused fields", `{` + flag + `,"debugEventsUntilDate":null,"offVariation":null}`, "", ""},
		{"flag", `{"variations":[1]}`, "", "key, version, on, fallthrough, salt missing"},
		{
			"clauses", `{` + flag + `,"rules":[{"variation":1,
				"clauses":[{"attribute":"a","op":"in","values":[null]},{},null]}]}`,
			"", "incomplete, rules[0].clauses[1].attribute, rules[0].clauses[1].op, rules[0].clauses[1].values, " +
				"rules[0].clauses[2] missing",
		},
		{
			"rollout", `{` + flag + `,"rules":[{"clauses":[],
				"rollout":{"variations":[{"variation":1,"untracked":null}]}}]}`,
			"", "incomplete, rules[0].rollout.variations[0].weight, rules[0].rollout.variations[0].untracked missing",
		},
		{"many", `{"targets":[{},{},{}]}`, "", "targets[0].variation, and 6 more missing"},
		{"segment", "", `{"included":["a",null]}`, "incomplete, key, version, included[1], salt missing"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			doc := `{"flags":{`
			if tt.flag != "" {
				doc += `"f":` + tt.flag
			}
			doc += `},"segments":{`
			if tt.segment != "" {
				doc += `"s":` + tt.segment
			}
			_, warnings, err := Vendor{}.Import([]byte(doc + "}}"))
			require.NoError(t, err)
			var found []string
			for _, w := range warnings {
				if strings.Contains(w.Message, "incomplete") {
					found = append(found, w.Message)
					assert.Equal(t, tt.segment != "", w.Segment == "s")
				}
			}
			if tt.want == "" {
				assert.Empty(t, found)
				return
			}
			require.Len(t, found, 1)
			assert.Contains(t, found[0], tt.want)
		})
	}
}
