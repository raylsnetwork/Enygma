package durable

import "golang.org/x/sys/unix"

// RenameNew atomically renames from to to, failing if to already exists.
func RenameNew(from, to string) error {
	return unix.RenameatxNp(unix.AT_FDCWD, from, unix.AT_FDCWD, to, unix.RENAME_EXCL)
}
