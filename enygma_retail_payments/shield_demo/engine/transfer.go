package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"

	"enygma_retail_payments/layout"
	tags "github.com/raylsnetwork/enygma_retail_payments/private_tags/src"
	rpcore "github.com/raylsnetwork/enygma_retail_payments/src/core"

	"github.com/ethereum/go-ethereum/common"
	ethtypes "github.com/ethereum/go-ethereum/core/types"
)

// ErrRefused marks a transfer refused before proving: nothing was proved and
// no transaction was sent.
var ErrRefused = errors.New("transfer refused")

// Transfer is one transfer between registered actors, by name.
type Transfer struct {
	From   string `json:"from"`
	To     string `json:"to"`
	Amount int64  `json:"amount"`
}

// defaultScript is the transfers between participants played after the
// fan-out of DefaultOptions' payouts. Each spends the payer's smallest note
// that covers it; the last, bigger than either of Diego's notes (60 and 100),
// merges them.
var defaultScript = []Transfer{
	{"Ana", "Bruno", 50},
	{"Elena", "Carla", 120},
	{"Carla", "Diego", 100},
	{"Bruno", "Felipe", 70},
	{"Felipe", "Ana", 30},
	{"Diego", "Elena", 150},
}

// channelWindowExpired reports whether err is the relayer's refusal of a
// channel payment because its block_n settlement window ran out before the
// relayer's pending-block simulation. The relayer sent no transaction, so
// the notes are free and the step can be retried with a fresh block_n.
func channelWindowExpired(err error) bool {
	var he *httpError
	return !errors.Is(err, errPending) && errors.As(err, &he) &&
		he.status >= 400 && he.status < 500 &&
		strings.Contains(he.msg, "ChannelPaymentOutsideWindow")
}

func refused(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrRefused, fmt.Sprintf(format, args...))
}

// smallestCovering returns the smallest available note holding at least
// amount, or nil if none does.
func (p purse) smallestCovering(amount *big.Int) *note {
	var best *note
	for _, n := range p.available() {
		if n.amount.Cmp(amount) >= 0 && (best == nil || n.amount.Cmp(best.amount) < 0) {
			best = n
		}
	}
	return best
}

// covers refuses an amount over owner's available notes in p: their
// balance less the notes in flight.
func (p purse) covers(owner, unit string, amount *big.Int) error {
	if free := total(p.available()); free.Cmp(amount) < 0 {
		if inFlight := new(big.Int).Sub(p.balance(), free); inFlight.Sign() > 0 {
			return refused("%s holds %s %s privately, %s of it in a payment still pending, cannot pay %s", owner, p.balance(), unit, inFlight, amount)
		}
		return refused("%s holds %s %s privately, cannot pay %s", owner, free, unit, amount)
	}
	return nil
}

// twoLargest returns the two largest available notes, largest first; b is
// nil if there are fewer than two.
func (p purse) twoLargest() (a, b *note) {
	for _, n := range p.available() {
		switch {
		case a == nil || n.amount.Cmp(a.amount) > 0:
			a, b = n, a
		case b == nil || n.amount.Cmp(b.amount) > 0:
			b = n
		}
	}
	return a, b
}

// spendable picks the single note owner spends to pay amount from p (the
// USDr fee leg spends one note): the smallest that covers it. It refuses an
// amount over owner's available notes, or bigger than every one of them.
func (p purse) spendable(owner, unit string, amount *big.Int) (*note, error) {
	if err := p.covers(owner, unit, amount); err != nil {
		return nil, err
	}
	n := p.smallestCovering(amount)
	if n == nil {
		return nil, refused("%s holds no single %s note of %s or more", owner, unit, amount)
	}
	return n, nil
}

