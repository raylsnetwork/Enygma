package ceremony

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	curve "github.com/consensys/gnark-crypto/ecc/bn254"
	"github.com/consensys/gnark-crypto/ecc/bn254/fp"
	"golang.org/x/crypto/blake2b"

	"enygma_ceremony/internal/testcircuits"
	"enygma_ceremony/internal/testptau"
)

// writePTAU writes p in a new directory and returns its path.
func writePTAU(t testing.TB, p *testptau.PTAU) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "toy.ptau")
	if err := p.Write(path); err != nil {
		t.Fatal(err)
	}
	return path
}

// toyImportSHA256 is the sha256 of the SRS imported from the toy powers of
// tau TestImportedSRSSetsUpKeysThatProve writes, which no change but one to
// the SRS's encoding changes.
const toyImportSHA256 = "171c1b68368286e56057cc632367574e8ba1eaa284b642684683abbcf77b82b7"

// TestImportedSRSSetsUpKeysThatProve (ADR 0010): an SRS imported from a
// powers of tau records the file's sha256, BLAKE2b and count of
// contributions, is the same file on every import, and is a rehearsal's
// unless the file is Hermez's; and a whole Phase 2 on it seals keys that
// prove.
func TestImportedSRSSetsUpKeysThatProve(t *testing.T) {
	ptau := writePTAU(t, testptau.New(6, 7, 11, 13, 2))
	f := &fixture{dir: t.TempDir()}
	srs := f.path("srs")
	r, err := ImportPTAU(srs, ptau, true)
	if err != nil {
		t.Fatal(err)
	}
	data := readFile(t, ptau)
	want := Import{SHA256: sha256.Sum256(data), BLAKE2b: blake2b.Sum512(data), Contributions: 2}
	i, err := Inspect(srs)
	if err != nil {
		t.Fatal(err)
	}
	if i.Kind != KindSRS || i.N != 64 || i.Origin.Import == nil || *i.Origin.Import != want || i.Origin.Phase1 != nil || i.Index != 2 || i.Hash != r.Hash || !i.Origin.Rehearsal() {
		t.Fatalf("the imported SRS says %+v (import %+v), want import %+v", i, i.Origin.Import, want)
	}
	if again, err := ImportPTAU(f.path("again"), ptau, true); err != nil || again.Hash != r.Hash {
		t.Fatalf("a second import: sha256 %x (%v), the first's %x", again.Hash, err, r.Hash)
	}
	// The bytes of an import are pinned (HermezSRS): a change to the SRS's
	// encoding changes this toy import's sha256, and Hermez's import's too.
	if got := hex.EncodeToString(r.Hash[:]); got != toyImportSHA256 {
		t.Fatalf("the toy import has sha256 %s, not %s: the SRS's encoding changed, so import Hermez's file again and pin its SRS in hermezSRS, then this", got, toyImportSHA256)
	}

	f.r1cs = f.path("r1cs")
	if err := os.Mkdir(f.r1cs, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := testcircuits.WriteR1CS(f.r1cs); err != nil {
		t.Fatal(err)
	}
	if f.circuits, err = CircuitsIn(f.r1cs); err != nil {
		t.Fatal(err)
	}
	if _, err := NewPhase2(f.path("refused"), "test", SRS{Path: srs, SHA256: r.Hash}, f.circuits); !errors.Is(err, ErrSRS) ||
		!strings.Contains(err.Error(), "imported from a powers of tau other than Hermez's") {
		t.Fatalf("NewPhase2 from the import of a file not Hermez's, not told it is a rehearsal: %v, want %v", err, ErrSRS)
	}
	f.p2 = f.chain(t, "p2", 2, func(out string) (Receipt, error) { return NewPhase2(out, "test", rehearsal(t, srs), f.circuits) })
	keys := f.path("keys")
	sealed, err := SealPhase2(keys, "test", rehearsal(t, srs), f.circuits, beaconB, chainOf(t, f.p2[1:]))
	if err != nil {
		t.Fatal(err)
	}
	if sealed.Origin.Import == nil || *sealed.Origin.Import != want || sealed.Origin.Phase1 != nil {
		t.Errorf("SealPhase2 reports the origin %+v, want the import %+v", sealed.Origin, want)
	}
	if err := testcircuits.CheckKeys(keys, f.r1cs); err != nil {
		t.Fatal(err)
	}
}

// TestImportTakesOnlyHermez: but in a rehearsal, the import refuses any
// file but Hermez's, and writes nothing; and an SRS is a rehearsal's unless
// it is Hermez's import, one sealed from a Phase 1 with a drand round too.
func TestImportTakesOnlyHermez(t *testing.T) {
	ptau := writePTAU(t, testptau.New(3, 7, 11, 13, 1))
	out := filepath.Join(t.TempDir(), "srs")
	if _, err := ImportPTAU(out, ptau, false); !errors.Is(err, ErrPTAU) || !strings.Contains(err.Error(), "not Hermez's") {
		t.Fatalf("the import of a toy file: %v, want %v", err, ErrPTAU)
	}
	if _, err := os.Stat(out); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the refused import left %s: %v", out, err)
	}
	if h := Hermez(); (Origin{Import: &h}).Rehearsal() {
		t.Error("an SRS imported from Hermez's file is a rehearsal's")
	}
	if !(Origin{Phase1: &Provenance{Contributions: 3, Beacon: Beacon{DrandRound: 5, CloseAt: time.Unix(1, 0)}}}).Rehearsal() {
		t.Error("an SRS sealed from a Phase 1 of the ceremony's own, with a drand round, is not a rehearsal's")
	}
	other := Hermez()
	other.Contributions++
	if !(Origin{Import: &other}).Rehearsal() {
		t.Error("an SRS imported from a file claiming Hermez's digests and another count is not a rehearsal's")
	}
}

