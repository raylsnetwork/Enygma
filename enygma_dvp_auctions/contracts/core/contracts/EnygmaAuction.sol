// SPDX-License-Identifier: BUSL-1.1
pragma solidity ^0.8.20;

import {AccessControl}   from "@openzeppelin/contracts/access/AccessControl.sol";
import {ReentrancyGuard} from "@openzeppelin/contracts/security/ReentrancyGuard.sol";

import {IEnygmaAuction} from "../interfaces/IEnygmaAuction.sol";

// ---------------------------------------------------------------------------
// Minimal external interfaces used by this contract
// ---------------------------------------------------------------------------

interface IVerifier {
    function verifyProof(
        uint256        vkId,
        SnarkProof     calldata proof,
        uint256[]      calldata inputs
    ) external view returns (bool);
}

struct G1Point { uint256 x; uint256 y; }
struct G2Point { uint256[2] x; uint256[2] y; }
struct SnarkProof { G1Point a; G2Point b; G1Point c; }

interface ICoinVault {
    function verifyRoot(uint256 treeNumber, uint256 root) external view returns (bool);
    function lockCoin(uint256 treeNumber, uint256 nullifier) external returns (bool);
    function unlockCoin(uint256 treeNumber, uint256 nullifier) external returns (bool);
    function nullifyCoin(uint256 treeNumber, uint256 nullifier) external returns (bool);
    function registerCoins(uint256[] calldata commitments) external returns (bool);
}

// ---------------------------------------------------------------------------
// EnygmaAuction
// ---------------------------------------------------------------------------

