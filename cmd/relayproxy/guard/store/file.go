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

	current, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if fileRevision(current) != revision {
		return guard.ErrConflict
	}
	if replaceErr := replaceFile(path, content); replaceErr != nil {
		if err := writeInPlace(path, content, current); err != nil {
			return errors.Join(err, replaceErr)
		}
	}
	return nil
}

func fileRevision(content []byte) string {
	sum := sha256.Sum256(content)
	return hex.EncodeToString(sum[:])
}

// replaceFile renames a new file over the previous one, with the same mode and owner.
func replaceFile(path string, content []byte) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }() // fails once renamed
	_, err = tmp.Write(content)
	err = errors.Join(err, keepOwner(tmp, info), tmp.Chmod(info.Mode().Perm()), tmp.Sync(), tmp.Close())
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// writeInPlace overwrites before it truncates, which leaves the shortest time for a reader to see a partial content.
// After a failure it puts the previous content back.
func writeInPlace(path string, content, previous []byte) error {
	file, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	err = overwrite(file, content)
	if err != nil {
		err = errors.Join(err, overwrite(file, previous))
	}
	return errors.Join(err, file.Close())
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
