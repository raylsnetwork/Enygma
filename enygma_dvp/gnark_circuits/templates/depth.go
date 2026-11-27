package templates

import retail "enygma_retail_payments/gnark_circuits/templates"

// MerkleTreeDepth is the depth of the vaults' Merkle trees. The DvP legs
// (DvpInitiator, DvpDestination) spend notes from the same vaults as the
// Payment-family circuits, which are retail's, so they take retail's depth.
// cmd/genlayout renders it into the layout package.
const MerkleTreeDepth = retail.MerkleTreeDepth

// EnygmaErc20CoinVaultTreeDepth is the depth of the DvP deployment's
// EnygmaErc20CoinVault tree, through which Enygma (enygma_payments) moves
// value in and out. No circuit spends from that tree: Enygma redeems a
// note by its commitment (withdrawThroughEnygma), so a deeper tree would
// hide nothing, and each depositThroughEnygma pays about 39k gas a level
// to insert. Enygma's MAX_REGISTERED_ACCOUNTS is sized so that a withdraw
// into ten deposits fits EIP-7825's per-transaction gas cap at this
// depth. cmd/genlayout renders it into the layout package.
const EnygmaErc20CoinVaultTreeDepth = 8
