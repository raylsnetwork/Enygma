package templates

import (
	pos "enygma_gnark_shared/poseidon"
	"enygma_gnark_shared/valuebound"
	"enygma_retail_payments/gnark_circuits/primitives"
	"github.com/consensys/gnark/frontend"
)

// PaymentCircuitConfig holds the compile-time parameters for the Payment circuit.
// It holds Go ints only: the value bound is the fixed valuebound constant, not
// a field here, since gnark compiles a frontend.Variable in a circuit struct as
// a prover-chosen witness (circuitconfig.Check guards this in the tests).
type PaymentCircuitConfig struct {
	TmNInputs         int
	TmMOutputs        int
	TmMerkleTreeDepth int
}

type PaymentCircuit struct {
	Config PaymentCircuitConfig `gnark:"-"` // compile-time shape only; never a witness

	// --- public inputs (statement; layout derived in statement.go) ---
	StMessage         frontend.Variable   `gnark:",public"` // 0 = payment, MessageWithdraw = withdrawal
	StTreeNumbers     []frontend.Variable `gnark:",public"` // TmNInputs — sub-tree index per input
	StMerkleRoots     []frontend.Variable `gnark:",public"` // TmNInputs — Merkle root per input
	StNullifiers      []frontend.Variable `gnark:",public"` // TmNInputs — nf[i] = Poseidon(sk[i], leafIndex[i])
	StCommitmentsOut  []frontend.Variable `gnark:",public"` // TmMOutputs — output commitment per output
	StContractAddress frontend.Variable   `gnark:",public"` // vault contract address (uint160)
	StCiphertextHash  frontend.Variable   `gnark:",public"` // the payment's note ciphertexts (see bindCiphertextHash)

	// --- private witnesses: inputs ---
	WtPrivateKeysIn []frontend.Variable   // TmNInputs — sk_spend per input
	WtValuesIn      []frontend.Variable   // TmNInputs — amount per input
	WtSaltsIn       []frontend.Variable   // TmNInputs — saltIn[i] (from when Alice received this note)
	WtPathElements  [][]frontend.Variable // TmNInputs x TmMerkleTreeDepth
	WtPathIndices   []frontend.Variable   // TmNInputs — leaf position per input

	// Shared across all inputs and outputs (single token per proof)
	WtTokenId frontend.Variable

	// --- private witnesses: outputs ---
	WtSpendPublicKeysOut []frontend.Variable // TmMOutputs — pk_spend of each recipient
	WtValuesOut          []frontend.Variable // TmMOutputs — amount per output
	WtSaltsOut           []frontend.Variable // TmMOutputs — salt per output (HKDF-derived for output 0; Poseidon(sk, nullifier0) for the change, see assertChangeSalt)
}

// MessageWithdraw is the StMessage of a withdrawal proof. The Payment-family
// circuits accept StMessage 0, a payment (EnygmaDvp.payment, vault transfer),
// or MessageWithdraw, a withdrawal (Erc20CoinVault.partialWithdraw,
// partialWithdrawWithRelayerFee, withdrawV2). Each settlement function takes
// only its own value, so a withdrawal receipt cannot be settled as a payment
// (which would insert the withdrawal output as an unspendable note) or a
// payment as a withdrawal. Same value as enygma_dvp's templates and
// WITHDRAW_MESSAGE in enygma_dvp's IEnygmaDvp.sol.
const MessageWithdraw = 1

// assertPaymentMessage restricts StMessage to 0 or MessageWithdraw.
func assertPaymentMessage(api frontend.API, message frontend.Variable) {
	api.AssertIsEqual(api.Mul(message, api.Sub(message, MessageWithdraw)), 0)
}

// assertChangeSalt makes the change note (output[1]) of every Payment-family
// proof, a payment or a withdrawal, recoverable from the owner's key alone:
// the change salt must be Poseidon(sk, nullifier0), and input 0 must be a real
// note, so that nullifier0 is unique and on chain. The ciphertexts that go
// with a receipt are not bound by the proof: whoever settles the receipt first
// can drop or replace them, and the sender's own transaction then reverts
// although the input note is spent. With this rule the owner rebuilds the
// change note from public data instead (the spent nullifier, and the change
// value the owner chose); see core.ChangeSalt and core.ChangeNote. It applied
// to withdrawals only at first; a payment's change salt was random, so a
// wallet that lost it lost the change note.
func assertChangeSalt(api frontend.API, sk, nullifier0, changeSalt frontend.Variable) {
	api.AssertIsDifferent(nullifier0, 0)
	api.AssertIsEqual(changeSalt, pos.Poseidon(api, []frontend.Variable{sk, nullifier0}))
}

