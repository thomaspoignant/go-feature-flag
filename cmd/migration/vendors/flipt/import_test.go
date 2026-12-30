package flipt_test

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/engine"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
	reference "github.com/thomaspoignant/go-feature-flag/cmd/migration/reference/flipt"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors/flipt"
)

func document(flags string) []byte {
	return []byte(`{"namespace":{"key":"default"},"flags":[` + flags + `]}`)
}

func segment(key, match, constraints string) string {
	return fmt.Sprintf(`{"key":%q,"name":"","matchType":"%s_SEGMENT_MATCH_TYPE","constraints":[%s]}`, key, match,
		constraints)
}

func condition(kind, operator, value string) string {
	return fmt.Sprintf(`{"type":"%s_CONSTRAINT_COMPARISON_TYPE","property":"x","operator":%q,"value":%q}`, kind,
		operator, value)
}

// checkout has one rule for the given segments, with two variants, and a boolean flag.
func checkout(segments, operator, distributions string) []byte {
	return document(fmt.Sprintf(`{"key":"checkout","name":"checkout","enabled":true,"type":"VARIANT_FLAG_TYPE",
		"rules":[{"id":"1","segmentOperator":"%s_SEGMENT_OPERATOR","segments":[%s],"distributions":[%s]}]},
		{"key":"banner","name":"Banner","enabled":false,"type":"BOOLEAN_FLAG_TYPE","rollouts":[
		{"type":"THRESHOLD_ROLLOUT_TYPE","threshold":{"percentage":25,"value":true}}]}`, operator, segments, distributions))
}

const all = `{"variantKey":"blue","variantAttachment":"{\"c\":1}","rollout":100}`

func evaluator(t *testing.T, raw []byte) *engine.Engine {
	t.Helper()
	file, _, err := flipt.Vendor{}.Import(raw)
	require.NoError(t, err)
	e, err := engine.New(file, flipt.Vendor{}.Dialect())
	require.NoError(t, err)
	return e
}

func user(id, x, engine string) map[string]any {
	return map[string]any{"entityId": id, "context": map[string]string{"x": x}, "engine": engine}
}

func TestConditions(t *testing.T) {
	tests := []struct {
		kind, operator, value, x string
		server, client           string // yes, no or error
	}{
		{"STRING", "eq", "a", "a", "yes", "yes"},
		{"STRING", "prefix", "a", " ab", "yes", "no"},
		{"STRING", "notempty", "", " ", "no", "yes"},
		{"STRING", "neq", "a", "", "no", "no"},
		{"STRING", "contains", "b", "abc", "yes", "yes"},
		{"STRING", "notcontains", "b", "abc", "no", "no"},
		{"STRING", "isoneof", `["a","b"]`, "b", "yes", "yes"},
		{"STRING", "isnotoneof", `a,b`, "c", "no", "yes"},
		{"STRING", "matches", "a", "a", "no", "no"},
		{"NUMBER", "eq", "1", "1.0", "yes", "no"},
		{"NUMBER", "lt", "5", "4", "yes", "yes"},
		{"NUMBER", "gt", "5", "old", "error", "no"},
		{"NUMBER", "gt", "5", "", "no", "no"},
		{"NUMBER", "isnotoneof", "[1,2]", "3", "yes", "yes"},
		{"NUMBER", "isoneof", "1,2", "1", "error", "no"},
		{"BOOLEAN", "true", "", "1", "yes", "no"},
		{"BOOLEAN", "false", "", "false", "yes", "yes"},
		{"BOOLEAN", "present", "", " ", "no", "yes"},
		{"DATETIME", "lte", "2024-01-01", "2024-01-01T00:00:00Z", "yes", "no"},
		{"DATETIME", "eq", "2024-01-01T00:00:00Z", "2024-01-01T00:00:00.5Z", "no", "yes"},
		{"ENTITY_ID", "prefix", "us", "", "yes", "yes"},
		{"OTHER", "eq", "a", "a", "no", "no"},
	}
	for _, tt := range tests {
		t.Run(strings.Join([]string{tt.kind, tt.operator, tt.value, tt.x}, " "), func(t *testing.T) {
			e := evaluator(t, checkout(segment("s", "ALL", condition(tt.kind, tt.operator, tt.value)), "OR", all))
			for engineName, want := range map[string]string{"": tt.server, flipt.EngineClient: tt.client} {
				a := e.Evaluate("checkout", user("user", tt.x, engineName))
				got := "no"
				switch a.Reason {
				case engine.ReasonRule:
					got = "yes"
				case engine.ReasonError:
					got = "error"
				}
				assert.Equal(t, want, got, "engine %q: %+v", engineName, a)
			}
		})
	}
}

