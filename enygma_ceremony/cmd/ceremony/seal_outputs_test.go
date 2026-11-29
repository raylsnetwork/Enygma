package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"enygma_ceremony/coordinator"
)

// TestSealChecksItsOutputsFirst (audit I8): a seal whose record is there
// already refuses before its work, rather than write an SRS beside a record
// of another seal.
func TestSealChecksItsOutputsFirst(t *testing.T) {
	dir := t.TempDir()
	srs := filepath.Join(dir, "phase1.srs")
	if err := os.WriteFile(srs+".json", []byte(`{"kind":"srs"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	code, _, stderr := runCommand("phase1-seal", "-transcript", filepath.Join(dir, "no-transcript"), "-head", strings.Repeat("ab", 32),
		"-unverified-beacon", strings.Repeat("a5", 32), "-out", srs)
	if code == 0 || !strings.Contains(stderr, "phase1.srs.json: an output is there already") {
		t.Fatalf("phase1-seal with its record there: exit %d, %s; want it refused for the record, first", code, stderr)
	}
	if _, err := os.Lstat(srs); err == nil {
		t.Fatal("phase1-seal wrote an SRS beside another seal's record")
	}
}

// TestRecordIsWrittenWhole (audit I8): a seal's record is put in place
// whole, readable by anyone, never over a file there, and leaves nothing
// else behind.
func TestRecordIsWrittenWhole(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "phase1.srs.json")
	if err := writeRecord(path, sealRecord{Kind: "srs", Head: strings.Repeat("ab", 32)}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var r sealRecord
	if err := json.Unmarshal(data, &r); err != nil || r.Head != strings.Repeat("ab", 32) {
		t.Fatalf("the record reads back as %+v, %v", r, err)
	}
	wantReadableByAll(t, path)
	if err := writeRecord(path, sealRecord{Kind: "srs", Head: strings.Repeat("cd", 32)}); err == nil {
		t.Fatal("a second record written over the first")
	}
	if again, err := os.ReadFile(path); err != nil || string(again) != string(data) {
		t.Fatalf("the first record changed: %s, %v", again, err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Fatalf("left behind: %v, want only the record", names)
	}
}

// TestNewMakesItsDirectory (audit I19): phase1-new -out p1/state-0 makes
// p1, as the README's first command has it.
func TestNewMakesItsDirectory(t *testing.T) {
	out := filepath.Join(t.TempDir(), "p1", "state-0")
	if code, stdout, stderr := runCommand("phase1-new", "-size", "8", "-out", out); code != 0 {
		t.Fatalf("phase1-new into a directory not made yet: exit %d\n%s%s", code, stdout, stderr)
	}
	if _, err := os.Stat(out); err != nil {
		t.Fatal(err)
	}
}

// wantReadableByAll fails t unless the file at path is there and readable
// by everyone (-rw-r--r--), as what a ceremony publishes is written. Windows
// keeps no such mode bits: there only that it is there.
func wantReadableByAll(t *testing.T, path string) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o644 {
		t.Fatalf("%s is %v, want -rw-r--r--", path, info.Mode())
	}
}

// TestRefusedWhereNoCoordinatorRuns (audit L20): coordinate and append
// refuse at once where no coordinator runs, before any check of a phase's
// start, which for a Phase 2 takes minutes.
func TestRefusedWhereNoCoordinatorRuns(t *testing.T) {
	t.Cleanup(func() { supported = coordinator.Supported })
	supported = func() error { return errors.New("no coordinator runs here") }
	for _, args := range [][]string{
		{"coordinate", "-dir", filepath.Join(t.TempDir(), "none")},
		{"append", "-dir", filepath.Join(t.TempDir(), "none"), "-in", filepath.Join(t.TempDir(), "next"), "-name", "Alice"},
	} {
		if code, _, stderr := runCommand(args...); code == 0 || !strings.Contains(stderr, "no coordinator runs here") {
			t.Fatalf("%s where no coordinator runs: exit %d, %s; want it refused first", args[0], code, stderr)
		}
	}
}

// TestPhase2SealChecksItsKeysFirst (audit I8): phase2-seal refuses a key
// there already before it reads its SRS, which with -phase1 reseals
// Phase 1, or replays anything.
func TestPhase2SealChecksItsKeysFirst(t *testing.T) {
	keys := t.TempDir()
	if err := os.WriteFile(filepath.Join(keys, "CubicPK.key"), []byte("left over"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, _, stderr := runCommand("phase2-seal", "-ceremony", "test", "-srs", filepath.Join(t.TempDir(), "no.srs"), "-srs-sha256", strings.Repeat("ab", 32),
		"-rehearsal", "-r1cs", cubic(t), "-circuits", "Cubic", "-unverified-beacon", strings.Repeat("5a", 32), "-head", strings.Repeat("ab", 32),
		"-transcript", filepath.Join(t.TempDir(), "none"), "-keys", keys)
	if code == 0 || !strings.Contains(stderr, "CubicPK.key: an output is there already") {
		t.Fatalf("phase2-seal with a key there already: exit %d, %s; want it refused for the key, first", code, stderr)
	}
}