// bindCiphertextHash binds StCiphertextHash, the hash of the note ciphertexts
// a payment publishes (EnygmaDvp.payment's ctxt/encTxData, a vault
// transferV2's per-output ciphertexts), into the proof. The circuit cannot
// check the hash itself: the contract recomputes it from the ciphertexts it
// is given and compares it with this signal (CiphertextHash.sol). Before,
// the ciphertexts were plain call arguments, so whoever settled a receipt
// first, through any entry point, could publish other ciphertexts or none,
// and the recipient's scan never found the note.
//
// A public input that appears in no constraint is not bound by a Groth16
// proof (its verifying-key term is zero), so the signal is squared: a
// constraint that holds for every value, the hash of no ciphertexts and a
// withdrawal's unchecked value included.
func bindCiphertextHash(api frontend.API, h frontend.Variable) {
	api.AssertIsEqual(api.Mul(h, h), api.Mul(h, h))
}

func (circuit *PaymentCircuit) Define(api frontend.API) error {

	assertPaymentMessage(api, circuit.StMessage)

	// Change outputs (j >= 1) are constrained to use this key below.
	senderPk := primitives.PublicKey(api, circuit.WtPrivateKeysIn[0])

	inputsTotal := frontend.Variable(0)
	outputsTotal := frontend.Variable(0)

	// --- verify input notes ---
	for i := 0; i < circuit.Config.TmNInputs; i++ {
		// Range check: 0 <= valueIn[i] < 10^36 (valuebound: fixed 120-bit width).
		valuebound.Assert(api, circuit.WtValuesIn[i])

		// isZero/enable must be computed first — used by nullifier, Merkle, and ownership checks.
		isZero := api.IsZero(circuit.WtValuesIn[i])
		enable := api.Sub(1, isZero)

		// Derive pk_spend from sk_spend inside the circuit.
		pkIn := primitives.PublicKey(api, circuit.WtPrivateKeysIn[i])

		// Zero-value padding inputs are exempt — they may use any key.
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

		// Input commitment: Poseidon(pk[i], saltIn[i], valueIn[i], tokenId)
		commitment := primitives.Erc20CommitmentV2(api,
			pkIn,
			circuit.WtSaltsIn[i],
			circuit.WtValuesIn[i],
			circuit.WtTokenId,
		)

		// Merkle proof: enforce root match only when value > 0.
		// VULN-3 fix: zero-value inputs MUST have StMerkleRoots[i] = 0 so the on-chain
		// guard `if (root != 0)` correctly skips root validation and nullifier recording.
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

		// Output commitment: Poseidon(pkOut[j], saltOut[j], valueOut[j], tokenId)
		commitment := primitives.Erc20CommitmentV2(api,
			circuit.WtSpendPublicKeysOut[j],
			circuit.WtSaltsOut[j],
			circuit.WtValuesOut[j],
			circuit.WtTokenId,
		)
		api.AssertIsEqual(commitment, circuit.StCommitmentsOut[j])

		// Output 0 is the payment to the recipient — no ownership constraint.
		if j >= 1 {
			api.AssertIsEqual(circuit.WtSpendPublicKeysOut[j], senderPk)
		}

		outputsTotal = api.Add(outputsTotal, circuit.WtValuesOut[j])
	}

	// Conservation: total inputs must equal total outputs
	api.AssertIsEqual(outputsTotal, inputsTotal)

	assertChangeSalt(api, circuit.WtPrivateKeysIn[0], circuit.StNullifiers[0], circuit.WtSaltsOut[1])

	// Bind StContractAddress (the vault address, checked on-chain against the
	// verifying vault): a public input that appears in no constraint is not
	// bound by the proof, so it would be free to rewrite.
	api.AssertIsDifferent(circuit.StContractAddress, 0)

	bindCiphertextHash(api, circuit.StCiphertextHash)

	return nil
}
