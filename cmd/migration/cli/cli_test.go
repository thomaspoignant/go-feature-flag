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
	assert.Contains(t, out, "with every flag identical (100%)")

	assert.Contains(t, out, "Every rule and every outcome that a user can reach was exercised at least once.")
	assert.Contains(t, out, "legacy-search: every rule, the flag is switched off")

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

func TestProveShowsWhatIsNotReached(t *testing.T) {
	dir := t.TempDir()
	document := `{"features": {"flag": {"defaultValue": 0, "rules": [
		{"condition": {"age": {"$gte": 18}, "plan": "pro"}, "force": 1, "coverage": 0.002, "hashAttribute": "id"},
		{"condition": {"age": {"$gt": 65, "$lt": 18}}, "force": 2},
		{"condition": {"a": {"$regex": "^b"}, "$not": {"a": {"$regex": "b"}}}, "force": 3}
	]}}}`
	raw := filepath.Join(dir, "raw.json")
	require.NoError(t, os.WriteFile(raw, []byte(document), 0o600))
	_, err := run(t, "import", "growthbook", "--input", raw, "--out", dir)
	require.NoError(t, err)
	files, err := filepath.Glob(filepath.Join(dir, "*.yaml"))
	require.NoError(t, err)
	require.Len(t, files, 1)
	file, original := files[0], strings.TrimSuffix(files[0], ".yaml")+".original.json"
	const contradiction = "No user can reach these parts:\n  flag: rule 2, its conditions contradict each other"
	tests := []struct {
		name  string
		args  []string
		want  []string
		never []string
	}{
		{"aimed", []string{"--random", "50"}, []string{
			"of these users were built for a rule", "so they are not proven:\n  flag: rule 3\n", contradiction,
		}, []string{"was exercised"}},
		{"not aimed", []string{"--random", "50", "--aim", "0"}, []string{"flag: rule 1, rule 3\n", contradiction},
			[]string{"were built", "was exercised"}},
		{"json", []string{"--random", "50", "--json"}, []string{`"neverServed"`, `"certain": true`, `"aimed"`}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out, err := run(t, append([]string{"prove", "--original", original, "--file", file}, tt.args...)...)
			require.NoError(t, err)
			for _, want := range tt.want {
				assert.Contains(t, out, want)
			}
			for _, never := range tt.never {
				assert.NotContains(t, out, never)
			}
		})
	}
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
