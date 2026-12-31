package flagfile_test

import (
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

// TestAnyNumber checks that whole numbers are read back from the YAML, without losing a digit when they fit
// in 64 bits, and as decimals beyond.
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
		{"18446744073709551616", "18446744073709552000"},
		{"-9223372036854775808", "-9223372036854775808"},
		{"-9223372036854775809", "-9223372036854776000"},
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
