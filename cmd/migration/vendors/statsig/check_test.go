package statsig_test

import (
	"encoding/json"
	"maps"
	"math/rand/v2"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
	reference "github.com/thomaspoignant/go-feature-flag/cmd/migration/reference/statsig"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors/statsig"
)

const handWritten = `
formatVersion: 1
source: {vendor: statsig}
segments:
  testers: {rules: [{if: {op: hashed_id, values: [n4bQgYhM]}}]}
flags:
  gate:other:
    variations: {"on": true, "off": false}
    offVariation: "off"
    defaultRule: {variation: "off"}
  gate:new:
    variations: {"on": true, "off": false}
    offVariation: "off"
    defaultRule: {variation: "off"}
    targeting:
      - if: IF
        split: {method: statsig-percentage, attribute: userID, salt: s, buckets: [{variation: "on", weight: 50}]}
        onMiss: "off"
`

// TestHandWritten writes conditions by hand: the ones that some SDKs read in another way, or that look like a mistake,
// are refused.
func TestHandWritten(t *testing.T) {
	tests := []struct{ name, condition, err string }{
		{"text", `{op: any, attribute: country, values: [FR]}`, ""},
		{"nobody", `{op: any, attribute: country}`, ""},
		{"op beside all", `{op: none, all: [{op: any, attribute: country, values: [FR]}]}`, "cannot be empty, or be with"},
		{"attribute beside all", `{attribute: a, all: [{op: any, attribute: country, values: [FR]}]}`, "cannot be empty"},
		{"op beside any", `{op: none, attribute: a, any: [{op: any, attribute: country, values: [FR]}]}`, "only a list"},
		{"op beside not", `{op: none, attribute: a, not: {op: any, attribute: country, values: [FR]}}`, "only a list"},
		{"nested all", `{all: [{all: [{op: any, attribute: country, values: [FR]}]}]}`, "only a list"},
		{"op beside a nested all", `{all: [{op: none, attribute: a, all: [{op: any, attribute: a}]}]}`, "only a list"},
		{"empty all", `{all: []}`, "cannot be empty"},
		{"nothing", `{}`, `needs an "op"`},
		{"no op", `{attribute: country, values: [FR]}`, `needs an "op"`},
		{"no attribute", `{op: any, values: [FR]}`, "attribute is missing"},
		{"no id", `{op: any, contextKind: unit_id, values: [a]}`, "attribute is missing"},
		{"bucket", `{op: lt, contextKind: user_bucket, values: [5], split: {method: statsig-user-bucket, salt: s}}`, ""},
		{"bucket without split", `{op: lt, contextKind: user_bucket, attribute: userID, values: [5]}`, "needs a split"},
		{"split elsewhere", `{op: any, attribute: a, split: {method: statsig-user-bucket}}`, "is for"},
		{"date", `{op: after, attribute: signup, values: [1767225600000]}`, ""},
		{"date without value", `{op: after, attribute: signup, values: []}`, "needs a date"},
		{"date in seconds", `{op: after, attribute: signup, values: [1767225600]}`, "in milliseconds"},
		{"before", `{op: before, attribute: signup, values: [1767225600000]}`, `add {op: after, attribute: signup`},
		{"between", `{all: [{op: before, attribute: signup, values: [1767225600000]},
			{op: after, attribute: signup, values: [100000000000]}]}`, ""},
		{"current time", `{op: before, contextKind: current_time, values: [1767225600000]}`, ""},
		{"gate", `{op: pass_gate, values: ["other"]}`, ""},
		{"unknown gate", `{op: fail_gate, values: [nope]}`, `"gate:nope" does not exist`},
		{"no gate", `{op: fail_gate}`, "needs the name of a gate"},
		{"itself", `{op: pass_gate, values: [new]}`, "depends on this one"},
		{"segment", `{op: in_segment_list, contextKind: unit_id, attribute: userID, values: [testers]}`, ""},
		{"unknown segment", `{op: not_in_segment_list, contextKind: unit_id, attribute: userID, values: [nope]}`,
			`segment "nope" does not exist`},
		{"list on an attribute", `{op: in_segment_list, attribute: email, values: [testers]}`, "unit_id"},
		{"unknown kind", `{op: any, contextKind: user, attribute: a, values: [x]}`, `contextKind "user" does not exist`},
		{"unknown operator", `{op: contains, attribute: a, values: [x]}`, `operator "contains" does not exist`},
		{"other name", `{op: any, attribute: user_id, values: [x]}`, `write the attribute "userID"`},
		{"other letters", `{op: version_gt, attribute: appversion, values: ["1"]}`, `write the attribute "appVersion"`},
		{"no app", `{op: none, contextKind: target_app, values: ["null"]}`, "no value at all"},
		{"undefined", `{op: any, attribute: a, values: [Undefined]}`, "no value at all"},
		{"null is a text", `{op: any, attribute: a, values: ["null"]}`, ""},
		{"no browser", `{op: any, contextKind: ua_based, attribute: browser_name, values: ["null"]}`, "no value at all"},
		{"empty text", `{op: str_contains_any, attribute: a, values: [""]}`, "empty"},
		{"number in a list", `{op: any, attribute: a, values: [42]}`, "add quotes"},
		{"version", `{op: version_gt, attribute: appVersion, values: ["1.2"]}`, ""},
		{"version as a number", `{op: version_gt, attribute: appVersion, values: [1.2]}`, "between quotes"},
		{"extra", `{op: any, attribute: a, values: [x], extra: {idtype: b}}`, "unknown field"},
		{"marker", `{op: fail_gate, values: [nope], extra: {asImported: "000000000000 missing"}}`, "does not exist"},
		{"native field", `{op: any, attribute: a, values: [x], extra: {fields: {targetValue: [y]}}}`, "cannot be in"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			file, err := flagfile.Parse([]byte(strings.Replace(handWritten, "IF", tt.condition, 1)))
			require.NoError(t, err)
			raw, err := statsig.Vendor{}.Render(file)
			if tt.err != "" {
				require.ErrorContains(t, err, tt.err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, "feature_gate", part(t, raw, "flag")["entity"])
		})
	}

	for _, version := range []any{-1.0, 1.5, 4294967296.0} {
		file, err := flagfile.Parse([]byte(strings.Replace(handWritten, "IF", `{op: any, attribute: a, values: [x]}`, 1)))
		require.NoError(t, err)
		for _, f := range file.Flags {
			f.Extra = map[string]any{"version": version}
		}
		_, err = statsig.Vendor{}.Render(file)
		require.Error(t, err)
	}

	// The legacy Node SDK refuses a document that has null here.
	withLayers, err := flagfile.Parse([]byte(`{"formatVersion": 1, "extra": {"layers": {"checkout": null}}}`))
	require.NoError(t, err)
	raw, err := statsig.Vendor{}.Render(withLayers)
	require.NoError(t, err)
	assert.Contains(t, string(raw), `"layers":{"checkout":[]}`)

	// Without attribute, all the SDKs use the user id because the document says it.
	file, err := flagfile.Parse([]byte(strings.Replace(strings.Replace(handWritten, "attribute: userID, salt", "salt", 1),
		"IF", `{op: any, attribute: country, values: [FR]}`, 1)))
	require.NoError(t, err)
	delete(file.Flags, "gate:other")
	raw, err = statsig.Vendor{}.Render(file)
	require.NoError(t, err)
	assert.Equal(t, "userID", part(t, raw, "rule")["idType"])
}

