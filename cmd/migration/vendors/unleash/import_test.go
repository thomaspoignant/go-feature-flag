package unleash_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
	reference "github.com/thomaspoignant/go-feature-flag/cmd/migration/reference/unleash"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/server"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors/unleash"
)

var (
	_ server.Watcher          = unleash.Vendor{}
	_ server.ContextConverter = unleash.Vendor{}
)

func doc(strategies string) string {
	return `{"version":2,"features":[{"name":"f","enabled":true,"strategies":[` + strategies + `]}],
		"segments":[{"id":1,"constraints":[{"contextName":"plan","operator":"IN","values":["pro"]}]}]}`
}

func constraint(field, operator, value, more string) string {
	return doc(`{"name":"default","constraints":[{"contextName":"` + field + `","operator":"` + operator +
		`","value":"` + value + `","values":["` + strings.ReplaceAll(value, ",", `","`) + `"]` + more + `}]}`)
}

const (
	inverted = `,"inverted":true`
	anyCase  = `,"caseInsensitive":true`
)

type user = map[string]any

func TestImport(t *testing.T) {
	flexible := func(parameters string) string {
		return doc(`{"name":"flexibleRollout","parameters":{` + parameters + `}}`)
	}
	tests := []struct {
		name, raw string
		user      user
		want      bool
		warning   string // a part of the only warning
	}{
		{"no strategy", doc(``), user{}, true, ""},
		{"disabled", strings.Replace(doc(``), "true", "false", 1), user{}, false, ""},
		{"default", doc(`{"name":"default"}`), user{}, true, ""},
		{"in", constraint("userId", "IN", "a,b", ""), user{"userId": "b"}, true, ""},
		{"in, other case", constraint("userId", "IN", "a,b", ""), user{"userId": "B"}, false, ""},
		{"not in, no value", constraint("plan", "NOT_IN", "a,b", ""), user{}, true, ""},
		{"starts with, any case", constraint("plan", "STR_STARTS_WITH", "PR", anyCase),
			user{"properties": user{"plan": "pro"}}, true, ""},
		{"ends with", constraint("plan", "STR_ENDS_WITH", "o", ""), user{"properties": user{"plan": "pro"}}, true, ""},
		{"does not contain", constraint("plan", "STR_CONTAINS", "r", inverted),
			user{"properties": user{"plan": "pro"}}, false, ""},
		{"number", constraint("age", "NUM_GTE", "18", ""), user{"properties": user{"age": "18.0"}}, true, ""},
		{"number given as a number", constraint("age", "NUM_LT", "18", ""), user{"properties": user{"age": 17.5}}, true, ""},
		{"inverted, infinite number", constraint("age", "NUM_GT", "12", inverted), user{"age": "Infinity"}, false, "inverted"},
		{"inverted, infinite negative number", constraint("age", "NUM_GT", "12", inverted), user{"age": "-Infinity"}, true,
			"inverted"},
		{"infinite number", constraint("age", "NUM_GT", "12", ""), user{"age": "Infinity"}, true, ""},
		{"inverted, empty number", constraint("age", "NUM_LT", "12", inverted), user{"age": ""}, false, "inverted"},
		{"inverted, date with a space", constraint("currentTime", "DATE_AFTER", "2026-01-01T00:00:00Z", inverted),
			user{"currentTime": "2031-05-06 00:00:00Z"}, false, "inverted"},
		{"inverted, date in lower case", constraint("currentTime", "DATE_AFTER", "2026-01-01T00:00:00Z", inverted),
			user{"currentTime": "2031-05-06t00:00:00z"}, false, "inverted"},
		{"inverted, date without a time", constraint("currentTime", "DATE_AFTER", "2026-01-01T00:00:00Z", inverted),
			user{"currentTime": "2031-05-06"}, false, "inverted"},
		{"inverted, version with a space", constraint("version", "SEMVER_GT", "1.2.3", inverted),
			user{"version": "1.2.4 "}, false, "inverted"},
		{"address with a space", constraint("remoteAddress", "IN_CIDR", "10.0.0.0/8", ""),
			user{"remoteAddress": "10.1.2.3 "}, false, "does not know this operator"},
		{"address with a space, in a strategy", doc(`{"name":"remoteAddress","parameters":{"IPs":"10.0.0.0/8"}}`),
			user{"remoteAddress": "10.1.2.3 "}, false, ""},
		{"Greek capital", constraint("name", "STR_CONTAINS", "ας", `,"caseInsensitive":true`),
			user{"name": "ΑΣ"}, true, ""},
		{"inverted number without value", constraint("age", "NUM_GTE", "18", inverted), user{}, true, "inverted"},
		{"date", constraint("currentTime", "DATE_BEFORE", "2030-01-01T00:00:00Z", ""),
			user{"currentTime": "2029-12-31T23:59:59Z"}, true, ""},
		{"semver", constraint("version", "SEMVER_GT", "1.2.3-rc.1", ""),
			user{"properties": user{"version": "1.2.3"}}, true, ""},
		{"recent operator", constraint("version", "SEMVER_GTE", "1.2.3", ""),
			user{"properties": user{"version": "1.2.3"}}, true, "does not know this operator"},
		{"address range", constraint("remoteAddress", "IN_CIDR", "10.0.0.0/8", ""),
			user{"remoteAddress": "10.1.2.3"}, true, "does not know this operator"},
		{"unknown operator", constraint("plan", "SOUNDS_LIKE", "x", ""), user{}, false, "unknown operator"},
		{"invalid value", constraint("age", "NUM_EQ", "old", ""), user{"properties": user{"age": "1"}}, false,
			"invalid value"},
		{"users", doc(`{"name":"userWithId","parameters":{"userIds":"a, b ,c"}}`), user{"userId": "b"}, true, ""},
		{"addresses", doc(`{"name":"remoteAddress","parameters":{"IPs":"1.1.1.1,10.0.0.0/8"}}`),
			user{"remoteAddress": "10.0.0.9"}, true, ""},
		{"IPv4 address written as an IPv6 one", doc(`{"name":"remoteAddress","parameters":{"IPs":"10.0.0.9,10.0.0.0/8"}}`),
			user{"remoteAddress": "::ffff:10.0.0.9"}, false, ""},
		{"IPv4 address written as an IPv6 one, same in the list",
			doc(`{"name":"remoteAddress","parameters":{"IPs":"::ffff:10.0.0.9"}}`),
			user{"remoteAddress": "::ffff:10.0.0.9"}, true, ""},
		{"IPv6 range", doc(`{"name":"remoteAddress","parameters":{"IPs":"2001:db8::/32"}}`),
			user{"remoteAddress": "2001:db8::1"}, true, "IPv6"},
		{"segment", doc(`{"name":"default","segments":[1]}`), user{"properties": user{"plan": "pro"}}, true, ""},
		{"not in the segment", doc(`{"name":"default","segments":[1]}`), user{}, false, ""},
		{"unknown segment", doc(`{"name":"default","segments":[7]},{"name":"default"}`), user{}, false, "does not exist"},
		{"custom strategy, then default", doc(`{"name":"mine","segments":[7]},{"name":"default"}`), user{}, true, "*"},
		{"rollout 0", flexible(`"rollout":"0","stickiness":"default","groupId":"g"`), user{"userId": "a"}, false, ""},
		{"rollout 100", flexible(`"rollout":100,"stickiness":"default","groupId":"g"`), user{"userId": "a"}, true, ""},
		{"rollout on a missing field", flexible(`"rollout":"100","stickiness":"plan","groupId":"g"`), user{}, false, ""},
		{"no group", flexible(`"rollout":"100","stickiness":"default"`), user{"userId": "a"}, true, "groupId"},
		{"no group, hashed with an empty one", flexible(`"rollout":"33","stickiness":"default"`), user{"userId": "p-1"}, true,
			"groupId"},
		{"random", flexible(`"rollout":"100","stickiness":"random","groupId":"g"`), user{}, true, "cannot be compared"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			file, warnings, err := unleash.Vendor{}.Import([]byte(tt.raw))
			require.NoError(t, err)
			en, err := engine.New(file, unleash.Vendor{}.Dialect())
			require.NoError(t, err)
			value, _ := en.Evaluate("f", tt.user).Value.(map[string]any)
			assert.Equal(t, tt.want, value["enabled"] == true)
			switch tt.warning {
			case "":
				assert.Empty(t, warnings)
			case "*":
				assert.NotEmpty(t, warnings)
			default:
				require.Len(t, warnings, 1)
				assert.Contains(t, warnings[0].Message, tt.warning)
				assert.Equal(t, "f", warnings[0].Flag)
			}
		})
	}
}

