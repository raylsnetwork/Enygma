//go:build unix

package main

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// TestPublishTree (the second review, 16): a seal's directory, written
// under any umask, is published readable by all, every directory and file
// in it, nested ones too, so a service account reads the keys through them.
func TestPublishTree(t *testing.T) {
	old := syscall.Umask(0o077)
	defer syscall.Umask(old)
	dir := filepath.Join(t.TempDir(), "keys")
	nested := filepath.Join(dir, "scripts", "keys")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	key := filepath.Join(nested, "CubicPK.key")
	if err := os.WriteFile(key, []byte("key"), 0o644); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(nested); err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("under umask 077, %s is %v, %v; want 0700 before publishing", nested, fi, err)
	}
	if err := publishTree(dir); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]os.FileMode{dir: 0o755, filepath.Dir(nested): 0o755, nested: 0o755, key: 0o644} {
		if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != want {
			t.Errorf("%s: %v, %v; want %v", path, fi, err, want)
		}
	}
	// A directory created at -keys after preflight belongs to the other
	// writer even if it is empty.
	existing := t.TempDir()
	before, err := os.Stat(existing)
	if err != nil {
		t.Fatal(err)
	}
	if err := renameKeys(dir, existing); err == nil {
		t.Fatal("published a seal over a competing empty directory")
	}
	if after, err := os.Stat(existing); err != nil || !os.SameFile(before, after) {
		t.Fatalf("competing directory replaced: %v, %v", after, err)
	}
	// A link in it is refused, and what it names left as it was.
	outside := filepath.Join(t.TempDir(), "private")
	if err := os.WriteFile(outside, []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(nested, "link")); err != nil {
		t.Fatal(err)
	}
	if err := publishTree(dir); err == nil {
		t.Fatal("publishTree of a tree holding a link: published")
	}
	if fi, err := os.Stat(outside); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("what a link in the tree names: %v, %v; want it left 0600", fi, err)
	}
}
