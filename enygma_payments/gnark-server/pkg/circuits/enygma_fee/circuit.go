package enygma_fee

import (
	"math/big"

	pos "enygma_payments/gnark-server/poseidon"
	utils "enygma_payments/gnark-server/utils"

	"github.com/consensys/gnark/frontend"
	"github.com/consensys/gnark/std/algebra/native/twistededwards"
)

// JubJubPrimeSubGroupStr is the Baby JubJub prime subgroup order.
const JubJubPrimeSubGroupStr = "2736030358979909402780800718157159386076813972158567259200215660948447373041"

type EnygmaFeeCircuitConfig struct {
	NCommitment int
}

// EnygmaFeeCircuit extends EnygmaCircuit with a public Fee signal and two
// aggregate public outputs that expose the conservation sums to the verifier.
//
// Signal layout (85 public slots; StatementLayout.TRANSFER_FEE_* is generated
// from this struct):
//
//	0–35  FingerPrintofSharedSecrets (6×6, row-major)
//	36–41 PublicKey           (×6)
//	42–53 PreviousCommit      (X,Y ×6)
//	54–65 TxCommit            (X,Y ×6)
//	66    BlockNumber
//	67–72 AnonymitySet        (×6)
//	73–78 MessageTags         (×6)
//	79    Nullifier
//	80    Fee                 (Enygma.sol's protocolFee)
//	81–82 SumTxCommit         (X,Y of Σ TxCommit + Fee·G, asserted (0,1))
//	83    SumTxValuesWithFee  (Σ(TxValues)+fee mod P)
//	84    DomainId
//
// Conservation is hard-asserted below: Σ(TxCommit) + Fee·G == (0,1) over all
// k slots, so transferWithFee applies all k slots and burns Fee from supply.
type EnygmaFeeCircuit struct {
	Config EnygmaFeeCircuitConfig

	// Public signals
	FingerPrintofSharedSecrets [][]frontend.Variable  `gnark:",public"` // k×k matrix: FingerPrint[i][senderCol] = Poseidon(SharedSecrets[i]); other cells free here, pinned on chain
	PublicKey                  []frontend.Variable    `gnark:",public"` // public keys for all participants
	PreviousCommit             [][2]frontend.Variable `gnark:",public"` // previous Pedersen commitments
	TxCommit                   [][2]frontend.Variable `gnark:",public"` // new Pedersen commitments for this tx
	BlockNumber                frontend.Variable      `gnark:",public"` // block number for randomness
	AnonymitySet               []frontend.Variable    `gnark:",public"` // participant indices (k-anonymity)
	MessageTags                []frontend.Variable    `gnark:",public"` // unique transaction tags
	Nullifier                  frontend.Variable      `gnark:",public"` // double-spend prevention
	Fee                        frontend.Variable      `gnark:",public"` // the protocol fee, burned on chain
	SumTxCommit                [2]frontend.Variable   `gnark:",public"` // Σ(TxCommit) + Fee·G, X,Y
	SumTxValuesWithFee         frontend.Variable      `gnark:",public"` // (Σ(TxValues)+fee) mod P
	// Fix L-01: chainId<<160 | contractAddress — see
	// enygma/circuit.go's DomainId field doc comment for the full
	// reasoning; identical here.
	DomainId frontend.Variable `gnark:",public"`

	// Private signals
	SenderId                  frontend.Variable   // sender index
	SharedSecrets             []frontend.Variable // shared secrets per participant
	SecretKey                 frontend.Variable   // sender's secret key
	PreviousSenderBalance     frontend.Variable   // sender's previous balance
	PreviousSenderRandomValue frontend.Variable   // sender's previous Pedersen blinding factor
	TxValues                  []frontend.Variable // per-participant value deltas (sender negative)
	TxRandomValues            []frontend.Variable // per-participant Pedersen blinding factors
	SenderTxValue             frontend.Variable   // total amount sender spends (dest + change + fee)
}

