package templates

import (
	"enygma_gnark_shared/valuebound"
	"enygma_retail_payments/gnark_circuits/primitives"
	"github.com/consensys/gnark/frontend"
)

// UsdrFeeCircuit is a second, independent relayer-fee asset: a 1-in/2-out
// circuit structurally identical to PaymentFeeCircuit's input/output note
// verification, but with two differences that give it its own identity:
//
//   - StTokenId is a PUBLIC signal here (private WtTokenId everywhere else
//     in this codebase). USDr is a single, fixed, known token — exactly like
//     making FeeAmount public was the core design decision for enygma_payments'
//     USDrCircuit, there is nothing to hide about USDr's token identity, and
//     making it public is what gives this circuit's statement a length distinct
//     from every other 1-in/2-out circuit's (see
//     Erc20CoinVault.checkReceiptConditions).
//   - The fee is PAID, not burned: output[0] is a real spendable note for the
//     relayer, constrained to StFee, unlike PaymentFeeCircuit's StFee (which
//     is simply subtracted from the conservation check with no matching
//     output commitment).
//
// Conservation law (nothing burned — all value accounted for in outputs):
//
//	Σ(valuesIn) == valOut[0] + valOut[1]
//
// Fee binding (links the public StFee to the relayer's private note amount):
//
//	WtValuesOut[0] == StFee
//
// Output layout:
//
//	[0] Relayer fee note — any pk_spend, amount == StFee (publicly verifiable)
//	[1] Sender's change  — constrained to senderPk
type UsdrFeeCircuit struct {
	Config PaymentCircuitConfig `gnark:"-"` // compile-time shape only; never a witness

	// --- public inputs ---
	StMessage         frontend.Variable   `gnark:",public"`
	StTreeNumbers     []frontend.Variable `gnark:",public"`
	StMerkleRoots     []frontend.Variable `gnark:",public"`
	StNullifiers      []frontend.Variable `gnark:",public"`
	StCommitmentsOut  []frontend.Variable `gnark:",public"` // length 2: [relayerFee, change]
	StContractAddress frontend.Variable   `gnark:",public"`
	StFee             frontend.Variable   `gnark:",public"` // relayer fee amount, publicly verifiable
	StTokenId         frontend.Variable   `gnark:",public"` // USDr's fixed token id — public, unlike WtTokenId elsewhere
	StCiphertextHash  frontend.Variable   `gnark:",public"` // the payment's note ciphertexts (see bindCiphertextHash)

	// --- private witnesses: inputs ---
	WtPrivateKeysIn []frontend.Variable
	WtValuesIn      []frontend.Variable
	WtSaltsIn       []frontend.Variable
	WtPathElements  [][]frontend.Variable
	WtPathIndices   []frontend.Variable

	// --- private witnesses: outputs (2 total) ---
	WtSpendPublicKeysOut []frontend.Variable // [relayerPk, senderPk]
	WtValuesOut          []frontend.Variable // [feeAmt, changeAmt]
	WtSaltsOut           []frontend.Variable // [saltFee, saltChange]
}

