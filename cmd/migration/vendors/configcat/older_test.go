package configcat

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
)

// TestOlder checks the rules written for the SDKs that read config_v5.json. A flag that these SDKs would not evaluate
// like the current ones must be left out, with a warning at import.
func TestOlder(t *testing.T) {
	const served = `"s":{"v":{"b":true},"i":"on"}`
	const segments = `[{"n":"one","r":[{"a":"A","c":0,"l":["x","y"]}]},{"n":"two","r":[{"a":"A","c":0,"l":["x"]},{"a":"B","c":0,"l":["x"]}]},` +
		`{"n":"version","r":[{"a":"A","c":6,"s":"1.0.0"}]},{"n":"ends","r":[{"a":"A","c":32,"l":["x"]}]}]`
	user := func(comparator int, operand string) string {
		return fmt.Sprintf(`"r":[{"c":[{"u":{"a":"A","c":%d,%s}}],%s}]`, comparator, operand, served)
	}
	segment := func(index, comparator int) string {
		return fmt.Sprintf(`"r":[{"c":[{"s":{"s":%d,"c":%d}}],%s}]`, index, comparator, served)
	}
	rule := func(comparator int, text string) string {
		return fmt.Sprintf(`[{"o":0,"a":"A","t":%d,"c":%q,"v":true,"i":"on"}]`, comparator, text)
	}
	tests := []struct {
		name, flag, wantRules, wantErr string
	}{
		{"no rule", `"i":"x"`, `[]`, ""},
		{"one of", user(0, `"l":["x","y z"]`), rule(0, "x,y z"), ""},
		{"not one of", user(1, `"l":["x"]`), rule(1, "x"), ""},
		{"contains", user(2, `"l":["x"," y,z"]`), `[{"o":0,"a":"A","t":2,"c":"x","v":true,"i":"on"},
			{"o":1,"a":"A","t":2,"c":" y,z","v":true,"i":"on"}]`, ""},
		{"contains nothing", user(2, `"l":[]`), `[]`, ""},
		{"does not contain", user(3, `"l":["x"]`), rule(3, "x"), ""},
		{"version one of", user(4, `"l":["1.0.0"," 2.0.0 "]`), rule(4, "1.0.0, 2.0.0 "), ""},
		{"version", user(9, `"s":"1.0.0"`), rule(9, "1.0.0"), ""},
		{"number", user(12, `"d":1.50`), rule(12, "1.5"), ""},
		{"equals", user(28, `"s":"x"`), rule(0, "x"), ""},
		{"not equals", user(29, `"s":"x"`), rule(1, "x"), ""},
		{"in segment", segment(0, 0), rule(0, "x,y"), ""},
		{"not in segment", segment(0, 1), rule(1, "x,y"), ""},
		{"not in segment of versions", segment(2, 1), rule(9, "1.0.0"), ""},

		{"list with a comma", user(0, `"l":["x,y"]`), "", "comma"},
		{"list with a space", user(1, `"l":[" x"]`), "", "spaces"},
		{"equals with a comma", user(28, `"s":"x,y"`), "", "comma"},
		{"does not contain two values", user(3, `"l":["x","y"]`), "", "accept one"},
		{"no value", user(0, `"s":"x"`), "", "compares to nothing"},
		{"no number", user(10, `"s":"1"`), "", "compares to nothing"},
		{"not a version", user(6, `"s":"1"`), "", "not a version"},
		{"list with something else than a version", user(5, `"l":["1.0.0","x"]`), "", "not a version"},
		{"hashed", user(16, `"l":["ab"]`), "", "hashed"},
		{"hashed equals", user(20, `"s":"ab"`), "", "hashed"},
		{"date", user(18, `"d":1`), "", "dateBefore"},
		{"starts with", user(30, `"l":["x"]`), "", "startsWithAnyOf"},
		{"unknown comparator", user(99, `"s":"x"`), "", "99"},
		{"segment with two conditions", segment(1, 0), "", "2 conditions"},
		{"not in segment of another kind", segment(3, 1), "", "endsWithAnyOf"},
		{"two conditions", `"r":[{"c":[{"s":{"s":0,"c":0}},{"s":{"s":0,"c":0}}],` + served + `}]`, "", "several conditions"},
		{"other flag", `"r":[{"c":[{"p":{"f":"flag","c":0,"v":{"b":true}}}],` + served + `}]`, "", "another flag"},
		{"empty condition", `"r":[{"c":[{}],` + served + `}]`, "", "empty condition"},
		{"percentages in a rule", `"r":[{"p":[{"p":100,"v":{"b":true}}]}]`, "", "has percentages"},
		{"rule without value", `"r":[{"c":[{"s":{"s":0,"c":0}}]}]`, "", "serves nothing"},
		{"percentages on an attribute", `"a":"Plan","p":[{"p":100,"v":{"b":true}}]`, "", `"Plan"`},
		{"incomplete percentages", `"p":[{"p":10,"v":{"b":true}}]`, "", "add up"},
		{"unknown type", `"t":-1`, "", "unknown"},
		{"value of another type", `"t":1`, "", "not of type text"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			raw := []byte(`{"s":` + segments + `,"f":{"flag":{"v":{"b":false},` + tt.flag + `}}}`)
			c, err := parseNative(raw)
			require.NoError(t, err)
			flags, left := older(c)
			_, warnings, err := Vendor{}.Import(raw)
			require.NoError(t, err)
			if tt.wantErr != "" {
				assert.Empty(t, flags)
				require.ErrorContains(t, left["flag"], tt.wantErr)
				message := ""
				for _, w := range warnings {
					assert.Equal(t, "flag", w.Flag)
					message += w.Message
				}
				assert.Contains(t, message, "config_v5.json")
				assert.Contains(t, message, tt.wantErr)
				return
			}
			assert.Empty(t, warnings)
			got, err := json.Marshal(flags["flag"].Rules)
			require.NoError(t, err)
			assert.JSONEq(t, tt.wantRules, string(got))
		})
	}
}

