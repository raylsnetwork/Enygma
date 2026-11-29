//go:build !(darwin || linux || freebsd || dragonfly)

package coordinator

import (
	"os"
	"path/filepath"
)

// safeguarded: here a coordinator could neither lock its directory, sync
// it, nor tell its free disk space, so New refuses to run one (audit L20).
// The participant's program and verify run here all the same.
const safeguarded = false

// lockDir opens dir's lock file (LockFile) without locking it; New refuses
// to run a coordinator here first.
func lockDir(dir string) (*os.File, error) {
	return os.OpenFile(filepath.Join(dir, LockFile), os.O_RDWR|os.O_CREATE, 0o644)
}

// freeSpace cannot be told here.
func freeSpace(string) (uint64, bool) { return 0, false }