// TestReadable shows what the owner of the flags gets.
func TestReadable(t *testing.T) {
	file, warnings, err := unleash.Vendor{}.Import([]byte(simpleDocument))
	require.NoError(t, err)
	assert.Empty(t, warnings)
	assert.Equal(t, "development", file.Source.Environment)
	f := file.Flags["checkout"]
	assert.Equal(t, "shop", f.Metadata["project"])
	assert.Len(t, f.Variations, 3)
	require.Len(t, f.Targeting, 1)
	rule := f.Targeting[0]
	assert.Equal(t, "flexibleRollout", rule.Kind)
	require.Len(t, rule.If.All, 3)
	assert.Equal(t, "segment", rule.If.All[0].Op)
	assert.Equal(t, flagfile.Condition{Op: "IN", Attribute: "plan", Values: []any{"pro"}}, rule.If.All[1])
	assert.Equal(t, 100.0, rule.If.All[2].Split.Buckets[0].Weight)
	assert.Equal(t, "blue", rule.Split.Buckets[0].Variation)
}

func render(t *testing.T, file *flagfile.File) string {
	t.Helper()
	data, err := unleash.Vendor{}.Render(file)
	require.NoError(t, err)
	return string(data)
}

func TestRoundTrip(t *testing.T) {
	for i := range uint64(40) {
		raw := reference.Reference{}.RandomEnvironment(rand.New(rand.NewPCG(11, i)), 20)
		file, _, err := unleash.Vendor{}.Import(raw)
		require.NoError(t, err)
		first := render(t, file)
		for _, format := range []string{"yaml", "json"} {
			data, err := file.Marshal(format)
			require.NoError(t, err)
			parsed, err := flagfile.Parse(data)
			require.NoError(t, err)
			assert.JSONEq(t, first, render(t, parsed), format)
		}
		again, _, err := unleash.Vendor{}.Import([]byte(first))
		require.NoError(t, err)
		require.JSONEq(t, first, render(t, again))
	}
}

