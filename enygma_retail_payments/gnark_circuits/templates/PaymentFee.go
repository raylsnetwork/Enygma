package templates

import (
	"enygma_gnark_shared/valuebound"
	"enygma_retail_payments/gnark_circuits/primitives"
	"github.com/consensys/gnark/frontend"
)

// PaymentFeeCircuit is the fee-absorbed variant of the plain 1-in/2-out payment
// circuit: the protocol fee is deducted from the sender's input rather than
// paid out as a separate spendable note.
//
//   - StFee is a public signal — the chain can verify the exact fee Alice paid.
//   - Fee is NOT an output note; it is simply unaccounted-for value, absorbed
//     into the conservation check below (mirrors EnygmaDvp.paymentWithFee()).
//
// Conservation law (fee absorbed, not an output):
//
//	Σ(valuesIn) == valOut[0] + valOut[1] + StFee
//
// Output layout:
//
//	[0] Bob's payment  — no ownership constraint (any pk_spend)
//	[1] Alice's change — constrained to senderPk
type PaymentFeeCircuit struct {
	Config PaymentCircuitConfig `gnark:"-"` // compile-time shape only; never a witness

	// --- public inputs ---
	StMessage         frontend.Variable   `gnark:",public"`
	StTreeNumbers     []frontend.Variable `gnark:",public"`
	StMerkleRoots     []frontend.Variable `gnark:",public"`
	StNullifiers      []frontend.Variable `gnark:",public"`
	StCommitmentsOut  []frontend.Variable `gnark:",public"` // length 2: [bob, change]
	StContractAddress frontend.Variable   `gnark:",public"`
	StFee             frontend.Variable   `gnark:",public"` // protocol fee, publicly verifiable
	StCiphertextHash  frontend.Variable   `gnark:",public"` // the payment's note ciphertexts (see bindCiphertextHash)

	// --- private witnesses: inputs ---
	WtPrivateKeysIn []frontend.Variable
	WtValuesIn      []frontend.Variable
	WtSaltsIn       []frontend.Variable
	WtPathElements  [][]frontend.Variable
	WtPathIndices   []frontend.Variable

	WtTokenId frontend.Variable

	// --- private witnesses: outputs (2 total) ---
	WtSpendPublicKeysOut []frontend.Variable // [bobPk, alicePk]
	WtValuesOut          []frontend.Variable // [payAmt, changeAmt]
	WtSaltsOut           []frontend.Variable // [saltBob, saltChange]
}

func (circuit *PaymentFeeCircuit) Define(api frontend.API) error {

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
			circuit.WtTokenId,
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
			circuit.WtTokenId,
		)
		api.AssertIsEqual(commitment, circuit.StCommitmentsOut[j])

		// output[1] (Alice's change) must be owned by sender.
		// output[0] = Bob's payment (any key).
		if j == 1 {
			api.AssertIsEqual(circuit.WtSpendPublicKeysOut[j], senderPk)
		}

		outputsTotal = api.Add(outputsTotal, circuit.WtValuesOut[j])
	}

	// Conservation: outputs + fee must equal inputs — fee is absorbed, not an output.
	// StFee is public and is used only in the conservation equation below, which
	// holds in the field. Every input and output value is range-checked, but StFee
	// was not: a prover could pick StFee = Fr - d and satisfy
	// sum(out) + StFee == sum(in) (mod Fr) with outputs worth d more than the
	// inputs, creating value from nothing. Bound it like every note value: an
	// honest fee is part of an input note's value, so it is below 10^36.
	// (Same check as enygma_dvp's PaymentFee; the vault's MAX_FEE_AMOUNT bound
	// also enforces it on-chain.)
	valuebound.Assert(api, circuit.StFee)

	api.AssertIsEqual(api.Add(outputsTotal, circuit.StFee), inputsTotal)

	// The change note (output[1]) uses the recoverable salt.
	assertChangeSalt(api, circuit.WtPrivateKeysIn[0], circuit.StNullifiers[0], circuit.WtSaltsOut[1])

	// Bind StContractAddress (the vault address, checked on-chain against the
	// verifying vault): a public input that appears in no constraint is not
	// bound by the proof, so it would be free to rewrite.
	api.AssertIsDifferent(circuit.StContractAddress, 0)

	bindCiphertextHash(api, circuit.StCiphertextHash)

	return nil
}
