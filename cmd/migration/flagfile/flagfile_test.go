package flagfile_test

import (
	"bytes"
	"encoding/json"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
)

func TestParse(t *testing.T) {
	tests := []struct {
		name, in string
		wantErr  assert.ErrorAssertionFunc
	}{
		{"yaml", "formatVersion: 1\nflags: {a: {variations: {x: 1}}}", assert.NoError},
		{"json", ` {"formatVersion":1,"flags":{"a":{"variations":{"x":1}}}}`, assert.NoError},
		{"no flags", "formatVersion: 1", assert.NoError},
		{"other version", "formatVersion: 2", assert.Error},
		{"no version", "flags: {}", assert.Error},
		{"empty", "", assert.Error},
		{"invalid yaml", "a: [", assert.Error},
		{"invalid json", "{", assert.Error},
		{"whole numbers as keys", "formatVersion: 1\nflags: {1: {variations: {2: b}}}", assert.NoError},
		{"ambiguous keys", "formatVersion: 1\nflags: {a: {variations: {1.50: b}}}", assert.Error},
		{"wrong type", "formatVersion: 1\nflags: 3", assert.Error},
		{"unknown name in a flag", "formatVersion: 1\nflags: {a: {variations: {x: 1}, disabled: true}}", assert.Error},
		{"unknown name in a rule", "formatVersion: 1\nflags: {a: {defaultRule: {variatoin: x}}}", assert.Error},
		{"unknown name in a segment", "formatVersion: 1\nsegments: {a: {rule: []}}", assert.Error},
		{"unknown name in json", `{"formatVersion":1,"flags":{"a":{"disabled":true}}}`, assert.Error},
		{"two documents in json", `{"formatVersion":1}{"formatVersion":1}`, assert.Error},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f, err := flagfile.Parse([]byte(tt.in))
			tt.wantErr(t, err)
			if err == nil {
				require.NotNil(t, f.Flags)
				if f.Flags["a"] != nil {
					assert.InEpsilon(t, 1.0, f.Flags["a"].Variations["x"], 0)
				}
			}
		})
	}
}

// Text that YAML could read as something else must survive, and so must the exact numbers.
func TestSaveAndLoad(t *testing.T) {
	want := &flagfile.File{FormatVersion: flagfile.CurrentVersion, Flags: map[string]*flagfile.Flag{
		"yes": {
			Variations: map[string]any{
				"true": true, "null": nil, "1": "1", "no": "no", "date": "2026-01-01", "big": float64(1 << 53),
				"small": 1e-7, "text": "a: b\n# c", "list": []any{1.5, "0x10", nil}, "object": map[string]any{"~": "~"},
			},
			VariationOrder: []string{"true", "null", "1"},
			OffVariation:   flagfile.Ptr("null"),
			Targeting: []flagfile.Rule{{If: &flagfile.Condition{Op: "in", Values: []any{"007", 7.0, false, "1e3"}},
				Split: &flagfile.Split{Method: "m", Seed: flagfile.Ptr(int64(0)), Buckets: []flagfile.Bucket{{Weight: 33.333}}}}},
		},
	}}
	for _, name := range []string{"flags.yaml", "flags.json"} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), name)
			require.NoError(t, want.Save(path))
			got, err := flagfile.Load(path)
			require.NoError(t, err)
			assert.Equal(t, want, got)
			info, err := os.Stat(path)
			require.NoError(t, err)
			assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
			list, err := os.ReadDir(filepath.Dir(path))
			require.NoError(t, err)
			assert.Len(t, list, 1, "no temporary file is left")
		})
	}
	_, err := flagfile.Load(filepath.Join(t.TempDir(), "missing.yaml"))
	require.ErrorIs(t, err, os.ErrNotExist)
	require.Error(t, want.Save(filepath.Join(t.TempDir(), "missing", "flags.yaml")))
}

