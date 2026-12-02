package ceremony

import (
	"bufio"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math/big"
	"math/bits"
	"os"
	"runtime"
	"sync"

	curve "github.com/consensys/gnark-crypto/ecc/bn254"
	"github.com/consensys/gnark-crypto/ecc/bn254/fp"
	gcmpc "github.com/consensys/gnark-crypto/ecc/bn254/mpcsetup"
	"github.com/consensys/gnark/backend/groth16/bn254/mpcsetup"
	"golang.org/x/crypto/blake2b"
)

// Import is the public powers of tau an SRS was imported from (ADR 0010),
// as the SRS records it: the .ptau file's sha256, and its BLAKE2b-512, the
// digest snarkjs publishes for it; and the contributions the file records.
// The SRS's domain is the file's: 2^power powers of τ in G2.
type Import struct {
	SHA256        [32]byte
	BLAKE2b       [64]byte
	Contributions uint32
}

// Hermez is the powers of tau a ceremony's SRS is imported from (ADR 0010):
// powersOfTau28_hez_final_18.ptau, Hermez's 54 contributions and a beacon,
// prepared for 2^18. Its BLAKE2b is the one snarkjs's README gives beside
// the link to it. It returns a copy, so no caller can move the pin.
func Hermez() Import { return hermez }

// HermezSRS is the sha256 of the SRS ImportPTAU writes from Hermez's file:
// the same bytes on every import (ADR 0010), so every build knows the one
// SRS a production Phase 2 starts from, and takes no other, whatever an
// SRS says it was made from. It returns a copy, as Hermez does.
func HermezSRS() [32]byte { return hermezSRS }

var hermezSRS = [32]byte(mustHex("982e90fd0f409044177224475beda58bccafc278232e0083f432e41830ffcef9"))

var hermez = Import{
	SHA256:        [32]byte(mustHex("e970efa7774da80101e0ac336d083ef3339855c98112539338d706b2b89ac694")),
	BLAKE2b:       [64]byte(mustHex("7e6a9c2e5f05179ddfc923f38f917c9e6831d16922a902b0b4758b8e79c2ab8a81bb5f29952e16ee6c5067ed044d7857b5de120a90704c1d3b637fd94b95b13e")),
	Contributions: 55,
}

func mustHex(s string) []byte {
	b, err := hex.DecodeString(s)
	if err != nil {
		panic(err)
	}
	return b
}

// Origin is where an SRS's powers come from (audit H1): a Phase 1 of the
// ceremony's own, sealed (Phase1), or a public powers of tau, imported
// (Import, ADR 0010). An SRS has exactly one.
type Origin struct {
	Phase1 *Provenance
	Import *Import
}

// Rehearsal reports whether an SRS of this origin is fit for a rehearsal
// only: any but one imported from Hermez's file (ADR 0010). A Phase 1 of the
// ceremony's own is a rehearsal's, whatever its beacon.
func (o Origin) Rehearsal() bool { return o.Import == nil || *o.Import != hermez }

// encode writes the origin: a byte naming which, then it.
func (o Origin) encode(w io.Writer) error {
	if o.Import != nil {
		if err := put(w, originImport); err != nil {
			return err
		}
		return o.Import.encode(w)
	}
	if err := put(w, originPhase1); err != nil {
		return err
	}
	return o.Phase1.encode(w)
}

// decode reads an origin as encode wrote it.
func (o *Origin) decode(r *body) error {
	var which uint8
	if err := get(r, &which); err != nil {
		return err
	}
	switch which {
	case originPhase1:
		o.Phase1, o.Import = new(Provenance), nil
		return o.Phase1.decode(r)
	case originImport:
		o.Phase1, o.Import = nil, new(Import)
		return o.Import.decode(r)
	}
	return fmt.Errorf("%w: an SRS from neither a Phase 1 nor an import (origin %d)", ErrFormat, which)
}

// The byte that names an SRS's origin.
const (
	originPhase1 uint8 = 1
	originImport uint8 = 2
)

