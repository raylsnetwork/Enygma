package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"enygma_ceremony/ceremony"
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
	code, _, stderr := runCommand("phase1-seal", "-rehearsal", "-transcript", filepath.Join(dir, "no-transcript"), "-head", strings.Repeat("ab", 32),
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

// TestPhase2SealChecksItsKeysFirst (audit I8; the remediation review,
// other table): phase2-seal refuses a -keys there already, and outputs
// that would land on one another, before it reads its SRS, which with
// -phase1 reseals Phase 1, or replays anything.
func TestPhase2SealChecksItsKeysFirst(t *testing.T) {
	seal := func(r1cs, keys string) (int, string) {
		code, _, stderr := runCommand("phase2-seal", "-ceremony", "test", "-srs", filepath.Join(t.TempDir(), "no.srs"), "-srs-sha256", strings.Repeat("ab", 32),
			"-rehearsal", "-r1cs", r1cs, "-circuits", "Cubic", "-unverified-beacon", strings.Repeat("5a", 32), "-head", strings.Repeat("ab", 32),
			"-transcript", filepath.Join(t.TempDir(), "none"), "-keys", keys)
		return code, stderr
	}
	if code, stderr := seal(cubic(t), t.TempDir()); code == 0 || !strings.Contains(stderr, "-keys is a new directory") {
		t.Fatalf("phase2-seal into a -keys there already: exit %d, %s; want it refused, first", code, stderr)
	}
	for _, c := range []struct{ what, manifest, want string }{
		{"a key named as the record", `{"Cubic":{"PK":"ceremony-seal.json","VK":"CubicVK.key"}}`, "would be one file"},
		{"two keys one file but for case", `{"Cubic":{"PK":"keys/Cubic.key","VK":"keys/cubic.KEY"}}`, "would be one file"},
		{"a key a directory another is under", `{"Cubic":{"PK":"keys/pk","VK":"keys/pk/vk"}}`, "a directory the other is written under"},
		{"two spellings of one accented name", `{"Cubic":{"PK":"keys/caf\u00e9.key","VK":"keys/cafe\u0301.key"}}`, "beyond printable ASCII"},
		{"a name ending in a dot", `{"Cubic":{"PK":"keys/PK.key.","VK":"keys/VK.key"}}`, "ending in a dot or a space"},
		{"a name ending in a space", `{"Cubic":{"PK":"keys/PK.key ","VK":"keys/VK.key"}}`, "ending in a dot or a space"},
		{"a directory another is under, but for case", `{"Cubic":{"PK":"Keys/pk","VK":"keys/PK/vk"}}`, "a directory the other is written under"},
		{"one file once cleaned", `{"Cubic":{"PK":"keys/./pk.key","VK":"Keys/PK.key"}}`, "would be one file"},
		{"a name like a short name", `{"Cubic":{"PK":"keys/PAYMEN~1.KEY","VK":"keys/VK.key"}}`, "like a Windows short name"},
		{"a short name after another ~", `{"Cubic":{"PK":"keys/AB~CDE~1.KEY","VK":"keys/VK.key"}}`, "like a Windows short name"},
	} {
		r1cs := cubic(t)
		if err := os.WriteFile(filepath.Join(r1cs, ceremony.ManifestFile), []byte(c.manifest), 0o644); err != nil {
			t.Fatal(err)
		}
		if code, stderr := seal(r1cs, filepath.Join(t.TempDir(), "keys")); code == 0 || !strings.Contains(stderr, c.want) {
			t.Errorf("phase2-seal with %s: exit %d, %s; want it refused, first", c.what, code, stderr)
		}
	}
}

// TestVerifyEntries: verify -entries checks a phase's own directory at the
// close, replaying nothing (audit H2, H3): its entries a chain to the head,
// each state its entry's sha256, each receipt a contribution's own; a state
// changed since, or an entry left with no state beside it, is not counted,
// and it takes no flag of a download or a replay.
func TestVerifyEntries(t *testing.T) {
	needsCoordinator(t)
	dir, _, _ := phase1Transcript(t)
	r1, r2 := sha256Hex(t, filepath.Join(dir, "state-1")), sha256Hex(t, filepath.Join(dir, "state-2"))
	code, stdout, stderr := runCommand("verify", "-unsigned", "-dir", dir, "-entries", "-head", r2, "-size", "8", "-mine", r1+","+r2)
	if code != 0 || !strings.Contains(stdout, "ENTRIES OK") {
		t.Fatalf("verify -entries of a sound phase: exit %d\n%s%s", code, stdout, stderr)
	}
	// An entry with no state beside it (a commit that failed half way) is
	// no contribution: its sha256 is not found.
	left := strings.Repeat("ef", 32)
	entry := fmt.Sprintf(`{"index":3,"participant":"x","identity":"open:x","sha256":"%s","prev":"%s","at":"2026-12-01T12:00:00Z"}`, left, r2)
	if err := os.WriteFile(filepath.Join(dir, "state-3.json"), []byte(entry), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, stdout, stderr := runCommand("verify", "-unsigned", "-dir", dir, "-entries", "-head", r2, "-mine", left); code == 0 || !strings.Contains(stdout+stderr, "not in the chain checked") {
		t.Fatalf("verify -entries -mine of an entry with no state: exit %d\n%s%s", code, stdout, stderr)
	}
	// A state changed since its entry was written.
	if err := os.WriteFile(filepath.Join(dir, "state-2"), append(readFile(t, filepath.Join(dir, "state-2")), 0), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, stdout, stderr := runCommand("verify", "-unsigned", "-dir", dir, "-entries", "-head", r2); code == 0 || !strings.Contains(stdout+stderr, "but its entry says") {
		t.Fatalf("verify -entries of a state changed since: exit %d\n%s%s", code, stdout, stderr)
	}
	for _, flags := range [][]string{{"-url", "https://example.org"}, {"-sync"}, {"-max-state", "9"}, {"-srs-sha256", r1}} {
		if code, _, _ := runCommand(append([]string{"verify", "-unsigned", "-dir", dir, "-entries"}, flags...)...); code != 2 {
			t.Fatalf("verify -entries %s: exit %d, want 2: -entries checks DIR as it is", flags, code)
		}
	}
}
