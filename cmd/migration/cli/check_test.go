package cli_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func replace(flags, field string) string { return strings.Replace(flags, "%s", field, 1) }

func TestCheck(t *testing.T) {
	const flags = "formatVersion: 1\nsource: {vendor: growthbook}\nflags:\n" +
		"  shop: {variations: {a: red, b: blue}, defaultRule: {variation: a}%s}\n" +
		"  beta: {variations: {on: true}, defaultRule: {variation: on}}\n"
	tests := []struct {
		name, content string
		want, wantErr string
	}{
		{"valid, one flag cannot be switched off", replace(flags, ""), "refused: shop\n", ""},
		{"valid", replace(flags, ", offVariation: b"), "valid, 2 flags, 0 segments\n", ""},
		{"switched off", replace(flags, ", offVariation: b, disable: true"), "valid", ""},
		{"nothing to serve", replace(flags, ", disable: true"), "", "set offVariation"},
		{"a rule that serves another flag", replace(flags, ", targeting: [{flag: beta}]"), "", "cannot serve another flag"},
		{"unknown vendor", "formatVersion: 1\nsource: {vendor: nobody}\n", "", "nobody"},
		{"not a flag file", "{", "", "flags.yaml"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "flags.yaml")
			require.NoError(t, os.WriteFile(path, []byte(tt.content), 0o600))
			out, err := run(t, "check", path)
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Contains(t, out, tt.want)
			assert.NotContains(t, out, "beta")
		})
	}
}

func TestImportListsFlagsWithoutOff(t *testing.T) {
	out, err := run(t, "import", "configcat", "--input", "../examples/configcat/production.original.json", "--out", t.TempDir())
	require.NoError(t, err)
	assert.Contains(t, out, "give an offVariation to these flags")
}
