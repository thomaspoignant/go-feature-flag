package flagfile_test

import (
	"os"
	"path/filepath"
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
