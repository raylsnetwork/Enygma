//go:build darwin || linux || freebsd || dragonfly

package coordinator

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// safeguarded: here a coordinator locks its directory, syncs it, and tells
// its free disk space (New).
const safeguarded = true

// lockDir takes dir's lock (LockFile), or fails if another coordinator holds
// it. The lock is the open file's: closing it, or the process ending, lets it go.
func lockDir(dir string) (*os.File, error) {
	f, err := os.OpenFile(filepath.Join(dir, LockFile), os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, fmt.Errorf("%s: another coordinator is serving this phase (it holds %s)", dir, LockFile)
		}
		return nil, fmt.Errorf("locking %s: %w", dir, err)
	}
	return f, nil
}

// freeSpace is the disk space under dir that this process may use; ok is
// false when it cannot be told.
func freeSpace(dir string) (free uint64, ok bool) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, false
	}
	return freeBytes(uint64(max(st.Bavail, 0)), uint64(max(st.Bsize, 0)), fragmentSize(&st)), true
}