// inputs picks the notes owner spends to pay amount from p: the smallest
// single note that covers it, or else their two largest notes, merged, of
// those not in flight. It refuses an amount over owner's available notes, or
// one even their two largest notes can't cover, since a transfer merges at
// most two notes.
func (p purse) inputs(owner, unit string, amount *big.Int) ([]*note, error) {
	if err := p.covers(owner, unit, amount); err != nil {
		return nil, err
	}
	if n := p.smallestCovering(amount); n != nil {
		return []*note{n}, nil
	}
	a, b := p.twoLargest()
	if b == nil || new(big.Int).Add(a.amount, b.amount).Cmp(amount) < 0 {
		return nil, refused("%s's two largest %s notes cannot cover %s (a transfer merges at most two notes)", owner, unit, amount)
	}
	return []*note{a, b}, nil
}

// total is the sum of notes' amounts.
func total(notes []*note) *big.Int {
	sum := new(big.Int)
	for _, n := range notes {
		sum.Add(sum, n.amount)
	}
	return sum
}

// amounts lists notes' amounts, e.g. "100 + 60".
func amounts(notes []*note) string {
	parts := make([]string, len(notes))
	for i, n := range notes {
		parts[i] = n.amount.String()
	}
	return strings.Join(parts, " + ")
}

// actorNamed returns the registered actor (the sender or a participant) named name.
func (e *Engine) actorNamed(name string) (*Actor, error) {
	for _, a := range e.registrable() {
		if a.Name == name {
			return a, nil
		}
	}
	return nil, refused("no sender or participant named %q", name)
}

// sent is a transfer as it settled, with what the UI shows about it.
type sent struct {
	Settlement
	change           *big.Int
	proveMs, relayMs int64
	tx               *relayTxResponse
	method           string
	// merged is set when the transfer merged two notes (Payment2in).
	merged bool
	// channel is, with tags on, the tag channel payment it settled as: the
	// block its tag is for, the tag, the sealed note and the payee's salt.
	channel *tags.ChannelPayment
	// proof and stmt are the main proof as the vault checked it, and res
	// the prover's whole result, from which its relay request is built.
	proof []string
	stmt  []*big.Int
	res   *rpcore.PaymentResult
	// relayReq is the relay request that settled it, as sent: a replay
	// sends it again.
	relayReq relayRequest
}

