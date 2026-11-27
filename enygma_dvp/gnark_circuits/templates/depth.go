package templates

import retail "enygma_retail_payments/gnark_circuits/templates"

// MerkleTreeDepth is the depth of the vaults' Merkle trees. The DvP legs
// (DvpInitiator, DvpDestination) spend notes from the same vaults as the
// Payment-family circuits, which are retail's, so they take retail's depth.
// cmd/genlayout renders it into the layout package.
const MerkleTreeDepth = retail.MerkleTreeDepth