// encode writes the import: the file's sha256, its BLAKE2b, its count of
// contributions.
func (i *Import) encode(w io.Writer) error {
	return put(w, i.SHA256, i.BLAKE2b, i.Contributions)
}

// decode reads an import as encode wrote it. Its count is not of anything
// that follows, so it is read from r itself, not r.bounded().
func (i *Import) decode(r *body) error {
	if err := get(r, &i.SHA256, &i.BLAKE2b, &i.Contributions); err != nil {
		return err
	}
	if i.Contributions == 0 {
		return fmt.Errorf("%w: an SRS imported from a powers of tau of no contribution", ErrFormat)
	}
	return nil
}

// ErrPTAU is a powers of tau the import refuses: not a snarkjs .ptau of
// BN254 whose powers check, or, but in a rehearsal, not Hermez's.
var ErrPTAU = errors.New("not a powers of tau the SRS is imported from")

// ImportPTAU reads the snarkjs powers of tau at ptau and writes, at out, the
// SRS of its whole domain, with where it came from (ADR 0010). But in a
// rehearsal, it takes only Hermez's file. Before writing, it checks what
// any file must be to hold powers of one τ:
//   - a .ptau of BN254, its sections whole;
//   - every point canonical, on its curve, in its subgroup and not at
//     infinity; τ⁰ each group's generator, and τ¹ not;
//   - the powers of τ in G1 and G2, and α's and β's in G1, powers of one τ
//     (SameRatioMany), and β in G2 β in G1's;
//   - the powers its last contribution names.
//
// Nothing in a file shows that no one knows its τ: that is what its
// contributions are for, which `snarkjs powersoftau verify` checks, once,
// for the file pinned.
func ImportPTAU(out, ptau string, rehearsal bool) (Receipt, error) {
	p, err := readPTAU(ptau)
	if err != nil {
		return Receipt{}, fmt.Errorf("%w: %s: %v", ErrPTAU, ptau, err)
	}
	if !rehearsal && p.origin != hermez {
		return Receipt{}, fmt.Errorf("%w: %s has sha256 %x and BLAKE2b %x, and is not Hermez's powersOfTau28_hez_final_18.ptau, the one pinned (sha256 %x)",
			ErrPTAU, ptau, p.origin.SHA256, p.origin.BLAKE2b, hermez.SHA256)
	}
	commons, err := p.powers()
	if err != nil {
		return Receipt{}, fmt.Errorf("%w: %s: %v", ErrPTAU, ptau, err)
	}
	srs := &srsFile{n: p.n, origin: Origin{Import: &p.origin}, commons: *commons}
	// The pin and the import must agree: a build whose import of Hermez's
	// file gives another SRS would refuse every production Phase 2 on it.
	// Checked before anything is written, so no such file ever exists.
	if p.origin == hermez {
		sum := sha256.New()
		if err := write(sum, KindSRS, srs.encode); err != nil {
			return Receipt{}, err
		}
		if got := [32]byte(sum.Sum(nil)); got != hermezSRS {
			return Receipt{}, fmt.Errorf("this program imports Hermez's powers of tau as an SRS of sha256 %x, not the %x it pins: "+
				"this build is broken; nothing written", got, hermezSRS)
		}
	}
	h, err := create(out, KindSRS, srs.encode)
	return Receipt{Info: srs.info(h)}, err
}

// ptauFile is a .ptau as read: its digests and count of contributions, its
// domain, and its sections 2 to 7, as they are in the file.
type ptauFile struct {
	origin                                  Import
	n                                       uint64
	tauG1, tauG2, alphaTau, betaTau, betaG2 []byte
	contributions                           []byte
}

// The sizes of a point as snarkjs writes it, uncompressed: each coordinate
// 32 bytes, its Montgomery form's 64-bit words, little-endian.
const (
	g1Size = 2 * 32
	g2Size = 4 * 32
)