// TestEdit checks that a change of the flag file reaches both the answers of this service and the SDKs.
func TestEdit(t *testing.T) {
	pro := user{"userId": "a", "properties": user{"plan": "pro", "country": "FR"}}
	tests := []struct {
		name    string
		edit    func(*flagfile.File)
		user    user
		enabled bool
		variant string
	}{
		{"no change", func(*flagfile.File) {}, pro, true, "blue"},
		{"disable", func(f *flagfile.File) { f.Flags["checkout"].Disable = true }, pro, false, "disabled"},
		{"rollout", func(f *flagfile.File) {
			f.Flags["checkout"].Targeting[0].If.All[2].Split.Buckets[0].Weight = 0
		}, pro, false, "disabled"},
		{"constraint", func(f *flagfile.File) {
			f.Flags["checkout"].Targeting[0].If.All[1].Values = []any{"free"}
		}, pro, false, "disabled"},
		{"segment", func(f *flagfile.File) { f.Segments["1"].Rules[0].If.Values = []any{"IT"} }, pro, false, "disabled"},
		{"variant", func(f *flagfile.File) {
			f.Flags["checkout"].Variations["green"] = map[string]any{
				"enabled": true, "variant": map[string]any{"name": "green"},
			}
			f.Flags["checkout"].Targeting[0].Split.Buckets[0].Variation = "green"
		}, pro, true, "green"},
		{"new rule", func(f *flagfile.File) {
			f.Flags["checkout"].Targeting = append(f.Flags["checkout"].Targeting, flagfile.Rule{
				If:        &flagfile.Condition{Op: "IN", Attribute: "userId", Values: []any{"tester"}},
				Variation: flagfile.Ptr("enabled"),
			})
		}, user{"userId": "tester"}, true, "disabled"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			file, _, err := unleash.Vendor{}.Import([]byte(simpleDocument))
			require.NoError(t, err)
			tt.edit(file)
			en, err := engine.New(file, unleash.Vendor{}.Dialect())
			require.NoError(t, err)
			evaluator, err := reference.Reference{}.New([]byte(render(t, file)))
			require.NoError(t, err)
			defer evaluator.Close()
			want := evaluator.Evaluate("checkout", tt.user)
			assert.Equal(t, want, reference.Reference{}.Normalize(file, "checkout", en.Evaluate("checkout", tt.user)))
			value, _ := want.Value.(map[string]any)
			variant, _ := value["variant"].(map[string]any)
			assert.Equal(t, tt.enabled, value["enabled"])
			assert.Equal(t, tt.variant, variant["name"])
		})
	}
}

