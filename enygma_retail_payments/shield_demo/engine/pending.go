package engine

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"slices"
	"time"

	"enygma_retail_payments/layout"
	rpcore "github.com/raylsnetwork/enygma_retail_payments/src/core"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/accounts/abi/bind"
	"github.com/ethereum/go-ethereum/common"
	ethtypes "github.com/ethereum/go-ethereum/core/types"
)

// errSpentElsewhere marks a payment whose first note another transaction
// spent: it did not settle and cannot.
var errSpentElsewhere = errors.New("spent by another transaction")

// errPending marks a payment whose outcome the chain has not shown yet: its
// request may still settle, so its notes stay out of the payer's next
// payments until the vault shows them spent.
var errPending = errors.New("payment pending")

// payment is a payment whose relay request has left: once it leaves, whoever
// holds it (the relayer, or anyone who copied its transaction) can settle
// it, whatever the relayer answers. The vault decides its outcome: once
// its first nullifier is spent, it settled if its change note is among the
// vault's leaves, and another transaction spent the note if not.
type payment struct {
	ins []*note
	// trees and nullifiers are each input's tree number and nullifier, as
	// the proof's statement publishes them.
	trees, nullifiers []*big.Int
	// change is the change back to the payer, whose note is
	// ChangeNote(sk, nullifiers[0], change, tokenId).
	change *big.Int
	// fee is the USDr fee leg sent with it, or nil.
	fee *usdrFeeLeg
	// flying is set while its notes are in flight on its account.
	flying bool
}

// inFlight sets whether p's notes, its fee leg's included, are in flight:
// a note in flight is not picked for another payment.
func (p *payment) inFlight(on bool) {
	p.flying = on
	for _, n := range p.ins {
		n.pending = on
	}
	if p.fee != nil {
		p.fee.in.pending = on
	}
}

// sendPayment records p on a as sent, its notes in flight.
func (a *Actor) sendPayment(p *payment) {
	p.inFlight(true)
	a.payments = append(a.payments, p)
}

// dropPayment forgets p, its outcome known, and takes its notes out of
// flight if p had them in flight.
func (a *Actor) dropPayment(p *payment) {
	if p.flying {
		p.inFlight(false)
	}
	a.payments = slices.DeleteFunc(a.payments, func(q *payment) bool { return q == p })
}

// nullifierSpent reads the vault's nullifiers(tree, nullifier).
func nullifierSpent(ctx context.Context, vault *bind.BoundContract, vaultName string, tree, nullifier *big.Int) (bool, error) {
	var out []any
	if err := vault.Call(&bind.CallOpts{Context: ctx}, &out, "nullifiers", tree, nullifier); err != nil {
		return false, fmt.Errorf("%s vault nullifiers: %w", vaultName, err)
	}
	if len(out) != 1 {
		return false, fmt.Errorf("%s vault nullifiers returned %d values, want 1", vaultName, len(out))
	}
	spent, ok := out[0].(bool)
	if !ok {
		return false, fmt.Errorf("%s vault nullifiers returned %T, want bool", vaultName, out[0])
	}
	return spent, nil
}

// leafTx is the transaction that inserted commitment into the vault at
// vaultAddr, from its LeafInserted events; ok is false if none has.
func (c *chain) leafTx(ctx context.Context, vaultAddr common.Address, commitment *big.Int) (tx common.Hash, ok bool, err error) {
	leaves, err := c.vaultLeaves(ctx, vaultAddr)
	if err != nil {
		return common.Hash{}, false, err
	}
	for _, l := range leaves {
		if l.Leaf.Cmp(commitment) == 0 {
			return l.tx, true, nil
		}
	}
	return common.Hash{}, false, nil
}

// changeNote is the payer's change note of p, rebuilt from their spend key
// and p's first nullifier, as the Payment circuits require its salt.
func (p *payment) changeNote(a *Actor) (*note, error) {
	salt, commitment, err := rpcore.ChangeNote(a.Spend.PrivateKey, p.nullifiers[0], p.change, tokenId)
	if err != nil {
		return nil, err
	}
	return &note{commitment: commitment, salt: salt, amount: p.change}, nil
}

// outcome reads p's outcome from the vault. While p's first nullifier is
// unspent it returns nil and leaves p as it is. Once it is spent, p's
// outcome is known: if p's change note is among the vault's leaves, p
// settled, and outcome returns the receipt of the transaction that inserted
// it, for recordSettled to record; if not, another transaction spent the
// note, and outcome marks each input the vault shows spent, drops p and
// fails with errSpentElsewhere.
func (e *Engine) outcome(ctx context.Context, a *Actor, p *payment) (*ethtypes.Receipt, error) {
	c := e.chain
	spent, err := nullifierSpent(ctx, c.vault, assetErc20, p.trees[0], p.nullifiers[0])
	if err != nil || !spent {
		return nil, err
	}
	change, err := p.changeNote(a)
	if err != nil {
		return nil, err
	}
	tx, settled, err := c.leafTx(ctx, c.vaultAddr, change.commitment)
	if err != nil {
		return nil, err
	}
	if settled {
		receipt, err := c.client.TransactionReceipt(ctx, tx)
		if err != nil {
			return nil, fmt.Errorf("receipt for %s: %w", tx.Hex(), err)
		}
		return receipt, nil
	}
	for i, n := range p.ins {
		if i > 0 {
			if spent, err = nullifierSpent(ctx, c.vault, assetErc20, p.trees[i], p.nullifiers[i]); err != nil {
				return nil, err
			}
		}
		n.spent = n.spent || spent
	}
	if err := e.feeOutcome(ctx, p); err != nil {
		return nil, err
	}
	a.dropPayment(p)
	return nil, fmt.Errorf("%s's %s note was %w: their payment from %s did not settle", a.Name, p.ins[0].amount, errSpentElsewhere, amounts(p.ins))
}

