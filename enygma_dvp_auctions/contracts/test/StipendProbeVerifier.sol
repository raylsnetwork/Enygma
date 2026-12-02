// SPDX-License-Identifier: BUSL-1.1
pragma solidity ^0.8.20;

import {SnarkProof} from "./MockVerifier.sol";

/// @title StipendProbeVerifier
/// @notice Test double that reports an honest proof only when it was called
/// with the whole gas stipend: for `probedVk` it reverts, as a verifier out of
/// gas would, unless gasleft() on entry is at least `stipend - slack` (`slack`
/// covers its own dispatch and calldata checks). Every other vkId is accepted,
/// so the earlier phases can be set up without producing proofs.
contract StipendProbeVerifier {
    uint256 public immutable probedVk;
    uint256 public immutable stipend;
    uint256 public immutable slack;

    constructor(uint256 probedVk_, uint256 stipend_, uint256 slack_) {
        probedVk = probedVk_;
        stipend = stipend_;
        slack = slack_;
    }

    function verifyProof(
        uint256 vkId,
        SnarkProof calldata /*proof*/,
        uint256[] calldata /*inputs*/
    ) external view returns (bool) {
        if (vkId != probedVk) return true;
        require(gasleft() + slack >= stipend, "StipendProbeVerifier: called with less than the stipend");
        return true;
    }
}