func TestRenderRefusesWhatUnleashCannotExpress(t *testing.T) {
	tests := map[string]func(*flagfile.File){
		"or": func(f *flagfile.File) {
			f.Flags["search"].Targeting = []flagfile.Rule{{Variation: flagfile.Ptr("enabled"), If: &flagfile.Condition{
				Any: []flagfile.Condition{{Op: "IN", Attribute: "a"}, {Op: "IN", Attribute: "b"}}}}}
		},
		"rule that turns off": func(f *flagfile.File) {
			f.Flags["search"].Targeting = []flagfile.Rule{{Variation: flagfile.Ptr("disabled")}}
		},
		"segment name": func(f *flagfile.File) { f.Segments["french"] = f.Segments["1"] },
	}
	for name, edit := range tests {
		t.Run(name, func(t *testing.T) {
			file, _, err := unleash.Vendor{}.Import([]byte(simpleDocument))
			require.NoError(t, err)
			edit(file)
			_, err = unleash.Vendor{}.Render(file)
			assert.Error(t, err)
		})
	}
}

// flagVariants has a flag whose variants belong to the flag. Its two rules are given by the tests.
func flagVariants(strategies, more string) string {
	return `{"version":2,"features":[{"name":"f","enabled":true,"strategies":[` + strategies + `],"variants":[
		{"name":"blue","weight":600,"stickiness":"default"` + more + `},
		{"name":"green","weight":400,"stickiness":"default"}]}],
		"segments":[{"id":1,"constraints":[]}]}`
}

