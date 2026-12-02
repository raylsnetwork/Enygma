package ceremony

import (
	"crypto/sha256"
	"fmt"
	"io"
)

// CanonicalPhase2Start is the SHA-256 of state-0 computed from HermezSRS
// and the frozen retail and institutional payment circuits of the enygma phase.
func CanonicalPhase2Start() [32]byte {
	return [32]byte(mustHex("60b2726e4909d2d95ef3dba0524a4519dfe34cf60b8b62da4495e28d3e53f947"))
}

// Phase2Prefix retains the last decoded state of a chain verified from a
// trusted state-0 digest. It holds only public parameters.
type Phase2Prefix struct {
	genesis [32]byte
	state   *phase2State
	hash    [32]byte
}

func NewPhase2Prefix(genesis [32]byte) *Phase2Prefix {
	return &Phase2Prefix{genesis: genesis}
}

// NextIndex is the index the next state must have.
func (p *Phase2Prefix) NextIndex() uint32 {
	if p.state == nil {
		return 0
	}
	return p.state.index + 1
}

// Matches reports whether the exact bytes of the offered state were verified.
func (p *Phase2Prefix) Matches(input Info) bool {
	return p.state != nil && input.Kind == KindPhase2 && p.state.index == input.Index && p.hash == input.Hash
}

// Advance decodes and hashes the same bounded read, then checks the pinned
// start or every circuit's update on the previously verified state. A failure
// leaves the verified tip unchanged.
func (p *Phase2Prefix) Advance(r io.Reader, size int64) error {
	if size <= 0 {
		return fmt.Errorf("invalid Phase 2 state size %d", size)
	}
	h := sha256.New()
	b := &countingReader{r: io.LimitReader(r, size)}
	next := new(phase2State)
	if err := read(io.TeeReader(b, h), size, KindPhase2, next); err != nil {
		return err
	}
	if b.n != size || next.index != p.NextIndex() {
		return fmt.Errorf("expected state %d of %d bytes, read state %d of %d bytes", p.NextIndex(), size, next.index, b.n)
	}
	digest := [32]byte(h.Sum(nil))
	if p.state == nil {
		if digest != p.genesis {
			return fmt.Errorf("state-0 has sha256 %x, not the pinned Phase 2 start %x", digest, p.genesis)
		}
	} else if err := checkPhase2Step(p.state, next); err != nil {
		return fmt.Errorf("state-%d is not a valid contribution on the verified prefix: %w", next.index, err)
	}
	p.state, p.hash = next, digest
	return nil
}
