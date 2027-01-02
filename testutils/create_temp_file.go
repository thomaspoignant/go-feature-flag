package testutils

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func CopyFileToNewTempFile(t *testing.T, src string) *os.File {
	if _, err := os.Stat(src); os.IsNotExist(err) {
		require.Failf(t, "File does not exist", "path: %s", src)
	}
	srcContent, err := os.ReadFile(src)
	require.NoError(t, err)

	dir := t.TempDir()
	file, err := os.CreateTemp(dir, "")
	require.NoError(t, err)
	defer func() {
		_ = file.Close()
	}()

	err = os.WriteFile(file.Name(), srcContent, 0600) //nolint:gosec // G703 - path from CreateTemp is safe
	require.NoError(t, err)
	syncFile(t, file.Name())
	return file
}

func CopyContentToNewTempFile(t *testing.T, content string) *os.File {
	dir := t.TempDir()
	file, err := os.CreateTemp(dir, "")
	require.NoError(t, err)
	defer func() {
		_ = file.Close()
	}()

	err = os.WriteFile(file.Name(), []byte(content), 0600) //nolint:gosec // G703 - path from CreateTemp is safe
	require.NoError(t, err)
	syncFile(t, file.Name())
	return file
}

func CopyContentToExistingTempFile(t *testing.T, content string, file *os.File) *os.File {
	err := os.WriteFile(file.Name(), []byte(content), 0600) //nolint:gosec // G703 - path from caller's temp file is safe
	require.NoError(t, err)
	syncFile(t, file.Name())
	return file
}

func CopyFileToExistingTempFile(t *testing.T, src string, file *os.File) *os.File {
	if _, err := os.Stat(src); os.IsNotExist(err) {
		require.Failf(t, "File does not exist", "path: %s", src)
	}
	srcContent, err := os.ReadFile(src)
	require.NoError(t, err)
	return CopyContentToExistingTempFile(t, string(srcContent), file)
}

func ReplaceInFile(t *testing.T, file *os.File, old, newStr string) {
	content, err := os.ReadFile(file.Name()) //nolint:gosec // G703 - path from caller's file is safe
	require.NoError(t, err)
	updated := strings.Replace(string(content), old, newStr, 1)
	err = os.WriteFile(file.Name(), []byte(updated), 0600) //nolint:gosec // G703 - path from caller's file is safe
	require.NoError(t, err)
	syncFile(t, file.Name())
}

func ReplaceAndCopyFileToExistingFile(t *testing.T, src string, dstFile *os.File, old, newStr string) *os.File {
	srcContent, err := os.ReadFile(src)
	require.NoError(t, err)
	updatedContent := strings.Replace(string(srcContent), old, newStr, 1)
	return CopyContentToExistingTempFile(t, updatedContent, dstFile)
}

// syncFile ensures the file is written to disk before returning.
// This is important for file watchers that might detect changes before the file is fully written.
// Without syncing, the file watcher might detect the change before the OS has flushed the write,
// causing the reload to read stale or empty file content.
func syncFile(t *testing.T, filePath string) {
	file, err := os.OpenFile(filePath, os.O_RDWR, 0600) //nolint:gosec // G703 - path from caller is safe
	require.NoError(t, err, "failed to open file for syncing: %s", filePath)
	err = file.Sync()
	require.NoError(t, err, "failed to sync file: %s", filePath)
	err = file.Close()
	require.NoError(t, err, "failed to close file after syncing: %s", filePath)
}