// TestEditSameAnswers makes the edits that once gave another answer in the SDKs than here. They must now give the same
// one, or be refused with a clear message.
func TestEditSameAnswers(t *testing.T) {
	const (
		french  = `{"name":"default","constraints":[{"contextName":"country","operator":"IN","values":["FR"]}]}`
		rollout = `{"name":"flexibleRollout","parameters":{"rollout":"50","stickiness":"default","groupId":"f"}}`
		other   = `{"name":"flexibleRollout","parameters":{"rollout":"50","stickiness":"default","groupId":"g"}}`
		userID  = `{"name":"flexibleRollout","parameters":{"rollout":"50","stickiness":"userId","groupId":"f"}}`
		noGroup = `{"name":"flexibleRollout","parameters":{"rollout":"50","stickiness":"default"}}`
		legacy  = `{"name":"gradualRolloutUserId","parameters":{"percentage":"50","groupId":"f"}}`
		mine    = `{"name":"mine","parameters":{"level":"3"}}`
	)
	enabled := flagfile.Ptr("enabled")
	first := func(f *flagfile.Flag) *flagfile.Rule { return &f.Targeting[0] }
	everybody := func(f *flagfile.Flag) { f.DefaultRule = &flagfile.Rule{Variation: enabled} }
	extra := func(key string, value any) func(*flagfile.Flag) {
		return func(f *flagfile.Flag) { first(f).Extra = map[string]any{key: value} }
	}
	flagExtra := func(key string, value any) func(*flagfile.Flag) {
		return func(f *flagfile.Flag) { f.Extra = map[string]any{key: value} }
	}
	tests := []struct {
		name, raw string
		edit      func(*flagfile.Flag)
		refused   string // a part of the message, empty when the edit is accepted
	}{
		{"everybody else gets no variant", flagVariants(french, ""), everybody, ""},
		{"everybody else gets no variant, rollout", flagVariants(rollout, ""), everybody, ""},
		{"everybody else gets no variant, old rollout", flagVariants(legacy, ""), everybody, ""},
		{"a new first rule without variant", flagVariants(rollout, ""), func(f *flagfile.Flag) {
			f.Targeting = append([]flagfile.Rule{{Variation: enabled, If: &flagfile.Condition{
				Op: "IN", Attribute: "country", Values: []any{"FR"}}}}, f.Targeting...)
		}, ""},
		{"no variant, and a rollout with another salt", flagVariants(other, ""), everybody, "salt of the rollout"},
		{"no variant, and a rollout on another field", flagVariants(userID, ""), everybody, "same attribute"},
		{"no variant, and overrides",
			flagVariants(french, `,"overrides":[{"contextName":"userId","values":["user-1"]}]`), everybody, "overrides"},
		{"one variant after a rollout without salt", doc(noGroup), func(f *flagfile.Flag) {
			f.Variations["blue"] = map[string]any{"enabled": true, "variant": map[string]any{"name": "blue"}}
			first(f).Variation = flagfile.Ptr("blue")
		}, ""},

		{"custom strategy with a known name", doc(mine), func(f *flagfile.Flag) { first(f).Kind = "default" }, "custom"},
		{"custom strategy with the name of a rollout", doc(mine),
			func(f *flagfile.Flag) { first(f).Kind = "flexibleRollout" }, "custom"},
		{"custom strategy with another name", doc(mine), func(f *flagfile.Flag) { first(f).Kind = "yours" }, ""},

		{"extra segments", doc(french), extra("segments", []any{1.0}), "segments"},
		{"extra segments of a wrong type", doc(french), extra("segments", "x"), "segments"},
		{"extra constraints, other case", doc(french), extra("Constraints", []any{}), "Constraints"},
		{"extra variants", doc(french), extra("variants", "x"), "variants"},
		{"extra parameters of a wrong type", doc(french), extra("parameters", "x"), "parameters"},
		{"extra parameter that the strategy reads", doc(rollout),
			extra("parameters", map[string]any{"rollout": "100"}), "rollout"},
		{"extra parameter that nobody reads", doc(rollout), extra("parameters", map[string]any{"note": "x"}), ""},
		{"extra field unknown to the SDKs", doc(french), extra("note", []any{1.0}), ""},
		{"extra dependencies", doc(french), flagExtra("dependencies", []any{map[string]any{"feature": "g"}}), "dependencies"},
		{"extra impressionData", doc(french), flagExtra("impressionData", true), ""},
		{"extra impressionData of a wrong type", doc(french), flagExtra("impressionData", "yes"), "impressionData"},
		{"extra createdAt of a wrong type", doc(french), flagExtra("createdAt", "yesterday"), "createdAt"},
		{"metadata of a wrong type", doc(french),
			func(f *flagfile.Flag) { f.Metadata = map[string]any{"stale": "no"} }, "stale"},

		{"noGroupId on a rollout", doc(rollout),
			func(f *flagfile.Flag) { first(f).If.Split.Extra = map[string]any{"noGroupId": true} }, "noGroupId"},
		{"noGroupId on an old rollout", doc(legacy),
			func(f *flagfile.Flag) { first(f).If.Split.Extra = map[string]any{"noGroupId": true} }, ""},
		{"noGroupId is false", doc(rollout),
			func(f *flagfile.Flag) { first(f).If.Split.Extra = map[string]any{"noGroupId": false} }, ""},

		{"unknown operator", doc(french), func(f *flagfile.Flag) { first(f).If.Op = "ISIN" }, "ISIN"},
		{"unknown segment", doc(`{"name":"default","segments":[1]}`),
			func(f *flagfile.Flag) { first(f).If.Values = []any{"2"} }, "does not exist"},
		{"date on another field", doc(french), func(f *flagfile.Flag) {
			first(f).If = &flagfile.Condition{Op: "DATE_AFTER", Attribute: "birth", Values: []any{"2024-01-01T00:00:00Z"}}
		}, "currentTime"},
		{"share that is not an integer", doc(rollout),
			func(f *flagfile.Flag) { first(f).If.Split.Buckets[0].Weight = 33.5 }, "integer"},
		{"not, with a condition", doc(french),
			func(f *flagfile.Flag) { first(f).If = &flagfile.Condition{Not: first(f).If} }, ""},
	}
	ref := reference.Reference{}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			file, _, err := unleash.Vendor{}.Import([]byte(tt.raw))
			require.NoError(t, err)
			tt.edit(file.Flags["f"])
			document, err := unleash.Vendor{}.Render(file)
			if tt.refused != "" {
				require.ErrorContains(t, err, tt.refused)
				return
			}
			require.NoError(t, err)
			en, err := engine.New(file, unleash.Vendor{}.Dialect())
			require.NoError(t, err)
			evaluator, err := ref.New(document)
			require.NoError(t, err)
			defer evaluator.Close()
			for i := range 300 {
				u := user{"userId": fmt.Sprintf("user-%d", i), "properties": user{"country": []string{"FR", "DE"}[i%2]}}
				require.Equal(t, evaluator.Evaluate("f", u), ref.Normalize(file, "f", en.Evaluate("f", u)))
			}
		})
	}
}