func TestShares(t *testing.T) {
	// The shares are 10% and 30%: the SDKs that evaluate locally stretch them to 100%, the server leaves 60% out.
	e := evaluator(t, checkout(segment("s", "ALL", ""), "OR",
		`{"variantKey":"a","rollout":10},{"variantKey":"b","rollout":30}`))
	for engineName, want := range map[string]map[string]float64{
		"": {"a": .1, "b": .3, "": .6}, flipt.EngineClient: {"a": .25, "b": .75},
	} {
		count := map[string]float64{}
		for i := range 20000 {
			count[e.Evaluate("checkout", user(fmt.Sprint(i), "", engineName)).Variation] += 1.0 / 20000
		}
		assert.Len(t, count, len(want))
		for k, v := range want {
			assert.InDelta(t, v, count[k], 0.02, k)
		}
	}
}

func TestWarnings(t *testing.T) {
	bad := func(kind, operator string) []byte {
		return checkout(segment("s", "ALL", condition(kind, operator, "[1]")), "OR", all)
	}
	tests := []struct {
		name string
		raw  []byte
		want string
	}{
		{"nothing to say", bad("STRING", "eq"), ""},
		{"unknown operator", bad("STRING", "matches"), "matches nobody"},
		{"unknown type", bad("OTHER", "eq"), "unknown type"},
		{"lost type", bad("UNKNOWN", "eq"), "entityId.eq"},
		{"numbers", bad("NUMBER", "isnotoneof"), "did the opposite"},
		{"no share", checkout(segment("s", "ALL", ""), "OR", ""), "no distribution"},
		{"repeated share", checkout(segment("s", "ALL", ""), "OR", all+","+all), "several times"},
		{"lost segment", checkout(segment("", "ALL", ""), "OR", all), "matches everybody"},
		{"segments with the same key", checkout(segment("s", "ALL", "")+","+segment("s", "ANY", ""), "OR", all), "last one"},
		{"unknown segment operator", checkout(segment("s", "ALL", ""), "XOR", all), "read as OR"},
		{"unknown type of flag", document(`{"key":"f","name":"f","enabled":true}`), "read as a variant flag"},
		{"twice", document(`{"key":"f","name":"f","enabled":true,"type":"BOOLEAN_FLAG_TYPE"},
			{"key":"f","name":"f","enabled":true,"type":"BOOLEAN_FLAG_TYPE"}`), "defined twice"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, warnings, err := flipt.Vendor{}.Import(tt.raw)
			require.NoError(t, err)
			if tt.want == "" {
				assert.Empty(t, warnings)
				return
			}
			require.NotEmpty(t, warnings)
			assert.Contains(t, fmt.Sprint(warnings), tt.want)
		})
	}
}

