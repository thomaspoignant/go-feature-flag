package cli_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

//nolint:unparam // every call shows the file that it changes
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

// TestCheckByHand has files that the import never writes.
func TestCheckByHand(t *testing.T) {
	tests := []struct {
		name, vendor, content string
		want, wantErr         string
	}{
		{
			"LaunchDarkly without the order of the variations", "launchdarkly",
			"  f: {variations: {a: A, b: B}, defaultRule: {variation: b}}\n" +
				"  off: {disable: true, variations: {on: true, yes: true}, defaultRule: {variation: yes}}\n", "valid, 2 flags", "",
		},
		{
			"ConfigCat attribute only compared with an empty list", "configcat",
			"  f: {variations: {a: A, b: B}, extra: {type: text}, targeting: [{if: {op: arrayContainsAnyOf, attribute: Badge, " +
				"values: []}, variation: b}], defaultRule: {variation: a}}\n", "valid, 1 flags", "",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "flags.yaml")
			content := "formatVersion: 1\nsource: {vendor: " + tt.vendor + "}\nflags:\n" + tt.content
			require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
			out, err := run(t, "check", path)
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr, out)
				return
			}
			require.NoError(t, err, out)
			assert.Contains(t, out, tt.want)
		})
	}
}

func TestCheckRenamedSegment(t *testing.T) {
	dir := t.TempDir()
	_, err := run(t, "import", "flagsmith", "--input", "../examples/flagsmith/production.original.json", "--out", dir)
	require.NoError(t, err)
	path := filepath.Join(dir, "production.yaml")
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	renamed := strings.Replace(string(data), "name: paying customers", "name: payers", 1) // the segment, not the rule
	require.NotEqual(t, string(data), renamed)
	require.NoError(t, os.WriteFile(path, []byte(renamed), 0o600))
	out, err := run(t, "check", path)
	require.NoError(t, err, out)
	assert.Contains(t, out, "only the text of the reason differs")
	assert.Contains(t, out, `(reason "`)
}

// TestCheckEditedStatsig edits a flag next to a condition that the SDKs of Statsig do not read alike.
func TestCheckEditedStatsig(t *testing.T) {
	document := `{"has_updates":true,"time":1,"feature_gates":[{"name":"g","type":"feature_gate","salt":"s","enabled":true,
		"defaultValue":false,"idType":"userID","entity":"feature_gate","rules":[{"name":"new","id":"r1","salt":"r","groupName":"new",
		"passPercentage":100,"returnValue":true,"idType":"userID","conditions":[{"type":"user_field","field":"signup",
		"operator":"before","targetValue":1767225600000,"idType":"userID","additionalValues":{}}]}]}],
		"dynamic_configs":[],"layer_configs":[]}`
	dir := t.TempDir()
	raw := filepath.Join(dir, "production.json")
	require.NoError(t, os.WriteFile(raw, []byte(document), 0o600))
	_, err := run(t, "import", "statsig", "--input", raw, "--out", dir)
	require.NoError(t, err)
	path := filepath.Join(dir, "production.yaml")
	const warning = "the SDKs still do not agree on rule 1"
	out, err := run(t, "check", path)
	require.NoError(t, err, out)
	assert.NotContains(t, out, warning)

	data, err := os.ReadFile(path)
	require.NoError(t, err)
	edited := strings.Replace(string(data), "weight: 100", "weight: 50", 1)
	require.NotEqual(t, string(data), edited)
	require.NoError(t, os.WriteFile(path, []byte(edited), 0o600))
	out, err = run(t, "check", path)
	require.NoError(t, err, out)
	assert.Contains(t, out, warning)
}