// TestDropped checks that an import only keeps what the SDKs accept.
func TestDropped(t *testing.T) {
	file, warnings, err := unleash.Vendor{}.Import([]byte(`{"features":[{"name":"f","enabled":true,"impressionData":"yes",
		"stale":1,"createdAt":"2024-01-01T00:00:00Z","enabledRule":"true","note":[1],"strategies":[{"name":"default",
		"sortOrder":"x","parameters":{"a":1,"b":[2]}}]}]}`))
	require.NoError(t, err)
	assert.Len(t, warnings, 5)
	render(t, file)
	f := file.Flags["f"]
	assert.Equal(t, map[string]any{"createdAt": "2024-01-01T00:00:00Z", "note": []any{1.0}}, f.Extra)
	assert.Empty(t, f.Metadata)
	assert.Equal(t, map[string]any{"parameters": map[string]any{"a": "1"}}, f.Targeting[0].Extra)
}

func TestInvalidDocuments(t *testing.T) {
	for _, raw := range []string{
		``, `null`, `[]`, `{}`, `"x"`, `{"features":null}`, `{"features":{}}`, `{"features":[1]}`,
		`{"features":[{"name":1}]}`, `{"features":[{"name":"a","strategies":[{}]}]}`,
		`{"features":[],"segments":[{"id":"x"}]}`, `{"flags":{},"segments":{}}`, `<html></html>`,
	} {
		_, _, err := unleash.Vendor{}.Import([]byte(raw))
		assert.Error(t, err, raw)
	}
}

// load does everything the service does with a document. It must never panic.
func load(raw []byte) {
	file, _, err := unleash.Vendor{}.Import(raw)
	if err != nil {
		return
	}
	en, err := engine.New(file, unleash.Vendor{}.Dialect())
	if err != nil {
		return
	}
	for name := range file.Flags {
		en.Evaluate(name, user{"userId": "a", "properties": user{"plan": "pro", "x": nil, "y": []any{1}}})
	}
	_, _ = unleash.Vendor{}.Render(file)
}