// send pays to amount through the relayer, change back to from: from's
// smallest note that covers it with a 1-in/2-out Payment transfer, or, if no
// single note does, their two largest notes merged with a 2-in/2-out
// Payment2in transfer. With payUsdrFee it also pays the relayer's USDr fee
// from from's USDr note in the same transaction, USDr change back to from.
// With tags on it is a channel payment (#451) over from's tag channel to
// to: tagged for the block after the head, its note sealed under that
// block's channel key, with no capsule, and the proof binds the block, the
// tag and the sealed note.
// Anything it can tell will fail — over balance, no two notes that cover it,
// no USDr for the fee — it refuses with ErrRefused before proving. It returns
// once the transfer is mined, so from's change notes are already in the trees.
// The vault, not the relayer's answer, decides whether the transfer
// settled: from's earlier payments still pending are settled from the
// chain first (checkSend), and a relay that fails is too (relayOutcome),
// so a payment settled by a copy of the relayer's transaction, or mined
// after the relayer stopped waiting, is recorded with its change, and its
// notes are not spent again.
func (e *Engine) send(ctx context.Context, s *step, from, to *Actor, amount *big.Int, payUsdrFee bool) (*sent, error) {
	ins, err := e.checkSend(ctx, s, from, to, amount, payUsdrFee)
	if err != nil {
		return nil, err
	}
	c := e.chain
	change := new(big.Int).Sub(total(ins), amount)

	tree, sizes, err := c.vaultTree(ctx, c.vaultAddr)
	if err != nil {
		return nil, err
	}
	var values, salts, treeNums []*big.Int
	var keys []rpcore.KeyPair
	var proofs []*rpcore.MerkleProof
	var proveDetails []HopDetail
	for _, n := range ins {
		proof, err := merkleProof(ctx, tree, c.vault, assetErc20, n.commitment)
		if err != nil {
			return nil, fmt.Errorf("merkle proof for %s's %s note: %w", from.Name, n.amount, err)
		}
		values, salts = append(values, n.amount), append(salts, n.salt)
		keys = append(keys, rpcore.KeyPair{PrivateKey: from.Spend.PrivateKey, PublicKey: from.Spend.PublicKey})
		proofs, treeNums = append(proofs, proof), append(treeNums, big.NewInt(int64(proof.TreeNumber)))
		proveDetails = append(proveDetails, merklePath(NodeVault, from.Name, proof))
	}
	s.log("key", "rebuilt the vault's Merkle trees from its LeafInserted events: tree %d, %d leaves, root 0x%s…", tree.TreeNumber(), len(tree.GetLeaves()), tree.Root().Text(16)[:12])

	fromNode := ActorNode(from.ID)
	circuit := "Payment"
	if len(ins) == 2 {
		circuit = "Payment2in"
	}
	if err := s.await(ctx, "prove", to.Name); err != nil {
		return nil, err
	}
	ch, err := e.prepareChannelPayment(ctx, from, to, amount)
	if err != nil {
		return nil, err
	}
	gnark, rec := rpcore.NewPaymentClient(e.cfg.GnarkURL), &recorder{}
	gnark.Client = rec.client(gnark.Client.Timeout)
	proveStart := time.Now()
	vaultField := new(big.Int).SetBytes(c.vaultAddr.Bytes())
	valuesOut, spendPks := []*big.Int{amount, change}, []*big.Int{to.Spend.PublicKey, from.Spend.PublicKey}
	var res *rpcore.PaymentResult
	if ch != nil {
		res, err = gnark.BoundChannelPaymentProof(vaultField, values, keys, salts, valuesOut, spendPks,
			rpcore.ChannelPaymentNote{Salt: ch.Salt, BlockNumber: ch.BlockNumber, Tag: ch.Tag, Ctxt: ch.Ctxt},
			merkleDepth, proofs, treeNums, tokenId)
	} else {
		res, err = gnark.BoundPaymentProof(vaultField, big.NewInt(0), values, keys, salts, valuesOut, spendPks,
			[][]byte{to.View.EncapsKey, from.View.EncapsKey}, merkleDepth, proofs, treeNums, tokenId)
	}
	proveTime := time.Since(proveStart)
	proveMs := proveTime.Milliseconds()
	if err != nil {
		s.hopFailed(fromNode, NodeGnark, "prove "+circuit, err)
		return nil, fmt.Errorf("prove payment: %w", err)
	}
	stmt := res.ContractStatement()
	nullifiersOffset, commitmentsOutOffset := layout.PaymentNullifiersOffset, layout.PaymentCommitmentsOutOffset
	if len(ins) == 2 {
		nullifiersOffset, commitmentsOutOffset = layout.Payment2inNullifiersOffset, layout.Payment2inCommitmentsOutOffset
	}
	// publicInputs also checks the statement's length.
	inputs, err := publicInputs(circuit, NodeVault, proofs[0].TreeNumber, stmt)
	if err != nil {
		return nil, err
	}
	nullifiers := make([]string, len(ins))
	for i := range ins {
		nullifiers[i] = "0x" + stmt[nullifiersOffset+i].Text(16)[:12] + "…"
	}
	// Payment 1 is the first spend of a run, so it carries the cards of the
	// Merkle path and the nullifier: a walkthrough's with their values (see
	// below), a full run's by name only. A full run has no hop for the proof
	// coming back, so its Merkle path card goes on the proof request.
	payment1 := s.id == "fanout_1"
	if s.gated {
		// A walkthrough's payment 1 shows what stays in the wallet beside
		// what goes on chain.
		proveDetails = append(proveDetails, witness(circuit, from, to, ins, proofs, amount, change, res))
	} else if payment1 {
		proveDetails = append(proveDetails, formulaNamed(FormulaMerklePath, NodeVault, proofs[0].TreeNumber))
	}
	// Payment 1's proof request also carries its value conservation card: a
	// walkthrough's with the amounts, checked against the Verifier, a full
	// run's by name only.
	if payment1 {
		d := formulaNamed(FormulaConservation, NodeVault, proofs[0].TreeNumber)
		if s.gated {
			if d, err = c.conservationFormula(ctx, e.cfg, from, to, ins, proofs[0].TreeNumber, amount, change, res); err != nil {
				return nil, err
			}
		}
		proveDetails = append(proveDetails, d)
	}
	// What the gnark server did: its stats, and a walkthrough's witness.
	wire := rec.exchange()
	proverDetail, err := prover(circuit, NodeVault, proofs[0].TreeNumber, wire, e.opts.Walkthrough)
	if err != nil {
		return nil, err
	}
	s.hop(fromNode, NodeGnark, "prove "+circuit, fmt.Sprintf("%d ms; spends %s's %s note(s)", proveMs, from.Name, amounts(ins)), append(proveDetails, inputs, proverDetail, wire)...)
	if s.gated {
		// One hop per click: the proof coming back is a click of its own.
		if err := s.await(ctx, "proof", to.Name); err != nil {
			return nil, err
		}
		// Its formulas: each spent note's path, hashed up to a root the
		// vault has had.
		var paths []HopDetail
		for _, p := range proofs {
			d, err := merklePathFormula(ctx, c.vault, NodeVault, from.Name, p, sizes[p.TreeNumber])
			if err != nil {
				return nil, err
			}
			paths = append(paths, d)
		}
		s.hop(NodeGnark, fromNode, "proof", fmt.Sprintf("%d proof elements and %d public inputs", len(res.Proof), len(stmt)), paths...)
	}
	if len(ins) == 2 {
		s.log("zk", "Payment2in proof in %d ms — merges %s's %s notes, nullifiers %s",
			proveMs, from.Name, amounts(ins), strings.Join(nullifiers, ", "))
	} else {
		s.log("zk", "Payment proof in %d ms — spends %s's %s note, nullifier %s", proveMs, from.Name, ins[0].amount, nullifiers[0])
	}

	var fee *usdrFeeLeg
	if payUsdrFee {
		// The fee's proof is a request of its own, a click of its own.
		if err := s.await(ctx, "fee", to.Name); err != nil {
			return nil, err
		}
		if fee, err = e.proveUsdrFee(ctx, from, stmt); err != nil {
			s.hopFailed(fromNode, NodeGnark, "prove UsdrFee", err)
			return nil, err
		}
		// Payment 1's fee proof carries its value conservation card, out₀
		// pinned to the public Fee: a walkthrough's with the amounts, checked
		// against the fee EnygmaDvp requires, a full run's by name only.
		feeDetails := []HopDetail{fee.path}
		if payment1 {
			d := formulaNamed(FormulaFeeConservation, NodeUsdrVault, fee.tree)
			if s.gated {
				if d, err = c.feeConservationFormula(from, fee); err != nil {
					return nil, err
				}
			}
			feeDetails = append(feeDetails, d)
		}
		proverDetail, err := prover("UsdrFee", NodeUsdrVault, fee.tree, fee.wire, e.opts.Walkthrough)
		if err != nil {
			return nil, err
		}
		feeDetails = append(feeDetails, fee.inputs, proverDetail, fee.wire)
		s.hop(fromNode, NodeGnark, "prove UsdrFee", fmt.Sprintf("%d ms; %s USDr fee note to the relayer", fee.proveTime.Milliseconds(), e.usdrFixedFee), feeDetails...)
		s.log("zk", "UsdrFee proof in %d ms — %s USDr fee note to the relayer, %s USDr change back to %s",
			fee.proveTime.Milliseconds(), e.usdrFixedFee, fee.change.amount, from.Name)
	}

	if err := s.await(ctx, "relay", to.Name); err != nil {
		return nil, err
	}
	req, err := newRelayRequest(res, ch, fee)
	if err != nil {
		return nil, err
	}
	// From here the request is out of the wallet's hands: whoever holds
	// it can settle it, whatever the relayer answers, so the payment is
	// pending, its notes in flight, until the vault shows its outcome.
	sentPay := &payment{ins: ins, trees: treeNums, change: change, fee: fee}
	for i := range ins {
		sentPay.nullifiers = append(sentPay.nullifiers, stmt[nullifiersOffset+i])
	}
	from.sendPayment(sentPay)
	relayStart := time.Now()
	tx, relayed, err := e.relayer.relay(ctx, req)
	relayTime := time.Since(relayStart)
	var receipt *ethtypes.Receipt
	byRelayer := err == nil
	if byRelayer {
		if receipt, err = c.client.TransactionReceipt(ctx, common.HexToHash(tx.TxHash)); err != nil {
			return nil, fmt.Errorf("receipt for %s: %w", tx.TxHash, err)
		}
		if receipt.Status != ethtypes.ReceiptStatusSuccessful {
			err := fmt.Errorf("payment %s reverted", tx.TxHash)
			s.hopFailed(NodeRelayer, NodeDvp, "settle", err)
			return nil, err
		}
	} else {
		// The relayer did not report the payment mined: the vault says
		// whether it settled all the same (a copy of the relayer's
		// transaction landed first, or it was mined after the relayer's
		// wait, or the answer was lost).
		relayErr := err
		if receipt, err = e.relayOutcome(ctx, from, sentPay, relayErr); err != nil {
			if ch != nil && channelWindowExpired(err) {
				from.dropPayment(sentPay)
				err = fmt.Errorf("the channel payment's %d-block settlement window ran out before the relayer could submit it; nothing was spent, so retry the step", tags.ChannelPaymentWindow)
			}
			s.hopFailed(fromNode, NodeRelayer, "relay", err)
			return nil, err
		}
		tx = &relayTxResponse{TxHash: receipt.TxHash.Hex(), BlockNumber: receipt.BlockNumber.Uint64(), GasUsed: receipt.GasUsed}
		s.log("chain", "the relayer answered %v; the vault shows the payment settled in tx %s… (block %d)", relayErr, tx.TxHash[:10], tx.BlockNumber)
	}
	// The transfer settled: its times go into the run's totals.
	e.proving += proveTime
	if fee != nil {
		e.proving += fee.proveTime
	}
	e.relaying += relayTime
	relayMs := relayTime.Milliseconds()

	changeNote, feeSettled, err := e.recordSettled(ctx, from, sentPay, receipt)
	if err != nil {
		return nil, err
	}

	out := &sent{
		Settlement: Settlement{From: from.Name, To: to.Name, Amount: amount, TxHash: common.HexToHash(tx.TxHash)},
		change:     change, proveMs: proveMs, relayMs: relayMs, tx: tx, method: "payment", merged: len(ins) == 2,
		channel: ch, proof: res.Proof, stmt: stmt, res: res, relayReq: req,
	}
	if ch != nil {
		out.TagBlock = ch.BlockNumber
		out.method = "channelPayment"
	}
	if fee != nil {
		switch {
		case feeSettled:
			out.UsdrFeeNote = fee.feeNote
			out.method += "WithUsdrFee"
		case byRelayer:
			return nil, fmt.Errorf("%sWithUsdrFee %s did not insert the relayer's fee note and %s's USDr change", out.method, tx.TxHash, from.Name)
		default:
			// A copy of the main leg alone settled the payment: the fee
			// leg did not settle, and from keeps their USDr note.
			s.log("chain", "the payment settled without its USDr fee leg: %s keeps their %s USDr note", from.Name, fee.in.amount)
			fee = nil
		}
	}
	relayDetails := []HopDetail{relayed}
	relaySays := fmt.Sprintf("the relayer, not %s, submits the transaction", from.Name)
	if ch != nil {
		relaySays = fmt.Sprintf("one payload: the proof, a tag only %s can recognise and the note sealed for them; the relayer, not %s, submits it", to.Name, from.Name)
		// Payment 1's tag, the first on the Sender's tag channel to its
		// payee, carries the tag card: a walkthrough's with its values,
		// checked against the tag its ChannelPayment event logged, a full
		// run's by name only.
		if payment1 && e.carriesTagChannelCards(from, to) {
			d := formulaNamed(FormulaTag, NodeDvp, 0)
			if s.gated {
				if d, err = c.tagFormula(from, to, from.tags.out[to], ch, receipt); err != nil {
					return nil, err
				}
			}
			relayDetails = append(relayDetails, d)
		}
	}
	s.hop(fromNode, NodeRelayer, "relay", relaySays, relayDetails...)
	if err := s.await(ctx, "settle", to.Name); err != nil {
		return nil, err
	}
	settled := "the payment"
	if fee != nil {
		settled = "the payment and the USDr fee in one transaction"
	}
	settleDetails := []HopDetail{settleChecks(circuit, NodeVault, stmt, out.TxHash)}
	if fee != nil {
		settleDetails = append(settleDetails, settleChecks("UsdrFee", NodeUsdrVault, fee.statement, out.TxHash))
	}
	if s.gated {
		// A walkthrough's payment 1 shows each nullifier the vault just
		// published as the spend key and the note's position hash to it.
		for i, p := range proofs {
			d, err := nullifierFormula(from.Spend.PrivateKey, NodeVault, c.vaultAddr, p, i, receipt)
			if err != nil {
				return nil, err
			}
			settleDetails = append(settleDetails, d)
		}
	} else if payment1 {
		settleDetails = append(settleDetails, formulaNamed(FormulaNullifier, NodeVault, proofs[0].TreeNumber))
	}
	// Payment 1's settlement also carries its Groth16 card: a walkthrough's
	// with the proof and public inputs the vault just verified, checked
	// with the Verifier's verifyProof, a full run's by name only.
	if payment1 {
		d := formulaNamed(FormulaGroth16, NodeVault, proofs[0].TreeNumber)
		if s.gated {
			if d, err = c.groth16Formula(ctx, e.cfg, proofs[0].TreeNumber, res); err != nil {
				return nil, err
			}
		}
		settleDetails = append(settleDetails, d)
	}
	// Payment 1's settlement over a tag channel then carries the bound
	// payload card: a walkthrough's with the hash EnygmaDvp recomputed from
	// the block, the tag and the sealed note, checked against the proof's
	// StCiphertextHash, a full run's by name only.
	if ch != nil && payment1 && e.carriesTagChannelCards(from, to) {
		d := formulaNamed(FormulaChannelPayment, NodeDvp, 0)
		if s.gated {
			d = channelPaymentFormula(circuit, ch, stmt, out.TxHash)
		}
		settleDetails = append(settleDetails, d)
	}
	settleDetails = append(settleDetails, c.receipt(receipt))
	s.hop(NodeRelayer, NodeDvp, out.method, fmt.Sprintf("settles %s, block %d, gas %s", settled, tx.BlockNumber, formatNum(tx.GasUsed)), settleDetails...)
	owners := map[string]string{stmt[commitmentsOutOffset].String(): to.Name, changeNote.commitment.String(): from.Name}
	notesIn, err := c.leavesIn(ctx, NodeVault, c.vaultAddr, out.TxHash, owners)
	if err != nil {
		return nil, err
	}
	s.hop(NodeDvp, NodeVault, "notes in", fmt.Sprintf("%s's payment and %s's change, tx %s…", to.Name, from.Name, tx.TxHash[:10]), notesIn)
	if fee != nil {
		owners := map[string]string{fee.feeNote.String(): "Relayer", fee.change.commitment.String(): from.Name}
		feeIn, err := c.leavesIn(ctx, NodeUsdrVault, c.usdrVaultAddr, out.TxHash, owners)
		if err != nil {
			return nil, err
		}
		s.hop(NodeDvp, NodeUsdrVault, "fee note in", fmt.Sprintf("the relayer's %s USDr fee note, same tx %s…", e.usdrFixedFee, tx.TxHash[:10]), feeIn)
	}
	s.log("chain", "EnygmaDvp.%s() via relayer → block %d  gas %s  round-trip %d ms", out.method, tx.BlockNumber, formatNum(tx.GasUsed), relayMs)
	return out, nil
}

