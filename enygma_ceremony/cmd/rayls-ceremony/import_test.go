package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"enygma_ceremony/internal/testptau"
)

// toyPTAU writes a powers of tau of 2^3 for τ, which Cubic fits, and
// returns its path.
func toyPTAU(t *testing.T, tau int64) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "toy.ptau")
	if err := testptau.New(3, tau, 11, 13, 2).Write(path); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestPhase2OnAnImportedSRS (ADR 0010): srs-import writes the SRS of a
// powers of tau, and its record, the same on every import, and takes a file
// not Hermez's only in a rehearsal; a Phase 2 starts from that SRS, and is
// verified and sealed with it pinned by its sha256 or by the powers of tau
// imported again (-ptau), which must give the same file; and the seal's
// record names the import.
func TestPhase2OnAnImportedSRS(t *testing.T) {
	ptau := toyPTAU(t, 7)
	dir := t.TempDir()
	srs := filepath.Join(dir, "imported.srs")
	if code, stdout, stderr := runCommand("srs-import", "-ptau", ptau, "-out", srs); code != 1 || !strings.Contains(stderr, "not Hermez's") {
		t.Fatalf("srs-import of a toy file, not in a rehearsal: exit %d, want 1\n%s%s", code, stdout, stderr)
	}
	if _, err := os.Stat(srs); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the refused import left %s: %v", srs, err)
	}
	code, stdout, stderr := runCommand("srs-import", "-rehearsal", "-ptau", ptau, "-out", srs)
	if code != 0 || !strings.Contains(stdout, "imported from a powers of tau not Hermez's: a rehearsal's, of sha256 "+sha256Hex(t, ptau)) {
		t.Fatalf("srs-import -rehearsal: exit %d\n%s%s", code, stdout, stderr)
	}
	for _, args := range [][]string{{"-rehearsal", "-ptau", ptau}, {"-rehearsal", "-out", srs + "-2"}, {"-rehearsal", "-ptau", ptau, "-out", srs + "-3", "extra"}} {
		if code, stdout, stderr := runCommand(append([]string{"srs-import"}, args...)...); code != 2 || !strings.Contains(stderr, "srs-import takes -ptau and -out") {
			t.Errorf("srs-import %q: exit %d, want 2\n%s%s", args, code, stdout, stderr)
		}
	}
	srsHash := sha256Hex(t, srs)
	again := filepath.Join(dir, "again.srs")
	if code, stdout, stderr := runCommand("srs-import", "-rehearsal", "-ptau", ptau, "-out", again); code != 0 {
		t.Fatalf("srs-import again: exit %d\n%s%s", code, stdout, stderr)
	}
	raw := readFile(t, srs+".json")
	if sha256Hex(t, again) != srsHash || !bytes.Equal(readFile(t, again+".json"), raw) {
		t.Fatalf("a second import of the file wrote another SRS or record:\n%s\n%s", raw, readFile(t, again+".json"))
	}
	var record sealRecord
	if err := json.Unmarshal(raw, &record); err != nil {
		t.Fatal(err)
	}
	if record.Kind != "srs" || record.SRS != srsHash || record.Import == nil || record.Import.SHA256 != sha256Hex(t, ptau) || record.Import.Contributions != 2 ||
		!record.Rehearsal || record.Phase1 != nil || strings.Contains(string(raw), `"head"`) || strings.Contains(string(raw), `"beacon"`) {
		t.Fatalf("the import's record:\n%s", raw)
	}
	if _, stdout, _ := runCommand("info", srs); !strings.Contains(stdout, "the SRS for circuits of up to 8 constraints, imported") ||
		!strings.Contains(stdout, "imported from a powers of tau not Hermez's: a rehearsal's, of sha256 "+sha256Hex(t, ptau)) {
		t.Errorf("info of the imported SRS:\n%s", stdout)
	}

	r1cs := cubic(t)
	p2 := t.TempDir()
	start := filepath.Join(p2, "state-0")
	if code, stdout, stderr := runCommand("phase2-new", "-ceremony", "test", "-srs", srs, "-srs-sha256", srsHash, "-rehearsal", "-r1cs", r1cs, "-circuits", "Cubic",
		"-out", start); code != 0 || !strings.Contains(stdout, "imported from a powers of tau") {
		t.Fatalf("phase2-new on the imported SRS: exit %d\n%s%s", code, stdout, stderr)
	}
	verify := func(args ...string) (int, string, string) {
		return runCommand(append([]string{"verify", "-dir", p2, "-ceremony", "test", "-srs", srs, "-r1cs", r1cs, "-circuits", "Cubic"}, args...)...)
	}
	t.Run("verify -ptau imports the SRS again, and takes only that import", func(t *testing.T) {
		code, stdout, stderr := verify("-ptau", ptau, "-rehearsal")
		if code != 0 || !strings.Contains(stdout, "Imported "+ptau+" again: the same SRS.") || !strings.Contains(stdout, "OK: test's Phase 2, on the SRS of sha256 "+srsHash) {
			t.Fatalf("verify -ptau: exit %d\n%s%s", code, stdout, stderr)
		}
		if code, stdout, stderr := verify("-ptau", toyPTAU(t, 5), "-rehearsal"); code != 1 || !strings.Contains(stderr, "is not that file's import") {
			t.Errorf("verify -ptau of another powers of tau: exit %d, want 1\n%s%s", code, stdout, stderr)
		}
		if code, stdout, stderr := verify("-ptau", ptau, "-unsigned"); code != 1 || !strings.Contains(stderr, "not Hermez's") {
			t.Errorf("verify -ptau of a toy file, not in a rehearsal: exit %d, want 1\n%s%s", code, stdout, stderr)
		}
		if code, stdout, stderr := verify("-ptau", ptau, "-srs-sha256", srsHash, "-rehearsal"); code != 2 {
			t.Errorf("verify with both -srs-sha256 and -ptau: exit %d, want 2\n%s%s", code, stdout, stderr)
		}
		// A -ptau given blank (an unset shell variable) is said to be one.
		if code, stdout, stderr := verify("-ptau", "", "-rehearsal"); code != 2 || !strings.Contains(stderr, "-ptau given with nothing in it") {
			t.Errorf("verify -ptau '': exit %d, want 2\n%s%s", code, stdout, stderr)
		}
		if code, stdout, stderr := runCommand("phase2-seal", "-ceremony", "test", "-srs", srs, "-ptau", "", "-rehearsal", "-r1cs", r1cs, "-circuits", "Cubic",
			"-unverified-beacon", strings.Repeat("5a", 32), "-head", srsHash, "-keys", filepath.Join(t.TempDir(), "keys"), start); code != 2 ||
			!strings.Contains(stderr, "-ptau given with nothing in it") {
			t.Errorf("phase2-seal -ptau '': exit %d, want 2\n%s%s", code, stdout, stderr)
		}
		_, sealed, _ := phase1Transcript(t)
		if code, stdout, stderr := runCommand("verify", "-dir", p2, "-ceremony", "test", "-srs", sealed, "-ptau", ptau, "-rehearsal", "-r1cs", r1cs, "-circuits", "Cubic"); code != 1 ||
			!strings.Contains(stderr, "is the seal of a Phase 1, not an import") {
			t.Errorf("verify -ptau of an SRS sealed from a Phase 1: exit %d, want 1\n%s%s", code, stdout, stderr)
		}
	})
	t.Run("phase2-seal -ptau, and the seal's record names the import", func(t *testing.T) {
		next := filepath.Join(t.TempDir(), "p2-1")
		if code, stdout, stderr := runCommand("contribute", "-in", start, "-out", next, "-srs-sha256", srsHash); code != 0 {
			t.Fatalf("contribute: exit %d\n%s%s", code, stdout, stderr)
		}
		keys := filepath.Join(t.TempDir(), "keys")
		code, stdout, stderr := runCommand("phase2-seal", "-ceremony", "test", "-srs", srs, "-ptau", ptau, "-rehearsal", "-r1cs", r1cs, "-circuits", "Cubic",
			"-unverified-beacon", strings.Repeat("5a", 32), "-head", sha256Hex(t, next), "-keys", keys, next)
		if code != 0 || !strings.Contains(stdout, "the same SRS") {
			t.Fatalf("phase2-seal -ptau: exit %d\n%s%s", code, stdout, stderr)
		}
		var sealed sealRecord
		if err := json.Unmarshal(readFile(t, filepath.Join(keys, phase2SealFile)), &sealed); err != nil {
			t.Fatal(err)
		}
		if sealed.SRS != srsHash || sealed.Import == nil || *sealed.Import != *record.Import || sealed.Phase1 != nil {
			t.Fatalf("the seal recorded SRS %s, import %+v, Phase 1 %+v; want the import %+v", sealed.SRS, sealed.Import, sealed.Phase1, record.Import)
		}
	})
}