// TestRegex writes regular expressions by hand. The document has what all the SDKs read like Go does.
func TestRegex(t *testing.T) {
	guard := `{"type":"user_field","operator":"str_contains_any","field":"a","targetValue":[""]}`
	tests := []struct{ pattern, written, err string }{
		{`^pro$`, `^pro$`, ""},
		{`@corp\.com$`, `@corp\.com$`, ""},
		{`pro|team`, `pro|team`, ""},
		{`^\w+$`, `^[0-9A-Z_a-z]+$`, "guard"},
		{`\d\s`, `[0-9][\x09\x0a\x0c\x0d ]`, ""},
		{`.`, `[^\x0a]`, "guard"},
		{`[^a]`, `[^a]`, "guard"},
		{`p{,3}`, `p\{,3\}`, ""},
		{`[]a]`, `[\]a]`, ""},
		{`[a&&b]`, `[\&ab]`, ""},
		{`\<`, `<`, ""},
		{`[\d-x]`, `[\-0-9x]`, ""},
		{`\x{41}`, `A`, ""},
		{`(?P<n>a)`, `(a)`, ""},
		{`\Apro\z`, `^pro$`, ""},
		{`[😀a]b`, `(?:😀|[a])b`, ""},
		{`\bpro\b`, "", "write (^|"},
		{`(?m)^a`, "", "(?m)"},
		{`\pL`, "", "too many"},
		{`pro|`, "", "needs a character, or add"},
		{`(`, "", "valid in Go"},
	}
	for _, tt := range tests {
		t.Run(tt.pattern, func(t *testing.T) {
			condition, err := json.Marshal(map[string]any{"op": "str_matches", "attribute": "a", "values": []any{tt.pattern}})
			require.NoError(t, err)
			file, err := flagfile.Parse([]byte(strings.Replace(handWritten, "IF", string(condition), 1)))
			require.NoError(t, err)
			raw, err := statsig.Vendor{}.Render(file)
			if tt.written == "" {
				require.ErrorContains(t, err, tt.err)
				return
			}
			require.NoError(t, err)
			conditions := part(t, raw, "rule")["conditions"].([]any)
			last := conditions[len(conditions)-1].(map[string]any)
			assert.Equal(t, tt.written, last["targetValue"])
			if tt.err == "" {
				assert.Len(t, conditions, 1)
				return
			}
			require.Len(t, conditions, 2)
			first := conditions[0].(map[string]any)
			var want map[string]any
			require.NoError(t, json.Unmarshal([]byte(guard), &want))
			for k, v := range want {
				assert.Equal(t, v, first[k])
			}
		})
	}

	// A pattern that matches an empty text says what happens without the attribute.
	explicit := `{all: [{op: str_contains_any, attribute: a, values: [""]}, {op: str_matches, attribute: a, values: ["pro|"]}]}`
	file, err := flagfile.Parse([]byte(strings.Replace(handWritten, "IF", explicit, 1)))
	require.NoError(t, err)
	_, err = statsig.Vendor{}.Render(file)
	require.NoError(t, err)
}