// checkSend checks a transfer send would make before anything is proved or
// sent, and returns the notes from would spend. It first settles from's
// earlier payments still pending from the vault (settlePayments), so their
// notes are spent or free and their change is in the purse. It refuses with
// ErrRefused paying oneself, a non-positive amount, an amount from's
// available notes can't cover, or no USDr note for the fee; it fails if the
// relayer takes no USDr fees.
func (e *Engine) checkSend(ctx context.Context, s *step, from, to *Actor, amount *big.Int, payUsdrFee bool) ([]*note, error) {
	if err := e.settlePayments(ctx, s, from); err != nil {
		return nil, err
	}
	if from == to {
		return nil, refused("%s cannot pay themselves", from.Name)
	}
	if amount.Sign() <= 0 {
		return nil, refused("the amount must be positive, got %s", amount)
	}
	ins, err := from.notes.inputs(from.Name, "RaylsERC20", amount)
	if err != nil {
		return nil, err
	}
	if payUsdrFee {
		if e.relayerFeePk == nil {
			return nil, fmt.Errorf("the relayer publishes no fee spend key (set RELAYER_FEE_SPEND_PRIVATE_KEY)")
		}
		if _, err := from.usdr.spendable(from.Name, "USDr", e.usdrFixedFee); err != nil {
			return nil, fmt.Errorf("%w for the relayer's fee", err)
		}
	}
	return ins, nil
}

