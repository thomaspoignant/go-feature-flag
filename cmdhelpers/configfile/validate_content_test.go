package configfile_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmdhelpers/configfile"
)

const (
	validGuarded = `
flag-a:
  variations: {old: false, new: true}
  defaultRule:
    variation: old
    guardedRollout:
      to: new
      metrics:
        - {name: errors, type: errors, traces: {}}
`
	invalidGuarded = `
flag-b:
  variations: {old: false, new: true}
  targeting:
    - name: beta
      query: beta eq "true"
      variation: old
      guardedRollout: {to: other, metrics: [{name: errors, type: errors, traces: {}}]}
  defaultRule:
    variation: old
    guardedRollout: {to: new, stepDurations: 1m, metrics: [{name: errors, type: errors, traces: {}}]}
flag-a:
  variations: {old: false, new: true}
`
	validGuardedJSON   = `{"f":{"variations":{"old":false,"new":true},"defaultRule":{"variation":"old","guardedRollout":{"to":"new","metrics":[{"name":"e","type":"errors","traces":{}}]}}}}`
	invalidGuardedJSON = `{"f":{"variations":{"old":false,"new":true},"defaultRule":{"variation":"old","guardedRollout":{"to":"new","metrics":[]}}}}`
	guardedTOML        = `
[f.variations]
old = false
new = true
[f.defaultRule]
variation = "old"
[f.defaultRule.guardedRollout]
to = "new"
[[f.defaultRule.guardedRollout.metrics]]
name = "errors"
type = "errors"
traces = {}
`
	plainTOML = "[f.variations]\nold = false\n[f.defaultRule]\nvariation = \"old\"\n"
)

func TestValidateContent(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		content string
		format  string
		want    []string
		wantErr bool
	}{
		{name: "valid yaml", content: validGuarded, format: "yaml"},
		{name: "valid json", content: validGuardedJSON, format: "json"},
		{name: "json read as yaml", content: validGuardedJSON, format: ""},
		{
			name: "every error, sorted by flag", content: invalidGuarded, format: "yaml",
			want: []string{
				"invalid flag flag-a: missing default rule",
				`invalid flag flag-b: invalid guardedRollout: unknown field "stepDurations"`,
				`invalid flag flag-b: rule beta: invalid guardedRollout: variation "other" does not exist`,
			},
		},
		{
			name: "invalid json", content: invalidGuardedJSON, format: "JSON",
			want: []string{"invalid flag f: invalid guardedRollout: at least one metric is required"},
		},
		{name: "toml without guarded rollout", content: plainTOML, format: "toml"},
		{
			name: "toml", content: guardedTOML, format: "TOML",
			want: []string{
				"invalid flag f: invalid guardedRollout: it is not supported in TOML files, use YAML or JSON",
			},
		},
		{name: "not a flag file", content: "a: [", format: "yaml", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			flags, errs, err := configfile.ValidateContent([]byte(tt.content), tt.format)
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.NotEmpty(t, flags)
			var got []string
			for _, e := range errs {
				got = append(got, e.Error())
			}
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestValidateConfigFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir() + string(filepath.Separator)
	require.NoError(t, os.WriteFile(dir+"flags.goff.json", []byte(invalidGuardedJSON), 0o600))
	broken := filepath.Join(t.TempDir(), "broken.json")
	require.NoError(t, os.WriteFile(broken, []byte("{"), 0o600))
	tests := []struct {
		name      string
		file      string
		format    string
		locations []string
		wantErrs  int
		wantErr   string
	}{
		{name: "example", file: "../../examples/guarded_rollout/flags.goff.yaml", format: "yaml"},
		{name: "found in a default location, with the format of its extension", format: "toml", locations: []string{dir}, wantErrs: 1},
		{name: "not a flag file", file: broken, format: "json", wantErr: broken + ": could not parse file (json)"},
		{name: "directory", file: dir, format: "json", wantErr: "is a directory"},
		{name: "missing file", file: "unknown.yaml", format: "yaml", wantErr: "impossible to find config file unknown.yaml"},
		{name: "nothing in the default locations", locations: []string{"unknown/"}, wantErr: "default locations"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			errs, err := configfile.ValidateConfigFile(tt.file, tt.format, tt.locations)
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Len(t, errs, tt.wantErrs)
		})
	}
}
