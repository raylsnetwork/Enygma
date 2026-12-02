// Package testptau writes snarkjs powers of tau of a τ, α and β the test
// chooses, for the tests of the SRS's import: the file a snarkjs ceremony
// writes, but with its contributions' public keys and hashes zero, which
// the import does not read, since `snarkjs powersoftau verify` checks them.
package testptau

import (
	"bytes"
	"encoding/binary"
	"math/big"
	"os"

	curve "github.com/consensys/gnark-crypto/ecc/bn254"
	"github.com/consensys/gnark-crypto/ecc/bn254/fp"
	"github.com/consensys/gnark-crypto/ecc/bn254/fr"
)

// PTAU is a powers of tau as its file holds it, for a test to change before
// writing it.
type PTAU struct {
	N8            uint32 // the field's size in bytes: 32
	Q             *big.Int
	Power         uint32 // the file holds 2^Power powers of τ in G2
	TauG1         []curve.G1Affine
	TauG2         []curve.G2Affine
	AlphaTau      []curve.G1Affine
	BetaTau       []curve.G1Affine
	BetaG2        curve.G2Affine
	Contributions []Contribution
	// Records is the count of contributions the file gives, when not 0;
	// else len(Contributions).
	Records uint32
	// Section7, when not nil, is the contributions' section as given, in
	// place of the one Contributions and Records make.
	Section7 []byte
	// Trailing are sections after the seventh, as a prepared file's
	// Lagrange bases are, numbered from 12.
	Trailing [][]byte
}

// Contribution is one contribution's record: the powers it names.
type Contribution struct {
	TauG1       curve.G1Affine
	TauG2       curve.G2Affine
	Alpha, Beta curve.G1Affine
	BetaG2      curve.G2Affine
	Params      []byte
	// ParamsLen is the length the file gives Params, when not 0.
	ParamsLen uint32
}

// New is the powers of tau of τ, α and β for 2^power, as contributions
// contributions left them, the last naming its powers and each one before
// naming τ+i; and one trailing section, as in a prepared file.
func New(power uint32, tau, alpha, beta int64, contributions int) *PTAU {
	n := 1 << power
	p := &PTAU{N8: 32, Q: fp.Modulus(), Power: power, Trailing: [][]byte{make([]byte, 64)}}
	t := big.NewInt(tau)
	pow := big.NewInt(1)
	for i := range 2*n - 1 {
		p.TauG1 = append(p.TauG1, G1(pow))
		if i < n {
			p.TauG2 = append(p.TauG2, G2(pow))
			p.AlphaTau = append(p.AlphaTau, G1(mul(pow, alpha)))
			p.BetaTau = append(p.BetaTau, G1(mul(pow, beta)))
		}
		pow = mul(pow, tau)
	}
	p.BetaG2 = G2(big.NewInt(beta))
	for i := range contributions {
		last := i == contributions-1
		c := Contribution{TauG1: p.TauG1[1], TauG2: p.TauG2[1], Alpha: p.AlphaTau[0], Beta: p.BetaTau[0], BetaG2: p.BetaG2, Params: []byte{1, 3, 'a', 'b', 'c'}}
		if !last {
			earlier := new(big.Int).Add(t, big.NewInt(int64(contributions-1-i)))
			c.TauG1, c.TauG2 = G1(earlier), G2(earlier)
		}
		p.Contributions = append(p.Contributions, c)
	}
	return p
}

// G1 is [s]₁.
func G1(s *big.Int) (p curve.G1Affine) {
	p.ScalarMultiplicationBase(s)
	return p
}

// G2 is [s]₂.
func G2(s *big.Int) (p curve.G2Affine) {
	p.ScalarMultiplicationBase(s)
	return p
}

// mul is a·b, mod the order of the groups.
func mul(a *big.Int, b int64) *big.Int {
	m := new(big.Int).Mul(a, big.NewInt(b))
	return m.Mod(m, fr.Modulus())
}

// Bytes is the file, as snarkjs writes it.
func (p *PTAU) Bytes() []byte {
	var sections [][]byte
	header := new(bytes.Buffer)
	le(header, p.N8)
	q := p.Q.FillBytes(make([]byte, 32))
	for i := len(q) - 1; i >= 0; i-- {
		header.WriteByte(q[i])
	}
	le(header, p.Power, p.Power)
	sections = append(sections, header.Bytes(), g1s(p.TauG1), g2s(p.TauG2), g1s(p.AlphaTau), g1s(p.BetaTau), g2s([]curve.G2Affine{p.BetaG2}))
	records := new(bytes.Buffer)
	count := uint32(len(p.Contributions))
	if p.Records != 0 {
		count = p.Records
	}
	le(records, count)
	for _, c := range p.Contributions {
		records.Write(g1s([]curve.G1Affine{c.TauG1}))
		records.Write(g2s([]curve.G2Affine{c.TauG2}))
		records.Write(g1s([]curve.G1Affine{c.Alpha, c.Beta}))
		records.Write(g2s([]curve.G2Affine{c.BetaG2}))
		records.Write(make([]byte, 768+216+64)) // its public key, hash state and next challenge
		params := uint32(len(c.Params))
		if c.ParamsLen != 0 {
			params = c.ParamsLen
		}
		le(records, uint32(0), params)
		records.Write(c.Params)
	}
	if p.Section7 != nil {
		sections = append(sections, p.Section7)
	} else {
		sections = append(sections, records.Bytes())
	}
	sections = append(sections, p.Trailing...)
	out := new(bytes.Buffer)
	out.WriteString("ptau")
	le(out, uint32(1), uint32(len(sections)))
	for i, s := range sections {
		kind := uint32(i + 1)
		if i >= 7 {
			kind = uint32(12 + i - 7)
		}
		le(out, kind, uint64(len(s)))
		out.Write(s)
	}
	return out.Bytes()
}

// Write writes the file at path.
func (p *PTAU) Write(path string) error { return os.WriteFile(path, p.Bytes(), 0o644) }

func le(b *bytes.Buffer, vs ...any) {
	for _, v := range vs {
		_ = binary.Write(b, binary.LittleEndian, v)
	}
}

// element writes a coordinate as snarkjs does: its Montgomery form's
// words, little-endian, as fp.Element holds them.
func element(b *bytes.Buffer, z fp.Element) {
	for _, w := range z {
		le(b, w)
	}
}

func g1s(ps []curve.G1Affine) []byte {
	b := new(bytes.Buffer)
	for _, p := range ps {
		element(b, p.X)
		element(b, p.Y)
	}
	return b.Bytes()
}

func g2s(ps []curve.G2Affine) []byte {
	b := new(bytes.Buffer)
	for _, p := range ps {
		element(b, p.X.A0)
		element(b, p.X.A1)
		element(b, p.Y.A0)
		element(b, p.Y.A1)
	}
	return b.Bytes()
}