// row is the transfer's line in one of the UI's transfer tables.
// scan says how the recipient found it, if they have yet.
func (t *sent) row(n int, feeAmount *big.Int, scan string) string {
	fee, tag := "—", "—"
	if t.UsdrFeeNote != nil {
		fee = feeAmount.String() + " USDr"
	}
	if t.TagBlock != 0 {
		tag = fmt.Sprintf("block %d", t.TagBlock)
	}
	row, _ := json.Marshal(map[string]any{
		"n": n, "from": t.From, "to": t.To, "amount": t.Amount.String(), "fee": fee, "merged": t.merged, "tag": tag, "scan": scan,
		"proveMs": t.proveMs, "relayMs": t.relayMs, "gas": t.tx.GasUsed, "block": t.tx.BlockNumber, "tx": t.tx.TxHash,
	})
	return string(row)
}

// payByName is payTransfer between the registered actors t names.
func (e *Engine) payByName(ctx context.Context, s *step, t Transfer) error {
	from, err := e.actorNamed(t.From)
	if err != nil {
		return err
	}
	to, err := e.actorNamed(t.To)
	if err != nil {
		return err
	}
	return e.payTransfer(ctx, s, from, to, big.NewInt(t.Amount))
}

// payTransfer is one transfer between registered actors after the fan-out:
// send it, then let the recipient find it by scanning the chain. With tags
// on, the payer first opens a channel to the recipient if they have none,
// pays over it, and the recipient finds the payment by its tag.
func (e *Engine) payTransfer(ctx context.Context, s *step, from, to *Actor, amount *big.Int) error {
	if e.opts.Tags {
		// Refuse before opening a channel, so a refusal sends nothing.
		if _, err := e.checkSend(ctx, s, from, to, amount, e.opts.UsdrFee); err != nil {
			return err
		}
		if err := e.ensureChannel(ctx, s, from, to); err != nil {
			return err
		}
	}
	t, err := e.send(ctx, s, from, to, amount, e.opts.UsdrFee)
	if err != nil {
		return err
	}
	e.transfers = append(e.transfers, t.Settlement)

	var scan string
	if e.opts.Tags {
		if scan, err = e.discoverByTag(ctx, s, to, 1); err != nil {
			return err
		}
	} else {
		events, err := e.chain.noteEvents(ctx, e.chain.vaultAddr, erc20VaultId)
		if err != nil {
			return err
		}
		found := to.scan(events, &to.notes, assetErc20)
		if len(found) != 1 {
			return fmt.Errorf("%s found %d new notes by scanning, want the payment", to.Name, len(found))
		}
		scan = trialScan(len(events))
		s.hop(NodeVault, ActorNode(to.ID), "scan", fmt.Sprintf("%s trial-decrypted %d notes, opened the payment", to.Name, len(events)), decryption(found))
		s.log("key", "%s scanned %d encrypted notes and decrypted the payment with their ML-KEM view key", to.Name, len(events))
		s.actor(to, "scan", scan)
	}

	s.proto("transfer", t.row(len(e.transfers), e.usdrFixedFee, scan))
	for _, a := range []*Actor{from, to} {
		s.actor(a, "balance", a.notes.balance().String()+" RaylsERC20")
		s.actor(a, "note", "0x"+a.notes[len(a.notes)-1].commitment.Text(16))
	}
	merged := ""
	if t.merged {
		merged = ", merging two notes"
	}
	if t.UsdrFeeNote != nil {
		s.actor(from, "usdr", from.usdr.balance().String()+" USDr")
		s.proto("relayerUsdrIncome", e.relayerIncome().String()+" USDr")
		s.done("%s paid %s %s privately%s and the relayer %s USDr in one transaction (proof %d ms, relay %d ms, gas %s) — %s change back",
			from.Name, to.Name, amount, merged, e.usdrFixedFee, t.proveMs, t.relayMs, formatNum(t.tx.GasUsed), t.change)
		return nil
	}
	s.done("%s paid %s %s privately%s (proof %d ms, relay %d ms, gas %s) — %s change back",
		from.Name, to.Name, amount, merged, t.proveMs, t.relayMs, formatNum(t.tx.GasUsed), t.change)
	return nil
}

