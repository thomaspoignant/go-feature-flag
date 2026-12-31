package store

import (
	"os"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A file mounted in a container can't be replaced by a rename. It needs to be root to mount a file.
func TestFile_BindMount(t *testing.T) {
	source, target := tempFile(t, "v1", 0o644), tempFile(t, "hidden", 0o644)
	if err := syscall.Mount(source, target, "", syscall.MS_BIND, ""); err != nil {
		t.Skipf("can't mount a file: %v", err)
	}
	t.Cleanup(func() { require.NoError(t, syscall.Unmount(target, 0)) })
	tmp, err := prepareFile(target, []byte("x"))
	require.NoError(t, err)
	require.ErrorIs(t, os.Rename(tmp, target), syscall.EBUSY)
	checkStore(t, NewFile(target), func(content string) {
		require.NoError(t, os.WriteFile(source, []byte(content), 0o644))
	})
	content, err := os.ReadFile(source)
	require.NoError(t, err)
	assert.Equal(t, "v3", string(content))

	require.NoError(t, syscall.Mount("", target, "", syscall.MS_BIND|syscall.MS_REMOUNT|syscall.MS_RDONLY, ""))
	s := NewFile(target)
	_, revision, err := s.Read(t.Context())
	require.NoError(t, err)
	require.ErrorIs(t, s.Write(t.Context(), []byte("v4"), revision, ""), syscall.EROFS)
}
