package templates

import (
	"enygma_dvp/gnark_circuits/primitives"
	"enygma_gnark_shared/valuebound"
	"github.com/consensys/gnark/frontend"
)

type DvPDestinationCircuitConfig struct {
	TmMerkleTreeDepth int
	// No value bound here: it is the fixed valuebound constant. A
	// frontend.Variable in this struct would compile as a prover-chosen witness.
}

// DvPDestinationCircuit proves Bob's side of a DvP (Delivery vs Payment) swap.
//
// Bob spends his current note (asset 2) and proves:
//  1. COMMIT_A — Alice's receiving commitment — correctly encodes Bob's asset.
//  2. COMMIT_B — Alice's delivery commitment to Bob — is computed from the same
//     parameters Alice used, binding StMessage to this specific swap.
//
// This is the key linking constraint of the protocol:
//
//	COMMIT_A = Poseidon4(spendPkAlice, saltA, valueIn, tokenIdIn)
//	COMMIT_B = Poseidon4(spendPkBob,   saltB,  valueAlice, tokenIdAlice)
//
// HIGH-3 fix: StMessage is constrained to equal COMMIT_B. Without this constraint,
// StMessage is an under-constrained public input — the prover can set it to any
// value, breaking the binding between this proof and the specific swap context.
// Constraining StMessage = COMMIT_B ensures each DvP-Destination proof is uniquely
// tied to one swap (the one where Alice delivers exactly the note encoded in COMMIT_B).
//
// Off-chain Bob decapsulates CTXT to recover ss_B, then derives:
//
//	saltA  = HKDF(ss_B, "Init Salt")  → WtSaltA
//	saltB  = HKDF(ss_B, "note salt")  → WtSaltB
//	encKey = HKDF(ss_B, "encryption key")
//
// Bob decrypts ENC_TX_DATA to get (tokenIdAlice, valueAlice) and verifies
// both COMMIT_B and COMMIT_A before submitting his proof.
//
// Public statement (9 elements):
//
//	[commitB, treeNum, root, nf_B, commitA, counterVault, deadline, groupId, vault]
//
// counterVault is the address of the vault Bob expects to be paid from: the one
// COMMIT_B is inserted into at settlement (see DvPInitiatorCircuit). Deadline
// and groupId are Bob's terms: EnygmaDvp settles the leg only up to its
// deadline (Unix seconds) and only in that group, so a leg Bob handed over for
// one swap cannot be settled after it. vault is the address of the vault Bob's
// input note is spent in, checked like the initiator's.
type DvPDestinationCircuit struct {
	Config DvPDestinationCircuitConfig `gnark:"-"` // compile-time shape only; never a witness

	// --- public inputs ---
	StMessage      frontend.Variable `gnark:",public"` // COMMIT_B — Alice's delivery commitment to Bob (HIGH-3: must equal computed commitB)
	StTreeNumber   frontend.Variable `gnark:",public"` // sub-tree index for Bob's input note
	StMerkleRoot   frontend.Variable `gnark:",public"` // Merkle root
	StNullifier    frontend.Variable `gnark:",public"` // nf_B = NullifierWithTree(sk_B, treeNum, leafIndex)
	StCommitA      frontend.Variable `gnark:",public"` // COMMIT_A from Alice's initiator proof
	StCounterVault frontend.Variable `gnark:",public"` // vault Bob must be paid from (COMMIT_B's vault)
	StDeadline     frontend.Variable `gnark:",public"` // Unix seconds: the last time the leg settles
	StGroupID      frontend.Variable `gnark:",public"` // group of Bob's input vault
	StVault        frontend.Variable `gnark:",public"` // vault Bob's input note is spent in

	// --- private witnesses: Bob's input note ---
	WtSpendKeyIn   frontend.Variable   // Bob's spend secret key
	WtValueIn      frontend.Variable   // amount_2 (Bob's asset)
	WtSaltIn       frontend.Variable   // saltBField of Bob's current note
	WtTokenIdIn    frontend.Variable   // token_id_2
	WtPathElements []frontend.Variable // Merkle path (TmMerkleTreeDepth elements)
	WtPathIndex    frontend.Variable   // leaf index in the tree

	// --- private witnesses: cross-commitment inputs ---
	WtSpendPkAlice frontend.Variable // Alice's spend public key
	WtSaltA        frontend.Variable // HKDF(ss_B, "Init Salt") — Bob derived this by decapsulating
	WtSaltB        frontend.Variable // HKDF(ss_B, "note salt") — used by Alice to build COMMIT_B
	WtValueAlice   frontend.Variable // amount_1 (Alice's asset — from ENC_TX_DATA decryption)
	WtTokenIdAlice frontend.Variable // token_id_1 (Alice's asset — from ENC_TX_DATA decryption)
}

