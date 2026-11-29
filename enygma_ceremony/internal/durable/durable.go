// Package durable writes the files a ceremony publishes so that they survive
// a crash or a power loss, and anyone may read them.
//
// A file is written whole beside its place, synced, then renamed or linked
// into it; the rename is a name in a directory, which survives a crash only
// once the directory is synced too (SyncDir). The files are the transcript,
// a seal's keys and its record: public, so made readable by everyone
// (CreatePublic), not only by the account that wrote them.
package durable

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// CreatePublic creates a new file in dir, named from pattern as
// os.CreateTemp names it, that everyone may read where the file system lets
// it (Readable): the files a ceremony writes are published as they are
// (audit I19).
func CreatePublic(dir, pattern string) (*os.File, error) {
	f, err := os.CreateTemp(dir, pattern)
	if err != nil {
		return nil, err
	}
	_ = Readable(f) // a mode the file system refuses fails nothing written
	return f, nil
}

// WriteFile writes data to name in dir as a whole, readable by anyone: into
// a new file beside it, synced, renamed over name, and dir synced. A reader,
// or a crash, sees the old file or the new one, never part of one.
func WriteFile(dir, name string, data []byte) error {
	f, err := CreatePublic(dir, "."+name+"-")
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(f.Name(), filepath.Join(dir, name))
	}
	if err != nil {
		return errors.Join(err, os.Remove(f.Name()))
	}
	return SyncDir(dir)
}

// Readable makes f readable by everyone (0644), unless it is already: a
// file system that sets its own modes (FAT and exFAT mounts) may refuse a
// chmod, whose error the callers let pass.
func Readable(f *os.File) error {
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if info.Mode().Perm()&0o044 == 0o044 {
		return nil
	}
	return f.Chmod(0o644)
}

// MkdirAll makes dir, and every directory above it that is missing, as
// os.MkdirAll does, and syncs the directory above each one it made, so
// their names survive a crash too.
func MkdirAll(dir string) error {
	var made []string
	for d := filepath.Clean(dir); ; d = filepath.Dir(d) {
		_, err := os.Stat(d)
		if err == nil {
			break
		}
		if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		made = append(made, d)
		if d == filepath.Dir(d) {
			break
		}
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	var err error
	for _, d := range made {
		err = errors.Join(err, SyncDir(filepath.Dir(d)))
	}
	return err
}

// checkSync and checkLink are SyncDir and os.Link, for CheckDir: a test of
// a directory that takes neither sets them.
var (
	checkSync = SyncDir
	checkLink = os.Link
)

// CheckDir reports, as an error, whether the directory dir, which must be
// there, takes what a seal does with it: hard links, which put its keys and
// record in place (never over a file there), and a sync, which keeps their
// names. Some file systems take neither (FAT, exFAT, some network ones),
// and a seal finds out before its hours of work, not after (audit I8).
func CheckDir(dir string) error {
	if err := checkSync(dir); err != nil {
		return fmt.Errorf("%s cannot be synced, which a seal does to keep its outputs: seal into a directory on another file system: %w", filepath.Clean(dir), err)
	}
	f, err := os.CreateTemp(dir, ".link-test-")
	if err != nil {
		return err
	}
	name := f.Name()
	err = f.Close()
	if err == nil {
		if err = checkLink(name, name+".linked"); err == nil {
			err = os.Remove(name + ".linked")
		} else {
			err = fmt.Errorf("%s cannot take hard links, which a seal puts its outputs in place with: seal into a directory on another file system: %w", filepath.Clean(dir), err)
		}
	}
	return errors.Join(err, os.Remove(name))
}
