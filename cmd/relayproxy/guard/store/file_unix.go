//go:build unix && !solaris && !illumos && !aix

package store

import (
	"errors"
	"io/fs"
	"os"
	"syscall"
)

// tryLock returns false when another process has the lock. A file system without locks is not an error: the revision
// is still checked just before the write.
func tryLock(f *os.File) bool {
	err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	return !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EINTR)
}

// keepOwner fails when the owner of the file would change.
func keepOwner(f *os.File, info fs.FileInfo) error {
	want, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return nil
	}
	return f.Chown(int(want.Uid), int(want.Gid))
}