// TestOnlyHermezsImportStartsAProductionPhase2: an SRS's origin is its own
// word, so a toy import rewritten to say it is Hermez's starts no Phase 2
// but a rehearsal's: only the SRS of the sha256 the program pins does
// (HermezSRS). And an import of Hermez's file that gives another SRS than
// the pin is refused, its output removed: the build is broken.
func TestOnlyHermezsImportStartsAProductionPhase2(t *testing.T) {
	ptau := writePTAU(t, testptau.New(3, 7, 11, 13, 1))
	f := &fixture{dir: t.TempDir()}
	toy := f.path("toy.srs")
	if _, err := ImportPTAU(toy, ptau, true); err != nil {
		t.Fatal(err)
	}
	s, _, err := readSRS(toy)
	if err != nil {
		t.Fatal(err)
	}
	h := Hermez()
	s.origin.Import = &h
	var buf bytes.Buffer
	if err := write(&buf, KindSRS, s.encode); err != nil {
		t.Fatal(err)
	}
	forged := f.path("forged.srs")
	if err := os.WriteFile(forged, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	if i, err := Inspect(forged); err != nil || i.Origin.Rehearsal() {
		t.Fatalf("the forged SRS says %+v (%v), want Hermez's import", i.Origin, err)
	}
	f.r1cs = f.path("r1cs")
	if err := os.Mkdir(f.r1cs, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := testcircuits.WriteCircuit(f.r1cs, "Cubic", &testcircuits.Cubic{}); err != nil {
		t.Fatal(err)
	}
	if f.circuits, err = CircuitsIn(f.r1cs); err != nil {
		t.Fatal(err)
	}
	pin := sha256.Sum256(buf.Bytes())
	if _, err := NewPhase2(f.path("refused"), "test", SRS{Path: forged, SHA256: pin}, f.circuits); !errors.Is(err, ErrSRS) || !strings.Contains(err.Error(), "but is not that import") {
		t.Fatalf("NewPhase2 from an SRS claiming Hermez's import: %v, want %v", err, ErrSRS)
	}
	if _, err := NewPhase2(f.path("rehearsal"), "test", SRS{Path: forged, SHA256: pin, Rehearsal: true}, f.circuits); err != nil {
		t.Fatalf("NewPhase2 of a rehearsal from it: %v", err)
	}

	// A build whose pin is not its own import of the file pinned: here the
	// toy file stands in for Hermez's.
	data := readFile(t, ptau)
	pinned, pinnedSRS := hermez, hermezSRS
	t.Cleanup(func() { hermez, hermezSRS = pinned, pinnedSRS })
	hermez, hermezSRS = Import{SHA256: sha256.Sum256(data), BLAKE2b: blake2b.Sum512(data), Contributions: 1}, [32]byte{1}
	out := f.path("broken.srs")
	if _, err := ImportPTAU(out, ptau, false); err == nil || !strings.Contains(err.Error(), "this build is broken") {
		t.Fatalf("an import that is not the pinned SRS: %v", err)
	}
	if _, err := os.Stat(out); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the refused import left %s: %v", out, err)
	}
}

// TestImportChecksThePowers: the import refuses, naming what is wrong, a
// file that is no .ptau of BN254 whole, and one whose powers are not those
// of one τ, α and β, as its last contribution names them; and writes
// nothing.
func TestImportChecksThePowers(t *testing.T) {
	var offSubgroup curve.G2Affine
	for u := uint64(1); ; u++ {
		var e curve.E2
		e.A0.SetUint64(u)
		if offSubgroup = curve.MapToCurve2(&e); offSubgroup.IsOnCurve() && !offSubgroup.IsInSubGroup() {
			break
		}
	}
	var one fp.Element
	one.SetOne()
	for _, c := range []struct {
		name string
		edit func(p *testptau.PTAU)
		raw  func(b []byte) []byte
		want string
	}{
		{name: "not a .ptau", raw: func(b []byte) []byte { b[0] = 'x'; return b }, want: "not a snarkjs .ptau"},
		{name: "cut short in its header", raw: func(b []byte) []byte { return b[:6] }, want: "not a snarkjs .ptau"},
		{name: "another version", raw: func(b []byte) []byte { b[4] = 2; return b }, want: "a .ptau of version 2"},
		{name: "fewer than 7 sections", raw: func(b []byte) []byte { b[8] = 6; return b }, want: "6 sections, fewer than the 7"},
		{name: "a section out of order", raw: func(b []byte) []byte { b[12] = 2; return b }, want: "section 2 where section 1 is"},
		{name: "a section past the end", raw: func(b []byte) []byte { return b[:len(b)-10] }, want: "says 64 bytes, and 54 are left"},
		{name: "a section cut short", raw: func(b []byte) []byte { b[8] = 9; return b }, want: "section 9 cut short"},
		{name: "bytes after the sections", raw: func(b []byte) []byte { return append(b, 1, 2, 3) }, want: "3 bytes after its sections"},
		{name: "a field of another size", edit: func(p *testptau.PTAU) { p.N8 = 48 }, want: "a field of 48 bytes"},
		{name: "another field", edit: func(p *testptau.PTAU) { p.Q = new(big.Int).Add(p.Q, big.NewInt(2)) }, want: "not BN254's"},
		{name: "a power of 0", edit: func(p *testptau.PTAU) { p.Power = 0 }, want: "a power of 0, not 1 to 28"},
		{name: "a power past 28", edit: func(p *testptau.PTAU) { p.Power = 29 }, want: "a power of 29, not 1 to 28"},
		{name: "a power its sections do not hold", edit: func(p *testptau.PTAU) { p.Power = 4 }, want: "not the 1984 of 2^4 powers"},
		{name: "no contributions", edit: func(p *testptau.PTAU) { p.Contributions = nil }, want: "no contributions"},
		{name: "a contributions section shorter than its count", edit: func(p *testptau.PTAU) { p.Section7 = []byte{1, 0, 0} }, want: "its contributions cut short"},
		{name: "a contribution missing", edit: func(p *testptau.PTAU) { p.Records = 3 }, want: "contribution 3 of 3 cut short"},
		{name: "a contribution's parameters cut short", edit: func(p *testptau.PTAU) { p.Contributions[1].ParamsLen = 6 }, want: "contribution 2 of 2 cut short"},
		{name: "bytes after the last contribution", edit: func(p *testptau.PTAU) { p.Records = 1 }, want: "bytes after its last contribution"},
		{name: "a coordinate not below the modulus", edit: func(p *testptau.PTAU) { p.TauG1[3].X = modulusWords }, want: "[τⁱ]₁, i = 3: a coordinate not below the field's modulus"},
		{name: "a coordinate above the modulus", edit: func(p *testptau.PTAU) {
			p.TauG2[1].Y.A1 = modulusWords
			p.TauG2[1].Y.A1[3]++
		}, want: "[τⁱ]₂, i = 1: a coordinate not below the field's modulus"},
		{name: "a point at infinity", edit: func(p *testptau.PTAU) { p.AlphaTau[2] = curve.G1Affine{} }, want: "[ατⁱ]₁, i = 2: the point at infinity"},
		{name: "a point off its curve", edit: func(p *testptau.PTAU) { p.BetaTau[1].Y.Add(&p.BetaTau[1].Y, &one) }, want: "[βτⁱ]₁, i = 1: not on the curve"},
		{name: "a point outside its subgroup", edit: func(p *testptau.PTAU) { p.TauG2[2] = offSubgroup }, want: "[τⁱ]₂, i = 2: not in the subgroup"},
		{name: "[β]₂ outside its subgroup", edit: func(p *testptau.PTAU) { p.BetaG2 = offSubgroup }, want: "[β]₂: not in the subgroup"},
		{name: "[τ⁰]₁ not the generator", edit: func(p *testptau.PTAU) { p.TauG1[0] = testptau.G1(big.NewInt(2)) }, want: "are not the generators"},
		{name: "[τ⁰]₂ not the generator", edit: func(p *testptau.PTAU) { p.TauG2[0] = testptau.G2(big.NewInt(2)) }, want: "are not the generators"},
		{name: "τ = 1", edit: func(p *testptau.PTAU) { *p = *testptau.New(3, 1, 11, 13, 2) }, want: "τ is 1"},
		{name: "a power of τ swapped", edit: func(p *testptau.PTAU) { p.TauG1[2], p.TauG1[3] = p.TauG1[3], p.TauG1[2] }, want: "not powers of one τ"},
		{name: "α's powers of another τ", edit: func(p *testptau.PTAU) { p.AlphaTau[4] = p.AlphaTau[5] }, want: "not powers of one τ"},
		{name: "another β in G2", edit: func(p *testptau.PTAU) {
			p.BetaG2 = testptau.G2(big.NewInt(14))
			p.Contributions[1].BetaG2 = p.BetaG2
		}, want: "[β]₂ is not the β of [β]₁"},
		{name: "powers not the last contribution's", edit: func(p *testptau.PTAU) { p.Contributions[1].Alpha = testptau.G1(big.NewInt(12)) }, want: "contribution 2, the last: its τ, α and β are not the file's powers'"},
		{name: "a last contribution's point off its curve", edit: func(p *testptau.PTAU) { p.Contributions[1].TauG1.Y.Add(&p.Contributions[1].TauG1.Y, &one) }, want: "contribution 2, the last: not on the curve"},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := testptau.New(3, 7, 11, 13, 2)
			if c.edit != nil {
				c.edit(p)
			}
			data := p.Bytes()
			if c.raw != nil {
				data = c.raw(data)
			}
			ptau := filepath.Join(t.TempDir(), "toy.ptau")
			if err := os.WriteFile(ptau, data, 0o644); err != nil {
				t.Fatal(err)
			}
			out := filepath.Join(t.TempDir(), "srs")
			_, err := ImportPTAU(out, ptau, true)
			if !errors.Is(err, ErrPTAU) || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("the import: %v, want %v: …%s", err, ErrPTAU, c.want)
			}
			if _, err := os.Stat(out); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("the refused import left %s: %v", out, err)
			}
		})
	}
	// The toy file the cases above edit is imported whole.
	if _, err := ImportPTAU(filepath.Join(t.TempDir(), "srs"), writePTAU(t, testptau.New(3, 7, 11, 13, 2)), true); err != nil {
		t.Fatalf("the toy file, unedited: %v", err)
	}
}

