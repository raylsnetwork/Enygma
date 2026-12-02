package primitives

import (
	"math/big"

	pos "enygma_gnark_shared/poseidon"
	"github.com/consensys/gnark/frontend"
)

func Nullifier(api frontend.API, privateKey frontend.Variable, pathIndex frontend.Variable) frontend.Variable {
	return pos.Poseidon(api, []frontend.Variable{privateKey, pathIndex})
}

// globalIdx computes treeNumber*2^treeDepth + pathIndex — the same folding
// core.GetNullifierWithTree uses Go-side.
func globalIdx(api frontend.API, treeNumber, pathIndex frontend.Variable, treeDepth int) frontend.Variable {
	capacity := new(big.Int).Lsh(big.NewInt(1), uint(treeDepth))
	return api.Add(api.Mul(treeNumber, capacity), pathIndex)
}

// NullifierTree computes a tree- and vault-bound nullifier:
//
//	Poseidon(privateKey, treeNumber*2^treeDepth + pathIndex, vault)
//
// The one nullifier formula for every circuit that spends from a vault (the
// Payment family as well as the DvP circuits): the vault records spends by
// nullifier value only, so two formulas over the same commitment would give one
// note two unspent nullifiers and let it be spent once through each.
//
// The tree number keeps the same slot of two trees apart, and vault (the
// address of the vault the note is spent in, a public signal the vault checks
// against its own address) keeps the same position of two vaults apart: one
// key's notes at one position of two vaults have different nullifiers, so a
// spend in one vault cannot be matched to a spend in another. Matches
// core.GetNullifierWithTree's Go-side formula exactly.
func NullifierTree(api frontend.API, privateKey, treeNumber, pathIndex, vault frontend.Variable, treeDepth int) frontend.Variable {
	return pos.Poseidon(api, []frontend.Variable{privateKey, globalIdx(api, treeNumber, pathIndex, treeDepth), vault})
}
