// Copyright 2024-2025, Parity Holding Ltd.
// SPDX-License-Identifier: BUSL-1.1

pragma solidity ^0.8.24;

import {IEnygmaDvp} from "../interfaces/IEnygmaDvp.sol";
import {DvpStatementLayout as Dsl, DVP_INITIATOR_LEN, DVP_DESTINATION_LEN} from "./DvpStatementLayout.sol";

/// @notice Reads one leg of a DvP swap by name. A leg is proved by
///         DvpInitiator (it opens a swap) or DvpDestination (it completes
///         one), and the two are told apart by statement length, which is
///         checked before any field is read. Length alone does not prove a
///         receipt is a DvP leg: the vault that verifies the receipt pins
///         its circuit.
library DvpReceipt {
    /// The fields both DvP circuits carry.
    struct Leg {
        // Message: the commitment the counterparty's leg inserts.
        uint256 message;
        // TreeNumber, MerkleRoot and Nullifier of the one note the leg spends.
        uint256 treeNumber;
        uint256 merkleRoot;
        uint256 nullifier;
        // The commitment this leg inserts: an initiator's CommitB, a
        // destination's CommitA.
        uint256 commitment;
        // CounterVault: the vault this leg's prover is paid from.
        uint256 counterVault;
        // Deadline and GroupId: the prover's terms. The leg settles only up
        // to Deadline (Unix seconds) and only in group GroupId.
        uint256 deadline;
        uint256 groupId;
        // Vault: the vault the leg's note is spent in, which must be the
        // vault that checks the leg.
        uint256 vault;
    }

    function isLeg(uint256[] memory statement) internal pure returns (bool) {
        return statement.length == DVP_INITIATOR_LEN || statement.length == DVP_DESTINATION_LEN;
    }

    /// Reverts with InvalidStatementSize unless statement is a DvP leg's.
    function read(uint256[] memory statement) internal pure returns (Leg memory) {
        if (statement.length == DVP_INITIATOR_LEN) {
            return Leg({
                message: statement[Dsl.DVP_INITIATOR_MESSAGE_OFFSET],
                treeNumber: statement[Dsl.DVP_INITIATOR_TREE_NUMBER_OFFSET],
                merkleRoot: statement[Dsl.DVP_INITIATOR_MERKLE_ROOT_OFFSET],
                nullifier: statement[Dsl.DVP_INITIATOR_NULLIFIER_OFFSET],
                commitment: statement[Dsl.DVP_INITIATOR_COMMIT_B_OFFSET],
                counterVault: statement[Dsl.DVP_INITIATOR_COUNTER_VAULT_OFFSET],
                deadline: statement[Dsl.DVP_INITIATOR_DEADLINE_OFFSET],
                groupId: statement[Dsl.DVP_INITIATOR_GROUP_ID_OFFSET],
                vault: statement[Dsl.DVP_INITIATOR_VAULT_OFFSET]
            });
        }
        if (statement.length == DVP_DESTINATION_LEN) {
            return Leg({
                message: statement[Dsl.DVP_DESTINATION_MESSAGE_OFFSET],
                treeNumber: statement[Dsl.DVP_DESTINATION_TREE_NUMBER_OFFSET],
                merkleRoot: statement[Dsl.DVP_DESTINATION_MERKLE_ROOT_OFFSET],
                nullifier: statement[Dsl.DVP_DESTINATION_NULLIFIER_OFFSET],
                commitment: statement[Dsl.DVP_DESTINATION_COMMIT_A_OFFSET],
                counterVault: statement[Dsl.DVP_DESTINATION_COUNTER_VAULT_OFFSET],
                deadline: statement[Dsl.DVP_DESTINATION_DEADLINE_OFFSET],
                groupId: statement[Dsl.DVP_DESTINATION_GROUP_ID_OFFSET],
                vault: statement[Dsl.DVP_DESTINATION_VAULT_OFFSET]
            });
        }
        revert IEnygmaDvp.InvalidStatementSize();
    }
}