// TestDisagreements edits a flag that has a condition which the SDKs do not read alike, as Statsig wrote it.
func TestDisagreements(t *testing.T) {
	const doc = `{"has_updates":true,"feature_gates":[{"name":"g","type":"feature_gate","salt":"s","enabled":true,
		"idType":"userID","entity":"feature_gate","defaultValue":false,"rules":[{"name":"r","id":"r","salt":"r",
		"passPercentage":100,"returnValue":true,"idType":"userID","conditions":[{"type":"user_field","field":"signup",
		"operator":"before","targetValue":1767225600000,"idType":"userID","additionalValues":{}}]}]}]}`
	tests := []struct {
		name string
		edit func(f *flagfile.Flag)
		want int
	}{
		{"as imported", func(*flagfile.Flag) {}, 0},
		{"another part", func(f *flagfile.Flag) { f.Targeting[0].Split.Buckets[0].Weight = 5 }, 1},
		{"defaultRule", func(f *flagfile.Flag) { f.DefaultRule.Variation = flagfile.Ptr("on") }, 1},
		{"switched off", func(f *flagfile.Flag) { f.Disable = true }, 0},
		{"without the condition", func(f *flagfile.Flag) { f.Targeting[0].If = nil }, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			file, _, err := statsig.Vendor{}.Import([]byte(doc))
			require.NoError(t, err)
			tt.edit(file.Flags["gate:g"])
			_, err = statsig.Vendor{}.Render(file)
			require.NoError(t, err)
			got := statsig.Vendor{}.Disagreements(file)
			require.Len(t, got, tt.want)
			if tt.want > 0 {
				assert.Equal(t, "gate:g", got[0].Flag)
				assert.Contains(t, got[0].Message, "rule 1")
				assert.Contains(t, got[0].Message, "signup")
			}
		})
	}
}