func (circuit *EnygmaFeeCircuit) Define(api frontend.API) error {
	k := circuit.Config.NCommitment
	JubJubPrimeSubGroup := frontend.Variable(JubJubPrimeSubGroupStr)

	///////////////////////////////////**///////////////////////////////////
	// Check if SenderId is in the anonymity set
	sumIsInK := frontend.Variable(0)
	for i := 0; i < k; i++ {
		isEqual := api.IsZero(api.Sub(circuit.AnonymitySet[i], circuit.SenderId))
		sumIsInK = api.Add(isEqual, sumIsInK)
	}
	api.AssertIsEqual(sumIsInK, 1)

	///////////////////////////////////**///////////////////////////////////
	// Check sender's TxValue matches SenderTxValue (negated mod P)
	selected_v := frontend.Variable(0)
	for i := 0; i < k; i++ {
		diff := api.Sub(circuit.SenderId, circuit.AnonymitySet[i])
		eq := api.IsZero(diff)
		selected_v = api.Add(selected_v, api.Mul(eq, circuit.TxValues[i]))
	}

	// selectedVBits stays at 252 bits: it's the sender's TxValues slot, the
	// mod-P NEGATIVE encoding (P - amount), which is legitimately close to
	// P (~251 bits) for any nonzero amount — narrowing it would reject
	// honest transfers. It needs no separate C-02 bound anyway: the
	// AssertIsEqual below pins it to expectedTxValueMod, which
	// ReduceModP (Fix C-01) already guarantees is < P.
	selectedVBits := api.ToBinary(selected_v, 252)
	// vBits: Fix C-02. SenderTxValue is a genuine monetary quantity (the
	// spend amount, always small and positive) that both feeds a Pedersen
	// scalar mult (via TxCommit, transitively) and was independently
	// range-checked here at 252 bits — the mismatch C-02 exploits, since
	// 252 bits admits values up to 2P and Com(b,r) == Com(b+kP,r). Bounded
	// to 64 bits: ample for any realistic amount, and 2^64 << P leaves no
	// room for a +P/+2P alias at all.
	vBits := api.ToBinary(circuit.SenderTxValue, 64)
	pDiffBits := api.ToBinary(JubJubPrimeSubGroup, 252)

	selectedVConstrained := api.FromBinary(selectedVBits...)
	vConstrained := api.FromBinary(vBits...)
	pDiffConstrained := api.FromBinary(pDiffBits...)

	// Sender absorbs fee: TxValues[sender] = (P - SenderTxValue - Fee) mod P
	expectedTxValue := api.Sub(api.Sub(pDiffConstrained, vConstrained), circuit.Fee)
	expectedTxValueMod := utils.ReduceModP(api, expectedTxValue) // Fix C-01
	api.AssertIsEqual(selectedVConstrained, expectedTxValueMod)

	///////////////////////////////////**///////////////////////////////////
	// Fix C-03: only the sender's own slot (selected_v, just constrained
	// above) had any bound on its magnitude. Every other TxValues[i] was
	// unconstrained except for the aggregate conservation identity below —
	// P − w (a debit of w) is a perfectly valid field element, so a prover
	// could credit an accomplice honestly at one slot and hide P − w at
	// another, debiting a victim who never consented. Range-check every
	// non-sender slot to 64 bits (same bound C-02 uses for every other
	// monetary quantity here) and assert the non-sender credits sum to
	// SenderTxValue as INTEGERS. The Fee term cancels symmetrically in this
	// circuit's conservation identity (sender's slot already absorbs it:
	// TxValues[sender] = P - SenderTxValue - Fee), so the target is
	// SenderTxValue here too, not SenderTxValue+Fee.
	sumNonSenderValues := frontend.Variable(0)
	for i := 0; i < k; i++ {
		isSenderSlot := api.IsZero(api.Sub(circuit.AnonymitySet[i], circuit.SenderId))
		nonSenderValue := api.Select(isSenderSlot, frontend.Variable(0), circuit.TxValues[i])
		nonSenderBits := api.ToBinary(nonSenderValue, 64)
		nonSenderConstrained := api.FromBinary(nonSenderBits...)
		sumNonSenderValues = api.Add(sumNonSenderValues, nonSenderConstrained)
	}
	api.AssertIsEqual(sumNonSenderValues, vConstrained)

	///////////////////////////////////**///////////////////////////////////
	// Check all commits lie on the Baby JubJub curve
	for i := 0; i < k; i++ {
		utils.AssertPointsIsOnCurve(api, circuit.PreviousCommit[i][0], circuit.PreviousCommit[i][1])
		utils.AssertPointsIsOnCurve(api, circuit.TxCommit[i][0], circuit.TxCommit[i][1])
	}

	///////////////////////////////////**///////////////////////////////////
	// Check knowledge of sender's shared secret
	selectedSecret := frontend.Variable(0)
	for i := 0; i < k; i++ {
		eq := api.IsZero(api.Sub(circuit.SenderId, circuit.AnonymitySet[i]))
		selectedSecret = api.Add(selectedSecret, api.Mul(eq, circuit.SharedSecrets[i]))
	}

	// Fix (nullifier canonicality): the blinding factor reaches a Pedersen
	// scalar multiplication, which only sees it mod P, but it used to reach
	// the Poseidon below as a raw field element. Every value r + k*P below Fr
	// (up to 8 of them) therefore opens the SAME on-chain commitment yet
	// produced a different secretRemain and nullifier, so one state had
	// several valid nullifiers. Hashing the reduced value makes the nullifier
	// a function of the commitment's actual opening. Honest blinding factors
	// are already < P, so honest nullifiers are unchanged.
	prevRCanonical := utils.ReduceModP(api, circuit.PreviousSenderRandomValue)
	secretSenderCalculated := pos.Poseidon(api, []frontend.Variable{prevRCanonical, circuit.SecretKey})
	secretRemain := utils.ReduceModP(api, secretSenderCalculated) // Fix C-01
	api.AssertIsEqual(secretRemain, selectedSecret)

	///////////////////////////////////**///////////////////////////////////
	// Check FingerPrintofSharedSecrets is well formed for the sender's
	// column, as the transfer circuit does (enygma/circuit.go):
	// FingerPrintofSharedSecrets[i][senderCol] = Poseidon(SharedSecrets[i])
	// for every i other than the sender. SharedSecrets[i] is what shifts
	// participant i's blinding factor below, and transferWithFee requires the
	// whole matrix to equal the fingerprints both parties of each pair
	// confirmed on chain, so a sender cannot make up the secret for another
	// participant and shift that participant's commitment by a blinding factor
	// only the sender knows. The off-diagonal cells outside the sender's column
	// are free here, and pinned by the contract.
	for i := 0; i < k; i++ {
		calculatedHash := pos.Poseidon(api, []frontend.Variable{circuit.SharedSecrets[i]})
		hashMod := utils.ReduceModP(api, calculatedHash) // Fix C-01

		isRowSender := api.IsZero(api.Sub(circuit.AnonymitySet[i], circuit.SenderId))

		for j := 0; j < k; j++ {
			isColSender := api.IsZero(api.Sub(circuit.AnonymitySet[j], circuit.SenderId))
			// Only 0 when both i and j are the sender's position.
			isNotDiagonal := api.Sub(1, api.Mul(isRowSender, isColSender))
			// If j is the sender's column and not the diagonal: FingerPrint[i][j] == hashMod.
			shouldCheck := api.Mul(isColSender, isNotDiagonal)
			diff := api.Sub(circuit.FingerPrintofSharedSecrets[i][j], hashMod)
			api.AssertIsEqual(api.Mul(shouldCheck, diff), 0)
		}
	}

	///////////////////////////////////**///////////////////////////////////
	// Check knowledge of secret key (generates sender's public key)
	selectedPK := frontend.Variable(0)
	for i := 0; i < k; i++ {
		diff := api.Sub(circuit.SenderId, circuit.AnonymitySet[i])
		eq := api.IsZero(diff)
		selectedPK = api.Add(selectedPK, api.Mul(eq, circuit.PublicKey[i]))
	}
	pk := pos.Poseidon(api, []frontend.Variable{circuit.SecretKey, circuit.SecretKey})
	pkMod := utils.ReduceModP(api, pk) // Fix C-01
	api.AssertIsEqual(selectedPK, pkMod)

	///////////////////////////////////**///////////////////////////////////
	// Check knowledge of sender's previous Pedersen commitment
	selectedPreviousCommitmentX := frontend.Variable(0)
	selectedPreviousCommitmentY := frontend.Variable(0)
	for i := 0; i < k; i++ {
		diff := api.Sub(circuit.SenderId, circuit.AnonymitySet[i])
		eq := api.IsZero(diff)
		selectedPreviousCommitmentX = api.Add(selectedPreviousCommitmentX, api.Mul(eq, circuit.PreviousCommit[i][0]))
		selectedPreviousCommitmentY = api.Add(selectedPreviousCommitmentY, api.Mul(eq, circuit.PreviousCommit[i][1]))
	}
	computedPreviousCommitment := utils.PedersenCommitment(api, circuit.PreviousSenderBalance, circuit.PreviousSenderRandomValue)
	api.AssertIsEqual(selectedPreviousCommitmentX, computedPreviousCommitment.X)
	api.AssertIsEqual(selectedPreviousCommitmentY, computedPreviousCommitment.Y)

	///////////////////////////////////**///////////////////////////////////
	// Nullifier: Poseidon(preimage, blockNumber), with preimage =
	// Poseidon(secretRemain, secretRemain) mod p computed here rather than
	// published, so no public signal recomputes the nullifier and picks out
	// the sender's slot. It is computed before the message tags and the
	// blinding factors because both derive their per-slot nonce from it.
	selectedPreImage := utils.ReduceModP(api, pos.Poseidon(api, []frontend.Variable{selectedSecret, selectedSecret}))
	computedNullifier := pos.Poseidon(api, []frontend.Variable{selectedPreImage, circuit.BlockNumber})
	api.AssertIsEqual(computedNullifier, circuit.Nullifier)

	///////////////////////////////////**///////////////////////////////////
	// Check message tags are well-formed: MessageTags[i] =
	// Poseidon(HashTag, SharedSecrets[i], perSlotNonce) with perSlotNonce =
	// Poseidon(Nullifier, Poseidon(SenderId, AnonymitySet[i])), as in the
	// transfer circuit (enygma/circuit.go, H-01). BlockNumber is the epoch
	// anchor, the same for every write of an epoch, and a pair of banks shares
	// one secret in both directions; the nullifier changes with every send,
	// and the ordered (SenderId, AnonymitySet[i]) pair differs by direction,
	// so no tag repeats across two transfers, whichever of a pair sends. A
	// receiver recomputes its tag from the public Nullifier and AnonymitySet.
	// The nonce is folded in with two chained 2-input Poseidon calls because
	// the Poseidon gadget takes at most 3 inputs per call.
	HashTag := pos.Poseidon(api, []frontend.Variable{12})
	for i := 0; i < k; i++ {
		directionTag := pos.Poseidon(api, []frontend.Variable{circuit.SenderId, circuit.AnonymitySet[i]})
		perSlotNonce := pos.Poseidon(api, []frontend.Variable{computedNullifier, directionTag})
		calculatedMessageTag := pos.Poseidon(api, []frontend.Variable{HashTag, circuit.SharedSecrets[i], perSlotNonce})
		calculatedMessageTagMod := utils.ReduceModP(api, calculatedMessageTag) // Fix C-01
		api.AssertIsEqual(circuit.MessageTags[i], calculatedMessageTagMod)
	}

	///////////////////////////////////**///////////////////////////////////
	// Aggregate 1: expose (Σ(TxValues) + fee) mod P as public output SumTxValuesWithFee.
	// The circuit does NOT assert a specific value — the verifier/contract does.
	//   off-chain fee model: SumTxValuesWithFee == PROTOCOL_FEE  (Σ(TxValues)==0)
	//   on-chain  fee model: SumTxValuesWithFee == 0             (Σ(TxValues)==−fee)
	sumX := frontend.Variable(0)
	for i := 0; i < k; i++ {
		sumX = api.Add(sumX, circuit.TxValues[i])
	}
	sumXWithFee := api.Add(sumX, circuit.Fee)
	sumXWithFeeMod := utils.ReduceModP(api, sumXWithFee) // Fix C-01
	api.AssertIsEqual(sumXWithFeeMod, circuit.SumTxValuesWithFee)

	// Aggregate 2: compute Σ(TxCommit) + fee·G and hard-assert == (0,1).
	// Sender's TxValue = -(amount+fee) ⟹ Σ(TxCommit) = (-fee)·G.
	// Adding fee·G gives 0·G = BJJ identity = (0,1).
	// The proof is unproducible if conservation is violated.
	txCommitSum := twistededwards.Point{
		X: circuit.TxCommit[0][0],
		Y: circuit.TxCommit[0][1],
	}
	for i := 1; i < k; i++ {
		pt := twistededwards.Point{
			X: circuit.TxCommit[i][0],
			Y: circuit.TxCommit[i][1],
		}
		txCommitSum = utils.PointAdd(api, txCommitSum, pt)
	}
	feeCommit := utils.ScalarMul(api, utils.G, circuit.Fee)
	txCommitSum = utils.PointAdd(api, txCommitSum, feeCommit)
	api.AssertIsEqual(txCommitSum.X, frontend.Variable(0))
	api.AssertIsEqual(txCommitSum.Y, frontend.Variable(1))
	api.AssertIsEqual(txCommitSum.X, circuit.SumTxCommit[0])
	api.AssertIsEqual(txCommitSum.Y, circuit.SumTxCommit[1])

	///////////////////////////////////**///////////////////////////////////
	// Range proof: previousBalance >= (senderTxValue + fee) >= 0.
	// Sender deducts (amount + fee) from commitment — must have sufficient balance.
	// Fix C-02: PreviousSenderBalance is the exact case the audit
	// demonstrated — it's passed directly into PedersenCommitment above
	// (utils.PedersenCommitment(api, circuit.PreviousSenderBalance, ...)),
	// the same wire, so a 252-bit bound here left claimed = real + P or
	// real + 2P satisfying both that commitment (periodic mod P) and this
	// solvency check with an inflated balance. 64 bits closes it the same
	// way as SenderTxValue above.
	previousVBits := api.ToBinary(circuit.PreviousSenderBalance, 64)
	previousVConstrained := api.FromBinary(previousVBits...)

	// Fix C-02: Fee is the same shape again — the same wire feeds
	// feeCommit := utils.ScalarMul(api, utils.G, circuit.Fee) above, so an
	// unbounded-past-P Fee was the mechanism C-02 absorbed C-07 through
	// (Fee = P - X flips a burn of Fee into a mint of X). Bounded to 64
	// bits like the other monetary quantities here.
	feeBits := api.ToBinary(circuit.Fee, 64)
	feeConstrained := api.FromBinary(feeBits...)

	// Total debit = transfer amount + protocol fee, each now bounded to 64
	// bits, so their sum fits in 65 without truncation — no need for the
	// original's 253-bit width, which reopened exactly the gap the two
	// operands were just closed against.
	totalDebit := api.Add(vConstrained, feeConstrained)
	totalDebitBits := api.ToBinary(totalDebit, 65)
	totalDebitConstrained := api.FromBinary(totalDebitBits...)

	// previousBalance >= totalDebit
	prevVGreaterEqualTotal := api.Cmp(previousVConstrained, totalDebitConstrained)
	api.AssertIsEqual(api.IsZero(api.Add(prevVGreaterEqualTotal, frontend.Variable(1))), frontend.Variable(0))

	// senderTxValue >= 0
	vGreaterEqualZero := api.Cmp(vConstrained, frontend.Variable(0))
	api.AssertIsEqual(api.IsZero(api.Add(vGreaterEqualZero, frontend.Variable(1))), frontend.Variable(0))

	///////////////////////////////////**///////////////////////////////////
	// Check each TxCommit is the correct Pedersen commitment
	for i := 0; i < k; i++ {
		computedPedersenCommitment := utils.PedersenCommitment(api, circuit.TxValues[i], circuit.TxRandomValues[i])
		api.AssertIsEqual(circuit.TxCommit[i][0], computedPedersenCommitment.X)
		api.AssertIsEqual(circuit.TxCommit[i][1], computedPedersenCommitment.Y)
	}

	///////////////////////////////////**///////////////////////////////////
	// Check random factors are well-formed, with the transfer circuit's
	// derivation (enygma/circuit.go, H-02): slot i's blinding hash is
	// Poseidon(HashRandom, SharedSecrets[i], perSlotNonce), perSlotNonce as
	// for the message tags above. A fresh nonce per transfer and direction
	// means the difference of one slot's commitment deltas across two
	// transfers keeps a blinding term, so it does not reduce to (v1 - v2)*G.
	calculatedRandomFactor := make([]frontend.Variable, k)
	receiverHashesModP := make([]frontend.Variable, k)
	sumOfReceiverHashes := frontend.Variable(0)

	HashRandom := pos.Poseidon(api, []frontend.Variable{21})

	for i := 0; i < k; i++ {
		randomDirectionTag := pos.Poseidon(api, []frontend.Variable{circuit.SenderId, circuit.AnonymitySet[i]})
		randomPerSlotNonce := pos.Poseidon(api, []frontend.Variable{computedNullifier, randomDirectionTag})
		RandomFactor := pos.Poseidon(api, []frontend.Variable{HashRandom, circuit.SharedSecrets[i], randomPerSlotNonce})
		hashModP := utils.ReduceModP(api, RandomFactor) // Fix C-01
		receiverHashesModP[i] = hashModP

		isSender := api.IsZero(api.Sub(circuit.AnonymitySet[i], circuit.SenderId))
		isReceiver := api.Sub(1, isSender)
		sumOfReceiverHashes = api.Add(sumOfReceiverHashes, api.Mul(isReceiver, hashModP))
	}

	senderRandomFactor := utils.ReduceModP(api, sumOfReceiverHashes) // Fix C-01

	for i := 0; i < k; i++ {
		isSender := api.IsZero(api.Sub(circuit.AnonymitySet[i], circuit.SenderId))
		receiverRandomFactor := api.Sub(JubJubPrimeSubGroup, receiverHashesModP[i])
		calculatedRandomFactor[i] = api.Select(isSender, senderRandomFactor, receiverRandomFactor)
	}
	for i := 0; i < k; i++ {
		api.AssertIsEqual(calculatedRandomFactor[i], circuit.TxRandomValues[i])
	}

	// Fix L-01: keep DomainId a genuinely constrained wire.
	api.AssertIsEqual(circuit.DomainId, circuit.DomainId)

	return nil
}

