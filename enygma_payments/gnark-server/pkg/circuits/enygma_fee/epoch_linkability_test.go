package enygma_fee

// A chain observer sees the public signals of every transferWithFee call,
// and every write of an epoch names the same BlockNumber (the contract's
// epoch anchor). These tests build honest fee transfers that all name one
// anchor, keep the ones the circuit accepts, and then look at them as that
// observer, with no key:
//
//   - two transfers by one sender: a receiver slot's tag must not repeat, and
//     the difference of a slot's two commitment deltas must keep a blinding
//     term, so no table lookup gives the amounts;
//   - one transfer in each direction of a pair: the pair's tag must not
//     reappear at the other slot, and the blinding must not cancel either;
//   - one transfer by each of the six banks: the first sender's blinding
//     factor, and with it its next nullifier, must not return to a value it
//     already used.
//
// feeTransfer builds the witness with either derivation (per-slot nonce or
// the epoch anchor) and keeps the one the circuit accepts, so each test
// checks what the circuit as it stands lets an observer see.
//
//	CC=/usr/bin/clang go test ./pkg/circuits/enygma_fee -run 'TestFeeTransfers|TestFeeCircuit' -v

import (
	"math/big"
	"sync"
	"testing"

	utils "enygma_payments/gnark-server/utils"

	"github.com/consensys/gnark-crypto/ecc"
	"github.com/consensys/gnark/constraint"
	"github.com/consensys/gnark/constraint/solver"
	"github.com/consensys/gnark/frontend"
	"github.com/consensys/gnark/frontend/cs/r1cs"
	"github.com/iden3/go-iden3-crypto/babyjub"
)

// linkLedger is every bank's opening of its own balance commitment.
type linkLedger struct {
	bal []*big.Int
	r   []*big.Int
}

func newLinkLedger(balance int64) *linkLedger {
	st := &linkLedger{bal: make([]*big.Int, k), r: make([]*big.Int, k)}
	for i := 0; i < k; i++ {
		st.bal[i] = big.NewInt(balance)
		st.r[i] = big.NewInt(int64(67890 + 7*i))
	}
	return st
}

func linkSk(i int) *big.Int { return big.NewInt(int64(1000 + i)) }

// linkPairSecret is the secret banks i and j agreed: one value per pair,
// whichever of them sends (go_client/agreement keys it by min_max).
func linkPairSecret(i, j int) *big.Int {
	if i > j {
		i, j = j, i
	}
	return big.NewInt(int64(900000 + 100*i + j))
}

// linkTx is what a chain observer sees of one transferWithFee call, plus the
// witness and the blinding deltas the contract applies.
type linkTx struct {
	witness  *EnygmaFeeCircuit
	tags     []*big.Int
	txCommit [][2]*big.Int
	txRandom []*big.Int
	total    int64
	fee      int64
	sender   int
}

// buildLinkTx is the witness of one fee transfer by sender crediting
// credits[i] to slot i at epoch anchor block. epochTags and epochBlinding
// derive the tags and the blinding hashes from Poseidon(c, s_i, block)
// instead of Poseidon(c, s_i, perSlotNonce).
func buildLinkTx(t *testing.T, st *linkLedger, sender int, credits []int64, fee int64, block *big.Int, epochTags, epochBlinding bool) linkTx {
	t.Helper()
	sk := linkSk(sender)
	s := make([]*big.Int, k)
	anonymitySet := make([]*big.Int, k)
	for i := 0; i < k; i++ {
		anonymitySet[i] = big.NewInt(int64(i + 1))
		if i == sender {
			s[i] = fpReduce(fpHash(t, fpReduce(st.r[sender]), sk))
		} else {
			s[i] = linkPairSecret(sender, i)
		}
	}
	nullifier := fpHash(t, fpReduce(fpHash(t, s[sender], s[sender])), block)

	hashTag := fpHash(t, big.NewInt(12))
	hashRandom := fpHash(t, big.NewInt(21))
	tags := make([]*big.Int, k)
	rVals := make([]*big.Int, k)
	rSum := big.NewInt(0)
	for i := 0; i < k; i++ {
		nonce := fpPerSlotNonce(t, nullifier, anonymitySet[sender], anonymitySet[i])
		tagNonce, blindNonce := nonce, nonce
		if epochTags {
			tagNonce = block
		}
		if epochBlinding {
			blindNonce = block
		}
		tags[i] = fpReduce(fpHash(t, hashTag, s[i], tagNonce))
		rVals[i] = fpReduce(fpHash(t, hashRandom, s[i], blindNonce))
		if i != sender {
			rSum = fpReduce(new(big.Int).Add(rSum, rVals[i]))
		}
	}

	total := int64(0)
	for i, c := range credits {
		if i != sender {
			total += c
		}
	}

	w := createCircuitTemplate(DefaultConfig)
	tx := linkTx{witness: &w, tags: tags, txCommit: make([][2]*big.Int, k), txRandom: make([]*big.Int, k), total: total, fee: fee, sender: sender}
	for i := 0; i < k; i++ {
		var txValue *big.Int
		if i == sender {
			txValue = fpNeg(big.NewInt(total + fee))
			tx.txRandom[i] = rSum
		} else {
			txValue = big.NewInt(credits[i])
			tx.txRandom[i] = fpNeg(rVals[i])
		}
		prev := fpPedersen(st.bal[i], st.r[i])
		tx.txCommit[i] = fpPedersen(txValue, tx.txRandom[i])

		for j := 0; j < k; j++ {
			w.FingerPrintofSharedSecrets[i][j] = big.NewInt(0)
		}
		if i != sender {
			w.FingerPrintofSharedSecrets[i][sender] = fpReduce(fpHash(t, s[i]))
		}
		pkI := linkSk(i)
		w.PublicKey[i] = fpReduce(fpHash(t, pkI, pkI))
		w.PreviousCommit[i] = [2]frontend.Variable{prev[0], prev[1]}
		w.TxCommit[i] = [2]frontend.Variable{tx.txCommit[i][0], tx.txCommit[i][1]}
		w.AnonymitySet[i] = anonymitySet[i]
		w.MessageTags[i] = tags[i]
		w.SharedSecrets[i] = s[i]
		w.TxValues[i] = txValue
		w.TxRandomValues[i] = tx.txRandom[i]
	}
	w.BlockNumber = block
	w.Nullifier = nullifier
	w.Fee = big.NewInt(fee)
	w.SumTxCommit = [2]frontend.Variable{0, 1}
	w.SumTxValuesWithFee = 0
	w.DomainId = 1
	w.SenderId = anonymitySet[sender]
	w.SecretKey = sk
	w.PreviousSenderBalance = st.bal[sender]
	w.PreviousSenderRandomValue = st.r[sender]
	w.SenderTxValue = big.NewInt(total)
	return tx
}