func TestOlderDocument(t *testing.T) {
	c, err := parseNative([]byte(`{"p":{"u":"","r":0,"s":"x"},"f":{
		"percent":{"t":2,"a":"Identifier","v":{"i":1},"i":"a","p":[{"p":30,"v":{"i":2},"i":"b"},{"p":70,"v":{"i":3},"i":"c"}]},
		"everybody":{"t":1,"v":{"s":"x"},"r":[{"s":{"v":{"s":"y"},"i":"d"}},{"c":[{}]}],"p":[{"p":1,"v":{}}]},
		"large":{"t":2,"v":{"i":9007199254740993}}
	}}`))
	require.NoError(t, err)
	flags, left := older(c)
	assert.ErrorContains(t, left["large"], "digits")
	v4, err := olderDocument(c.Preferences, flags, configV4)
	require.NoError(t, err)
	want := `{"percent":{"t":2,"v":1,"i":"a","r":[],"p":[{"o":0,"p":30,"v":2,"i":"b"},{"o":1,"p":70,"v":3,"i":"c"}]},` +
		`"everybody":{"t":1,"v":"y","i":"d","r":[],"p":[]}}`
	assert.JSONEq(t, want, string(v4))
	v5, err := olderDocument(c.Preferences, flags, configV5)
	require.NoError(t, err)
	assert.JSONEq(t, `{"p":{"u":"","r":0},"f":`+want+`}`, string(v5))
}

// TestOlderDisabled checks that the kill switch reaches the older SDKs, even for a flag that they could not evaluate.
func TestOlderDisabled(t *testing.T) {
	file, _, err := Vendor{}.Import([]byte(sample))
	require.NoError(t, err)
	file.Flags["checkout"].Disable = true
	file.Flags["limit"].Disable, file.Flags["limit"].OffVariation = true, flagfile.Ptr("10")
	raw, err := Vendor{}.Render(file)
	require.NoError(t, err)
	c, err := parseNative(raw)
	require.NoError(t, err)
	flags, left := older(c)
	assert.Empty(t, left)
	assert.Equal(t, false, flags["checkout"].Value)
	assert.InDelta(t, 10, flags["limit"].Value, 0)
}
