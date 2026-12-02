# A channel payment's block is the next block, not a reference block

The paper tags a channel payment for a reference block b that "also fixes the tree root used by the proof" (§3). Retail does not. The payer tags the payment for `block_n = head + 1`, and the proof binds `block_n` with the tag and the sealed note through `StCiphertextHash`. The payment settles only in blocks `block_n … block_n + 100`. Nothing ties `block_n` to the Merkle root, whose freshness the vault checks against its root history, as for any payment (#451 Decided 1, kept in #545).

## Considered Options

- **Tie `block_n` to the proof's root**, as the paper does. Rejected: the contract would need the root as of each block, a new lookup kept per block. It would buy little, since the root is already checked, and the window already bounds how late the payment can land.

## Consequences

A payment proved too long before it is relayed reverts with `ChannelPaymentOutsideWindow`, and the payer has to tag and prove it again for a new block (#543). The payee scans each block's tags for payments that land up to 100 blocks after their `block_n` (#542).
