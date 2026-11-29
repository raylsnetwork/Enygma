//go:build unix

package durable

import "os"

// SyncDir makes the names in dir, as creates, renames and links left them,
// survive a crash. It syncs as (*os.File).Sync does, which on macOS asks the
// drive to write its cache out too (F_FULLFSYNC): a plain fsync there leaves
// the names in the drive's cache, where a power loss takes them (audit L19).
func SyncDir(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	err = f.Sync()
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}