func (circuit *UsdrFeeCircuit) Define(api frontend.API) error {

	api.AssertIsEqual(circuit.StMessage, 0)

	senderPk := primitives.PublicKey(api, circuit.WtPrivateKeysIn[0])

	inputsTotal := frontend.Variable(0)
	outputsTotal := frontend.Variable(0)

	// --- verify input notes ---
	for i := 0; i < circuit.Config.TmNInputs; i++ {
		// Range check: 0 <= valueIn[i] < 10^36 (valuebound: fixed 120-bit width).
		valuebound.Assert(api, circuit.WtValuesIn[i])

		isZero := api.IsZero(circuit.WtValuesIn[i])
		enable := api.Sub(1, isZero)

		pkIn := primitives.PublicKey(api, circuit.WtPrivateKeysIn[i])

		if i > 0 {
			pkDiff := api.Sub(pkIn, senderPk)
			api.AssertIsEqual(api.Mul(pkDiff, enable), 0)
		}

		// The note's nullifier: Poseidon(sk, treeNumber*2^depth + pathIndex,
		// vault), binding StTreeNumbers. It must be the same formula as every
		// other circuit that spends from this vault (DvpInitiator,
		// DvpDestination): the vault records spends by nullifier value only, so
		// two formulas would give one note two unspent nullifiers and let it be
		// spent once through each. The vault is StContractAddress, which the
		// vault checks against its own address, so the same key and position in
		// two vaults give two unrelated nullifiers.
		nullifier := primitives.NullifierTree(api, circuit.WtPrivateKeysIn[i], circuit.StTreeNumbers[i], circuit.WtPathIndices[i], circuit.StContractAddress, circuit.Config.TmMerkleTreeDepth)
		nullifierDiff := api.Sub(nullifier, circuit.StNullifiers[i])
		api.AssertIsEqual(api.Mul(nullifierDiff, enable), 0)
		api.AssertIsEqual(api.Mul(circuit.StNullifiers[i], isZero), 0)

		commitment := primitives.Erc20CommitmentV2(api,
			pkIn,
			circuit.WtSaltsIn[i],
			circuit.WtValuesIn[i],
			circuit.StTokenId,
		)

		pathElements := make([]frontend.Variable, circuit.Config.TmMerkleTreeDepth)
		for j := 0; j < circuit.Config.TmMerkleTreeDepth; j++ {
			pathElements[j] = circuit.WtPathElements[i][j]
		}
		root := primitives.MerkleProof(api, commitment, circuit.WtPathIndices[i], pathElements)
		diff := api.Sub(circuit.StMerkleRoots[i], root)
		api.AssertIsEqual(api.Mul(diff, enable), 0)
		api.AssertIsEqual(api.Mul(circuit.StMerkleRoots[i], isZero), 0)

		inputsTotal = api.Add(inputsTotal, circuit.WtValuesIn[i])
	}

	// --- verify output notes ---
	for j := 0; j < circuit.Config.TmMOutputs; j++ {
		// Range check: 0 <= valueOut[j] < 10^36 (valuebound: fixed 120-bit width).
		valuebound.Assert(api, circuit.WtValuesOut[j])

		commitment := primitives.Erc20CommitmentV2(api,
			circuit.WtSpendPublicKeysOut[j],
			circuit.WtSaltsOut[j],
			circuit.WtValuesOut[j],
			circuit.StTokenId,
		)
		api.AssertIsEqual(commitment, circuit.StCommitmentsOut[j])

		// output[1] (sender's change) must be owned by sender.
		// output[0] = relayer fee note (any key, but amount == StFee below).
		if j == 1 {
			api.AssertIsEqual(circuit.WtSpendPublicKeysOut[j], senderPk)
		}

		outputsTotal = api.Add(outputsTotal, circuit.WtValuesOut[j])
	}

	// Conservation: both outputs sum to all inputs — nothing burned, unlike
	// PaymentFeeCircuit where StFee is subtracted with no matching output.
	api.AssertIsEqual(outputsTotal, inputsTotal)

	// Fee binding: relayer's note amount must equal the public StFee signal.
	api.AssertIsEqual(circuit.WtValuesOut[0], circuit.StFee)

	// The change note (output[1]) uses the recoverable salt.
	assertChangeSalt(api, circuit.WtPrivateKeysIn[0], circuit.StNullifiers[0], circuit.WtSaltsOut[1])

	// Bind StContractAddress (the vault address, checked on-chain against the
	// verifying vault): a public input that appears in no constraint is not
	// bound by the proof, so it would be free to rewrite.
	api.AssertIsDifferent(circuit.StContractAddress, 0)

	bindCiphertextHash(api, circuit.StCiphertextHash)

	return nil
}