// readPTAU reads the .ptau at path in one pass, hashing it as it reads: its
// header, its sections 1 to 7, which snarkjs writes first and in order, and
// whatever sections follow (a prepared file's Lagrange bases), which it
// hashes and skips.
func readPTAU(path string) (*ptauFile, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	sum := sha256.New()
	long, _ := blake2b.New512(nil) // fails only for a key, and it has none
	r := &body{r: bufio.NewReaderSize(io.TeeReader(f, io.MultiWriter(sum, long)), 1<<20), left: st.Size()}
	var head [12]byte
	if _, err := r.Read(head[:]); err != nil || string(head[:4]) != "ptau" {
		return nil, errors.New("not a snarkjs .ptau")
	}
	if v := le32(head[4:]); v != 1 {
		return nil, fmt.Errorf("a .ptau of version %d, not 1", v)
	}
	sections := le32(head[8:])
	if sections < 7 {
		return nil, fmt.Errorf("%d sections, fewer than the 7 of a powers of tau", sections)
	}
	p := new(ptauFile)
	for i := uint32(1); i <= sections; i++ {
		var sh [12]byte
		if _, err := r.Read(sh[:]); err != nil {
			return nil, fmt.Errorf("section %d cut short", i)
		}
		kind, size := le32(sh[:]), binary.LittleEndian.Uint64(sh[4:])
		if size > uint64(r.left) {
			return nil, fmt.Errorf("section %d says %d bytes, and %d are left", kind, size, r.left)
		}
		if i > 7 {
			if _, err := io.CopyN(io.Discard, r, int64(size)); err != nil {
				return nil, fmt.Errorf("section %d cut short", kind)
			}
			continue
		}
		if kind != i {
			return nil, fmt.Errorf("section %d where section %d is: snarkjs writes 1 to 7 first, in order", kind, i)
		}
		if want := p.sectionSize(i); i != 7 && size != want {
			return nil, fmt.Errorf("section %d is %d bytes, not the %d of 2^%d powers", i, size, want, bits.TrailingZeros64(p.n))
		}
		b := make([]byte, size)
		if _, err := r.Read(b); err != nil {
			return nil, fmt.Errorf("section %d cut short", i)
		}
		switch i {
		case 1:
			if p.n, err = ptauDomain(b); err != nil {
				return nil, err
			}
		case 2:
			p.tauG1 = b
		case 3:
			p.tauG2 = b
		case 4:
			p.alphaTau = b
		case 5:
			p.betaTau = b
		case 6:
			p.betaG2 = b
		case 7:
			p.contributions = b
		}
	}
	if r.left != 0 {
		return nil, fmt.Errorf("%d bytes after its sections", r.left)
	}
	if p.origin.Contributions, err = contributionCount(p.contributions); err != nil {
		return nil, err
	}
	copy(p.origin.SHA256[:], sum.Sum(nil))
	copy(p.origin.BLAKE2b[:], long.Sum(nil))
	return p, nil
}

// sectionSize is the size section i must have for p's domain; section 7's,
// the contributions, is the file's to say.
func (p *ptauFile) sectionSize(i uint32) uint64 {
	switch i {
	case 1:
		return 4 + 32 + 4 + 4
	case 2:
		return (2*p.n - 1) * g1Size
	case 3:
		return p.n * g2Size
	case 4, 5:
		return p.n * g1Size
	case 6:
		return g2Size
	}
	return 0
}

// ptauDomain reads the header section: the field's size in bytes and its
// modulus, which must be BN254's base field; the power the file holds; and
// the power of the ceremony it was cut from. The domain is 2^power.
func ptauDomain(b []byte) (uint64, error) {
	if n8 := le32(b); n8 != 32 {
		return 0, fmt.Errorf("a field of %d bytes, not BN254's 32", n8)
	}
	q := new(big.Int).SetBytes(reversed(b[4:36]))
	if q.Cmp(fp.Modulus()) != 0 {
		return 0, fmt.Errorf("the field of modulus %d, not BN254's", q)
	}
	power := le32(b[36:])
	if power < 1 || power > 28 {
		return 0, fmt.Errorf("a power of %d, not 1 to 28", power)
	}
	return 1 << power, nil
}

// contributionCount counts the contributions section 7 records, which
// must be whole.
func contributionCount(b []byte) (uint32, error) {
	_, count, err := lastContribution(b)
	return count, err
}

