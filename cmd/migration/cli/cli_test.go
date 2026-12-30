package cli_test

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/cli"
	_ "github.com/thomaspoignant/go-feature-flag/cmd/migration/reference/all"
	_ "github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors/all"
)

const sample = "../examples/launchdarkly/production.original.json"

func run(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	cmd := cli.New()
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs(args)
	err := cmd.ExecuteContext(t.Context())
	return out.String(), err
}

func TestImportThenProve(t *testing.T) {
	dir := t.TempDir()
	out, err := run(t, "import", "launchdarkly", "--input", sample, "--out", dir)
	require.NoError(t, err)
	assert.Contains(t, out, "production: 5 flags, 1 segments")
	original, file := filepath.Join(dir, "production.original.json"), filepath.Join(dir, "production.yaml")

	_, err = run(t, "import", "launchdarkly", "--input", sample, "--out", dir)
	require.ErrorContains(t, err, "--force")
	_, err = run(t, "import", "launchdarkly", "--input", sample, "--out", dir, "--force")
	require.NoError(t, err)

	out, err = run(t, "prove", "--original", original, "--file", file, "--random", "3000")
	require.NoError(t, err)
	assert.Contains(t, out, "3000 with every flag identical (100%)")

	users := filepath.Join(dir, "users.ndjson")
	require.NoError(t, os.WriteFile(users, []byte("{\"key\":\"alice\"}\n\n{\"key\":\"zoe\"}\n"), 0o600))
	out, err = run(t, "prove", "--original", original, "--file", file, "--users", users, "--random", "0")
	require.NoError(t, err)
	assert.Contains(t, out, "users      2")
	assert.Contains(t, out, "not proven")

	// An edited flag must be reported, and the command must fail.
	data, err := os.ReadFile(file)
	require.NoError(t, err)
	edited := strings.Replace(string(data), "alice", "zoe", 1)
	require.NotEqual(t, string(data), edited)
	require.NoError(t, os.WriteFile(file, []byte(edited), 0o600))
	out, err = run(t, "prove", "--original", original, "--file", file, "--users", users, "--random", "0")
	require.ErrorIs(t, err, cli.ErrDifferent)
	assert.Contains(t, out, "Differences:")
	assert.NotContains(t, out, "(100%)")
	out, err = run(t, "prove", "--original", original, "--file", file, "--users", users, "--random", "0", "--json")
	require.ErrorIs(t, err, cli.ErrDifferent)
	assert.True(t, strings.HasPrefix(out, "{"))
}

func TestErrors(t *testing.T) {
	invalid := filepath.Join(t.TempDir(), "users.ndjson")
	require.NoError(t, os.WriteFile(invalid, []byte("{\n"), 0o600))
	file := "../examples/launchdarkly/production.yaml"
	tests := []struct {
		name string
		args []string
		want string
	}{
		{"unknown vendor", []string{"import", "nobody", "--input", sample}, "nobody"},
		{"version of a vendor that has one", []string{"import", "launchdarkly", "--input", sample, "--server-version", "1"},
			"--server-version"},
		{"missing document", []string{"import", "launchdarkly", "--input", "missing"}, "missing"},
		{"nothing to import", []string{"import", "launchdarkly"}, "key"},
		{"no flag file", []string{"prove", "--original", sample, "--file", "missing"}, "missing"},
		{"no original", []string{"prove", "--original", "missing", "--file", file}, "missing"},
		{"nothing compared", []string{"prove", "--original", sample, "--file", file, "--random", "0"}, "nothing was compared"},
		{"invalid users", []string{"prove", "--original", sample, "--file", file, "--users", invalid}, "line 1"},
		{"no configuration", []string{"serve", "--config", "missing"}, "missing"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := run(t, tt.args...)
			require.ErrorContains(t, err, tt.want)
		})
	}
}
