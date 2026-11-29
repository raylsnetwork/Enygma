package durable

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// TestCreatePublic: a file made to be published is readable by everyone,
// whatever the process's umask lets os.CreateTemp make it (0600).
func TestCreatePublic(t *testing.T) {
	dir := t.TempDir()
	f, err := CreatePublic(dir, "state-")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); runtime.GOOS != "windows" && mode != 0o644 {
		t.Fatalf("%s is %v, want -rw-r--r--", f.Name(), mode)
	}
	if _, err := CreatePublic(filepath.Join(dir, "missing"), "state-"); err == nil {
		t.Fatal("a file in a directory that does not exist: created")
	}
}

// TestSyncDir: a directory is synced, and one that is not there is an error
// rather than a sync that did nothing. (That a sync reaches the drive no
// test can see.)
func TestSyncDir(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "state-0"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := SyncDir(dir); err != nil {
		t.Fatalf("SyncDir(%s): %v", dir, err)
	}
	if runtime.GOOS != "windows" { // where SyncDir does nothing (sync_other.go)
		if err := SyncDir(filepath.Join(dir, "missing")); err == nil {
			t.Fatal("SyncDir of a directory that is not there: no error")
		}
	}
}

// TestCheckDir: a directory that takes hard links and a sync passes, and
// is left as it was; one that is not there does not. (A file system
// without hard links, no test has.)
func TestCheckDir(t *testing.T) {
	dir := t.TempDir()
	if err := CheckDir(dir); err != nil {
		t.Fatalf("CheckDir(%s): %v", dir, err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatalf("CheckDir left %v behind, %v", entries, err)
	}
	if err := CheckDir(filepath.Join(dir, "missing")); err == nil {
		t.Fatal("CheckDir of a directory that is not there: no error")
	}
}

// TestMkdirAll: every missing directory is made.
func TestMkdirAll(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "out", "new", "keys")
	if err := MkdirAll(dir); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		t.Fatalf("%s: %v, %v", dir, info, err)
	}
	if err := MkdirAll(dir); err != nil {
		t.Fatalf("MkdirAll of a directory that is there: %v", err)
	}
}

// TestReadableLeavesAReadableFile: a file everyone may read already is
// left as it is, chmod not asked for (a FAT mount refuses one).
func TestReadableLeavesAReadableFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows keeps no mode bits to leave as they are")
	}
	path := filepath.Join(t.TempDir(), "state-0")
	if err := os.WriteFile(path, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := Readable(f); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o755 {
		t.Fatalf("a file readable already: %v %v, want it left 0755", info.Mode(), err)
	}
}

// TestCheckDirRefuses: a directory that cannot be synced, or cannot take a
// hard link, is refused, saying which.
func TestCheckDirRefuses(t *testing.T) {
	dir := t.TempDir()
	t.Cleanup(func() { checkSync, checkLink = SyncDir, os.Link })
	checkSync = func(string) error { return errors.New("not supported") }
	if err := CheckDir(dir); err == nil || !strings.Contains(err.Error(), "cannot be synced") {
		t.Fatalf("a directory that cannot be synced: %v", err)
	}
	checkSync = SyncDir
	checkLink = func(string, string) error { return errors.New("operation not permitted") }
	if err := CheckDir(dir); err == nil || !strings.Contains(err.Error(), "cannot take hard links") {
		t.Fatalf("a directory that cannot take hard links: %v", err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatalf("CheckDir, refusing, left %v behind, %v", entries, err)
	}
}

// TestWriteFile: WriteFile writes a file whole, readable by anyone, over the
// one there, and leaves nothing beside it; in a directory that is not there,
// it fails.
func TestWriteFile(t *testing.T) {
	dir := t.TempDir()
	for _, data := range []string{"first\n", "second, longer\n"} {
		if err := WriteFile(dir, "f", []byte(data)); err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile(filepath.Join(dir, "f"))
		if err != nil || string(got) != data {
			t.Fatalf("f holds %q (%v), want %q", got, err, data)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("the directory holds %v (%v), want f alone", entries, err)
	}
	if fi, err := os.Stat(filepath.Join(dir, "f")); err != nil || fi.Mode().Perm()&0o044 != 0o044 {
		t.Fatalf("f is not readable by anyone: %v %v", fi.Mode(), err)
	}
	if err := WriteFile(filepath.Join(dir, "none"), "f", nil); err == nil {
		t.Fatal("WriteFile into a directory that is not there: no error")
	}
	// A rename that fails, over a directory, leaves nothing written beside.
	over := t.TempDir()
	if err := os.MkdirAll(filepath.Join(over, "f", "in"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := WriteFile(over, "f", []byte("x")); err == nil {
		t.Fatal("WriteFile over a directory: no error")
	}
	if entries, err := os.ReadDir(over); err != nil || len(entries) != 1 {
		t.Fatalf("after a failed WriteFile, the directory holds %v (%v), want f alone", entries, err)
	}
}
