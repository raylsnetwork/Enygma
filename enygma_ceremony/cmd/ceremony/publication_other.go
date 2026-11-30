//go:build !windows

package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"enygma_ceremony/internal/durable"
)

// privateTemp creates an owner-only directory or reports that the volume
// cannot enforce that mode (for example a volume with fixed permissions).
func privateTemp(parent, prefix string) (string, error) {
	path, err := os.MkdirTemp(parent, prefix)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(path)
	if err == nil && info.Mode().Perm()&0o077 == 0 {
		return path, nil
	}
	if err == nil {
		err = fmt.Errorf("%s cannot provide an owner-only directory: %w", parent, errors.ErrUnsupported)
	}
	return "", errors.Join(err, os.Remove(path))
}

var linkContribution = os.Link

// renameKeys uses a kernel no-replace rename where available. On other
// Unix filesystems os.Rename rejects a directory already at to, but has
// a gap between that check and rename. The operator must control the parent.
var renameKeys = func(from, to string) error {
	err := durable.RenameNew(from, to)
	if errors.Is(err, errors.ErrUnsupported) {
		return os.Rename(from, to)
	}
	return err
}

// publishTree makes a finished bundle readable. It syncs the metadata on
// the filesystem's own terms and never follows a link outside the tree.
func publishTree(dir string) error {
	return filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if err := os.Chmod(path, 0o755); err != nil {
				return err
			}
			return durable.SyncDir(path)
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("%s is not a regular seal file", path)
		}
		if err := os.Chmod(path, 0o644); err != nil {
			return err
		}
		f, err := os.OpenFile(path, os.O_RDWR, 0)
		if err != nil {
			return err
		}
		return errors.Join(f.Sync(), f.Close())
	})
}
