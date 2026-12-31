package store

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard"
)

func tempFile(t *testing.T, content string, mode os.FileMode) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "flags.yaml")
	require.NoError(t, os.WriteFile(path, []byte(content), mode))
	require.NoError(t, os.Chmod(path, mode))
	return path
}

// checkStore is the contract of every store. The file must contain "v1" and change modifies it from outside.
func checkStore(t *testing.T, s guard.Store, change func(content string)) {
	t.Helper()
	ctx := context.Background()
	content, revision, err := s.Read(ctx)
	require.NoError(t, err)
	assert.Equal(t, "v1", string(content))
	_, same, err := s.Read(ctx)
	require.NoError(t, err)
	assert.Equal(t, revision, same)

	require.NoError(t, s.Write(ctx, []byte("version 2"), revision, "to v2"))
	content, second, err := s.Read(ctx)
	require.NoError(t, err)
	assert.Equal(t, "version 2", string(content))
	assert.NotEqual(t, revision, second)
	require.ErrorIs(t, s.Write(ctx, []byte("lost"), revision, "stale"), guard.ErrConflict)

	change("by hand")
	require.ErrorIs(t, s.Write(ctx, []byte("lost"), second, "stale"), guard.ErrConflict)
	content, third, err := s.Read(ctx)
	require.NoError(t, err)
	assert.Equal(t, "by hand", string(content))
	require.NoError(t, s.Write(ctx, []byte("v3"), third, "to v3"))
}

func TestFile(t *testing.T) {
	path := tempFile(t, "v1", 0o640)
	checkStore(t, NewFile(path), func(content string) {
		require.NoError(t, os.WriteFile(path, []byte(content), 0o640))
	})
	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o640), info.Mode().Perm())
	entries, err := os.ReadDir(filepath.Dir(path))
	require.NoError(t, err)
	assert.Len(t, entries, 1, "temporary files are left")
}

func TestFile_Symlink(t *testing.T) {
	path := tempFile(t, "v1", 0o600)
	link := filepath.Join(t.TempDir(), "link.yaml")
	require.NoError(t, os.Symlink(path, link))
	checkStore(t, NewFile(link), func(content string) {
		require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	})
	content, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, "v3", string(content))
}

func TestFile_WriteInPlace(t *testing.T) {
	for _, content := range []string{"longer than before", "s", ""} {
		path := tempFile(t, "previous", 0o600)
		require.NoError(t, writeInPlace(path, []byte(content), fileRevision([]byte("previous"))))
		got, err := os.ReadFile(path)
		require.NoError(t, err)
		assert.Equal(t, content, string(got))
	}
	assert.Error(t, writeInPlace(t.TempDir(), nil, ""))
	read, err := os.Open(tempFile(t, "previous", 0o600))
	require.NoError(t, err)
	defer func() { _ = read.Close() }()
	assert.Error(t, overwrite(read, []byte("x")))
	_, err = prepareFile(filepath.Join(t.TempDir(), "missing"), nil)
	assert.Error(t, err)
	stale := tempFile(t, "edited", 0o600)
	require.ErrorIs(t, writeInPlace(stale, []byte("lost"), fileRevision([]byte("previous"))), guard.ErrConflict)
	content, err := os.ReadFile(stale)
	require.NoError(t, err)
	assert.Equal(t, "edited", string(content))
}

// An editor takes no lock. Its change must be noticed even when it is made while the new file is being prepared.
func TestFile_EditedWhilePreparing(t *testing.T) {
	path := tempFile(t, "v1", 0o600)
	s := NewFile(path)
	_, revision, err := s.Read(t.Context())
	require.NoError(t, err)
	// The new content is large enough for its temporary file to be seen before it is complete.
	big := bytes.Repeat([]byte("0123456789abcdef"), 4<<20)
	done := make(chan error, 1)
	go func() { done <- s.Write(context.Background(), big, revision, "") }()
	require.Eventually(t, func() bool {
		found, _ := filepath.Glob(filepath.Join(filepath.Dir(path), ".*.tmp"))
		return len(found) > 0
	}, 5*time.Second, 50*time.Microsecond)
	require.NoError(t, os.WriteFile(path, []byte("edited"), 0o600))
	require.ErrorIs(t, <-done, guard.ErrConflict)
	content, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, "edited", string(content))
	entries, err := os.ReadDir(filepath.Dir(path))
	require.NoError(t, err)
	assert.Len(t, entries, 1, "temporary files are left")
}

func TestFile_Missing(t *testing.T) {
	s := NewFile(filepath.Join(t.TempDir(), "missing"))
	_, _, err := s.Read(context.Background())
	require.ErrorIs(t, err, os.ErrNotExist)
	require.ErrorIs(t, s.Write(context.Background(), nil, "", ""), os.ErrNotExist)
}

func TestFile_Locked(t *testing.T) {
	path := tempFile(t, "v1", 0o600)
	unlock, err := lockAll(context.Background(), time.Minute, path)
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), 4*lockRetry)
	defer cancel()
	s := NewFile(path)
	_, revision, err := s.Read(ctx)
	require.NoError(t, err)
	require.ErrorIs(t, s.Write(ctx, []byte("v2"), revision, ""), context.DeadlineExceeded)
	unlock()
	require.NoError(t, s.Write(context.Background(), []byte("v2"), revision, ""))
}

func TestFile_LockedByAFrozenProcess(t *testing.T) {
	path := tempFile(t, "v1", 0o600)
	unlock, err := lockAll(context.Background(), time.Minute, path)
	require.NoError(t, err)
	defer unlock()
	s := NewFile(path)
	s.lockTimeout = 4 * lockRetry
	_, revision, err := s.Read(context.Background())
	require.NoError(t, err)
	require.ErrorIs(t, s.Write(context.Background(), []byte("v2"), "stale", ""), guard.ErrConflict)
	require.NoError(t, s.Write(context.Background(), []byte("v2"), revision, ""), "a rollback does not wait for it")
}

// Each writer has its own store, like the processes of several relay proxies: no increment can be lost.
func TestFile_ConcurrentWriters(t *testing.T) {
	const writers, increments = 8, 20
	path := tempFile(t, "0", 0o600)
	var wg sync.WaitGroup
	errs := make(chan error, writers)
	for range writers {
		s := NewFile(path)
		s.lockTimeout = time.Minute // a slow machine is not a frozen process
		wg.Go(func() { errs <- increment(s, increments) })
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}
	content, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, strconv.Itoa(writers*increments), string(content))
}

func increment(s guard.Store, times int) error {
	ctx := context.Background()
	for done := 0; done < times; {
		content, revision, err := s.Read(ctx)
		if err != nil {
			return err
		}
		value, err := strconv.Atoi(string(content))
		if err != nil {
			return fmt.Errorf("partial content: %w", err)
		}
		switch err := s.Write(ctx, []byte(strconv.Itoa(value+1)), revision, ""); err {
		case nil:
			done++
		case guard.ErrConflict:
		default:
			return err
		}
	}
	return nil
}