// EnygmaFeeRequest is the JSON body for POST /proof/enygma_fee.
// Fee is a non-negative decimal string (e.g. "1000000000000000" for 0.001 native token).
// Fix M-08 (remote panics): see the identical note on EnygmaRequest —
// these tags used to allow 1-6 elements while the handler always indexes
// [0..5]. len=6 (and dive,len=2 on the [2]string pairs) matches what the
// handler actually requires.
type EnygmaFeeRequest struct {
	FingerPrintofSharedSecrets [][]string  `json:"fingerprint_shared_secrets" binding:"required,len=6,dive,len=6"`
	PublicKey                  []string    `json:"public_keys" binding:"required,len=6"`
	PreviousCommit             [][2]string `json:"previous_commits" binding:"required,len=6,dive,len=2"`
	TxCommit                   [][2]string `json:"tx_commits" binding:"required,len=6,dive,len=2"`
	BlockNumber                string      `json:"block_number" binding:"required"`
	AnonymitySet               []string    `json:"anonymity_set" binding:"required,len=6"`
	MessageTags                []string    `json:"message_tags" binding:"required,len=6"`
	Nullifier                  string      `json:"nullifier" binding:"required"`
	Fee                        string      `json:"fee" binding:"required"`

	SenderID                  string   `json:"sender_id" binding:"required"`
	SharedSecrets             []string `json:"shared_secrets" binding:"required,len=6"`
	SecretKey                 string   `json:"secret_key" binding:"required"`
	PreviousSenderBalance     string   `json:"previous_sender_balance" binding:"required"`
	PreviousSenderRandomValue string   `json:"previous_sender_random_value" binding:"required"`
	TxValues                  []string `json:"tx_values" binding:"required,len=6"`
	TxRandomValues            []string `json:"tx_random_values" binding:"required,len=6"`
	SenderTxValue             string   `json:"sender_tx_value" binding:"required"`
	// Fix L-01: caller-supplied chainId<<160|contractAddress.
	DomainId string `json:"domain_id" binding:"required"`
}

type EnygmaFeeOutput struct {
	Proof        []*big.Int `json:"proof"`
	PublicSignal []*big.Int `json:"publicSignal"`
}