// trialScan describes a scan without tags: every note on chain tried.
func trialScan(notes int) string {
	return fmt.Sprintf("%d notes trial-decrypted", notes)
}

// Transfer makes a manual transfer between registered actors, by name, after
// Run has completed, with the run's fee setting. It reports through the sink
// as its own step; a transfer it can tell will fail it refuses with
// ErrRefused before proving.
func (e *Engine) Transfer(ctx context.Context, from, to string, amount int64) error {
	if e.chain == nil || len(e.actors) == 0 {
		return refused("run the scenario first")
	}
	st := &step{e: e, id: fmt.Sprintf("manual_%d", len(e.transfers)+1), label: "Manual transfer"}
	st.start(fmt.Sprintf("%s pays %s %d privately…", from, to, amount))
	if err := e.payByName(ctx, st, Transfer{From: from, To: to, Amount: amount}); err != nil {
		if errors.Is(err, ErrRefused) {
			st.log("", "✗ %v", err)
		}
		e.sink.Emit(Event{Kind: StepFailed, Step: st.id, Label: st.label, Msg: err.Error()})
		return err
	}
	// The transfer has settled; a failed audit refresh only leaves the
	// auditor's view behind.
	if err := e.publishAudit(ctx, st); err != nil {
		st.log("", "✗ auditor view not updated: %v", err)
	}
	if _, err := e.publishTotals(ctx, st); err != nil {
		st.log("", "✗ totals not updated: %v", err)
	}
	return nil
}