// TestEditedFile changes the file by hand: our engine and the SDKs must both see it.
func TestEditedFile(t *testing.T) {
	raw := checkout(segment("fr", "ALL", condition("STRING", "eq", "fr")), "OR", all)
	is := func(want string, enabled bool) func(*testing.T, answers) {
		return func(t *testing.T, p answers) {
			t.Helper()
			assert.Equal(t, want, p.variant("checkout"))
			assert.Equal(t, fmt.Sprint(enabled), p.variant("banner"))
		}
	}
	tests := []struct {
		name string
		edit func(f *flagfile.File)
		want func(*testing.T, answers)
	}{
		{"nothing", func(*flagfile.File) {}, is("blue", false)},
		{"condition", func(f *flagfile.File) { f.Segments["fr"].Rules[0].If.All[0].Values[0] = "us" }, is("", false)},
		{"disable", func(f *flagfile.File) {
			f.Flags["checkout"].Variations["red"] = "red"
			f.Flags["checkout"].Disable, f.Flags["checkout"].OffVariation = true, flagfile.Ptr("red")
		}, is("red", false)},
		{"disable a boolean flag without offVariation", func(f *flagfile.File) {
			f.Flags["banner"].Targeting[0].Split.Buckets[0].Weight = 100
			f.Flags["banner"].Disable = true
		}, is("blue", false)},
		{"threshold", func(f *flagfile.File) {
			f.Flags["banner"].Targeting[0].Split.Buckets[0].Weight = 100
		}, is("blue", true)},
		{"disable a boolean flag", func(f *flagfile.File) {
			f.Flags["banner"].Targeting[0].Split.Buckets[0].Weight = 100
			f.Flags["banner"].Disable, f.Flags["banner"].OffVariation = true, flagfile.Ptr("disabled")
		}, is("blue", false)},
		{"default", func(f *flagfile.File) {
			f.Flags["checkout"].Targeting = nil
			f.Flags["checkout"].Variations["red"] = "red"
			f.Flags["checkout"].DefaultRule.Variation = flagfile.Ptr("red")
			f.Flags["banner"].DefaultRule.Variation = flagfile.Ptr("enabled")
		}, is("red", true)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			file, _, err := flipt.Vendor{}.Import(raw)
			require.NoError(t, err)
			tt.edit(file)
			data, err := file.Marshal("yaml")
			require.NoError(t, err)
			file, err = flagfile.Parse(data)
			require.NoError(t, err)
			e, err := engine.New(file, flipt.Vendor{}.Dialect())
			require.NoError(t, err)
			tt.want(t, func(flag string) any { return e.Evaluate(flag, user("u", "fr", "")).Value })
			rendered, err := flipt.Vendor{}.Render(file)
			require.NoError(t, err)
			official, err := reference.Reference{}.New(rendered)
			require.NoError(t, err)
			defer official.Close()
			tt.want(t, func(flag string) any {
				out := official.Evaluate(flag, user("u", "fr", flipt.EngineClient))
				if v, ok := out.Value.(map[string]any); ok {
					return v["variant"]
				}
				return out.Value
			})
		})
	}
}

type answers func(flag string) any

func (p answers) variant(flag string) string {
	if v := p(flag); v != nil {
		return fmt.Sprint(v)
	}
	return ""
}

func TestRefusedFiles(t *testing.T) {
	raw := checkout(segment("fr", "ALL", condition("STRING", "eq", "fr")), "OR", all)
	tests := map[string]func(f *flagfile.File){
		"disable without offVariation": func(f *flagfile.File) { f.Flags["checkout"].Disable = true },
		"requires":                     func(f *flagfile.File) { f.Flags["checkout"].Requires = []flagfile.Requirement{{Flag: "banner"}} },
		"direct target":                func(f *flagfile.File) { f.Flags["checkout"].Targeting[0].If = &flagfile.Condition{Op: "string.eq"} },
		"unknown segment":              func(f *flagfile.File) { delete(f.Segments, "fr") },
		"not a key":                    func(f *flagfile.File) { f.Flags["checkout"].Variations["blue"] = 5 },
		"salt":                         func(f *flagfile.File) { f.Flags["banner"].Targeting[0].Split.Salt = "x" },
		"nested": func(f *flagfile.File) {
			f.Segments["fr"].Rules[0].If.All[0] = flagfile.Condition{Any: []flagfile.Condition{{Op: "string.eq"}}}
		},
	}
	for name, edit := range tests {
		t.Run(name, func(t *testing.T) {
			file, _, err := flipt.Vendor{}.Import(raw)
			require.NoError(t, err)
			edit(file)
			_, err = flipt.Vendor{}.Render(file)
			assert.Error(t, err)
		})
	}
}

func TestRoundTrip(t *testing.T) {
	for seed := range uint64(30) {
		raw := reference.Reference{}.RandomEnvironment(rand.New(rand.NewPCG(seed, 3)), 6)
		file, _, err := flipt.Vendor{}.Import(raw)
		require.NoError(t, err)
		first, err := flipt.Vendor{}.Render(file)
		require.NoError(t, err)
		again, _, err := flipt.Vendor{}.Import(first)
		require.NoError(t, err)
		second, err := flipt.Vendor{}.Render(again)
		require.NoError(t, err)
		require.JSONEq(t, string(first), string(second))
	}
}

