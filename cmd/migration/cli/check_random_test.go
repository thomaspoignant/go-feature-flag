package cli_test

import (
	"math/rand/v2"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/prove"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors"
)

// TestCheckAcceptsImports looks for false alarms: a file that nobody edited must be accepted.
func TestCheckAcceptsImports(t *testing.T) {
	const environments, flags = 4, 8
	for _, name := range vendors.Names() {
		t.Run(name, func(t *testing.T) {
			v, err := vendors.Get(name)
			require.NoError(t, err)
			ref, err := prove.Get(name)
			require.NoError(t, err)
			accepted := 0
			for seed := range uint64(environments) {
				raw := ref.RandomEnvironment(rand.New(rand.NewPCG(seed, 77)), flags) //nolint:gosec // reproducible
				file, _, err := v.Import(raw)
				if err != nil {
					continue // refused by the import, with its own message
				}
				path := filepath.Join(t.TempDir(), "flags.yaml")
				require.NoError(t, file.Save(path))
				out, err := run(t, "check", path)
				if assert.NoError(t, err, "seed %d: %s", seed, out) {
					accepted++
				}
			}
			assert.Positive(t, accepted)
		})
	}
}