// simulateScript checks the script against the fan-out's payouts before
// anything runs: each transfer must name two different registered actors and
// be payable from one of the payer's notes, or two merged, at that point.
func (o Options) simulateScript() error {
	purses := map[string]*purse{"Sender": {{amount: big.NewInt(o.ShieldTotal)}}}
	for _, name := range participantNames {
		purses[name] = &purse{}
	}
	pay := func(from, to string, amount *big.Int) error {
		fp, tp := purses[from], purses[to]
		if fp == nil || tp == nil || from == to {
			return refused("%s → %s does not name two different participants", from, to)
		}
		if amount.Sign() <= 0 {
			return refused("the amount must be positive, got %s", amount)
		}
		ins, err := fp.inputs(from, "RaylsERC20", amount)
		if err != nil {
			return err
		}
		for _, n := range ins {
			n.spent = true
		}
		*fp = append(*fp, &note{amount: new(big.Int).Sub(total(ins), amount)})
		*tp = append(*tp, &note{amount: amount})
		return nil
	}
	for i, p := range o.Payouts {
		if err := pay("Sender", participantNames[i], big.NewInt(p)); err != nil {
			return err
		}
	}
	for i, t := range o.Script {
		if err := pay(t.From, t.To, big.NewInt(t.Amount)); err != nil {
			return fmt.Errorf("scripted transfer %d: %w", i+1, err)
		}
	}
	return nil
}