var (
	linkCCSOnce sync.Once
	linkCCS     constraint.ConstraintSystem
	linkCCSErr  error
)

// linkSolve reports whether the circuit accepts w; the circuit is compiled once.
func linkSolve(t *testing.T, w *EnygmaFeeCircuit) error {
	t.Helper()
	linkCCSOnce.Do(func() {
		solver.RegisterHint(utils.ModHint)
		tmpl := createCircuitTemplate(DefaultConfig)
		linkCCS, linkCCSErr = frontend.Compile(ecc.BN254.ScalarField(), r1cs.NewBuilder, &tmpl)
	})
	if linkCCSErr != nil {
		t.Fatalf("compile: %v", linkCCSErr)
	}
	full, err := frontend.NewWitness(w, ecc.BN254.ScalarField())
	if err != nil {
		t.Fatalf("witness: %v", err)
	}
	return linkCCS.IsSolved(full)
}

// feeTransfer is the honest fee transfer the circuit accepts, under whichever
// tag and blinding derivation it accepts, applied to the ledger as
// Enygma.sol applies the commitment deltas.
func feeTransfer(t *testing.T, st *linkLedger, sender int, credits []int64, fee int64, block *big.Int) linkTx {
	t.Helper()
	for _, mode := range [][2]bool{{false, false}, {true, false}, {false, true}, {true, true}} {
		tx := buildLinkTx(t, st, sender, credits, fee, block, mode[0], mode[1])
		if linkSolve(t, tx.witness) != nil {
			continue
		}
		for i := 0; i < k; i++ {
			if i == sender {
				st.bal[i] = new(big.Int).Sub(st.bal[i], big.NewInt(tx.total+fee))
			} else {
				st.bal[i] = new(big.Int).Add(st.bal[i], big.NewInt(credits[i]))
			}
			st.r[i] = fpReduce(new(big.Int).Add(st.r[i], tx.txRandom[i]))
		}
		return tx
	}
	t.Fatalf("bank %d's honest fee transfer: the circuit accepts neither derivation", sender)
	return linkTx{}
}

// linkSub is a - b on BabyJubJub (the negative of (x, y) is (-x, y)).
func linkSub(a, b [2]*big.Int) *babyjub.Point {
	negB := &babyjub.Point{X: new(big.Int).Mod(new(big.Int).Neg(b[0]), ecc.BN254.ScalarField()), Y: b[1]}
	pa := &babyjub.Point{X: a[0], Y: a[1]}
	return babyjub.NewPoint().Projective().Add(pa.Projective(), negB.Projective()).Affine()
}

// linkSmallLog is the observer's table lookup: the d in [-limit, limit] with
// point == d*G, if there is one. No key is used.
func linkSmallLog(point *babyjub.Point, limit int64) (int64, bool) {
	if point.X.Sign() == 0 && point.Y.Cmp(big.NewInt(1)) == 0 {
		return 0, true
	}
	acc := babyjub.NewPoint()
	for d := int64(1); d <= limit; d++ {
		acc = babyjub.NewPoint().Projective().Add(acc.Projective(), utils.CircuitGBabyJub.Projective()).Affine()
		if acc.X.Cmp(point.X) == 0 && acc.Y.Cmp(point.Y) == 0 {
			return d, true
		}
		negX := new(big.Int).Mod(new(big.Int).Neg(acc.X), ecc.BN254.ScalarField())
		if negX.Cmp(point.X) == 0 && acc.Y.Cmp(point.Y) == 0 {
			return -d, true
		}
	}
	return 0, false
}

