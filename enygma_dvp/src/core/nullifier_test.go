package core

import (
	"math/big"
	"testing"

	"github.com/iden3/go-iden3-crypto/poseidon"
)

// A note's nullifier is Poseidon(sk, tree*2^depth + index, vault): the same
// key at the same position of two vaults gives two unrelated nullifiers, so
// a spend in one vault cannot be matched to a spend in another.
func TestGetNullifierWithTree_NamesTheVault(t *testing.T) {
	sk, tree, index := big.NewInt(12345), big.NewInt(3), big.NewInt(5)
	vaultA, vaultB := big.NewInt(0xA11CE), big.NewInt(0xB0B0)
	a, err := GetNullifierWithTree(sk, tree, index, vaultA, 16)
	if err != nil {
		t.Fatal(err)
	}
	b, err := GetNullifierWithTree(sk, tree, index, vaultB, 16)
	if err != nil {
		t.Fatal(err)
	}
	if a.Cmp(b) == 0 {
		t.Fatalf("one key at tree 3, leaf 5 of two vaults has one nullifier %s", a)
	}
	globalIdx := new(big.Int).Add(new(big.Int).Lsh(tree, 16), index)
	want, err := poseidon.Hash([]*big.Int{sk, globalIdx, vaultA})
	if err != nil {
		t.Fatal(err)
	}
	if a.Cmp(want) != 0 {
		t.Fatalf("nullifier %s, want Poseidon(sk, tree*2^16 + index, vault) %s", a, want)
	}
}

// A nullifier needs the vault the note is spent in: zero (or none) names no
// vault, and the circuits refuse it.
func TestGetNullifierWithTree_RefusesAZeroVault(t *testing.T) {
	for _, v := range []*big.Int{nil, big.NewInt(0)} {
		if nf, err := GetNullifierWithTree(big.NewInt(1), big.NewInt(0), big.NewInt(0), v, 16); err == nil {
			t.Errorf("vault %v gave nullifier %s", v, nf)
		}
	}
}