// TestSRSNamesItsImport: an SRS's origin is a Phase 1 sealed or a powers of
// tau imported, and nothing else; and an import of no contribution is none
// the import writes.
func TestSRSNamesItsImport(t *testing.T) {
	srs := filepath.Join(t.TempDir(), "srs")
	if _, err := ImportPTAU(srs, writePTAU(t, testptau.New(3, 7, 11, 13, 1)), true); err != nil {
		t.Fatal(err)
	}
	data := readFile(t, srs)
	originAt := len(magic) + 1 + 8 // after the header and the domain
	if data[originAt] != originImport {
		t.Fatalf("the origin at offset %d is %d, want %d: has the layout changed?", originAt, data[originAt], originImport)
	}
	data[originAt] = 3
	other := srs + "-origin-3"
	if err := os.WriteFile(other, data, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Inspect(other); !errors.Is(err, ErrFormat) || !strings.Contains(err.Error(), "neither a Phase 1 nor an import") {
		t.Errorf("an SRS of origin 3: %v, want %v", err, ErrFormat)
	}
	s, _, err := readSRS(srs)
	if err != nil {
		t.Fatal(err)
	}
	s.origin.Import.Contributions = 0
	var buf bytes.Buffer
	if err := write(&buf, KindSRS, s.encode); err != nil {
		t.Fatal(err)
	}
	none := srs + "-no-contributions"
	if err := os.WriteFile(none, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Inspect(none); !errors.Is(err, ErrFormat) || !strings.Contains(err.Error(), "of no contribution") {
		t.Errorf("an SRS imported from no contribution: %v, want %v", err, ErrFormat)
	}
}