func TestInvalidDocuments(t *testing.T) {
	for _, raw := range []string{
		``, `null`, `[]`, `{}`, `5`, `{"namespace":{"key":"a"}}`, `{"flags":[]}`, `{"namespace":{"key":"a"},"flags":[null]}`,
		`{"namespace":{"key":"a"},"flags":[{"key":"f"}]}`, string(checkout(`{"key":"s"}`, "OR", all)),
		string(checkout(segment("s", "ALL", `{"type":"x"}`), "OR", all)), string(checkout("", "OR", `{"rollout":5}`)),
	} {
		t.Run(raw, func(t *testing.T) {
			_, _, err := flipt.Vendor{}.Import([]byte(raw))
			assert.Error(t, err)
		})
	}
}

// FuzzImport checks that no document makes the importer, the engine or the renderer panic.
func FuzzImport(f *testing.F) {
	f.Add(checkout(segment("s", "ALL", condition("STRING", "eq", "a")), "OR", all))
	for seed := range uint64(3) {
		f.Add(reference.Reference{}.RandomEnvironment(rand.New(rand.NewPCG(seed, 9)), 3))
	}
	f.Fuzz(func(_ *testing.T, raw []byte) { importAnything(raw) })
}

// TestDamagedDocuments replaces random parts of valid documents.
func TestDamagedDocuments(t *testing.T) {
	r := rand.New(rand.NewPCG(4, 2))
	served := 0
	for seed := range uint64(2000) {
		var doc any
		raw := reference.Reference{}.RandomEnvironment(rand.New(rand.NewPCG(seed%40, 9)), 3)
		require.NoError(t, json.Unmarshal(raw, &doc))
		for range 1 + r.IntN(3) {
			doc = damage(r, doc, 1+r.IntN(9))
		}
		raw, err := json.Marshal(doc)
		require.NoError(t, err)
		if importAnything(raw) {
			served++
		}
	}
	assert.Positive(t, served)
}

func damage(r *rand.Rand, v any, depth int) any {
	bad := []any{nil, "", "x", -1, 1e30, 0.5, true, []any{}, map[string]any{}, []any{nil}, "[", "[1e999]",
		strings.Repeat("9", 400)}
	if depth > 0 {
		switch t := v.(type) {
		case map[string]any:
			n := r.IntN(len(t) + 1)
			for k := range t { // the order of a map is random too
				if n == 0 {
					t[k] = damage(r, t[k], depth-1)
					return t
				}
				n--
			}
		case []any:
			if len(t) > 0 {
				i := r.IntN(len(t))
				t[i] = damage(r, t[i], depth-1)
				return t
			}
		}
	}
	return bad[r.IntN(len(bad))]
}

func importAnything(raw []byte) bool {
	file, _, err := flipt.Vendor{}.Import(raw)
	if err != nil {
		return false
	}
	_, _ = flipt.Vendor{}.Render(file)
	e, err := engine.New(file, flipt.Vendor{}.Dialect())
	if err != nil {
		return false
	}
	for name := range file.Flags {
		for _, kind := range []string{"", flipt.EngineClient} {
			e.Evaluate(name, map[string]any{
				"entityId": "u", "context": map[string]any{"plan": "pro", "age": "5", "since": "2024-01-01"}, "engine": kind,
			})
			e.Evaluate(name, map[string]any{"engine": kind})
		}
	}
	return true
}

