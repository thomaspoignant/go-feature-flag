package all_test

import (
	"encoding/json"
	"math/rand/v2"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/prove"
	_ "github.com/thomaspoignant/go-feature-flag/cmd/migration/reference/all"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors"
	_ "github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors/all"
)

// TestExamples proves the example of every vendor, with users read from JSON like the ones of "prove --users": their
// types are not always the ones of the generated users.
func TestExamples(t *testing.T) {
	for _, name := range vendors.Names() {
		t.Run(name, func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join("..", "..", "examples", name, "production.original.json"))
			require.NoError(t, err)
			vendor, err := vendors.Get(name)
			require.NoError(t, err)
			reference, err := prove.Get(name)
			require.NoError(t, err)
			next, err := reference.Contexts(raw)
			require.NoError(t, err)
			r := rand.New(rand.NewPCG(1, 1))
			users := make([]map[string]any, 3000)
			for i := range users {
				data, err := json.Marshal(next(r))
				require.NoError(t, err)
				require.NoError(t, json.Unmarshal(data, &users[i]))
			}
			report, err := prove.Run(vendor, reference, prove.Options{Raw: raw, Users: users})
			require.NoError(t, err)
			assert.Empty(t, report.Differences)
			assert.True(t, report.Exact())
			assert.EqualValues(t, len(users), report.Users)
		})
	}
}
