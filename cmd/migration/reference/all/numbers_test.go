package all_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/flagfile"
	"github.com/thomaspoignant/go-feature-flag/cmd/migration/vendors"
)

// TestLargeNumbers checks that a value given to the applications keeps every digit, from the document of the vendor to
// the one sent to the SDKs. Go SDKs cannot see the difference, but Python, Java or Ruby ones do.
func TestLargeNumbers(t *testing.T) {
	const large = "9007199254740993" // 2^53 + 1
	tests := []struct{ vendor, old, new string }{
		{"configcat", `"v":{"i":100}`, `"v":{"i":` + large + `}`},
		{"flagsmith", `"feature_state_value": 100,`, `"feature_state_value": ` + large + `,`},
		{"growthbook", `"force":100`, `"force":` + large},
		{"growthbook", `"variations":["blue"`, `"variations":[` + large},
		{"launchdarkly", `"red"`, large},
		{"statsig", `{"maxUploads":100}`, `{"maxUploads":` + large + `}`},
	}
	for _, tt := range tests {
		t.Run(tt.vendor, func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join("..", "..", "examples", tt.vendor, "production.original.json"))
			require.NoError(t, err)
			require.Contains(t, string(raw), tt.old)
			vendor, err := vendors.Get(tt.vendor)
			require.NoError(t, err)
			file, _, err := vendor.Import([]byte(strings.Replace(string(raw), tt.old, tt.new, 1)))
			require.NoError(t, err)
			data, err := file.Marshal("yaml")
			require.NoError(t, err)
			assert.Contains(t, string(data), large)
			back, err := flagfile.Parse(data)
			require.NoError(t, err)
			sent, err := vendor.Render(back)
			require.NoError(t, err)
			assert.Contains(t, string(sent), large)
		})
	}
}