// feeOutcome marks p's USDr fee note spent if the USDr vault shows it
// spent, when p's fee leg did not settle with it.
func (e *Engine) feeOutcome(ctx context.Context, p *payment) error {
	if p.fee == nil {
		return nil
	}
	spent, err := nullifierSpent(ctx, e.chain.usdrVault, assetUsdr,
		p.fee.statement[layout.UsdrFeeTreeNumbersOffset], p.fee.statement[layout.UsdrFeeNullifiersOffset])
	if err != nil {
		return err
	}
	p.fee.in.spent = p.fee.in.spent || spent
	return nil
}

// recordSettled records p, settled by receipt, in a's purses: its inputs
// spent and its change note added, and, if receipt also inserted the fee
// leg's notes, the USDr note spent and its change added. feeSettled says
// whether it did: a copy of the main leg alone (through payment()) settles
// the payment without its fee. It fails if receipt did not insert p's change
// note.
func (e *Engine) recordSettled(ctx context.Context, a *Actor, p *payment, receipt *ethtypes.Receipt) (change *note, feeSettled bool, err error) {
	c := e.chain
	if change, err = p.changeNote(a); err != nil {
		return nil, false, err
	}
	if !hasCommitmentLog(receipt.Logs, c.vaultAddr, change.commitment) {
		return nil, false, fmt.Errorf("payment %s did not insert %s's change note", receipt.TxHash.Hex(), a.Name)
	}
	for _, n := range p.ins {
		n.spent = true
	}
	a.notes = append(a.notes, change)
	if f := p.fee; f != nil {
		feeSettled = hasCommitmentLog(receipt.Logs, c.usdrVaultAddr, f.feeNote) && hasCommitmentLog(receipt.Logs, c.usdrVaultAddr, f.change.commitment)
		if feeSettled {
			f.in.spent = true
			a.usdr = append(a.usdr, f.change)
		} else if err := e.feeOutcome(ctx, p); err != nil {
			return nil, false, err
		}
	}
	a.dropPayment(p)
	// An earlier payment that spends one of p's notes can no longer settle.
	for _, q := range slices.Clone(a.payments) {
		if slices.ContainsFunc(q.ins, func(n *note) bool { return slices.Contains(p.ins, n) }) {
			a.dropPayment(q)
		}
	}
	return change, feeSettled, nil
}

// settlePayments reads the outcome of each of a's payments still pending
// and records those that settled: run before a picks the notes of a new
// payment, so a payment that settled after its request failed is in a's
// purse and its notes are not spent again.
func (e *Engine) settlePayments(ctx context.Context, s *step, a *Actor) error {
	for _, p := range slices.Clone(a.payments) {
		receipt, err := e.outcome(ctx, a, p)
		if errors.Is(err, errSpentElsewhere) {
			s.log("chain", "✗ %v", err)
			continue
		}
		if err != nil {
			return err
		}
		if receipt == nil {
			continue
		}
		change, _, err := e.recordSettled(ctx, a, p, receipt)
		if err != nil {
			return err
		}
		s.log("chain", "%s's earlier payment spending their %s note(s) settled in tx %s… (block %d): %s change back", a.Name, amounts(p.ins), receipt.TxHash.Hex()[:10], receipt.BlockNumber, change.amount)
	}
	return nil
}

// pendingTxWait bounds how long send waits for the transaction a relayer
// answered 202 for; pendingTxPoll is how often it asks for its receipt (a
// var so that tests can shorten it).
const pendingTxWait = 2 * time.Minute

var pendingTxPoll = 250 * time.Millisecond

// awaitMined waits up to pendingTxWait for tx's receipt; it returns once
// tx is mined, the wait is over, or ctx is done, and reports nothing: the
// vault then says what settled.
func (c *chain) awaitMined(ctx context.Context, tx common.Hash) {
	ctx, cancel := context.WithTimeout(ctx, pendingTxWait)
	defer cancel()
	for {
		if _, err := c.client.TransactionReceipt(ctx, tx); err == nil || !errors.Is(err, ethereum.NotFound) {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(pendingTxPoll):
		}
	}
}

// relayOutcome is the outcome of p, whose relay failed with relayErr. For
// the relayer's 202 it first waits for that transaction. Then the vault
// decides: if p settled, it returns the receipt that settled it; if another
// transaction spent its note, it fails. If p's nullifier is unspent and the
// relayer refused it (a 4xx answer other than 409, "already in flight"),
// nothing the relayer sent can still settle it now: p's notes leave
// flight, and p stays recorded, as whoever holds its request can still
// settle it later, and it fails with relayErr. Otherwise (no answer, a 409,
// a 5xx, a 202 still unmined) p may be in flight: its notes stay out of
// a's next payments and it fails with errPending.
func (e *Engine) relayOutcome(ctx context.Context, a *Actor, p *payment, relayErr error) (*ethtypes.Receipt, error) {
	var pending *relayPending
	if errors.As(relayErr, &pending) {
		e.chain.awaitMined(ctx, pending.hash)
	}
	receipt, err := e.outcome(ctx, a, p)
	if receipt != nil || err != nil {
		return receipt, err
	}
	var he *httpError
	if errors.As(relayErr, &he) && he.status >= 400 && he.status < 500 && he.status != http.StatusConflict {
		p.inFlight(false)
		return nil, relayErr
	}
	return nil, fmt.Errorf("%w: %s's %s note(s) stay out of their payments until the vault shows them spent: %w", errPending, a.Name, amounts(p.ins), relayErr)
}
