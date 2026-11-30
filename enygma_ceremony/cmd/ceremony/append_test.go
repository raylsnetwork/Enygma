package main

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"enygma_ceremony/coordinator"
)

// TestAppendCommand (audit H3): a lined-up contributor's contribution,
// made by hand on the latest state, is added to the phase, whose chain then
// verifies under the head append prints; append refuses what is no
// contribution on top of the latest, and a directory a coordinator serves.
func TestAppendCommand(t *testing.T) {
	needsCoordinator(t)
	dir, work := t.TempDir(), t.TempDir()
	if code, stdout, stderr := runCommand("phase1-new", "-size", "8", "-out", filepath.Join(dir, "state-0")); code != 0 {
		t.Fatalf("phase1-new: %d\n%s%s", code, stdout, stderr)
	}
	next := filepath.Join(work, "next")
	if code, stdout, stderr := runCommand("contribute", "-in", filepath.Join(dir, "state-0"), "-out", next); code != 0 {
		t.Fatalf("contribute: %d\n%s%s", code, stdout, stderr)
	}
	head := fmt.Sprintf("%x", sha256.Sum256(readFile(t, next)))

	if code, _, _ := runCommand("append", "-dir", dir, "-in", next); code != 2 {
		t.Fatalf("append without -name: exit %d, want 2", code)
	}
	inDir := filepath.Join(dir, "incoming-next")
	if err := os.WriteFile(inDir, readFile(t, next), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, _, stderr := runCommand("append", "-dir", dir, "-in", inDir, "-name", "Alice"); code != 2 || !strings.Contains(stderr, "inside -dir") {
		t.Fatalf("append of a file in the phase's directory: exit %d, want 2\n%s", code, stderr)
	}
	c, err := coordinator.New(coordinator.Config{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if code, stdout, stderr := runCommand("append", "-dir", dir, "-in", next, "-name", "Alice"); code != 1 {
		t.Fatalf("append while a coordinator serves the directory: exit %d, want 1\n%s%s", code, stdout, stderr)
	}
	c.Release()

	code, stdout, stderr := runCommand("append", "-dir", dir, "-in", next, "-name", "Alice")
	if code != 0 || !strings.Contains(stdout, "head sha256 "+head) || !strings.Contains(stdout, "-include") ||
		!strings.Contains(stdout, "-entries -head "+head) || !strings.Contains(stdout, "Before sealing, check the whole chain") ||
		strings.Count(stdout, "-head "+head+" -size 8 -unsigned -mine <their published receipts") != 2 {
		t.Fatalf("append: exit %d\n%s%s", code, stdout, stderr)
	}
	if code, stdout, stderr := runCommand("verify", "-unsigned", "-dir", dir, "-size", "8", "-head", head, "-mine", head); code != 0 {
		t.Fatalf("verify after append: exit %d\n%s%s", code, stdout, stderr)
	}
	wantReadableByAll(t, filepath.Join(dir, "state-1")) // published as it is (audit I19)
	if code, stdout, stderr := runCommand("append", "-dir", dir, "-in", next, "-name", "Alice"); code != 1 {
		t.Fatalf("append of what is no longer on top of the latest: exit %d, want 1\n%s%s", code, stdout, stderr)
	}
}

// TestInside: append's check that -in is not in the phase's directory sees
// through a link to it.
func TestInside(t *testing.T) {
	real := t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(real, "incoming"), 0o700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(real, "incoming", "next")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "next")
	if err := os.WriteFile(outside, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	fileLink := filepath.Join(t.TempDir(), "next")
	if err := os.Symlink(file, fileLink); err != nil {
		t.Fatal(err)
	}
	linkInDir := filepath.Join(real, "incoming", "elsewhere")
	if err := os.Symlink(outside, linkInDir); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		path, dir string
		want      bool
	}{{file, link, true}, {filepath.Join(link, "incoming", "next"), real, true}, {fileLink, real, true}, {linkInDir, real, true}, {outside, link, false}} {
		if got, err := inside(tc.path, tc.dir); err != nil || got != tc.want {
			t.Errorf("inside(%s, %s) = %v, %v; want %v", tc.path, tc.dir, got, err, tc.want)
		}
	}
}
