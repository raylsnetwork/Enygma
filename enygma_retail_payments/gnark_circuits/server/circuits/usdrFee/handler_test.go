package usdrFee

import (
	"math/big"
	"testing"

	"github.com/consensys/gnark/backend/groth16"

	ht "enygma_retail_payments/gnark_circuits/server/circuits/internal/handlertest"
	"enygma_retail_payments/gnark_circuits/templates"
)

// TestHandler_ReturnsTheProofsPublicWitness drives the usdrFee prove handler
// with throwaway keys: the public signals it returns must be the proof's own
// public witness, as many as its statement length, and the proof must verify
// against them.
func TestHandler_ReturnsTheProofsPublicWitness(t *testing.T) {
	pkPath, vkPath, vk := keys(t)
	c := usdrFeeCase(t, 555)
	proof, signals := ht.Post(t, NewHandler(pkPath, vkPath), c.Request)
	ht.AssertStatementLen(t, signals, templates.UsdrFeeStatementLayout())
	ht.AssertProvedWitness(t, c.Assignment, vk, proof, signals)
}

// TestHandler_ProvesConcurrentRequests sends distinct fee payments to one
// handler at once: each must come back proving its own.
func TestHandler_ProvesConcurrentRequests(t *testing.T) {
	pkPath, vkPath, vk := keys(t)
	var cases []ht.Case
	for salt := int64(1); salt <= 6; salt++ {
		cases = append(cases, usdrFeeCase(t, salt))
	}
	ht.AssertConcurrentProofs(t, NewHandler(pkPath, vkPath), vk, cases)
}

// TestHandler_ReportsItsStats checks the response's stats: the UsdrFee
// circuit, its constraint count, and its compile, prove and verify times.
func TestHandler_ReportsItsStats(t *testing.T) {
	pkPath, vkPath, _ := keys(t)
	empty := templates.NewUsdrFeeCircuit(templates.UsdrFeeConfig)
	ht.AssertStats(t, NewHandler(pkPath, vkPath), usdrFeeCase(t, 555).Request, "UsdrFee", &empty)
}

func keys(t *testing.T) (pkPath, vkPath string, vk groth16.VerifyingKey) {
	t.Helper()
	empty := templates.NewUsdrFeeCircuit(templates.UsdrFeeConfig)
	return ht.Keys(t, &empty)
}

// usdrFeeCase pays a 20 fee from a 100 note and 80 back as change,
// the fee note salted with salt0. The change note has the salt the circuit
// requires, so salt0 is what tells cases apart.
func usdrFeeCase(t *testing.T, salt0 int64) ht.Case {
	t.Helper()
	cfg := templates.UsdrFeeConfig
	in := ht.NewNote(t, 12345, 100, 3, cfg.TmMerkleTreeDepth, ht.Vault)
	fee := big.NewInt(20)
	values := []*big.Int{fee, big.NewInt(80)} // == 100
	pks := []*big.Int{ht.Hash(t, big.NewInt(31337)), in.Pk}
	salts := []*big.Int{big.NewInt(salt0), in.ChangeSalt}
	cmts := []*big.Int{
		ht.Commitment(t, pks[0], salts[0], values[0], in.TokenId),
		ht.Commitment(t, pks[1], salts[1], values[1], in.TokenId),
	}

	var path [templates.MerkleTreeDepth]string
	copy(path[:], ht.Strings(in.Siblings...))
	request := UsdrFeeRequest{
		StMessage:            "0",
		StTreeNumbers:        [1]string{"0"},
		StMerkleRoots:        [1]string{in.Root.String()},
		StNullifiers:         [1]string{in.Nullifier.String()},
		StCommitmentsOut:     [2]string(ht.Strings(cmts...)),
		StContractAddress:    ht.VaultHex,
		StCiphertextHash:     ht.CiphertextHashHex,
		StFee:                fee.String(),
		StTokenId:            in.TokenId.String(),
		WtPrivateKeysIn:      [1]string{in.Sk.String()},
		WtValuesIn:           [1]string{in.Value.String()},
		WtSaltsIn:            [1]string{in.Salt.String()},
		WtPathElements:       [1][templates.MerkleTreeDepth]string{path},
		WtPathIndices:        [1]string{"0"},
		WtSpendPublicKeysOut: [2]string(ht.Strings(pks...)),
		WtValuesOut:          [2]string(ht.Strings(values...)),
		WtSaltsOut:           [2]string(ht.Strings(salts...)),
	}

	w := templates.NewUsdrFeeCircuit(cfg)
	w.StMessage = 0
	w.StTreeNumbers[0], w.StMerkleRoots[0], w.StNullifiers[0] = 0, in.Root, in.Nullifier
	for i := range cmts {
		w.StCommitmentsOut[i] = cmts[i]
	}
	w.StContractAddress = ht.Vault
	w.StCiphertextHash = ht.CiphertextHash
	w.StFee = fee
	w.StTokenId = in.TokenId
	return ht.Case{Request: request, Assignment: &w}
}
