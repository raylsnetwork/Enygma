package enygma_test

// The payments relayer signs a ledger write with relayergas.Limit of the
// node's estimate. A write costs more on the first block of an epoch than
// later in it (every account's commitments go into fresh storage on both
// ledgers: up to about 89k gas per registered account), and a node estimates
// in the block it has, so a transfer estimated in an epoch that already has a
// write can be mined after the epoch rolls. This settles such a transfer,
// with every account slot taken, at the limit the relayer would sign it with.
// The registry here holds the neutral point (0,1) as most USDr balances, a
// zero word that costs nothing to copy, so its roll costs about 70k gas per
// account; relayergas's own test checks the limit against the 89k measured
// with two non-zero words per commitment.
//
// Needs a chain at ENYGMA_CHAIN_URL (local Hardhat: make payments-stack).

import (
	"context"
	"testing"

	enygma "enygma_payments/go_client/contracts"
	relayergas "enygma_payments/relayer/gas"

	"github.com/ethereum/go-ethereum/accounts/abi/bind"
	ethtypes "github.com/ethereum/go-ethereum/core/types"
)

// TestRelayerGasLimit_SurvivesAnEpochRoll: a transfer estimated after the
// epoch's first write (the cheap path) and mined on the next epoch's first
// block settles with relayergas.Limit of that estimate.
func TestRelayerGasLimit_SurvivesAnEpochRoll(t *testing.T) {
	r := newFullRegistry(t)
	r.transfer() // the epoch's first write

	pubSig, deltas := buildTransferSignal(t, r.instance, r.addr, r.fingerprints, 394)
	accountIds := make([]int64, nBanks)
	for i := range r.banks {
		accountIds[i] = r.banks[i].accountID
	}
	proof := enygma.IEnygmaProof{Proof: zeroProof(), PublicSignal: pubSig}
	usdrDeltas, usdrProof := buildMockUsdrLeg(t, r.instance, r.addr, pubSig, accountIds, r.banks[0].addr)

	// The node's estimate in this epoch, as the relayer asks for it.
	estAuth := bankAuth(t, r.client, r.banks[0])
	estAuth.GasLimit = 0
	estAuth.NoSend = true
	estTx, err := r.instance.Transfer(estAuth, deltas, proof, usdrDeltas, usdrProof, r.bankIds(), "")
	if err != nil {
		t.Fatalf("estimate transfer: %v", err)
	}
	estimate := estTx.Gas()
	registered, err := r.instance.TotalRegisteredBanks(&bind.CallOpts{})
	if err != nil {
		t.Fatalf("TotalRegisteredBanks: %v", err)
	}
	limit := relayergas.Limit(estimate, registered.Uint64())

	r.toEpochBoundary()
	// What the transfer needs on the next epoch's first block: Hardhat
	// estimates in the pending block, which is that block now.
	estAuth = bankAuth(t, r.client, r.banks[0])
	estAuth.GasLimit = 0
	estAuth.NoSend = true
	rollTx, err := r.instance.Transfer(estAuth, deltas, proof, usdrDeltas, usdrProof, r.bankIds(), "")
	if err != nil {
		t.Fatalf("estimate transfer after the roll: %v", err)
	}
	needed := rollTx.Gas()
	t.Logf("%d accounts: estimated at %d in the epoch, %d on the next epoch's first block; the relayer's limit is %d", registered, estimate, needed, limit)
	if limit < needed {
		t.Fatalf("with %d accounts, a transfer estimated at %d needs %d after an epoch roll, above the relayer's limit %d", registered, estimate, needed, limit)
	}

	auth := bankAuth(t, r.client, r.banks[0])
	auth.GasLimit = limit
	tx, err := r.instance.Transfer(auth, deltas, proof, usdrDeltas, usdrProof, r.bankIds(), "")
	if err != nil {
		t.Fatalf("with %d accounts, a transfer estimated at %d and mined after an epoch roll was refused at the relayer's limit %d: %v", registered, estimate, limit, err)
	}
	rcpt, err := bind.WaitMined(context.Background(), r.client, tx)
	if err != nil {
		t.Fatalf("wait mined: %v", err)
	}
	if bn := rcpt.BlockNumber.Uint64(); bn%r.epoch != 0 {
		t.Fatalf("the transfer landed in block %d, not on an epoch boundary (interval %d)", bn, r.epoch)
	}
	if rcpt.Status != ethtypes.ReceiptStatusSuccessful {
		t.Fatalf("with %d accounts, a transfer estimated at %d and mined after an epoch roll reverted with the relayer's limit %d (gas used %d)",
			registered, estimate, limit, rcpt.GasUsed)
	}
	// The roll happened: mined, the transfer cost more than its estimate.
	if rcpt.GasUsed <= estimate {
		t.Fatalf("gas used %d is not above the estimate %d: no epoch roll between estimate and mining", rcpt.GasUsed, estimate)
	}
	t.Logf("%d accounts: estimated at %d, signed with %d, used %d on the next epoch's first block", registered, estimate, limit, rcpt.GasUsed)
}
