package test

import (
	"math/big"
	"testing"

	"github.com/consensys/gnark-crypto/ecc"
	"github.com/consensys/gnark/frontend"
	"github.com/consensys/gnark/test"
	"github.com/iden3/go-iden3-crypto/poseidon"

	"enygma_dvp/gnark_circuits/primitives"
	retail "enygma_retail_payments/gnark_circuits/primitives"
)

const nullifierTestDepth = 16

// nullifierCircuit computes a note's nullifier with enygma_dvp's primitive
// (the DvP circuits') and retail's (the Payment family's), and asserts both
// equal the public Nullifier.
type nullifierCircuit struct {
	Sk, Tree, Index, Vault frontend.Variable
	Nullifier              frontend.Variable `gnark:",public"`
}

func (c *nullifierCircuit) Define(api frontend.API) error {
	api.AssertIsEqual(primitives.NullifierTree(api, c.Sk, c.Tree, c.Index, c.Vault, nullifierTestDepth), c.Nullifier)
	api.AssertIsEqual(retail.NullifierTree(api, c.Sk, c.Tree, c.Index, c.Vault, nullifierTestDepth), c.Nullifier)
	return nil
}

func nullifierOf(t *testing.T, sk, tree, index, vault int64) *big.Int {
	t.Helper()
	globalIdx := new(big.Int).Add(new(big.Int).Lsh(big.NewInt(tree), nullifierTestDepth), big.NewInt(index))
	nf, err := poseidon.Hash([]*big.Int{big.NewInt(sk), globalIdx, big.NewInt(vault)})
	if err != nil {
		t.Fatal(err)
	}
	return nf
}

// One note has one nullifier whichever circuit family spends it: the DvP and
// the Payment-family primitives compute the same Poseidon(sk, tree*2^16 +
// index, vault). And the same key at the same position of two vaults has two
// nullifiers: a proof for vault A cannot publish vault B's, so a note planted
// at a victim's position in another vault does not mark the victim's spend.
func TestNullifierTree_OneFormulaThatNamesTheVault(t *testing.T) {
	const sk, tree, index, vaultA, vaultB = 12345, 3, 5, 0xA11CE, 0xB0B0
	nfA, nfB := nullifierOf(t, sk, tree, index, vaultA), nullifierOf(t, sk, tree, index, vaultB)
	if nfA.Cmp(nfB) == 0 {
		t.Fatal("one key at one position of two vaults has one nullifier")
	}
	for _, c := range []struct {
		name  string
		vault int64
		nf    *big.Int
		ok    bool
	}{
		{"vault A's note publishes vault A's nullifier", vaultA, nfA, true},
		{"vault B's note publishes vault B's nullifier", vaultB, nfB, true},
		{"vault A's note cannot publish vault B's nullifier", vaultA, nfB, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := &nullifierCircuit{Sk: sk, Tree: tree, Index: index, Vault: c.vault, Nullifier: c.nf}
			err := test.IsSolved(&nullifierCircuit{}, w, ecc.BN254.ScalarField())
			if c.ok && err != nil {
				t.Fatalf("not solved: %v", err)
			}
			if !c.ok && err == nil {
				t.Fatal("solved")
			}
		})
	}
}