// Every text must be the same after YAML, as a key and as a value, or users would change group.
func TestAnyText(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	parts := []string{"\n", "\r", "\t", " ", "x", "\u0085", "\u2028", "\ufeff", "\x00", "\x1b", "\x7f", "\u00a0", "😀", "é", "#", ":", "-",
		"'", "\"", "\\", "<<", "|", ">", "%", "@", "&a", "*a", "!!int", "null", "~", "1_000", "0o7", "1:30", "=", "{", "]", ",", "?", "---", "..."}
	//nolint:prealloc // a test
	texts := []string{"", "<<", "\n  x", "\t\nx", "x\n", "x\n\n", " \n", "yes", "NaN", ".inf", "2026-01-01"}
	for range 20000 {
		var s strings.Builder
		for range 1 + r.IntN(5) {
			s.WriteString(parts[r.IntN(len(parts))])
		}
		texts = append(texts, s.String())
	}
	want := &flagfile.File{FormatVersion: 1, Flags: map[string]*flagfile.Flag{}}
	for _, text := range texts {
		want.Flags[text] = &flagfile.Flag{
			Variations: map[string]any{text: text}, OffVariation: flagfile.Ptr(text),
			Targeting: []flagfile.Rule{{Name: text, If: &flagfile.Condition{Op: "in", Attribute: text, Values: []any{text, 1.0}}}},
		}
	}
	data, err := want.Marshal("yaml")
	require.NoError(t, err)
	got, err := flagfile.Parse(data)
	require.NoError(t, err)
	require.Len(t, got.Flags, len(want.Flags))
	for key := range want.Flags {
		require.Equal(t, want.Flags[key], got.Flags[key], "%q", key)
	}
}

// TestAnyNumber checks that whole numbers are read back from the YAML without losing a digit.
func TestAnyNumber(t *testing.T) {
	tests := []struct{ number, want string }{
		{"0", "0"},
		{"-1", "-1"},
		{"1.50", "1.5"},
		{"1e2", "100"},
		{"9007199254740993", "9007199254740993"},
		{"9223372036854775807", "9223372036854775807"},
		{"9223372036854775808", "9223372036854775808"},
		{"10000000000000000000", "10000000000000000000"},
		{"18446744073709551615", "18446744073709551615"},
		{"18446744073709551616", "18446744073709551616"},
		{"-9223372036854775808", "-9223372036854775808"},
		{"-9223372036854775809", "-9223372036854775809"},
		{"123456789012345678901", "123456789012345678901"},
		{"1000000000000000000000000", "1000000000000000000000000"},
		{"1.23456789012345678901e20", "123456789012345680000"},
	}
	for _, tt := range tests {
		t.Run(tt.number, func(t *testing.T) {
			file := &flagfile.File{FormatVersion: 1, Flags: map[string]*flagfile.Flag{"f": {
				Variations:  map[string]any{"v": json.Number(tt.number)},
				DefaultRule: &flagfile.Rule{Variation: flagfile.Ptr("v")},
			}}}
			data, err := file.Marshal("yaml")
			require.NoError(t, err)
			back, err := flagfile.Parse(data)
			require.NoError(t, err)
			got, err := json.Marshal(back.Flags["f"].Variations["v"])
			require.NoError(t, err)
			assert.Equal(t, tt.want, string(got))
		})
	}
}

// TestBigNumbersByHand checks the files that people write, or that another tool saved.
func TestBigNumbersByHand(t *testing.T) {
	tests := []struct{ name, yaml, want string }{
		{"a value", "123456789012345678901", `123456789012345678901`},
		{"with a sign", "+123456789012345678901", `123456789012345678901`},
		{"in an object and a list", "{a: [1, -123456789012345678901]}", `{"a":[1,-123456789012345678901]}`},
		{"a text", `"123456789012345678901"`, `"123456789012345678901"`},
		{"a text with a tag", `!!str 123456789012345678901`, `"123456789012345678901"`},
		{"the same value twice", "{a: &n 123456789012345678901, b: *n}",
			`{"a":123456789012345678901,"b":123456789012345678901}`},
		{"a text that looks like our mark", `["number:1", "_number:2", 123456789012345678901]`,
			`["number:1","_number:2",123456789012345678901]`},
		{"a hash without quotes", "7941503e6867", `"7941503e6867"`}, // as in the files written before
		{"a time without quotes", "12:30:45", `"12:30:45"`},
		{"an exponent", "3e19", `30000000000000000000`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			file, err := flagfile.Parse([]byte("formatVersion: 1\nflags: {f: {variations: {v: " + tt.yaml + "}}}"))
			require.NoError(t, err)
			got, err := json.Marshal(file.Flags["f"].Variations["v"])
			require.NoError(t, err)
			assert.Equal(t, tt.want, string(got))
		})
	}
}