// oddTexts are texts that a file could change, or that nobody expects at this place.
var oddTexts = []string{ //nolint:gochecknoglobals
	"", " ", "x", "~", "null", "true", "no", "1", "007", "1e3", "0x10", "1e999", "NaN", "Inf", "-5", "33.5", "<<", "=",
	"- a", "a: b", "#", "'", `"`, `\`, "%", "a,b", " a ", "é", "\u2028", "\u0085", "\x00", "\x7f", "\ufeff", "\U0001F600",
	"line\nline", "line\r\n", "tab\t", "2024-01-01", "default", "disabled", "enabled", "random", "userWithId", "flexibleRollout", "json",
	"xml", "text/plain", "IN", "REGEX", "(", "DATE_AFTER", "name", "enabled (2)", "::ffff:1.2.3.4/104",
}

// damage replaces parts of a document by other values, one in rarity. Texts are often replaced by other texts, because
// the Unleash server accepts any text in many places.
func damage(r *rand.Rand, v any, rarity int) any {
	odd := []any{
		nil, -1.0, 0.5, 1e300, 3e9, 1 << 40, true, []any{}, []any{nil}, []any{"x"}, []any{1.0}, map[string]any{},
		map[string]any{"a": nil}, map[string]any{"type": "xml", "value": "<a/>"},
	}
	if r.IntN(rarity) == 0 {
		if _, isText := v.(string); isText && r.IntN(8) > 0 {
			return oddTexts[r.IntN(len(oddTexts))]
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
				t[oddTexts[r.IntN(len(oddTexts))]] = t[k]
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
	number := func(name string, def int) int {
		if n, err := strconv.Atoi(os.Getenv(name)); err == nil {
			return n
		}
		return def
	}
	first, documents := number("MIGRATION_FIRST", 0), number("MIGRATION_DOCUMENTS", 600)
	dir := t.TempDir()
	accepted, marked := 0, 0
	for i := first; i < first+documents; i++ {
		r := rand.New(rand.NewPCG(5, uint64(i)))
		raw := reference.Reference{}.RandomEnvironment(r, 1+i%4)
		if i%10 > 0 {
			var v any
			require.NoError(t, json.Unmarshal(raw, &v))
			var err error
			raw, err = json.Marshal(damage(r, v, 40*(1+i%5)))
			require.NoError(t, err)
		}
		file, _, err := unleash.Vendor{}.Import(raw)
		if err != nil {
			require.NotZero(t, i%10, "document %d is not damaged: %v", i, err)
			continue
		}
		accepted++
		served, err := unleash.Vendor{}.Render(file)
		require.NoError(t, err, "document %d: %s", i, raw)
		if strings.Contains(string(served), "xml") {
			marked++
		}
		for _, name := range []string{"f.yaml", "f.json"} {
			path := filepath.Join(dir, name)
			require.NoError(t, file.Save(path))
			loaded, err := flagfile.Load(path)
			require.NoError(t, err, "document %d: %s", i, raw)
			_, err = vendors.NewEngine(loaded)
			require.NoError(t, err, "document %d: %s", i, raw)
			again, err := unleash.Vendor{}.Render(loaded)
			require.NoError(t, err, "document %d, %s: %s", i, name, raw)
			require.Equal(t, string(served), string(again), "document %d, %s", i, name)
		}
		// The documents served are accepted too, for a service that reads another one.
		file, _, err = unleash.Vendor{}.Import(served)
		require.NoError(t, err, "document %d: %s", i, served)
		_, err = unleash.Vendor{}.Render(file)
		require.NoError(t, err, "document %d: %s", i, served)
		require.NotPanics(t, func() { load(raw) })
	}
	t.Logf("%d documents, %d imported, all of them served; %d with a text that no SDK written in Rust accepts",
		documents, accepted, marked)
	assert.Greater(t, accepted, documents/4)
}

// TestPayloadType uses a type that the Unleash server accepts, but not its Rust SDKs.
func TestPayloadType(t *testing.T) {
	raw := `{"features":[{"name":"f","enabled":true,"strategies":[],"variants":[
		{"name":"a","weight":1000,"payload":{"type":"xml","value":"<a/>"}}]}]}`
	file, warnings, err := unleash.Vendor{}.Import([]byte(raw))
	require.NoError(t, err)
	require.Len(t, warnings, 1)
	assert.Contains(t, warnings[0].Message, `the type "xml"`)
	assert.Contains(t, render(t, file), `"payload":{"type":"xml","value":"\u003ca/\u003e"}`)

	payload := map[string]any{"type": "yml", "value": "a: b"}
	file.Flags["f"].Variations["a"] = map[string]any{
		"enabled": true, "variant": map[string]any{"name": "a", "payload": payload},
	}
	_, err = unleash.Vendor{}.Render(file)
	require.ErrorContains(t, err, `the type "yml"`)
}

func FuzzImport(f *testing.F) {
	f.Add([]byte(simpleDocument))
	f.Add([]byte(doc(`{"name":"flexibleRollout","parameters":{"rollout":"50","stickiness":"random"}}`)))
	f.Fuzz(func(_ *testing.T, raw []byte) { load(raw) })
}

// TestRandomShare checks the only thing that can be checked on random draws: how often they are true.
func TestRandomShare(t *testing.T) {
	for name, raw := range map[string]string{
		"flexibleRollout": `{"name":"flexibleRollout","parameters":{"rollout":"30","stickiness":"random","groupId":"g"}}`,
		"legacy":          `{"name":"gradualRolloutRandom","parameters":{"percentage":"30"}}`,
	} {
		file, _, err := unleash.Vendor{}.Import([]byte(doc(raw)))
		require.NoError(t, err)
		en, err := engine.New(file, unleash.Vendor{}.Dialect())
		require.NoError(t, err)
		on := 0
		for range 20000 {
			if v, _ := en.Evaluate("f", user{"userId": "a"}).Value.(map[string]any); v["enabled"] == true {
				on++
			}
		}
		assert.InDelta(t, 0.3, float64(on)/20000, 0.03, name)
	}
}

func TestFromOpenFeature(t *testing.T) {
	var v vendors.Vendor = unleash.Vendor{}
	c, ok := v.(server.ContextConverter)
	require.True(t, ok)
	assert.Equal(t, user{"userId": "a", "plan": "pro"}, c.FromOpenFeature(user{"targetingKey": "a", "plan": "pro"}))
	assert.Equal(t, user{"userId": "b"}, c.FromOpenFeature(user{"targetingKey": "a", "userId": "b"}))
	assert.Equal(t, user{}, c.FromOpenFeature(nil))
}
