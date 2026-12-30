package growthbook

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

// encryptText writes a section like GrowthBook does.
func encryptText(t *testing.T, key, text string) string {
	t.Helper()
	raw, err := encrypt([]byte(text), key)
	require.NoError(t, err)
	var out string
	require.NoError(t, json.Unmarshal(raw, &out))
	return out
}

// EncryptForTest is for the tests outside the package.
var EncryptForTest = encryptText //nolint:gochecknoglobals