// TestQuotes checks the texts that another YAML reader could take for something else, and that the others stay easy to
// read.
func TestQuotes(t *testing.T) {
	tests := []struct {
		name   string
		quoted bool
		texts  []string
	}{
		{"numbers", true, []string{"7941503e6867", "12e03", "1E5", "1_000", "1,000", "0x1F", "0b101", "0o17", "017", "089", "1.5",
			"1.", ".5", "-1", "+1", "-.5e3", "190:20:30.15", "1.2.3", "685_230.15", "e12", "E-3"}},
		{"infinity", true, []string{".inf", "-.Inf", "+.INF", ".nan", ".NaN", "NaN", "Infinity", "-Infinity", "inf"}},
		{"times", true, []string{"12:30:45", "1:30", "-1:30", "2026-01-01", "2026-01-01T12:30:45Z", "2026-1-1 1:02:03 +1"}},
		{"booleans", true, []string{"y", "N", "yes", "No", "ON", "off", "true", "True", "FALSE"}},
		{"nothing", true, []string{"~", "null", "Null", "NULL"}},
		{"others", true, []string{"<<", "=", ":symbol"}},
		{"texts", false, []string{"a", "e5a", "a7941503e6867", "variation-0", "beta users", "yesterday", "nobody", "user.key", "é"}},
	}
	for _, tt := range tests {
		for _, text := range tt.texts {
			t.Run(tt.name+" "+text, func(t *testing.T) {
				want := &flagfile.File{FormatVersion: 1, Flags: map[string]*flagfile.Flag{text: {
					Variations: map[string]any{text: text}, VariationOrder: []string{text}, OffVariation: flagfile.Ptr(text),
				}}}
				data, err := want.Marshal("yaml")
				require.NoError(t, err)
				quotes := bytes.Count(data, []byte(`"`+text+`"`)) + bytes.Count(data, []byte("'"+text+"'"))
				if tt.quoted {
					assert.Equal(t, 5, quotes, "%s", data)
				} else {
					assert.Zero(t, quotes, "%s", data)
				}
				got, err := flagfile.Parse(data)
				require.NoError(t, err)
				assert.Equal(t, want, got)
			})
		}
	}
}

// Only the first document would be read.
func TestSeveralDocuments(t *testing.T) {
	const one = "formatVersion: 1\nsource: {vendor: unleash}\nflags: {}\n"
	const refused = "a flag file has only one YAML document"
	tests := []struct{ name, text, err string }{
		{"one", one, ""},
		{"a separator before", "---\n" + one, ""},
		{"a comment and a separator before", "# flags\n---\n" + one, ""},
		{"an end", one + "...\n", ""},
		{"comments after", one + "# the end\n", ""},
		{"separator in a text", one + "extra:\n  a: |\n    x\n    ---\n    y\n", ""},
		{"two", one + "---\n" + one, refused},
		{"an empty one after", one + "---\n", ""},
		{"an empty one after, with a comment", one + "---\n# the end\n", ""},
		{"an empty one between two", one + "---\n---\n" + one, refused},
		{"null after", one + "---\nnull\n", refused},
		{"an empty one before", "---\n---\n" + one, refused},
		{"two, the first one in JSON", `{"formatVersion": 1, "flags": {}}` + "\n---\n" + one, "invalid"},
		{"something that is not YAML after", one + "---\n{", "invalid flag file"},
		{"empty", "", "unsupported flag file version 0"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := flagfile.Parse([]byte(tt.text))
			if tt.err == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tt.err)
		})
	}
}