// lastContribution returns the points the last contribution of section 7
// names, and the count of contributions. After the count, each is: its
// points, [τ]₁, [τ]₂, [α]₁, [β]₁ and [β]₂ (448 bytes); its public key
// (768); the hash state and next challenge snarkjs keeps (216 and 64); its
// type (4); and its parameters, after their length (4).
func lastContribution(b []byte) (points []byte, count uint32, err error) {
	const pointsSize = 3*g1Size + 2*g2Size
	const fixed = pointsSize + 768 + 216 + 64 + 4
	if len(b) < 4 {
		return nil, 0, errors.New("its contributions cut short")
	}
	count = le32(b)
	if count == 0 {
		return nil, 0, errors.New("no contributions")
	}
	at := 4
	for i := uint32(1); i <= count; i++ {
		if len(b)-at < fixed+4 {
			return nil, 0, fmt.Errorf("contribution %d of %d cut short", i, count)
		}
		points = b[at : at+pointsSize]
		at += fixed
		params := uint64(le32(b[at:]))
		at += 4
		if params > uint64(len(b)-at) {
			return nil, 0, fmt.Errorf("contribution %d of %d cut short", i, count)
		}
		at += int(params)
	}
	if at != len(b) {
		return nil, 0, fmt.Errorf("%d bytes after its last contribution", len(b)-at)
	}
	return points, count, nil
}

// powers decodes the file's powers and checks them, as ImportPTAU says, and
// returns them as gnark's SRS.
func (p *ptauFile) powers() (*mpcsetup.SrsCommons, error) {
	var c mpcsetup.SrsCommons
	var err error
	if c.G1.Tau, err = decodePoints(p.tauG1, g1Size, "[τⁱ]₁", g1Point); err != nil {
		return nil, err
	}
	if c.G2.Tau, err = decodePoints(p.tauG2, g2Size, "[τⁱ]₂", g2Point); err != nil {
		return nil, err
	}
	if c.G1.AlphaTau, err = decodePoints(p.alphaTau, g1Size, "[ατⁱ]₁", g1Point); err != nil {
		return nil, err
	}
	if c.G1.BetaTau, err = decodePoints(p.betaTau, g1Size, "[βτⁱ]₁", g1Point); err != nil {
		return nil, err
	}
	if c.G2.Beta, err = g2Point(p.betaG2); err != nil {
		return nil, fmt.Errorf("[β]₂: %v", err)
	}
	_, _, g1, g2 := curve.Generators()
	if !c.G1.Tau[0].Equal(&g1) || !c.G2.Tau[0].Equal(&g2) {
		return nil, errors.New("[τ⁰]₁ and [τ⁰]₂ are not the generators")
	}
	if c.G1.Tau[1].Equal(&g1) {
		return nil, errors.New("τ is 1")
	}
	if err := gcmpc.SameRatioMany(c.G1.Tau, c.G2.Tau, c.G1.AlphaTau, c.G1.BetaTau); err != nil {
		return nil, fmt.Errorf("the powers of τ, α and β are not powers of one τ: %v", err)
	}
	// e([β]₁, [1]₂) = e([1]₁, [β]₂): one β.
	var minusG1 curve.G1Affine
	minusG1.Neg(&g1)
	if ok, err := curve.PairingCheck([]curve.G1Affine{c.G1.BetaTau[0], minusG1}, []curve.G2Affine{g2, c.G2.Beta}); err != nil || !ok {
		return nil, errors.New("[β]₂ is not the β of [β]₁")
	}
	last, count, err := lastContribution(p.contributions)
	if err != nil {
		return nil, err
	}
	if err := namedBy(last, &c); err != nil {
		return nil, fmt.Errorf("contribution %d, the last: %v", count, err)
	}
	return &c, nil
}

