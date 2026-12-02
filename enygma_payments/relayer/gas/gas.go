// Package gas sizes the gas limit the relayer signs a ledger write with.
//
// A ledger write (Enygma.transfer, Enygma.transferWithFee) copies every
// registered account's balance commitment into the current epoch's slot on
// both ledgers. Later in an epoch that rewrites equal values; on the first
// write of an epoch it fills four fresh storage words per account (C1 and C2
// on each ledger), 22,100 gas each. A node estimates a transaction in the
// context of the block it has, so a write estimated in an epoch that already
// has a write and mined after the epoch rolls needs that much more gas than
// its estimate. Limit adds it.
package gas

const (
	// EpochRollPerAccount is the gas one registered account adds to a ledger
	// write that is the first of its epoch: four fresh storage words at
	// 22,100 (88,400) and the loop around them. Measured with mock verifiers
	// on Hardhat (2026-12-01): 88,881 per account at 7 accounts and 88,845 at
	// 80, as the difference between the same transfer's estimate in the
	// epoch's first block and later in the epoch.
	EpochRollPerAccount = 90_000

	// EpochRollMargin covers the part of that difference that does not grow
	// with the registry (3,368 gas over 88,400 per account at 7 accounts).
	EpochRollMargin = 50_000

	// TxCap is EIP-7825's per-transaction gas cap, 2^24: a node rejects a
	// transaction with a higher limit.
	TxCap = 1 << 24
)

// Limit returns the gas limit for a ledger write that the node estimated at
// estimate gas, with registered accounts in the registry: the estimate plus
// what an epoch roll before mining adds, at most TxCap, and never less than
// the estimate. A transaction that succeeds pays only for the gas it uses,
// so the headroom costs nothing unless it is needed.
func Limit(estimate, registered uint64) uint64 {
	limit := uint64(TxCap)
	if registered < TxCap/EpochRollPerAccount {
		limit = min(estimate+registered*EpochRollPerAccount+EpochRollMargin, TxCap)
	}
	return max(limit, estimate)
}
