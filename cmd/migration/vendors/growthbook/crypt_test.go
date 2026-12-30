package growthbook

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"testing"

	"github.com/stretchr/testify/require"
)

// encrypt writes a section like GrowthBook does.
func encrypt(t *testing.T, key, text string) string {
	t.Helper()
	secret, err := base64.StdEncoding.DecodeString(key)
	require.NoError(t, err)
	block, err := aes.NewCipher(secret)
	require.NoError(t, err)
	iv := []byte("an iv of 16 char")
	n := aes.BlockSize - len(text)%aes.BlockSize
	data := append([]byte(text), bytes.Repeat([]byte{byte(n)}, n)...)
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(data, data)
	return base64.StdEncoding.EncodeToString(iv) + "." + base64.StdEncoding.EncodeToString(data)
}

// EncryptForTest is for the tests outside the package.
var EncryptForTest = encrypt //nolint:gochecknoglobals