// TestSealed changes what is odd in a document of Statsig: it is only accepted as it was.
func TestSealed(t *testing.T) {
	const doc = `{"has_updates":true,"overrides":{"g":[]},"id_lists":{},"feature_gates":[{"name":"g","type":"feature_gate",
		"salt":"s","enabled":true,"idType":"userID","entity":"feature_gate","defaultValue":false,"rules":[{"name":"r","id":"r",
		"salt":"r","passPercentage":100,"returnValue":true,"idType":"userID","conditions":[
		{"type":"fail_gate","targetValue":"nope","idType":"userID","additionalValues":{},"operator":null,"field":null}]}]}]}`
	tests := []struct {
		name string
		edit func(f *flagfile.File, r *flagfile.Rule)
		err  string
	}{
		{"nothing", func(*flagfile.File, *flagfile.Rule) {}, ""},
		{"other name", func(_ *flagfile.File, r *flagfile.Rule) { r.If.Values = []any{"nop"} }, "does not exist"},
		{"other operator", func(_ *flagfile.File, r *flagfile.Rule) { r.If.Op = "pass_gate" }, "does not exist"},
		{"copied to another flag", func(f *flagfile.File, r *flagfile.Rule) {
			f.Flags["gate:h"] = &flagfile.Flag{
				Variations: map[string]any{"on": true, "off": false}, OffVariation: flagfile.Ptr("off"),
				DefaultRule: &flagfile.Rule{Variation: flagfile.Ptr("off")}, Targeting: []flagfile.Rule{*r},
			}
		}, "does not exist"},
		{"another part", func(_ *flagfile.File, r *flagfile.Rule) { r.Split.Buckets[0].Weight = 5 }, ""},
		{"overrides", func(f *flagfile.File, _ *flagfile.Rule) {
			f.Extra["fields"] = map[string]any{"overrides": map[string]any{"g": []any{"x"}}}
		}, "only some SDKs read it"},
		{"without overrides", func(f *flagfile.File, _ *flagfile.Rule) { delete(f.Extra, "fields") }, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			file, _, err := statsig.Vendor{}.Import([]byte(doc))
			require.NoError(t, err)
			tt.edit(file, &file.Flags["gate:g"].Targeting[0])
			if _, err = (statsig.Vendor{}).Render(file); tt.err == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tt.err)
			}
		})
	}
}

func TestWrongIDs(t *testing.T) {
	file, warnings, err := statsig.Vendor{}.Import([]byte(`{"has_updates":true,"id_lists":{"l":true},
		"id_list_contents":{"l":[null,"n4bQgYhM","","not hashed"],"empty":null}}`))
	require.NoError(t, err)
	warnings = slices.DeleteFunc(warnings, func(w vendors.Warning) bool { return w.Segment == "" })
	require.Len(t, warnings, 1)
	assert.Equal(t, "l", warnings[0].Segment)
	assert.Contains(t, warnings[0].Message, "3 ids")
	raw, err := statsig.Vendor{}.Render(file)
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"l": []any{"n4bQgYhM"}, "empty": []any{}}, decodeAll(t, raw)["id_list_contents"])
	file.Segments["l"].Rules[0].If.Values = []any{"user-1"}
	_, err = statsig.Vendor{}.Render(file)
	require.ErrorContains(t, err, "not a hashed id")
}

//nolint:gochecknoglobals
var damages = []string{
	"", "x", "1", "true", "userID", "stableID", "gate", "item-0", "item-1", "public", "PUBLIC", "pass_gate", "fail_gate",
	"user_field", "user_bucket", "unit_id", "any", "none", "before", "in_segment_list", "eq", "dynamic_config", "rules",
	"feature_gate", "conditions", "targetValue", "Name", "original", "enabled", "fields", "12345678", "1e5", "~", "é\u2028",
}

