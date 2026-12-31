//go:build !unix || solaris || illumos || aix

package store

import (
	"io/fs"
	"os"
)

// tryLock does nothing: only the writes of this process are serialized, and the revision is checked just before each.
func tryLock(_ *os.File) bool { return true }

func keepOwner(_ *os.File, _ fs.FileInfo) error { return nil }