/// @title  EnygmaAuction
/// @notice Two-phase ZK sealed-bid auction for ERC-721 NFTs paid in USDC notes,
///         with a deadline, a seller reserve (floor) price, an optimistic
///         settlement fast-path, and a privacy-preserving revert/cancel path.
///
/// Lifecycle
/// ---------
///   1. Bob calls initAuction()      — locks NFT, sets deadline + settlementDeadline + floorPrice (bound by his proof), opens bidding
///   2. Bidders call submitBid()     — locks USDC, publishes ML-KEM capsule (only before deadline)
///   3. Auctioneer calls submitBatch() (one per 100-bid batch) — Phase 1 (only after deadline)
///       └─ excludeBid()            — leaves out a bid whose ciphertext it cannot open
///   4. Auctioneer calls settleOptimistic() — posts Phase-2 claim; proof stored but not verified yet
///       └─ challengeSettlement()   — anyone forces verification during the challenge window
///       └─ finalizeSettlement()    — anyone finalizes an unchallenged claim after the window
///   5a. Bob calls revertAuction()  — cancels while BIDDING and before the first batch; reclaims NFT with fresh commitment
///   5b. Anyone calls recoverAuction() — timeout path once settlementDeadline passes (also for a claim stuck in
///                                    PENDING_SETTLEMENT); uses pre-committed revertCommit
///   6. Bidders call reclaimBid()   — releases pre-committed revertCommit into USDC tree (losers after SETTLED,
///                                    everyone after CANCELED, an excluded bid at any time)
///
/// Security model
/// --------------
/// - ZK proofs enforce correctness of every step; the floor price is enforced
///   *inside* the AuctionFinal circuit, so a sub-floor settlement proof cannot exist.
/// - submitBatch and settleOptimistic are restricted to AUCTIONEER_ROLE.
/// - Optimistic settlement is "trust, but verifiable on demand": the proof is stored
///   but not verified at submission time to save gas in the honest case. Anyone can
///   force real verification by challenging within the window.
/// - revertAuction() mints the NFT back under a *fresh* salt rather than reusing the
///   already-public locked commitment, so the reverted note cannot be linked back to
///   this specific auction by anyone watching the chain.
/// - reclaimBid requires no ZK proof; the contract simply checks
///   commitA ≠ overallWinnerCommit and that the auction is SETTLED or CANCELED
///   (or that the auctioneer excluded the bid).
contract EnygmaAuction is IEnygmaAuction, AccessControl, ReentrancyGuard {

    // -----------------------------------------------------------------------
    // Constants
    // -----------------------------------------------------------------------

    bytes32 public constant OWNER_ROLE      = keccak256("OWNER_ROLE");
    bytes32 public constant AUCTIONEER_ROLE = keccak256("AUCTIONEER_ROLE");

    // -----------------------------------------------------------------------
    // Storage
    // -----------------------------------------------------------------------

    address private _verifier;
    address private _erc20Vault;   // USDC vault
    address private _erc721Vault;  // NFT vault

    // VK IDs registered in the external IVerifier contract.
    uint256 public VK_LOCK;     // AuctionLock     circuit
    uint256 public VK_BID;      // AuctionBid      circuit
    uint256 public VK_BATCH;    // AuctionBatch    circuit (Phase 1)
    uint256 public VK_FINAL;    // AuctionFinal    circuit (Phase 2)
    uint256 public VK_REVERT;   // AuctionRevert   circuit
    uint256 public VK_WITHDRAW; // AuctionWithdraw circuit (Phase 0c)

    // Optimistic settlement parameters (owner-configurable).
    uint256 public challengeWindow = 1 days;

    // Longest allowed gap between the bidding deadline and the settlement
    // deadline. recoverAuction() only opens at settlementDeadline, so this is
    // the longest a seller's note can be held by an auction nobody settles.
    uint256 public constant MAX_SETTLEMENT_WINDOW = 30 days;

    // At most 10 batches of 100 bids can be settled, so more bids than this could
    // never all be batched; submitBid() stops accepting bids at this number.
    uint256 public constant MAX_BIDS = 1000;

    // How long after a claim's challenge window closes anyone may still finalize it
    // before recoverAuction() may cancel a claim that never finalizes.
    uint256 public constant STUCK_CLAIM_GRACE = 7 days;

    // Gas recoverAuction() must have before it tries to finalize a pending claim
    // (vault unlock/nullify/insert for the NFT and the winning bid, with margin).
    uint256 public constant RECOVER_FINALIZE_GAS = 3_000_000;

    uint256 private constant SNARK_SCALAR_FIELD =
        21888242871839275222246405745257275088548364400416034343698204186575808495617;

    // auctionId → number of bids that have been placed in a submitted batch.
    // settleOptimistic() requires this plus the excluded bids to equal the
    // auction's live bidCount, so the auctioneer cannot leave a bid out of
    // every batch without excluding it publicly.
    mapping(uint256 => uint256) private _batchedBids;

    // auctionId → commitA → true once the auctioneer has excluded the bid
    // (excludeBid), and auctionId → number of such bids. Settlement requires
    // batched + excluded bids to cover every live bid.
    mapping(uint256 => mapping(uint256 => bool)) private _excluded;
    mapping(uint256 => uint256) private _excludedBids;

    // Per-auction core state.
    struct AuctionCore {
        AuctionState state;
        uint256 nftTokenId;
        uint256 commitLocked;
        uint256 revertCommit;        // Erc721Commitment(tokenId, pk_B, saltRevert) — pre-committed recovery
        uint256 nftNullifier;
        uint256 nftTreeNumber;
        uint256 overallWinnerCommit; // zero until settled
        uint256 batchCount;
        uint256 deadline;            // bidding closes; settlement/revert may proceed after
        uint256 settlementDeadline;  // after this, anyone can call recoverAuction()
        uint256 floorPrice;          // seller's reserve price
        uint256 bidCount;            // total bids ever submitted
        uint256 sellerPk;            // seller's payout key: every bid's commitB pays it
    }

    mapping(uint256 => AuctionCore)                     private _auctions;
    mapping(uint256 => mapping(uint256 => BidData))     private _bids;     // auctionId → commitA → BidData
    mapping(uint256 => mapping(uint256 => BatchResult)) private _batches;  // auctionId → batchId → BatchResult
    mapping(uint256 => OptimisticClaim)                 private _claims;   // auctionId → pending claim

    // -----------------------------------------------------------------------
    // Constructor
    // -----------------------------------------------------------------------

    /// @param verifier_    Address of the IVerifier contract holding all VKs.
    /// @param erc20Vault_  Address of the USDC coin vault (ICoinVault).
    /// @param erc721Vault_ Address of the NFT coin vault (ICoinVault).
    /// @param vkLock_       VK ID for AuctionLock     proof.
    /// @param vkBid_        VK ID for AuctionBid      proof.
    /// @param vkBatch_      VK ID for AuctionBatch    proof.
    /// @param vkFinal_      VK ID for AuctionFinal    proof.
    /// @param vkRevert_     VK ID for AuctionRevert   proof.
    /// @param vkWithdraw_   VK ID for AuctionWithdraw proof.
    constructor(
        address verifier_,
        address erc20Vault_,
        address erc721Vault_,
        uint256 vkLock_,
        uint256 vkBid_,
        uint256 vkBatch_,
        uint256 vkFinal_,
        uint256 vkRevert_,
        uint256 vkWithdraw_
    ) {
        _verifier    = verifier_;
        _erc20Vault  = erc20Vault_;
        _erc721Vault = erc721Vault_;
        VK_LOCK      = vkLock_;
        VK_BID       = vkBid_;
        VK_BATCH     = vkBatch_;
        VK_FINAL     = vkFinal_;
        VK_REVERT    = vkRevert_;
        VK_WITHDRAW  = vkWithdraw_;

        _grantRole(OWNER_ROLE,      msg.sender);
        _grantRole(AUCTIONEER_ROLE, msg.sender);
        _setRoleAdmin(AUCTIONEER_ROLE, OWNER_ROLE);
    }

    // -----------------------------------------------------------------------
    // Admin
    // -----------------------------------------------------------------------

    function grantAuctioneer(address account) external onlyRole(OWNER_ROLE) {
        grantRole(AUCTIONEER_ROLE, account);
    }

    function revokeAuctioneer(address account) external onlyRole(OWNER_ROLE) {
        revokeRole(AUCTIONEER_ROLE, account);
    }

    function setChallengeWindow(uint256 window_) external onlyRole(OWNER_ROLE) {
        require(window_ >= 1 hours, "EnygmaAuction: window too short");
        challengeWindow = window_;
    }

    // -----------------------------------------------------------------------
    // Phase 0a — Bob locks the NFT and opens bidding
    // -----------------------------------------------------------------------
    //
    // AuctionLock public statement (8 elements):
    //   [0] StAuctionId    = Poseidon(commitLocked)
    //   [1] StTreeNumber   = Bob's NFT sub-tree index
    //   [2] StMerkleRoot   = current ERC-721 Merkle root
    //   [3] StNullifier    = Poseidon(sk_B, leafIndex)
    //   [4] StCommitLocked = Erc721Commitment(tokenId, pk_B, saltLocked)
    //   [5] StNftTokenId
    //   [6] StRevertCommit = Erc721Commitment(tokenId, pk_B, saltRevert)
    //   [7] StParamsHash   = keccak256(abi.encode(auctionId, deadline,
    //                        settlementDeadline, floorPrice, sellerPk)) mod Fr
    //
    // [7] binds the auction's parameters to Bob's proof. The statement is public
    // the moment initAuction() is broadcast, so without it a front-runner could
    // replay Bob's proof with parameters of its own (floor price 0, a deadline
    // that closes at once, a settlement deadline far out, its own payout key)
    // and hold his note or take his proceeds. Replaying Bob's own parameters is
    // harmless: they are what he chose.
    //
    // sellerPk is the spend public key the seller is paid to. submitBid() makes
    // every bid prove its commitB pays it (StSellerPk), and settlement pays out
    // the winning bid's commitB, so the proceeds can only reach the seller.

    function initAuction(
        uint256[8] calldata proof,
        uint256[8] calldata statement,
        uint256    deadline,
        uint256    settlementDeadline,
        uint256    floorPrice,
        uint256    sellerPk
    ) external nonReentrant returns (bool) {
        uint256 auctionId    = statement[0];
        uint256 treeNumber   = statement[1];
        uint256 merkleRoot   = statement[2];
        uint256 nftNullifier = statement[3];
        uint256 commitLocked = statement[4];
        uint256 nftTokenId   = statement[5];
        uint256 revertCommit = statement[6];

        if (_auctions[auctionId].state != AuctionState.INACTIVE) revert AuctionAlreadyExists();
        if (deadline <= block.timestamp)                          revert InvalidDeadline();
        if (settlementDeadline < deadline + 2 days)               revert InvalidSettlementDeadline();
        if (settlementDeadline > deadline + MAX_SETTLEMENT_WINDOW) revert InvalidSettlementDeadline();
        // A bid's StSellerPk is a public input, so it must be a non-zero field
        // element for any bid to verify.
        if (sellerPk == 0 || sellerPk >= SNARK_SCALAR_FIELD)      revert InvalidSellerPk();

        // The parameters must be the ones Bob's proof was made for.
        if (statement[7] != _paramsHash(auctionId, deadline, settlementDeadline, floorPrice, sellerPk))
            revert ParamsMismatch();

        // Verify the AuctionLock ZK proof.
        _verifyProof(VK_LOCK, proof, _toArr8(statement));

        // Ensure the Merkle root Alice used matches a root the NFT vault accepts.
        if (!ICoinVault(_erc721Vault).verifyRoot(treeNumber, merkleRoot))
            revert InvalidMerkleRoot();

        // Lock the NFT nullifier so Bob cannot spend the note while the auction is live.
        ICoinVault(_erc721Vault).lockCoin(treeNumber, nftNullifier);

        _auctions[auctionId] = AuctionCore({
            state:               AuctionState.BIDDING,
            nftTokenId:          nftTokenId,
            commitLocked:        commitLocked,
            revertCommit:        revertCommit,
            nftNullifier:        nftNullifier,
            nftTreeNumber:       treeNumber,
            overallWinnerCommit: 0,
            batchCount:          0,
            deadline:            deadline,
            settlementDeadline:  settlementDeadline,
            floorPrice:          floorPrice,
            bidCount:            0,
            sellerPk:            sellerPk
        });

        emit AuctionInitialized(auctionId, commitLocked, revertCommit, nftTokenId, deadline, settlementDeadline, floorPrice, sellerPk);
        return true;
    }

    // -----------------------------------------------------------------------
    // Phase 0b — Alice (bidder) submits a sealed bid — only before deadline
    // -----------------------------------------------------------------------
    //
    // AuctionBid public statement (10 elements):
    //   [0] StAuctionId   — must match an open auction
    //   [1] StTreeNumber  — bidder's USDC sub-tree
    //   [2] StMerkleRoot  — current ERC-20 Merkle root
    //   [3] StNullifier   — Poseidon(sk_A, leafIndex) — burns the input USDC note
    //   [4] StCommitA     — bidder's locked bid commitment (held in escrow)
    //   [5] StCommitB     — USDC payout destination for the seller if this bid wins
    //   [6] StRevertCommit — Erc20CommitmentV2(pk_A, saltRevert, amount, tokenId)
    //   [7] StCtxtHash     — keccak256(abi.encodePacked(keccak256(ctxt1), keccak256(ctxt2))) mod Fr
    //   [8] StFloorPrice   — the auction's floor price; the circuit proves bidAmount >= it
    //   [9] StSellerPk     — the auction's sellerPk; the circuit builds commitB from it
    //
    // The ciphertexts are not part of the proof otherwise, so [7] is what stops a
    // front-runner from registering this bid with ciphertexts of its own.

    function submitBid(
        uint256[8] calldata proof,
        uint256[10] calldata statement,
        bytes      calldata ctxt1,
        bytes      calldata ctxt2
    ) external nonReentrant returns (bool) {
        uint256 auctionId    = statement[0];
        uint256 treeNumber   = statement[1];
        uint256 merkleRoot   = statement[2];
        uint256 nullifier    = statement[3];
        uint256 commitA      = statement[4];
        uint256 commitB      = statement[5];
        uint256 revertCommit = statement[6];

        if (_auctions[auctionId].state != AuctionState.BIDDING) revert AuctionStateMismatch();
        if (block.timestamp >= _auctions[auctionId].deadline)   revert BiddingClosed();
        if (_bids[auctionId][commitA].active)                   revert BidAlreadyExists();
        if (_auctions[auctionId].bidCount >= MAX_BIDS)          revert MaxBidsReached();
        if (statement[7] != _ctxtHash(ctxt1, ctxt2))            revert CiphertextMismatch();
        // The proof shows the bid reaches this floor, so it must be this
        // auction's: otherwise dust bids could fill the MAX_BIDS slots.
        if (statement[8] != _auctions[auctionId].floorPrice)    revert FloorPriceMismatch();
        // The proof shows commitB pays this key, so it must be the seller's:
        // otherwise the winner could make commitB pay themselves, and settlement
        // (which pays out exactly the winning commitB) would hand them the NFT
        // and their money back.
        if (statement[9] != _auctions[auctionId].sellerPk)      revert SellerPkMismatch();

        // Verify the AuctionBid ZK proof.
        _verifyProof(VK_BID, proof, _toArr10(statement));

        // Ensure the Merkle root matches a root the USDC vault accepts.
        if (!ICoinVault(_erc20Vault).verifyRoot(treeNumber, merkleRoot))
            revert InvalidMerkleRoot();

        // Lock the bidder's USDC note so they cannot double-spend it while the
        // auction is live. The note is permanently spent (unlock + nullify) at
        // settlement, withdrawal, or reclaim time — never at submit time.
        ICoinVault(_erc20Vault).lockCoin(treeNumber, nullifier);

        _bids[auctionId][commitA] = BidData({
            active:       true,
            claimed:      false,
            batched:      false,
            commitB:      commitB,
            revertCommit: revertCommit,
            nullifier:    nullifier,
            treeNumber:   treeNumber
        });
        _auctions[auctionId].bidCount++;

        // Publish the ML-KEM capsule and encrypted bid data on-chain so the
        // auctioneer can monitor events and decrypt without trusting off-chain relays.
        emit BidSubmitted(auctionId, commitA, commitB, revertCommit, ctxt1, ctxt2);
        return true;
    }

    // -----------------------------------------------------------------------
    // Phase 0c — Bidder withdraws their bid before the deadline
    // -----------------------------------------------------------------------
    //
    // AuctionWithdraw public statement (2 elements):
    //   [0] StAuctionId — must match an open BIDDING auction
    //   [1] StCommitA   — the bid commitment being withdrawn
    //
    // The ZK proof proves the caller knows the preimage of commitA (i.e., knows
    // saltA), authenticating them as the original bidder. The contract then
    // permanently spends the locked USDC note and inserts the pre-committed
    // revertCommit into the USDC tree under a fresh, unlinkable salt.
    // The bid is marked inactive so submitBatch will reject it.
    //
    // Withdrawal is only permitted while state == BIDDING and before the deadline.
    // After the deadline the auctioneer has already started decrypting bids, and
    // allowing withdrawal at that point would let bidders selectively retract after
    // observing partial batch results.

    function withdrawBid(
        uint256[8] calldata proof,
        uint256[2] calldata statement
    ) external nonReentrant returns (bool) {
        uint256 auctionId = statement[0];
        uint256 commitA   = statement[1];

        // Access state sequentially without caching storage refs to avoid
        // simultaneous live variables exceeding the 16-slot EVM stack limit.
        if (_auctions[auctionId].state != AuctionState.BIDDING) revert AuctionStateMismatch();
        if (block.timestamp >= _auctions[auctionId].deadline)   revert WithdrawalDeadlinePassed();
        if (!_bids[auctionId][commitA].active)                  revert BidNotFound();
        if (_bids[auctionId][commitA].claimed)                  revert BidAlreadyClaimed();

        uint256[] memory inputs = new uint256[](2);
        inputs[0] = auctionId;
        inputs[1] = commitA;
        _verifyProofDyn(VK_WITHDRAW, proof, inputs);

        // Spend the bid note and return funds via revertCommit. Extracted to a
        // helper to bound stack depth (same pattern as _settleUsdcVault).
        _withdrawBidFunds(auctionId, commitA);
        _auctions[auctionId].bidCount--;

        emit BidWithdrawn(auctionId, commitA);
        return true;
    }

    function _withdrawBidFunds(uint256 auctionId, uint256 commitA) internal {
        BidData storage bid = _bids[auctionId][commitA];
        ICoinVault(_erc20Vault).unlockCoin(bid.treeNumber, bid.nullifier);
        ICoinVault(_erc20Vault).nullifyCoin(bid.treeNumber, bid.nullifier);
        uint256[] memory commits = new uint256[](1);
        commits[0] = bid.revertCommit;
        ICoinVault(_erc20Vault).registerCoins(commits);
        bid.active  = false;
        bid.claimed = true;
    }

    // -----------------------------------------------------------------------
    // Phase 1 — Auctioneer opens a batch of up to 100 bids — only after deadline
    // -----------------------------------------------------------------------
    //
    // AuctionBatch public statement (104 elements):
    //   [0]       StAuctionId
    //   [1..100]  StBidCommitA[0..99]  — on-chain commitA values (0 = inactive slot)
    //   [101]     StBatchWinnerCommit  — commitA of the batch winner
    //   [102]     StBatchWinnerPk      — spend public key of the batch winner
    //   [103]     StBatchWinnerAmount  — bid amount of the batch winner
    //
    // The contract verifies every non-zero StBidCommitA[i] was previously
    // registered by submitBid, preventing the auctioneer from including phantom bids.

    function submitBatch(
        uint256      batchId,
        uint256[8]   calldata proof,
        uint256[104] calldata statement
    ) external nonReentrant onlyRole(AUCTIONEER_ROLE) returns (bool) {
        uint256 auctionId = statement[0];

        // settleOptimistic() reads batchId 0 as an empty slot, so a batch stored
        // under it could never be included in a settlement.
        if (batchId == 0)                                        revert InvalidBatchId();
        if (_auctions[auctionId].state != AuctionState.BIDDING) revert AuctionStateMismatch();
        if (block.timestamp < _auctions[auctionId].deadline)    revert BidsStillOpen();
        if (_batches[auctionId][batchId].submitted)              revert BatchAlreadySubmitted();

        // Every active slot must reference a real, unbatched on-chain bid.
        // Marking each bid as batched here prevents the same commitA from
        // appearing in a second submitBatch call (cross-batch duplicate).
        uint256 batchedNow;
        for (uint256 i = 0; i < 100; i++) {
            uint256 commitA = statement[1 + i];
            if (commitA == 0) continue;
            BidData storage b = _bids[auctionId][commitA];
            if (!b.active)  revert UnknownBid(commitA);
            if (b.batched)  revert BidAlreadyBatched(commitA);
            if (_excluded[auctionId][commitA]) revert BidIsExcluded(commitA);
            b.batched = true;
            batchedNow++;
        }
        _batchedBids[auctionId] += batchedNow;

        // Verify the AuctionBatch ZK proof.
        uint256[] memory inputs = new uint256[](104);
        for (uint256 i = 0; i < 104; i++) inputs[i] = statement[i];
        _verifyProofDyn(VK_BATCH, proof, inputs);

        uint256 batchWinnerCommit = statement[101];
        uint256 batchWinnerPk    = statement[102];
        uint256 batchWinnerAmount = statement[103];

        _batches[auctionId][batchId] = BatchResult({
            submitted:         true,
            batchWinnerCommit: batchWinnerCommit,
            batchWinnerPk:     batchWinnerPk,
            batchWinnerAmount: batchWinnerAmount
        });

        if (_auctions[auctionId].batchCount >= 10) revert MaxBatchesExceeded();
        _auctions[auctionId].batchCount++;

        emit BatchProcessed(auctionId, batchId, batchWinnerCommit, batchWinnerAmount);
        return true;
    }

    // -----------------------------------------------------------------------
    // Phase 1b — Auctioneer excludes a bid it cannot open — only after deadline
    // -----------------------------------------------------------------------
    //
    // The bid proof binds the ciphertexts' hash, not that they decrypt to the
    // bid's commitA, and AuctionBatch needs every batched bid's opening. A bid
    // whose ciphertext does not open could otherwise never be batched, and
    // settlement (which needs every live bid batched) could never happen.
    //
    // Excluding a bid is recorded onchain with the key the auctioneer derived
    // from its capsule, so anyone can check offchain that it really does not
    // open. The excluded bid cannot be batched or win; its bidder can reclaim
    // it at once.

    function excludeBid(
        uint256 auctionId,
        uint256 commitA,
        bytes calldata openingKey
    ) external nonReentrant onlyRole(AUCTIONEER_ROLE) returns (bool) {
        if (_auctions[auctionId].state != AuctionState.BIDDING) revert AuctionStateMismatch();
        if (block.timestamp < _auctions[auctionId].deadline)    revert BidsStillOpen();
        BidData storage b = _bids[auctionId][commitA];
        if (!b.active)                                           revert UnknownBid(commitA);
        if (b.batched)                                           revert BidAlreadyBatched(commitA);
        if (_excluded[auctionId][commitA])                       revert BidIsExcluded(commitA);

        _excluded[auctionId][commitA] = true;
        _excludedBids[auctionId]++;

        emit BidExcluded(auctionId, commitA, openingKey);
        return true;
    }

    // -----------------------------------------------------------------------
    // Phase 2 — ZK-optimistic settlement: claim now, verify later (or never)
    //
    // AuctionFinal public statement (38 elements):
    //   [0]       StAuctionId
    //   [1..10]   StBatchWinnerCommit[0..9]   — from Phase-1 proofs
    //   [11..20]  StBatchWinnerPk[0..9]
    //   [21..30]  StBatchWinnerAmount[0..9]
    //   [31]      StOverallWinnerCommit        — the winning commitA
    //   [32]      StWinnerPk                   — winner's spend public key
    //   [33]      StWinnerCommitB              — USDC payout for the seller
    //   [34]      StWinnerNftCommit            — new NFT commitment for winner
    //   [35]      StNftTokenId
    //   [36]      StWinningAmount
    //   [37]      StFloorPrice
    // -----------------------------------------------------------------------

    /// @notice Auctioneer posts a settlement claim without verifying the proof
    ///         on-chain. Everything that CAN be checked for free against
    ///         already-verified Phase-1 data (winner selection) is checked
    ///         immediately; only the cryptographic construction of
    ///         StWinnerCommitB / StWinnerNftCommit is deferred.
    function settleOptimistic(
        uint256[8]  calldata proof,
        uint256[38] calldata statement,
        uint256[10] calldata batchIds
    ) external nonReentrant onlyRole(AUCTIONEER_ROLE) returns (bool) {
        uint256 auctionId = statement[0];

        if (_auctions[auctionId].state != AuctionState.BIDDING) revert AuctionStateMismatch();
        if (block.timestamp < _auctions[auctionId].deadline)    revert DeadlineNotReached();

        // Verify all submitted batches are present and no batchId is duplicated.
        // Without this an auctioneer could omit the batch containing the highest
        // bidder or repeat a lower batch to fill all 10 Phase-2 slots.
        //
        // Additionally enforce that batchIds[i] and statement[1+i] agree on
        // zero/non-zero: a phantom slot (batchIds[i] != 0 but statement[1+i] == 0)
        // passes the count check but is silently skipped by _crossCheckBatches,
        // allowing the auctioneer to hide a high-bidding batch from the circuit.
        uint256 nonZeroCount;
        for (uint256 i = 0; i < 10; i++) {
            bool hasId     = batchIds[i] != 0;
            bool hasCommit = statement[1 + i] != 0;
            if (hasId != hasCommit) revert BatchSlotMismatch(i);
            if (!hasId) continue;
            for (uint256 j = 0; j < i; j++) {
                require(batchIds[j] != batchIds[i], "EnygmaAuction: duplicate batchId");
            }
            nonZeroCount++;
        }
        require(
            nonZeroCount == _auctions[auctionId].batchCount,
            "EnygmaAuction: not all batches included"
        );

        _crossCheckBatches(auctionId, statement, batchIds);

        // Everything the contract can check from public data is checked now, so a
        // claim that could never be applied is refused instead of parked.
        _validateClaim(auctionId, statement);

        if (statement[35] != _auctions[auctionId].nftTokenId) revert InvalidNftTokenId();
        if (statement[37] != _auctions[auctionId].floorPrice) revert FloorPriceMismatch();

        OptimisticClaim storage claim = _claims[auctionId];
        claim.pending           = true;
        claim.auctioneer        = msg.sender;
        claim.challengeDeadline = block.timestamp + challengeWindow;
        claim.proof             = proof;
        claim.batchIds          = batchIds;
        claim.statement         = statement;

        _auctions[auctionId].state = AuctionState.PENDING_SETTLEMENT;

        emit AuctionSettlementProposed(
            auctionId, msg.sender, statement[31], statement[36], claim.challengeDeadline
        );
        return true;
    }

    /// @notice Anyone can force real verification of a pending claim's proof
    ///         within the challenge window. Resolves immediately and deterministically
    ///         — Groth16 verification is a one-shot check. Invalid proof voids the
    ///         claim and reopens bidding; valid proof finalizes settlement.
    // Gas verifyFinalProof() gives the verifier call, exactly. Verifying the
    // 38-input AuctionFinal proof costs about 712,000 gas from that call (93
    // cold storage loads for the key, 38 ecMul and 39 ecAdd, a 4-pair
    // pairing); this is about twice that. A proof that verifies never needs
    // more, so a verifier call that fails with this much gas failed because
    // the proof is false or malformed, never for lack of gas.
    uint256 private constant CHALLENGE_VERIFY_GAS = 1_500_000;
    // Gas spent between verifyFinalProof()'s gasleft() check and the CALL
    // (ABI-encoding the proof and the 38 inputs, the cold account access).
    uint256 private constant VERIFY_CALL_OVERHEAD = 20_000;

    // BUGFIX: this used to be an `internal` helper (`_verifyFinalProof`) called
    // directly from challengeSettlement(). That alone wasn't enough — the
    // Solidity/Yul optimizer inlines small internal functions back into their
    // caller, which re-merged this code's locals (the `inputs` memory array,
    // the try/catch's `ok`) with everything else already live in
    // challengeSettlement() (claim storage pointer, auctionId, the later
    // finalStatement copy), reproducing the exact same "Variable ... is 1 too
    // deep in the stack" error even after the split.
    //
    // Marking this `external` and calling it via `this.verifyFinalProof(...)`
    // below forces a genuine EVM CALL rather than a Yul-level inline — the
    // callee gets its own separate stack frame that cannot be merged with the
    // caller's, which is what actually fixes the stack-too-deep (the same
    // technique `_applySettlement`'s own helper split silently relied on
    // working, but here the optimizer's inliner defeated a same-visibility
    // internal split). `view` because verifyProof() itself is view — no state
    // is touched, so this is safe as a self-call with no reentrancy exposure.
    function verifyFinalProof(uint256 auctionId) external view returns (bool) {
        OptimisticClaim storage claim = _claims[auctionId];
        uint256[] memory inputs = new uint256[](38);
        for (uint256 i = 0; i < 38; i++) inputs[i] = claim.statement[i];
        SnarkProof memory proof = _makeSnarkProof(claim.proof);

        // A CALL is given at most 63/64 of the gas left (EIP-150). With less than
        // this, the verifier would run with less than CHALLENGE_VERIFY_GAS and an
        // out-of-gas would read as "invalid", so the whole call reverts instead.
        require(
            gasleft() >= CHALLENGE_VERIFY_GAS + CHALLENGE_VERIFY_GAS / 63 + VERIFY_CALL_OVERHEAD,
            "EnygmaAuction: insufficient gas for verification"
        );
        try IVerifier(_verifier).verifyProof{gas: CHALLENGE_VERIFY_GAS}(VK_FINAL, proof, inputs) returns (bool ok) {
            return ok;
        } catch {
            // The verifier reverted with CHALLENGE_VERIFY_GAS to spend: the proof
            // is malformed (a point off the curve, a coordinate out of range).
            return false;
        }
    }

    // BUGFIX: extracted out of challengeSettlement()'s "claim is valid" branch
    // for the same stack-too-deep reason documented on verifyFinalProof() above
    // — even after that first extraction, the finalStatement memory copy plus
    // the _applySettlement() call, combined with the external call's own
    // overhead, still pushed challengeSettlement() over the stack limit.
    function finalizeChallengedSettlement(uint256 auctionId) external {
        require(msg.sender == address(this), "EnygmaAuction: internal only");
        OptimisticClaim storage claim = _claims[auctionId];
        uint256[38] memory finalStatement = claim.statement;
        delete _claims[auctionId];
        _applySettlement(auctionId, finalStatement);
    }

    function challengeSettlement(uint256 auctionId) external nonReentrant returns (bool) {
        if (_auctions[auctionId].state != AuctionState.PENDING_SETTLEMENT) revert NoPendingSettlement();
        if (block.timestamp >= _claims[auctionId].challengeDeadline) revert ChallengeWindowClosed();

        // Reverts, and the whole challenge with it, when too little gas is left
        // to give the verifier CHALLENGE_VERIFY_GAS.
        bool valid = this.verifyFinalProof(auctionId);

        if (!valid) {
            // Auctioneer's claim was fraudulent (or malformed) — void the claim
            // and reopen bidding so the auctioneer can resubmit via settleOptimistic().
            delete _claims[auctionId];
            _auctions[auctionId].state = AuctionState.BIDDING;
            emit AuctionSettlementChallenged(auctionId, msg.sender, true);
            return true;
        }

        // Claim is valid — finalize settlement now that validity is proven.
        emit AuctionSettlementChallenged(auctionId, msg.sender, false);
        this.finalizeChallengedSettlement(auctionId);
        return true;
    }

    /// @notice Anyone can finalize an unchallenged claim once the challenge window
    ///         has elapsed. Trusts the claim without ever invoking the verifier.
    function finalizeSettlement(uint256 auctionId) external nonReentrant returns (bool) {
        if (_auctions[auctionId].state != AuctionState.PENDING_SETTLEMENT) revert NoPendingSettlement();
        if (block.timestamp < _claims[auctionId].challengeDeadline) revert ChallengeWindowOpen();

        // Reuses finalizeChallengedSettlement() — identical logic to what
        // challengeSettlement() does once a claim is proven valid; see the
        // stack-too-deep comment there for why this is a real external call
        // rather than duplicating the body inline here.
        this.finalizeChallengedSettlement(auctionId);
        return true;
    }

    // -----------------------------------------------------------------------
    // Phase 3 — Bob cancels the auction while bidding is open
    // -----------------------------------------------------------------------
    //
    // AuctionRevert public statement (4 elements):
    //   [0] StAuctionId
    //   [1] StCommitLocked   — must match auctions[id].commitLocked
    //   [2] StNftTokenId     — must match auctions[id].nftTokenId
    //   [3] StRevertedCommit — fresh commitment, re-inserted into the NFT tree
    //
    // Bob may cancel while the auction is in BIDDING state, before its deadline.
    // The ZK proof proves he owns the locked note.
    // Bidders reclaim their USDC via reclaimBid() once the auction is CANCELED.

    function revertAuction(
        uint256[8] calldata proof,
        uint256[4] calldata statement
    ) external nonReentrant returns (bool) {
        uint256 auctionId      = statement[0];
        uint256 commitLocked   = statement[1];
        uint256 nftTokenId     = statement[2];
        uint256 revertedCommit = statement[3];

        AuctionCore storage a = _auctions[auctionId];
        if (a.state != AuctionState.BIDDING)   revert AuctionStateMismatch();
        // Bob may cancel only while bidding is open. After the deadline the
        // auctioneer's submitBatch() carries the batch winners' amounts, and it
        // is visible in the mempool before it is mined, so a seller allowed to
        // cancel until the first batch lands could read the result there and
        // front-run it. An auction nobody settles is released by recoverAuction()
        // after settlementDeadline.
        if (block.timestamp >= a.deadline)     revert BiddingClosed();
        if (a.batchCount != 0)                 revert BatchesAlreadySubmitted();
        if (commitLocked != a.commitLocked)    revert CommitLockedMismatch();
        if (nftTokenId    != a.nftTokenId)     revert InvalidNftTokenId();

        uint256[] memory inputs = new uint256[](4);
        for (uint256 i = 0; i < 4; i++) inputs[i] = statement[i];
        _verifyProofDyn(VK_REVERT, proof, inputs);

        // Spend Bob's locked NFT note: unlock then permanently nullify — the
        // same vault calls as settlement, so a chain observer cannot distinguish
        // "sold" from "canceled" at the vault-spend level.
        ICoinVault(_erc721Vault).unlockCoin(a.nftTreeNumber, a.nftNullifier);
        ICoinVault(_erc721Vault).nullifyCoin(a.nftTreeNumber, a.nftNullifier);

        // Insert the freshly-salted commitment — no public link back to commitLocked.
        uint256[] memory nftCommits = new uint256[](1);
        nftCommits[0] = revertedCommit;
        ICoinVault(_erc721Vault).registerCoins(nftCommits);

        a.state = AuctionState.CANCELED;

        emit AuctionReverted(auctionId, revertedCommit);
        return true;
    }

    // -----------------------------------------------------------------------
    // Phase 3b — Timeout recovery: anyone triggers after settlement deadline
    // -----------------------------------------------------------------------
    //
    // If the auctioneer has not settled by settlementDeadline, anyone can call
    // recoverAuction() to return Bob's NFT via the pre-committed revert commitment
    // that was proven well-formed at initAuction() time. No new ZK proof required.
    //
    // After this call, individual losing bidders reclaim their USDC via reclaimBid().

    function recoverAuction(uint256 auctionId) external nonReentrant returns (bool) {
        AuctionCore storage a = _auctions[auctionId];
        if (a.state == AuctionState.PENDING_SETTLEMENT) {
            // A claim still pending a grace period after its challenge window
            // closed is released here, so the NFT and every bid cannot stay locked
            // forever. An unchallenged claim stands, though, so it is finalized if
            // it can be applied: cancelling one merely because nobody called
            // finalizeSettlement() would take the auction from its winner. Only a
            // claim whose settlement reverts is cancelled.
            uint256 releaseAt = _claims[auctionId].challengeDeadline + STUCK_CLAIM_GRACE;
            if (releaseAt < a.settlementDeadline) releaseAt = a.settlementDeadline;
            if (block.timestamp < releaseAt) revert SettlementDeadlineNotReached();
            // Enough gas that the settlement attempt cannot fail for lack of it:
            // otherwise a caller could make a healthy claim look stuck.
            require(gasleft() >= RECOVER_FINALIZE_GAS, "EnygmaAuction: insufficient gas to try the settlement");
            try this.finalizeChallengedSettlement(auctionId) {
                return true;
            } catch {
                delete _claims[auctionId];
            }
        } else {
            if (a.state != AuctionState.BIDDING)           revert AuctionStateMismatch();
            if (block.timestamp < a.settlementDeadline)    revert SettlementDeadlineNotReached();
        }

        // Spend Bob's locked NFT note: unlock then permanently nullify.
        ICoinVault(_erc721Vault).unlockCoin(a.nftTreeNumber, a.nftNullifier);
        ICoinVault(_erc721Vault).nullifyCoin(a.nftTreeNumber, a.nftNullifier);

        // Insert the pre-committed revert commitment — no ZK proof needed because
        // AuctionLock circuit already proved it is well-formed and unlinkable from
        // commitLocked (different salt, AssertIsDifferent enforced in-circuit).
        uint256[] memory nftCommits = new uint256[](1);
        nftCommits[0] = a.revertCommit;
        ICoinVault(_erc721Vault).registerCoins(nftCommits);

        a.state = AuctionState.CANCELED;

        emit AuctionRecovered(auctionId, a.revertCommit);
        return true;
    }

    // -----------------------------------------------------------------------
    // Phase 4 — Bidders reclaim their locked USDC
    // -----------------------------------------------------------------------
    //
    // No ZK proof is required. The contract checks:
    //   1. Auction is SETTLED or CANCELED, or the auctioneer excluded the bid.
    //   2. commitA was registered by submitBid.
    //   3. commitA is not the overall winner's commitment (always false when CANCELED).
    //   4. commitA has not already been reclaimed.
    //
    // On success, the bidder's pre-committed revertCommit is inserted into the
    // ERC-20 Merkle tree. Using revertCommit (not commitA) breaks the on-chain
    // link between the public bid and the returned note, preserving privacy.

    function reclaimBid(
        uint256 auctionId,
        uint256 commitA
    ) external nonReentrant returns (bool) {
        AuctionState state = _auctions[auctionId].state;
        if (state != AuctionState.SETTLED && state != AuctionState.CANCELED && !_excluded[auctionId][commitA])
            revert AuctionStateMismatch();
        if (!_bids[auctionId][commitA].active)                  revert BidNotFound();
        if (_bids[auctionId][commitA].claimed)                  revert BidAlreadyClaimed();
        if (commitA == _auctions[auctionId].overallWinnerCommit) revert WinnerCannotReclaim();

        // Permanently spend the bidder's locked USDC note and insert the
        // pre-committed revert commitment. Extracted to avoid stack-depth issues.
        _withdrawBidFunds(auctionId, commitA);

        emit BidReclaimed(auctionId, commitA);
        return true;
    }

    // -----------------------------------------------------------------------
    // View helpers
    // -----------------------------------------------------------------------

    /// @notice The seller payout key every bid's commitB must pay (see initAuction()).
    function getSellerPk(uint256 auctionId) external view returns (uint256) {
        return _auctions[auctionId].sellerPk;
    }

    function getAuctionState(uint256 auctionId) external view returns (AuctionState) {
        return _auctions[auctionId].state;
    }

    function getAuctionCore(uint256 auctionId) external view returns (
        AuctionState state,
        uint256 nftTokenId,
        uint256 commitLocked,
        uint256 revertCommit,
        uint256 overallWinnerCommit,
        uint256 batchCount,
        uint256 deadline,
        uint256 settlementDeadline,
        uint256 floorPrice,
        uint256 bidCount
    ) {
        AuctionCore storage a = _auctions[auctionId];
        return (
            a.state, a.nftTokenId, a.commitLocked, a.revertCommit,
            a.overallWinnerCommit, a.batchCount, a.deadline,
            a.settlementDeadline, a.floorPrice, a.bidCount
        );
    }

    function getBid(
        uint256 auctionId,
        uint256 commitA
    ) external view returns (BidData memory) {
        return _bids[auctionId][commitA];
    }

    function getBatchResult(
        uint256 auctionId,
        uint256 batchId
    ) external view returns (BatchResult memory) {
        return _batches[auctionId][batchId];
    }

    function getOptimisticClaim(uint256 auctionId) external view returns (OptimisticClaim memory) {
        return _claims[auctionId];
    }

    // -----------------------------------------------------------------------
    // Internal helpers
    // -----------------------------------------------------------------------

    /// @dev Public-data checks on a settlement claim. The batch winners' public keys and
    ///      amounts are public and were proven in Phase 1, so the winner selection, the
    ///      floor and the seller's payout commitment can all be checked without the
    ///      Phase-2 proof. Only the NFT commitment for the winner (statement[34]) still
    ///      depends on that proof.
    function _validateClaim(uint256 auctionId, uint256[38] calldata statement) internal view {
        AuctionCore storage a = _auctions[auctionId];

        // Every live bid must sit in a submitted batch or have been excluded,
        // publicly, with excludeBid: otherwise the auctioneer could leave the
        // highest bid out unseen.
        if (_batchedBids[auctionId] + _excludedBids[auctionId] != a.bidCount) revert BidsNotAllBatched();

        // The overall winner must be one of the verified batch winners and must
        // carry the highest amount among them.
        uint256 winnerCommit = statement[31];
        uint256 maxAmount;
        uint256 winnerSlot = type(uint256).max;
        for (uint256 i = 0; i < 10; i++) {
            uint256 slotCommit = statement[1 + i];
            if (slotCommit == 0) continue;
            if (statement[21 + i] > maxAmount) maxAmount = statement[21 + i];
            if (slotCommit == winnerCommit) winnerSlot = i;
        }
        require(winnerSlot != type(uint256).max, "EnygmaAuction: overall winner not in any verified batch");
        if (statement[11 + winnerSlot] != statement[32]) revert BatchResultMismatch(winnerSlot); // winner pk
        if (statement[21 + winnerSlot] != statement[36]) revert WinnerAmountMismatch();
        if (statement[36] != maxAmount)                  revert WinnerNotHighest();
        if (statement[36] < a.floorPrice)                revert BelowFloorPrice();

        // The payout must go to the commitB the winner published with the bid.
        BidData storage winnerBid = _bids[auctionId][winnerCommit];
        if (!winnerBid.active)                           revert UnknownBid(winnerCommit);
        if (statement[33] != winnerBid.commitB)          revert PayoutCommitMismatch();
    }

    /// @dev Cross-references each active batch slot in an AuctionFinal statement
    ///      against the stored Phase-1 result. This is pure public-data checking
    ///      (no ZK proof needed) since BatchResults were already proven on-chain.
    function _crossCheckBatches(
        uint256 auctionId,
        uint256[38] calldata statement,
        uint256[10] calldata batchIds
    ) internal view {
        for (uint256 i = 0; i < 10; i++) {
            uint256 slotCommit = statement[1 + i];
            if (slotCommit == 0) continue;

            BatchResult storage br = _batches[auctionId][batchIds[i]];
            if (!br.submitted)                            revert BatchNotFound();
            if (br.batchWinnerCommit != slotCommit)       revert BatchResultMismatch(i);
            if (br.batchWinnerPk     != statement[11 + i]) revert BatchResultMismatch(i);
            if (br.batchWinnerAmount != statement[21 + i]) revert BatchResultMismatch(i);
        }
    }

    /// @dev Shared settlement application, invoked from a failed challenge
    ///      (proof turned out valid) and from finalizeSettlement(). This
    ///      is the single place that releases funds and flips state to SETTLED,
    ///      so every entry path re-checks nftTokenId/floorPrice consistency.
    ///      All vault interaction is delegated to focused helpers to stay within
    ///      the EVM 16-slot stack limit when viaIR + optimizer are in use.
    function _applySettlement(uint256 auctionId, uint256[38] memory statement) internal {
        _checkAndFinalizeState(auctionId, statement[31], statement[35], statement[37]);
        _settleNftVault(auctionId, statement[34]);
        _settleUsdcVault(auctionId, statement[31], statement[33]);
        emit AuctionSettled(auctionId, statement[31], statement[33], statement[34], statement[36]);
    }

    function _checkAndFinalizeState(
        uint256 auctionId,
        uint256 overallWinnerCommit,
        uint256 nftTokenId,
        uint256 floorPrice
    ) internal {
        AuctionCore storage a = _auctions[auctionId];
        if (nftTokenId != a.nftTokenId) revert InvalidNftTokenId();
        if (floorPrice  != a.floorPrice) revert FloorPriceMismatch();
        a.overallWinnerCommit = overallWinnerCommit;
        a.state               = AuctionState.SETTLED;
    }

    function _settleNftVault(uint256 auctionId, uint256 nftCommit) internal {
        AuctionCore storage a = _auctions[auctionId];
        ICoinVault(_erc721Vault).unlockCoin(a.nftTreeNumber, a.nftNullifier);
        ICoinVault(_erc721Vault).nullifyCoin(a.nftTreeNumber, a.nftNullifier);
        uint256[] memory commits = new uint256[](1);
        commits[0] = nftCommit;
        ICoinVault(_erc721Vault).registerCoins(commits);
    }

    function _settleUsdcVault(
        uint256 auctionId,
        uint256 winnerCommit,
        uint256 payoutCommit
    ) internal {
        BidData storage winnerBid = _bids[auctionId][winnerCommit];
        // Bind settlement to exactly the commitB Alice published at submitBid time.
        // Without this check the AuctionFinal circuit's private WtPkBob witness
        // lets the auctioneer substitute an arbitrary recipient for the USDC payout.
        require(payoutCommit == winnerBid.commitB, "EnygmaAuction: payout commitment mismatch");
        ICoinVault(_erc20Vault).unlockCoin(winnerBid.treeNumber, winnerBid.nullifier);
        ICoinVault(_erc20Vault).nullifyCoin(winnerBid.treeNumber, winnerBid.nullifier);
        winnerBid.claimed = true;
        uint256[] memory commits = new uint256[](1);
        commits[0] = payoutCommit;
        ICoinVault(_erc20Vault).registerCoins(commits);
    }

    function _verifyProof(
        uint256    vkId,
        uint256[8] calldata p,
        uint256[]  memory   inputs
    ) internal view {
        bool ok = IVerifier(_verifier).verifyProof(vkId, _makeSnarkProof(p), inputs);
        require(ok, "EnygmaAuction: invalid proof");
    }

    function _verifyProofDyn(
        uint256    vkId,
        uint256[8] memory   p,
        uint256[]  memory   inputs
    ) internal view {
        bool ok = IVerifier(_verifier).verifyProof(vkId, _makeSnarkProof(p), inputs);
        require(ok, "EnygmaAuction: invalid proof");
    }

    /// @dev Converts the flat [ax,ay,bx1,bx0,by1,by0,cx,cy] array emitted by
    ///      the gnark server into the SnarkProof struct expected by IVerifier.
    ///      gnark's G2 element: X.A1 = p[2], X.A0 = p[3]; Y.A1 = p[4], Y.A0 = p[5].
    function _makeSnarkProof(
        uint256[8] memory p
    ) internal pure returns (SnarkProof memory) {
        return SnarkProof({
            a: G1Point(p[0], p[1]),
            b: G2Point([p[2], p[3]], [p[4], p[5]]),
            c: G1Point(p[6], p[7])
        });
    }

    function _toArr6(uint256[6] calldata s) internal pure returns (uint256[] memory a) {
        a = new uint256[](6);
        for (uint256 i = 0; i < 6; i++) a[i] = s[i];
    }

    function _toArr8(uint256[8] calldata s) internal pure returns (uint256[] memory a) {
        a = new uint256[](8);
        for (uint256 i = 0; i < 8; i++) a[i] = s[i];
    }

    /// @dev The value the AuctionBid circuit binds as StCtxtHash.
    function _ctxtHash(bytes calldata ctxt1, bytes calldata ctxt2) internal pure returns (uint256) {
        return uint256(keccak256(abi.encodePacked(keccak256(ctxt1), keccak256(ctxt2)))) % SNARK_SCALAR_FIELD;
    }

    function _toArr10(uint256[10] calldata s) internal pure returns (uint256[] memory a) {
        a = new uint256[](10);
        for (uint256 i = 0; i < 10; i++) a[i] = s[i];
    }

    /// @dev The value the AuctionLock circuit binds as StParamsHash.
    function _paramsHash(
        uint256 auctionId,
        uint256 deadline,
        uint256 settlementDeadline,
        uint256 floorPrice,
        uint256 sellerPk
    ) internal pure returns (uint256) {
        return uint256(keccak256(abi.encode(auctionId, deadline, settlementDeadline, floorPrice, sellerPk))) % SNARK_SCALAR_FIELD;
    }
}
