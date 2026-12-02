package coordinator

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"log"
	"path/filepath"
	"testing"

	"golang.org/x/crypto/blake2b"

	"enygma_ceremony/ceremony"
	"enygma_ceremony/internal/testcircuits"
	"enygma_ceremony/internal/testptau"
)

// TestStatusNamesPhase1 (audit H1): a Phase 2's status says which SRS it
// starts from, what that SRS says it was sealed from, and each circuit's
// constraint system, for participants to compare with the announcement.
func TestStatusNamesPhase1(t *testing.T) {
	work := t.TempDir()
	p := func(name string) string { return filepath.Join(work, name) }
	if _, err := ceremony.NewPhase1(p("p1-0"), 8); err != nil {
		t.Fatal(err)
	}
	if _, err := ceremony.Contribute(p("p1-0"), p("p1-1")); err != nil {
		t.Fatal(err)
	}
	r, err := ceremony.SealPhase1(p("srs"), ceremony.Beacon{Value: bytes.Repeat([]byte{7}, 32)}, ceremony.Chain{Paths: []string{p("p1-1")}, Head: sha256.Sum256(readFile(t, p("p1-1"))), NoEntries: true})
	if err != nil {
		t.Fatal(err)
	}
	r1cs := t.TempDir()
	if err := testcircuits.WriteCircuit(r1cs, "Cubic", &testcircuits.Cubic{}); err != nil {
		t.Fatal(err)
	}
	circuits, err := ceremony.CircuitsIn(r1cs)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if _, err := ceremony.NewPhase2(filepath.Join(dir, "state-0"), "enygma_retail_payments", ceremony.SRS{Path: p("srs"), SHA256: r.Hash, Rehearsal: true}, circuits); err != nil {
		t.Fatal(err)
	}
	srv, err := New(Config{Dir: dir, Auth: AuthOpen, Origin: r.Origin, Log: log.New(new(bytes.Buffer), "", 0)})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Release()
	st := srv.status()
	head := sha256.Sum256(readFile(t, p("p1-1")))
	cubicHash := sha256.Sum256(readFile(t, filepath.Join(r1cs, "Cubic.r1cs")))
	if st.SRS != hex.EncodeToString(r.Hash[:]) || len(st.R1CS) != 1 || st.R1CS[0] != hex.EncodeToString(cubicHash[:]) ||
		st.Phase1 == nil || st.Phase1.Head != hex.EncodeToString(head[:]) || st.Phase1.Contributions != 1 || st.Phase1.DrandRound != 0 {
		t.Fatalf("status %+v, Phase 1 %+v", st, st.Phase1)
	}
}

// TestStatusNamesTheImport (ADR 0010): a Phase 2's status says what its
// SRS was imported from, and whether the SRS is Hermez's import, by its
// bytes and not its word, for participants to compare with the
// announcement; and names no Phase 1.
func TestStatusNamesTheImport(t *testing.T) {
	work := t.TempDir()
	p := func(name string) string { return filepath.Join(work, name) }
	if err := testptau.New(3, 7, 11, 13, 2).Write(p("toy.ptau")); err != nil {
		t.Fatal(err)
	}
	r, err := ceremony.ImportPTAU(p("srs"), p("toy.ptau"), true)
	if err != nil {
		t.Fatal(err)
	}
	r1cs := t.TempDir()
	if err := testcircuits.WriteCircuit(r1cs, "Cubic", &testcircuits.Cubic{}); err != nil {
		t.Fatal(err)
	}
	circuits, err := ceremony.CircuitsIn(r1cs)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if _, err := ceremony.NewPhase2(filepath.Join(dir, "state-0"), "enygma_retail_payments", ceremony.SRS{Path: p("srs"), SHA256: r.Hash, Rehearsal: true}, circuits); err != nil {
		t.Fatal(err)
	}
	srv, err := New(Config{Dir: dir, Auth: AuthOpen, Origin: r.Origin, Log: log.New(new(bytes.Buffer), "", 0)})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Release()
	ptau := readFile(t, p("toy.ptau"))
	sum, long := sha256.Sum256(ptau), blake2b.Sum512(ptau)
	want := Import{SHA256: hex.EncodeToString(sum[:]), BLAKE2b: hex.EncodeToString(long[:]), Contributions: 2}
	if st := srv.status(); st.SRS != hex.EncodeToString(r.Hash[:]) || st.Import == nil || *st.Import != want || st.Phase1 != nil {
		t.Fatalf("status %+v, import %+v, want %+v", st, st.Import, want)
	}
	hermez := ceremony.Hermez()
	srv.cfg.Origin = ceremony.Origin{Import: &hermez}
	if st := srv.status(); st.Import == nil || st.Import.Hermez || st.Import.SHA256 != hex.EncodeToString(hermez.SHA256[:]) {
		t.Fatalf("status of a Phase 2 on an SRS saying it is Hermez's import, not its bytes: %+v", st.Import)
	}
	srv.start.SRS = ceremony.HermezSRS()
	if st := srv.status(); st.Import == nil || !st.Import.Hermez {
		t.Fatalf("status of a Phase 2 on Hermez's import: %+v", st.Import)
	}
}
