package growthbook_test

import (
	"encoding/json"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
	reference "github.com/thomaspoignant/go-feature-flag/cmd/migration/reference/growthbook"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors/growthbook"
)

// TestSameAnswersInJavaScript compares what the JS SDK answers on the original documents and on ours, malformed parts
// included. It needs node and MIGRATION_GROWTHBOOK_JS, a directory where "npm install @growthbook/growthbook" was run.
func TestSameAnswersInJavaScript(t *testing.T) {
	directory := os.Getenv("MIGRATION_GROWTHBOOK_JS")
	if directory == "" {
		t.Skip("MIGRATION_GROWTHBOOK_JS is not set")
	}
	type testCase struct {
		Original json.RawMessage  `json:"original"`
		Ours     json.RawMessage  `json:"ours"`
		Flags    []string         `json:"flags"`
		Users    []map[string]any `json:"users"`
	}
	environments, users := size("MIGRATION_ENVIRONMENTS", 20), size("MIGRATION_USERS", 200)
	first := size("MIGRATION_SEED", 0)
	var cases []testCase
	for i := first; i < first+environments; i++ {
		raw := environment(t, i)
		file, _, err := growthbook.Vendor{}.Import(raw)
		require.NoError(t, err)
		data, err := file.Marshal("yaml")
		require.NoError(t, err)
		file, err = flagfile.Parse(data)
		require.NoError(t, err)
		c := testCase{Original: raw}
		c.Ours, err = growthbook.Vendor{}.Render(file)
		require.NoError(t, err)
		for key := range file.Flags {
			c.Flags = append(c.Flags, key)
		}
		contexts, err := reference.Reference{}.Contexts(raw)
		require.NoError(t, err)
		for u := range users {
			c.Users = append(c.Users, contexts(rand.New(rand.NewPCG(uint64(i), uint64(u)))))
		}
		cases = append(cases, c)
	}
	data, err := json.Marshal(cases)
	require.NoError(t, err)
	path := filepath.Join(t.TempDir(), "cases.json")
	require.NoError(t, os.WriteFile(path, data, 0o600))
	directory, err = filepath.Abs(directory)
	require.NoError(t, err)
	out, err := exec.Command("node", "testdata/compare.cjs", directory, path).Output() // #nosec G204 -- a test
	require.NoError(t, err)
	var count struct {
		Same      int               `json:"same"`
		Different int               `json:"different"`
		Errors    int               `json:"errors"`
		Examples  []json.RawMessage `json:"examples"`
	}
	require.NoError(t, json.Unmarshal(out, &count), string(out))
	for _, example := range count.Examples {
		t.Logf("%s", example)
	}
	assert.Zero(t, count.Different)
	assert.Positive(t, count.Same)
	t.Logf("%d identical answers, %d of them errors in both", count.Same, count.Errors)
}
