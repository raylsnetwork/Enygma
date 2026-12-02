package main

import (
	"encoding/hex"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"enygma_ceremony/ceremony"
	"enygma_ceremony/coordinator"
)

// TestOriginSaysHermezsOnlyOfItsImport: an SRS is said to be imported from
// Hermez's powers of tau only when it is that import's bytes, not on its
// own word, which anyone writing an SRS can give; one whose word is false
// is said to be no such import.
func TestOriginSaysHermezsOnlyOfItsImport(t *testing.T) {
	const hermezs = "imported from Hermez's powersOfTau28_hez_final_18.ptau"
	hermez := ceremony.Hermez()
	srs := ceremony.Info{Kind: ceremony.KindSRS, Hash: ceremony.HermezSRS(), Origin: ceremony.Origin{Import: &hermez}}
	if got := originOf(srs); !strings.HasPrefix(got, hermezs) {
		t.Errorf("the origin of Hermez's import: %q, want %q", got, hermezs)
	}
	srs.Hash[0] ^= 1
	if got := originOf(srs); !strings.HasPrefix(got, "NOT Hermez's import") {
		t.Errorf("the origin of an SRS saying it is Hermez's import, not its bytes: %q", got)
	}
}

// TestJoinTakesAPhase2OnlyOnHermezsSRS (#565): with no SRS announced to it,
// join, and the program run with no command, which takes no flags,
// contribute to no Phase 2 on an SRS but the one the program pins, Hermez's
// import: they stop before drawing any randomness. -srs-sha256 names a
// rehearsal's SRS in its place.
func TestJoinTakesAPhase2OnlyOnHermezsSRS(t *testing.T) {
	needsCoordinator(t)
	srs := filepath.Join(t.TempDir(), "toy.srs")
	if code, stdout, stderr := runCommand("srs-import", "-rehearsal", "-ptau", toyPTAU(t, 7), "-out", srs); code != 0 {
		t.Fatalf("srs-import: exit %d\n%s%s", code, stdout, stderr)
	}
	srsHash := sha256Hex(t, srs)
	dir := t.TempDir()
	if code, stdout, stderr := runCommand("phase2-new", "-ceremony", "test", "-srs", srs, "-srs-sha256", srsHash, "-rehearsal",
		"-r1cs", cubic(t), "-circuits", "Cubic", "-out", filepath.Join(dir, "state-0")); code != 0 {
		t.Fatalf("phase2-new: exit %d\n%s%s", code, stdout, stderr)
	}
	// A short turn: each participant refused holds its turn until it ends.
	c, err := coordinator.New(coordinator.Config{
		Dir: dir, Auth: coordinator.AuthOpen, Turn: 3 * time.Second, Presence: 5 * time.Second, Poll: 20 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(c.Handler())
	defer srv.Close()
	defaultURL = srv.URL
	t.Cleanup(func() { defaultURL = "" })

	for _, args := range [][]string{{"join", "-url", srv.URL}, nil} {
		code, stdout, stderr := runCommand(args...)
		if code == 0 || !strings.Contains(stdout+stderr, "not one on the SRS of Hermez's powers of tau, of sha256 "+hex.EncodeToString(pinnedSRS[:])) ||
			strings.Contains(stdout, "Contributing.") {
			t.Fatalf("%q, of a Phase 2 on a toy SRS: exit %d\n%s%s", args, code, stdout, stderr)
		}
	}
	// Named, a rehearsal's SRS is taken, with a warning that it is not
	// Hermez's.
	warning := "WARNING: -srs-sha256 names the SRS of sha256 " + srsHash + ", not Hermez's powers of tau imported"
	if code, stdout, stderr := runCommand("join", "-url", srv.URL, "-srs-sha256", srsHash); code != 0 || !strings.Contains(stdout, "your contribution sha256 ") ||
		!strings.Contains(stdout, warning) {
		t.Fatalf("join -srs-sha256 <the rehearsal's SRS>: exit %d\n%s%s", code, stdout, stderr)
	}

	// So for a contribution by hand: refused on the toy SRS but named.
	start := filepath.Join(dir, "state-0")
	next := filepath.Join(t.TempDir(), "next")
	if code, stdout, stderr := runCommand("contribute", "-in", start, "-out", next); code == 0 ||
		!strings.Contains(stdout+stderr, "not one on the SRS of Hermez's powers of tau, of sha256 "+hex.EncodeToString(pinnedSRS[:])) {
		t.Fatalf("contribute, by hand, to a Phase 2 on a toy SRS: exit %d\n%s%s", code, stdout, stderr)
	}
	if code, stdout, stderr := runCommand("contribute", "-in", start, "-out", next, "-srs-sha256", srsHash); code != 0 || !strings.Contains(stdout, warning) {
		t.Fatalf("contribute -srs-sha256 <the rehearsal's SRS>: exit %d\n%s%s", code, stdout, stderr)
	}
}
