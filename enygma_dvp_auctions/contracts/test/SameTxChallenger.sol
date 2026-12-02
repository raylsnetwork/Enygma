// SPDX-License-Identifier: BUSL-1.1
pragma solidity ^0.8.20;

/// @title SameTxChallenger
/// @notice Test double for a contract-account auctioneer whose claim shares a
/// transaction with someone else's challenge (an ERC-4337 bundle, a batching
/// relayer). Holding AUCTIONEER_ROLE, it posts the claim and then makes the
/// challenge with exactly the gas the caller names, carrying on when the
/// challenge fails, as a bundler carries on past a failed operation. In that
/// transaction the claim's storage slots are already written, so voiding the
/// claim costs far less gas than it does in a transaction of its own.
contract SameTxChallenger {
    event ChallengeResult(bool ok);

    function claimThenChallenge(
        address auction,
        bytes calldata claimData,
        uint256 challengeGas,
        bytes calldata challengeData
    ) external {
        (bool claimed, ) = auction.call(claimData);
        require(claimed, "SameTxChallenger: claim failed");
        (bool ok, ) = auction.call{gas: challengeGas}(challengeData);
        emit ChallengeResult(ok);
    }
}