// TestSameDocument covers what the JavaScript SDK shows of a snapshot besides the answers: it lists the flags with the
// id of their default variant, and tells a missing text from an empty one. The SDK compares more in reference/flipt.
func TestSameDocument(t *testing.T) {
	flag := func(key, more string) string {
		return `{"key":"` + key + `","name":"n","enabled":true,"type":"VARIANT_FLAG_TYPE",` + more + `"rules":[]}`
	}
	raw := document(flag("a", `"description":"","defaultVariant":{"id":"7f3c","key":"on","attachment":""},`) + "," +
		flag("b", `"defaultVariant":{"id":"","key":"on"},`))
	file, _, err := flipt.Vendor{}.Import(raw)
	require.NoError(t, err)
	data, err := file.Marshal("yaml")
	require.NoError(t, err)
	file, err = flagfile.Parse(data)
	require.NoError(t, err)
	ours, err := flipt.Vendor{}.Render(file)
	require.NoError(t, err)
	var doc struct{ Flags []map[string]any }
	require.NoError(t, json.Unmarshal(ours, &doc))
	require.Len(t, doc.Flags, 2)
	assert.Equal(t, map[string]any{"id": "7f3c", "key": "on", "attachment": ""}, doc.Flags[0]["defaultVariant"])
	assert.Equal(t, "", doc.Flags[0]["description"])
	assert.Equal(t, map[string]any{"id": "", "key": "on"}, doc.Flags[1]["defaultVariant"])
	assert.NotContains(t, doc.Flags[1], "description")
}

// TestLooseDocuments checks that a document is refused exactly when the official engine refuses it.
func TestLooseDocuments(t *testing.T) {
	valid := string(checkout(segment("s", "ALL", condition("STRING", "eq", "a")), "OR", all))
	tests := []struct {
		name, old, new string
		refused        bool
	}{
		{"valid", "", "", false},
		{"the id of a rule is a number", `"id":"1"`, `"id":1`, false},
		{"a rank is a text", `"id":"1"`, `"rank":"x"`, false},
		{"the type of a rollout is not a text", `"type":"THRESHOLD_ROLLOUT_TYPE"`, `"type":{}`, false},
		{"a segment has no key", `"key":"s",`, ``, true},
		{"a segment has no match type", `"matchType":"ALL_SEGMENT_MATCH_TYPE",`, ``, true},
		{"the match type is a number", `"ALL_SEGMENT_MATCH_TYPE"`, `1`, true},
		{"a rule has no operator", `"segmentOperator":"OR_SEGMENT_OPERATOR",`, ``, true},
		{"a rollout has no operator", `"threshold":{"percentage":25,"value":true}`,
			`"segment":{"value":true,"segments":[]}`, false},
		{"the operator of a rollout is null", `"threshold":{"percentage":25,"value":true}`,
			`"segment":{"value":true,"segments":[],"segmentOperator":null}`, false},
		{"a rule has no distributions", `"distributions"`, `"d"`, true},
		{"a rule is null", `"rules":[`, `"rules":[null,`, true},
		{"a rollout is null", `"rollouts":[`, `"rollouts":[null,`, true},
		{"a flag has no name", `"name":"checkout",`, ``, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Contains(t, valid, tt.old)
			raw := []byte(strings.Replace(valid, tt.old, tt.new, 1))
			_, _, err := flipt.Vendor{}.Import(raw)
			assert.Equal(t, tt.refused, err != nil, "%v", err)
			theirs, err := reference.Reference{}.New(raw)
			assert.Equal(t, tt.refused, err != nil, "%v", err)
			if err == nil {
				theirs.Close()
			}
		})
	}
}

// TestEmptyRollout checks a rollout without threshold and segment: nobody matches it, but the reason of a disabled flag
// is not the one of a flag without rollouts.
func TestEmptyRollout(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		raw := document(fmt.Sprintf(`{"key":"f","name":"f","enabled":%t,"type":"BOOLEAN_FLAG_TYPE",
			"rollouts":[{"type":"THRESHOLD_ROLLOUT_TYPE"}]}`, enabled))
		file, _, err := flipt.Vendor{}.Import(raw)
		require.NoError(t, err)
		ours, err := flipt.Vendor{}.Render(file)
		require.NoError(t, err)
		for _, doc := range [][]byte{raw, ours} {
			theirs, err := reference.Reference{}.New(doc)
			require.NoError(t, err)
			ours := evaluator(t, raw)
			for i := range 200 {
				u := user(fmt.Sprintf("user-%d", i), "", "client")
				want := theirs.Evaluate("f", u)
				assert.Equal(t, enabled, want.Value)
				assert.Equal(t, "DEFAULT_EVALUATION_REASON", want.Reason)
				got := reference.Reference{}.Normalize(file, "f", ours.Evaluate("f", u))
				assert.Equal(t, want, got)
			}
			theirs.Close()
		}
	}
}