func (circuit *DvPDestinationCircuit) Define(api frontend.API) error {
	// H-2 fix: amount range checks on all value witnesses.
	// Without these, a prover can set WtValueIn or WtValueAlice to a large BN254 field
	// element (≈2^254) that wraps during on-chain uint256 arithmetic, enabling vault
	// drain or permanently bricking the DvP flow for a token pair.
	// Both are bounded to 0 <= v < 10^36 at the fixed valuebound width.
	valuebound.Assert(api, circuit.WtValueIn)
	valuebound.Assert(api, circuit.WtValueAlice)

	// 1. Derive Bob's spend public key from his secret key.
	pkBob := primitives.PublicKey(api, circuit.WtSpendKeyIn)

	// 2. Nullifier: nf_B = Poseidon(sk_B, treeNumber*2^treeDepth + leafIndex).
	// StTreeNumber fix: the plain Nullifier(sk, pathIndex) formula left
	// StTreeNumber completely unconstrained — NullifierTree matches what
	// DvPDestinationProof already computes Go-side via
	// core.GetNullifierWithTree ("HIGH-1 fix"), which this circuit had
	// never actually enforced (this comment previously said
	// "NullifierWithTree" but the code called the plain, non-tree-aware
	// primitive — a stale doc/code mismatch, now fixed for real).
	nullifier := primitives.NullifierTree(api, circuit.WtSpendKeyIn, circuit.StTreeNumber, circuit.WtPathIndex, circuit.Config.TmMerkleTreeDepth)
	api.AssertIsEqual(nullifier, circuit.StNullifier)

	// 3. Input commitment: Poseidon4(pk_B, saltIn, valueIn, tokenIdIn).
	commitIn := primitives.Erc20CommitmentV2(api,
		pkBob,
		circuit.WtSaltIn,
		circuit.WtValueIn,
		circuit.WtTokenIdIn,
	)

	// 4. Merkle membership: commitIn is in the tree at WtPathIndex.
	pathElems := make([]frontend.Variable, circuit.Config.TmMerkleTreeDepth)
	for j := 0; j < circuit.Config.TmMerkleTreeDepth; j++ {
		pathElems[j] = circuit.WtPathElements[j]
	}
	root := primitives.MerkleProof(api, commitIn, circuit.WtPathIndex, pathElems)
	api.AssertIsEqual(root, circuit.StMerkleRoot)

	// 5. COMMIT_A: must encode the same amount and token that Bob is delivering.
	commitA := primitives.Erc20CommitmentV2(api,
		circuit.WtSpendPkAlice,
		circuit.WtSaltA,
		circuit.WtValueIn,
		circuit.WtTokenIdIn,
	)
	api.AssertIsEqual(commitA, circuit.StCommitA)

	// 6. COMMIT_B: Alice's delivery commitment to Bob — computed from Alice's asset values
	//    that Bob recovered from ENC_TX_DATA decryption.
	// HIGH-3 fix: StMessage must equal COMMIT_B to bind this proof to the specific swap.
	commitB := primitives.Erc20CommitmentV2(api,
		pkBob,
		circuit.WtSaltB,
		circuit.WtValueAlice,
		circuit.WtTokenIdAlice,
	)
	api.AssertIsEqual(circuit.StMessage, commitB)

	// 7. The expected counterparty vault must be set; this constraint is also
	// what binds StCounterVault to the proof (see DvPInitiatorCircuit).
	api.AssertIsDifferent(circuit.StCounterVault, 0)

	// 8. Range constraints bind the deadline and group to the proof, as in
	// DvPInitiatorCircuit; the contract checks them.
	api.ToBinary(circuit.StDeadline, 64)
	api.ToBinary(circuit.StGroupID, 64)

	// 9. The vault the input note is spent in must be set; this constraint
	// binds StVault to the proof.
	api.AssertIsDifferent(circuit.StVault, 0)

	return nil
}
