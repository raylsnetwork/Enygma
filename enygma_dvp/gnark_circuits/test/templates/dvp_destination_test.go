// Tests for DvPDestinationCircuit's terms: the deadline and group the leg
// settles under, and the vault its note is spent in, are fixed by its proof.
package test

import (
	"math/big"
	"testing"

	"github.com/consensys/gnark-crypto/ecc"
	"github.com/consensys/gnark/backend/groth16"
	"github.com/consensys/gnark/frontend"
	"github.com/consensys/gnark/frontend/cs/r1cs"
	"github.com/consensys/gnark/test"
	"github.com/iden3/go-iden3-crypto/poseidon"

	"enygma_dvp/gnark_circuits/templates"
)

// buildValidDvpDestinationCircuit returns Bob's leg over his note at leaf 0
// of tree 0 of a depth-2 tree (dvpInitiatorTestDepth), answering a swap
// whose commitments it recomputes.
func buildValidDvpDestinationCircuit(t *testing.T) *templates.DvPDestinationCircuit {
	t.Helper()
	hash := func(xs ...*big.Int) *big.Int {
		h, err := poseidon.Hash(xs)
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	skBob, saltIn, valueIn, tokenIdIn := big.NewInt(222222), big.NewInt(4444), big.NewInt(1), big.NewInt(42)
	pkBob := hash(skBob)
	siblings := []*big.Int{big.NewInt(888), big.NewInt(999)}
	root := hash(pkBob, saltIn, valueIn, tokenIdIn)
	for _, sib := range siblings {
		root = hashLeftRight(root, sib)
	}
	pkAlice := hash(big.NewInt(111))
	saltA, saltB := big.NewInt(444), big.NewInt(333)
	valueAlice, tokenIdAlice := big.NewInt(100), big.NewInt(0)
	vault := new(big.Int).SetBytes([]byte{0x5e, 0x11, 0x0a, 0x7c, 0x09, 0xd1, 0x3b, 0x42})

	return &templates.DvPDestinationCircuit{
		Config: dvpDestinationTestConfig(),

		StMessage:      hash(pkBob, saltB, valueAlice, tokenIdAlice),
		StTreeNumber:   0,
		StMerkleRoot:   root,
		StNullifier:    hash(skBob, big.NewInt(0), vault), // globalIdx 0*4 + 0
		StCommitA:      hash(pkAlice, saltA, valueIn, tokenIdIn),
		StCounterVault: new(big.Int).SetBytes([]byte{0xa3, 0x4b, 0x0b, 0xb5, 0xf2, 0xd8, 0xc1, 0x67}),
		StDeadline:     uint64(1_800_000_000),
		StGroupID:      uint64(1),
		StVault:        vault,

		WtSpendKeyIn:   skBob,
		WtValueIn:      valueIn,
		WtSaltIn:       saltIn,
		WtTokenIdIn:    tokenIdIn,
		WtPathElements: []frontend.Variable{siblings[0], siblings[1]},
		WtPathIndex:    0,

		WtSpendPkAlice: pkAlice,
		WtSaltA:        saltA,
		WtSaltB:        saltB,
		WtValueAlice:   valueAlice,
		WtTokenIdAlice: tokenIdAlice,
	}
}

func dvpDestinationTestConfig() templates.DvPDestinationCircuitConfig {
	return templates.DvPDestinationCircuitConfig{TmMerkleTreeDepth: dvpInitiatorTestDepth}
}

func emptyDvpDestinationCircuit() *templates.DvPDestinationCircuit {
	cfg := dvpDestinationTestConfig()
	return &templates.DvPDestinationCircuit{
		Config:         cfg,
		WtPathElements: make([]frontend.Variable, cfg.TmMerkleTreeDepth),
	}
}

func TestDvpDestinationCircuit_ValidWitness_Succeeds(t *testing.T) {
	assert := test.NewAssert(t)
	assert.ProverSucceeded(emptyDvpDestinationCircuit(), buildValidDvpDestinationCircuit(t), test.WithCurves(ecc.BN254))
}

// TestDvpDestinationCircuit_ZeroVault_Fails: the vault the input note is
// spent in must be set.
func TestDvpDestinationCircuit_ZeroVault_Fails(t *testing.T) {
	assert := test.NewAssert(t)
	wc := buildValidDvpDestinationCircuit(t)
	wc.StVault = big.NewInt(0)
	assert.ProverFailed(emptyDvpDestinationCircuit(), wc, test.WithCurves(ecc.BN254))
}

// Each of the leg's terms is fixed by the original Groth16 proof, and the
// deadline and group fit the contract's uint64 reading of them.
func TestDvpDestinationCircuit_ProofBindsTerms(t *testing.T) {
	wc := buildValidDvpDestinationCircuit(t)
	// Let this test reach the verifier if a term loses all its constraints.
	ccs, err := frontend.Compile(ecc.BN254.ScalarField(), r1cs.NewBuilder, emptyDvpDestinationCircuit(), frontend.IgnoreUnconstrainedInputs())
	if err != nil {
		t.Fatal(err)
	}
	pk, vk, err := groth16.Setup(ccs)
	if err != nil {
		t.Fatal(err)
	}
	full, err := frontend.NewWitness(wc, ecc.BN254.ScalarField())
	if err != nil {
		t.Fatal(err)
	}
	proof, err := groth16.Prove(ccs, pk, full)
	if err != nil {
		t.Fatal(err)
	}
	honest, err := full.Public()
	if err != nil {
		t.Fatal(err)
	}
	if err := groth16.Verify(proof, vk, honest); err != nil {
		t.Fatalf("proof does not verify with its original public statement: %v", err)
	}

	outOfRange := new(big.Int).Lsh(big.NewInt(1), 64)
	for _, tc := range []struct {
		name   string
		change func(*templates.DvPDestinationCircuit)
	}{
		{"deadline exceeds uint64", func(c *templates.DvPDestinationCircuit) { c.StDeadline = outOfRange }},
		{"group exceeds uint64", func(c *templates.DvPDestinationCircuit) { c.StGroupID = outOfRange }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wide := *wc
			tc.change(&wide)
			witness, err := frontend.NewWitness(&wide, ecc.BN254.ScalarField())
			if err != nil {
				t.Fatal(err)
			}
			if err := ccs.IsSolved(witness); err == nil {
				t.Fatal("circuit accepted a term outside uint64")
			}
		})
	}

	for _, tc := range []struct {
		name   string
		change func(*templates.DvPDestinationCircuit)
	}{
		{"deadline", func(c *templates.DvPDestinationCircuit) { c.StDeadline = uint64(1_800_000_001) }},
		{"group", func(c *templates.DvPDestinationCircuit) { c.StGroupID = uint64(2) }},
		{"vault", func(c *templates.DvPDestinationCircuit) {
			c.StVault = new(big.Int).Add(wc.StVault.(*big.Int), big.NewInt(1))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			changed := *wc
			tc.change(&changed)
			public, err := frontend.NewWitness(&changed, ecc.BN254.ScalarField(), frontend.PublicOnly())
			if err != nil {
				t.Fatal(err)
			}
			if err := groth16.Verify(proof, vk, public); err == nil {
				t.Fatalf("proof verified with a different %s", tc.name)
			}
		})
	}
}