// namedBy checks that c's powers are the ones a contribution names: [τ]₁,
// [τ]₂, [α]₁, [β]₁ and [β]₂.
func namedBy(points []byte, c *mpcsetup.SrsCommons) error {
	tau1, err1 := g1Point(points)
	tau2, err2 := g2Point(points[g1Size:])
	alpha, err3 := g1Point(points[g1Size+g2Size:])
	beta, err4 := g1Point(points[2*g1Size+g2Size:])
	beta2, err5 := g2Point(points[3*g1Size+g2Size:])
	if err := errors.Join(err1, err2, err3, err4, err5); err != nil {
		return err
	}
	if !tau1.Equal(&c.G1.Tau[1]) || !tau2.Equal(&c.G2.Tau[1]) || !alpha.Equal(&c.G1.AlphaTau[0]) || !beta.Equal(&c.G1.BetaTau[0]) || !beta2.Equal(&c.G2.Beta) {
		return errors.New("its τ, α and β are not the file's powers'")
	}
	return nil
}

// decodePoints decodes the points of b, size bytes each, checking each
// with decode, in a part per CPU; what names them in an error.
func decodePoints[P any](b []byte, size int, what string, decode func([]byte) (P, error)) ([]P, error) {
	out := make([]P, len(b)/size)
	parts := runtime.GOMAXPROCS(0)
	each := (len(out) + parts - 1) / parts
	errs := make([]error, parts)
	var wg sync.WaitGroup
	for part := range parts {
		lo, hi := min(part*each, len(out)), min((part+1)*each, len(out))
		wg.Go(func() {
			for i := lo; i < hi; i++ {
				var err error
				if out[i], err = decode(b[i*size:]); err != nil {
					errs[part] = fmt.Errorf("%s, i = %d: %v", what, i, err)
					return
				}
			}
		})
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

// g1Point decodes a point of G1 as snarkjs writes it, and checks it.
func g1Point(b []byte) (p curve.G1Affine, err error) {
	var x, y bool
	p.X, x = element(b[0:])
	p.Y, y = element(b[32:])
	return p, checkPoint(x && y, &p)
}

// g2Point decodes a point of G2 as snarkjs writes it, x's then y's
// coefficients in order, and checks it.
func g2Point(b []byte) (p curve.G2Affine, err error) {
	var x0, x1, y0, y1 bool
	p.X.A0, x0 = element(b[0:])
	p.X.A1, x1 = element(b[32:])
	p.Y.A0, y0 = element(b[64:])
	p.Y.A1, y1 = element(b[96:])
	return p, checkPoint(x0 && x1 && y0 && y1, &p)
}

// checkPoint refuses a point with a coordinate not below the modulus, at
// infinity, off its curve or outside its subgroup.
func checkPoint(canonical bool, p interface {
	IsInfinity() bool
	IsOnCurve() bool
	IsInSubGroup() bool
}) error {
	switch {
	case !canonical:
		return errors.New("a coordinate not below the field's modulus")
	case p.IsInfinity():
		return errors.New("the point at infinity")
	case !p.IsOnCurve():
		return errors.New("not on the curve")
	case !p.IsInSubGroup():
		return errors.New("not in the subgroup")
	}
	return nil
}

// element decodes a coordinate as snarkjs writes it, its Montgomery form's
// words, little-endian, which is how fp.Element holds them; and reports
// whether it is below the modulus, as gnark's arithmetic needs.
func element(b []byte) (z fp.Element, canonical bool) {
	for i := range z {
		z[i] = binary.LittleEndian.Uint64(b[8*i:])
	}
	for i := len(z) - 1; i >= 0; i-- {
		if z[i] != modulusWords[i] {
			return z, z[i] < modulusWords[i]
		}
	}
	return z, false
}

// modulusWords is BN254's base field modulus, in 64-bit words, least
// significant first.
var modulusWords = func() (w fp.Element) {
	b := fp.Modulus().FillBytes(make([]byte, 32))
	for i := range w {
		w[i] = binary.BigEndian.Uint64(b[32-8*(i+1):])
	}
	return w
}()

func le32(b []byte) uint32 { return binary.LittleEndian.Uint32(b) }

// reversed returns b's bytes in reverse order, in a new slice.
func reversed(b []byte) []byte {
	r := make([]byte, len(b))
	for i, c := range b {
		r[len(b)-1-i] = c
	}
	return r
}
