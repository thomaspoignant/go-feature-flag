package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/thomaspoignant/go-feature-flag/cmd/relayproxy/guard"
)

// File is a flag file on the disk.
type File struct {
	path string
	mu   sync.Mutex
	// lockTimeout is how long a write waits for another process.
	lockTimeout time.Duration
}

var _ guard.Store = (*File)(nil)

// NewFile returns the store of a local file.
func NewFile(path string) *File { return &File{path: path, lockTimeout: lockTimeout} }

// Read implements guard.Store. The revision is the hash of the content.
func (f *File) Read(_ context.Context) ([]byte, string, error) {
	content, err := os.ReadFile(f.path)
	if err != nil {
		return nil, "", err
	}
	return content, fileRevision(content), nil
}

// Write implements guard.Store. The file is replaced at once, so that nobody reads half of it. When it can't be
// replaced, because it is a bind mount or its directory is read-only, it is written in place.
//
// The writes of the relay proxies exclude each other with a lock. An editor does not take it: its change is a conflict
// if it is complete when the content is checked for the last time, just before the rename (or before the write in
// place). Only a change made between this check and the next system call, some microseconds, is lost. So is what a
// program writes later through a file it opened before the rename.
func (f *File) Write(ctx context.Context, content []byte, revision, _ string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	path, err := filepath.EvalSymlinks(f.path)
	if err != nil {
		return err
	}
	unlock, err := lockAll(ctx, f.lockTimeout, filepath.Dir(path), path)
	if err != nil {
		return err
	}
	defer unlock()

	if _, err := checkRevision(path, revision); err != nil {
		return err
	}
	tmp, replaceErr := prepareFile(path, content)
	if replaceErr == nil {
		defer func() { _ = os.Remove(tmp) }() // fails once renamed
		if _, err := checkRevision(path, revision); err != nil {
			return err
		}
		replaceErr = os.Rename(tmp, path)
	}
	if replaceErr == nil {
		return nil
	}
	if err := writeInPlace(path, content, revision); errors.Is(err, guard.ErrConflict) {
		return err
	} else if err != nil {
		return errors.Join(err, replaceErr)
	}
	return nil
}

// checkRevision returns the content of the file, or ErrConflict if it is not the expected one.
func checkRevision(path, revision string) ([]byte, error) {
	content, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if fileRevision(content) != revision {
		return nil, guard.ErrConflict
	}
	return content, nil
}

func fileRevision(content []byte) string {
	sum := sha256.Sum256(content)
	return hex.EncodeToString(sum[:])
}

// prepareFile writes the content next to the file, with the same mode and owner. It is on the disk when the function
// returns: only the rename is left, because the slow part must come before the last check of the revision.
func prepareFile(path string, content []byte) (tmpPath string, err error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*.tmp")
	if err != nil {
		return "", err
	}
	_, err = tmp.Write(content)
	err = errors.Join(err, keepOwner(tmp, info), tmp.Chmod(info.Mode().Perm()), tmp.Sync(), tmp.Close())
	if err != nil {
		_ = os.Remove(tmp.Name())
		return "", err
	}
	return tmp.Name(), nil
}

// writeInPlace overwrites before it truncates, which leaves the shortest time for a reader to see a partial content.
// After a failure it puts the previous content back.
func writeInPlace(path string, content []byte, revision string) error {
	file, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }() // the content is synced
	previous, err := checkRevision(path, revision)
	if err != nil {
		return err
	}
	if err := overwrite(file, content); err != nil {
		return errors.Join(err, overwrite(file, previous))
	}
	return nil
}

func overwrite(file *os.File, content []byte) error {
	if _, err := file.WriteAt(content, 0); err != nil {
		return err
	}
	return errors.Join(file.Truncate(int64(len(content))), file.Sync())
}

const (
	lockTimeout = 2 * time.Second
	lockRetry   = 5 * time.Millisecond
)

// lockAll locks the paths for the other processes. The directory protects a file that is replaced, the file protects
// itself when it is mounted in several containers.
//
// A write takes milliseconds, so a lock that is still held after the timeout belongs to a process that is frozen. It is
// ignored: a rollback must not wait for it, and the revision is still checked just before the write.
func lockAll(ctx context.Context, timeout time.Duration, paths ...string) (unlock func(), err error) {
	var files []*os.File
	unlock = func() {
		for _, f := range files {
			_ = f.Close() // releases the lock
		}
	}
	expired := time.After(timeout)
	for _, path := range paths {
		f, err := os.Open(path)
		if err != nil {
			continue // a directory without the read permission
		}
		files = append(files, f)
		for !tryLock(f) {
			select {
			case <-ctx.Done():
				unlock()
				return nil, fmt.Errorf("%s is locked by another process: %w", path, ctx.Err())
			case <-expired:
				return unlock, nil
			case <-time.After(lockRetry):
			}
		}
	}
	return unlock, nil
}