// Two fee transfers by one bank inside one epoch: no receiver tag repeats and
// no slot's delta difference is a small multiple of G.
func TestFeeTransfers_SameSenderOneEpochShareNoTagOrBlinding(t *testing.T) {
	st := newLinkLedger(0)
	st.bal[0] = big.NewInt(500)
	epoch := big.NewInt(3000)

	tx1 := feeTransfer(t, st, 0, []int64{0, 100, 0, 0, 0, 0}, 20, epoch)
	tx2 := feeTransfer(t, st, 0, []int64{0, 0, 55, 0, 0, 0}, 20, epoch)

	for i := 0; i < k; i++ {
		if tx1.tags[i].Cmp(tx2.tags[i]) == 0 {
			t.Errorf("slot %d: message tag repeats across two fee transfers of one epoch", i)
		}
	}
	for i := 1; i < k; i++ {
		if d, ok := linkSmallLog(linkSub(tx1.txCommit[i], tx2.txCommit[i]), 1000); ok {
			t.Errorf("slot %d: blinding cancels across two fee transfers of one epoch, delta1 - delta2 = %d*G", i, d)
		}
	}
}

// One fee transfer in each direction of a pair, inside one epoch: the pair's
// tag does not reappear at the other slot, and the blinding does not cancel
// across the two directions.
func TestFeeTransfers_BothDirectionsShareNoTagOrBlinding(t *testing.T) {
	st := newLinkLedger(0)
	st.bal[0] = big.NewInt(500)
	st.bal[1] = big.NewInt(300)
	epoch := big.NewInt(3000)

	tx1 := feeTransfer(t, st, 0, []int64{0, 100, 0, 0, 0, 0}, 20, epoch) // bank 0 -> bank 1
	tx2 := feeTransfer(t, st, 1, []int64{30, 0, 0, 0, 0, 0}, 20, epoch)  // bank 1 -> bank 0

	if tx1.tags[1].Cmp(tx2.tags[0]) == 0 {
		t.Error("the pair's message tag repeats across the two directions: it names both senders")
	}
	if d, ok := linkSmallLog(linkSub(tx1.txCommit[1], tx2.txCommit[0]), 1000); ok {
		t.Errorf("blinding cancels across the two directions, delta(0->1) - delta(1->0) = %d*G", d)
	}
}

// Bank 0 sends a fee transfer, then each other bank sends one, all naming one
// epoch anchor. Bank 0's blinding factor does not return to the value it sent
// from, so its next nullifier is not the one transferWithFee already consumed.
func TestFeeTransfers_FirstSenderNullifierStaysFresh(t *testing.T) {
	st := newLinkLedger(500)
	epoch := big.NewInt(3000)
	start0 := new(big.Int).Set(st.r[0])

	used := make(map[string]bool)
	for sender := 0; sender < k; sender++ {
		credits := make([]int64, k)
		credits[(sender+1)%k] = int64(10 + sender)
		tx := feeTransfer(t, st, sender, credits, 20, epoch)
		used[tx.witness.Nullifier.(*big.Int).String()] = true
	}
	if st.r[0].Cmp(start0) == 0 {
		t.Error("bank 0's blinding factor is back at the value it sent from")
	}
	credits := make([]int64, k)
	credits[2] = 1
	next := feeTransfer(t, st, 0, credits, 20, epoch)
	if used[next.witness.Nullifier.(*big.Int).String()] {
		t.Error("bank 0's next fee transfer reuses a nullifier transferWithFee already consumed")
	}
}

// The circuit rejects a fee transfer whose tags use the epoch anchor in place
// of the per-slot nonce, blinding derived as it requires.
func TestFeeCircuit_RejectsEpochConstantTags(t *testing.T) {
	st := newLinkLedger(500)
	tx := buildLinkTx(t, st, 0, []int64{0, 100, 0, 0, 0, 0}, 20, big.NewInt(3000), true, false)
	if linkSolve(t, tx.witness) == nil {
		t.Fatal("the fee circuit accepts epoch-constant message tags")
	}
}

// The circuit rejects a fee transfer whose blinding factors use the epoch
// anchor in place of the per-slot nonce, tags derived as it requires.
func TestFeeCircuit_RejectsEpochConstantBlinding(t *testing.T) {
	st := newLinkLedger(500)
	tx := buildLinkTx(t, st, 0, []int64{0, 100, 0, 0, 0, 0}, 20, big.NewInt(3000), false, true)
	if linkSolve(t, tx.witness) == nil {
		t.Fatal("the fee circuit accepts epoch-constant blinding factors")
	}
}