// damage changes a part of a document here and there, one time out of rarity.
func damage(r *rand.Rand, v any, rarity int) any {
	odd := []any{
		nil, -1.0, 0.5, 1e300, 3e9, 1 << 40, true, false, []any{}, []any{nil}, []any{"x"}, []any{1.0}, map[string]any{},
		map[string]any{"a": nil}, map[string]any{"name": "x"}, json.Number("9007199254740993"), json.Number("-0"), 0.0,
	}
	if r.IntN(rarity) == 0 {
		if _, isText := v.(string); isText && r.IntN(8) > 0 {
			return damages[r.IntN(len(damages))]
		}
		return odd[r.IntN(len(odd))]
	}
	switch t := v.(type) {
	case map[string]any:
		for _, k := range slices.Sorted(maps.Keys(t)) {
			t[k] = damage(r, t[k], rarity)
			switch r.IntN(4 * rarity) {
			case 0:
				delete(t, k)
			case 1:
				t[damages[r.IntN(len(damages))]] = t[k]
			}
		}
	case []any:
		for i := range t {
			t[i] = damage(r, t[i], rarity)
		}
	}
	return v
}

// TestImportedIsServed checks the rule that protects the updates of the service: what Import accepts is never refused
// later, even after a trip on the disk, and always gives the same document. There is no exception. The number of
// documents is MIGRATION_DOCUMENTS, and the first one MIGRATION_FIRST.
func TestImportedIsServed(t *testing.T) {
	vendors.Register(statsig.Vendor{})
	first, documents := reference.Size("MIGRATION_FIRST", 0), reference.Size("MIGRATION_DOCUMENTS", 400)
	dir, ref := t.TempDir(), reference.Reference{}
	generate := []func(*rand.Rand, int) []byte{ref.UsualEnvironment, ref.RandomEnvironment, ref.MalformedEnvironment}
	accepted, disabled, inexact := 0, 0, 0
	for i := first; i < first+documents; i++ {
		r := rand.New(rand.NewPCG(5, uint64(i)))
		raw := generate[i%3](r, 1+i%7)
		if i%10 > 0 {
			var v any
			require.NoError(t, json.Unmarshal(raw, &v))
			var err error
			raw, err = json.Marshal(damage(r, v, 40*(1+i%5)))
			require.NoError(t, err)
		}
		file, warnings, err := statsig.Vendor{}.Import(raw)
		if err != nil {
			require.NotZero(t, i%10, "document %d is not damaged: %v", i, err)
			continue
		}
		accepted++
		for _, w := range warnings {
			if strings.Contains(w.Message, "is not kept exactly") {
				inexact++
			}
		}
		served, err := statsig.Vendor{}.Render(file)
		require.NoError(t, err, "document %d: %s", i, raw)
		for _, name := range []string{"f.yaml", "f.json"} {
			path := filepath.Join(dir, name)
			require.NoError(t, file.Save(path))
			loaded, err := flagfile.Load(path)
			require.NoError(t, err, "document %d: %s", i, raw)
			en, err := vendors.NewEngine(loaded)
			require.NoError(t, err, "document %d: %s", i, raw)
			again, err := statsig.Vendor{}.Render(loaded)
			require.NoError(t, err, "document %d, %s: %s", i, name, raw)
			if string(served) != string(again) {
				require.JSONEq(t, string(served), string(again), "document %d, %s", i, name)
				at := 0
				for at < min(len(served), len(again)) && served[at] == again[at] {
					at++
				}
				require.Failf(t, "the texts are not the same", "document %d, %s: %.80s\n%.80s", i, name,
					served[max(0, at-20):], again[max(0, at-20):])
			}
			require.NotPanics(t, func() {
				_, _, err = statsig.ServedDocuments(en, []map[string]any{{"userID": "a"}})
			}, "document %d: %s", i, raw)
			require.NoError(t, err, "document %d, %s: %s", i, name, raw)
		}
		// The documents served are accepted too, for a service that reads another one.
		again, _, err := statsig.Vendor{}.Import(served)
		require.NoError(t, err, "document %d: %s", i, served)
		_, err = statsig.Vendor{}.Render(again)
		require.NoError(t, err, "document %d: %s", i, served)

		// And every flag can be switched off, whatever Statsig wrote.
		for _, f := range file.Flags {
			require.False(t, f.Disable)
			f.Disable = true
			disabled++
		}
		_, err = statsig.Vendor{}.Render(file)
		require.NoError(t, err, "document %d: %s", i, raw)
	}
	t.Logf("%d documents, %d imported, all of them served; %d flags switched off, %d not written exactly",
		documents, accepted, disabled, inexact)
	assert.Zero(t, inexact)
	assert.Greater(t, accepted, documents/2)
}
