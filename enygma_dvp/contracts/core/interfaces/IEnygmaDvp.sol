// Copyright 2024-2025, Parity Holding Ltd.
// SPDX-License-Identifier: BUSL-1.1

pragma solidity ^0.8.0;

import {PRIVATE_MINT_LEN} from "../contracts/DvpStatementLayout.sol";

// StMessage of a withdrawal proof. The Payment-family circuits (Payment,
// Payment2in, PaymentRelayerFeePublic) accept StMessage 0, a payment, or
// WITHDRAW_MESSAGE, a withdrawal, and every settlement function takes only its
// own value: EnygmaDvp.payment*/the vault's transfer* require 0, the vault's
// partialWithdraw/partialWithdrawWithRelayerFee/withdrawV2 require
// WITHDRAW_MESSAGE, and the DvP entry points refuse it. With one value for
// both, anyone could settle a pending withdrawal as a payment first, turning
// the withdrawn amount into a note no one can spend, or as a full withdrawal
// that drops the change note. A DvP message is a hash, never 1.
uint256 constant WITHDRAW_MESSAGE = 1;

// The token id of every note in an Erc20CoinVault (its TOKEN_ID): a deposit
// and a private mint are refused any other (#592).
uint256 constant ERC20_TOKEN_ID = 0;


interface IEnygmaDvp {
    ///////////////////////////////////////////////
    //                  Structs
    //////////////////////////////////////////////
    struct G1Point {
        uint256 x;
        uint256 y;
    }
    struct G2Point {
        uint256[2] x;
        uint256[2] y;
    }

    struct VerifyingKey {
        G1Point alpha1;
        G2Point beta2;
        G2Point gamma2;
        G2Point delta2;
        G1Point[] ic;
    }

    struct SnarkProof {
        G1Point a;
        G2Point b;
        G1Point c;
    }

    struct EnygmaPrivateMintProof {
        uint256[8] proof;
        uint256[PRIVATE_MINT_LEN] public_signal;
    }

    // struct including the Ownership circuit
    // statement arguments + the proof
    struct ProofReceipt {
        SnarkProof proof;
        uint256[] statement;
        uint256 numberOfInputs;
        uint256 numberOfOutputs;
    }

    struct TransactionMetadata {
        uint256 vaultId;
        uint256 groupId;
        uint256 targetReceiptId; // commitA — what Bob's receiptUniqueId must equal (HIGH-2 fix)
        uint256 proofHash;       // reserved to mitigate potential replay attacks
        uint256 deadline;        // unix timestamp (seconds) after which the swap can be reclaimed
        uint256 swapId;          // Poseidon(Poseidon4(commitA, revertCommitA, nfA, commitB), deadline)
        uint256 revertCommitA;   // Alice's revert commitment, inserted into tree on timeout (CRIT-2 fix)
        uint256 commitB;         // Alice's receiptUniqueId — used to fetch vault receipt by Bob (HIGH-2 fix)
        address initiator;       // Alice's Ethereum address — restricts timeout claims (HIGH-10 fix)
    }

    enum AuctionStateEnum {
        AUCTION_INACTIVE,
        AUCTION_BIDDING,
        AUCTION_OPENNING,
        AUCTION_DECLARE_WINNER,
        AUCTION_CONCLUDED,
        AUCTION_REVERTED // TODO:: add the logic
    }

    enum BidStateEnum {
        BID_INACTIVE,
        BID_SEALED,
        BID_OPENED_PUBLICLY,
        BID_OPENED_PRIVATELY
    }

    struct AuctionData {
        uint256 auctionId;
        AuctionStateEnum auctionState;
        uint256[] uniqueIdParams;
        uint256 vaultId;
        uint256 bidVaultId;
        uint256 groupId;
        uint256 bidGroupId;
        address assetAddress;
        uint256 auctioneerItemPublicKey;
        uint256 sellerFundPublicKey;
        uint256 auctionEndsAtblock;
        IEnygmaDvp.ProofReceipt itemProof;
        uint256 numberOfSubmittedBids;
        uint256 numberOfOpenedBids;
        mapping(uint256 => AuctionBidData) bids;
    }

    struct AuctionBidData {
        BidStateEnum bidState;
        uint256 blindedBid;
        uint256 bidAmount;
        uint256 bidRandom;
        uint256 bidBlockNumber;
        uint256[2] bidCommitments;
        uint256[2] bidTreeNumbers;
        uint256[2] bidNullifiers;
        uint256 receivingPublicKey;
    }

    struct AuditorData {
        uint256 auditorOffchainId;
        uint256 auditorGroupId; // in case of having independent rings of auditors
        uint256[2] auditorPublicKey;
    }

    error AuctionIdMismatch();
    error BlindedBidMismatch();
    error WinningBidOpeningMismatch();
    error NotWinningBidsCountMismatch();
    error BidStateMismatch();
    error RottenChallenge();
    error InvalidOpening();
    error InvalidChallenge();
    error InvalidPaymentMessage();
    // A Payment-family receipt settled with other note ciphertexts than the
    // ones its proof's StCiphertextHash binds (see CiphertextHash.sol).
    error CiphertextHashMismatch();
    // A channel payment for block blockNumber, settled outside
    // blockNumber … blockNumber + CHANNEL_PAYMENT_WINDOW.
    error ChannelPaymentOutsideWindow(uint256 blockNumber, uint256 currentBlock);
    error InvalidDeliveryMessage();
    error JoinSplitWithSameCommitments();
    error InvalidMerkleRoot();
    error InvalidNullifier();
    error InvalidNumberOfInputs();
    error InvalidNumberOfOutputs();
    error NotImplemented();
    error NonFungiblePaymentVault();
    error FungibleDeliveryVault();
    error AuctionAlreadyExists();
    error AuctionStateMismatch();

    error GroupMembershipMismatch();
    error GroupFungibilityMismatch();
    error GroupIdOutOfRange();
    error GroupPairAlreadyRegistered();
    error InvalidSwapGroupPair();
    error InvalidExchangeGroupPair();

    error InvalidPartialProofReceipt();
    error SwapDeadlineExpired();
    error SwapDeadlineMismatch();
    error SwapGroupMismatch();
    error SwapDeadlineMustBeInFuture();
    error SwapNotFound();
    error SwapClosed();
    error CounterVaultMismatch();
    error SwapNotExpiredYet();
    error SwapDeadlineTooFar();
    error SwapDeadlineTooSoon();
    error SwapAlreadyPending();

    error InvalidStatementSize();
    error InvalidVaultId();
    error InvalidPublicKey();
    error InvalidSalt();
    // privateMint: no verifier has been registered (registerPrivateMintVerifier).
    error PrivateMintVerifierNotRegistered();
    // registerPrivateMintVerifier: the address holds no code.
    error PrivateMintVerifierHasNoCode();
    error PublicSignalMismatch();
    // privateMint: the vault has not been flagged mintable (setVaultMintable).
    error VaultNotMintable();
    // privateMint: the PrivateMint statement's TokenId is not ERC20_TOKEN_ID.
    error InvalidTokenId(uint256 tokenId);
    // privateMint: this commitment has been minted before, in any vault.
    error CommitmentAlreadyMinted();
    // paymentWithRelayerFee: the proof's public StFee signal does not match
    // the contract-configured relayerFixedFeeAmount.
    error InvalidRelayerFee();
    // A fee-circuit receipt whose public StFee is not below MAX_FEE_AMOUNT: see
    // Erc20CoinVault.checkReceiptConditions. Also setRelayerFixedFee or
    // setUsdrFixedFee with an amount not below it.
    error FeeOutOfRange();
    // paymentWithUsdrFee: the USDr leg's public StFee or StTokenId signal
    // does not match usdrFixedFeeAmount / usdrTokenId.
    error InvalidUsdrFee();
    // paymentWithUsdrFee: usdrVaultId is not the configured USDr vault (or none
    // has been configured with setUsdrFeeVaultId).
    error InvalidUsdrVault();

    error AuditorAlreadyRegistered(uint256, uint256);
    error AuditorNotRegistered(uint256);

    // unlockReceiptNullifiers: the receipt's note was not locked by
    // lockReceiptNullifiers with this same receipt and the same relayer.
    error NotLockedByCaller();

    // releaseExpiredRelayerLock: the receipt's note holds no relayer lock
    // taken with this same receipt.
    error NotRelayerLocked();

    // releaseExpiredRelayerLock: the lock was taken less than
    // MAX_SWAP_DURATION ago.
    error RelayerLockNotExpired();

    ///////////////////////////////////////////////
    //                  Events
    //////////////////////////////////////////////

    // Getting fired on a successful
    // VerifyOwnership functioncall
    event VerifyOwnershipReceipt(
        uint256 indexed challenge,
        uint256 indexed assetId,
        uint256 indexed tokenId,
        uint256 amountOrOne,
        address assetAddress,
        address senderAddress
    );

    event CoinLocked(
        uint256 indexed assetId,
        uint256 indexed treeNumber,
        uint256 indexed nullifier
    );

    event CoinUnlocked(
        uint256 indexed assetId,
        uint256 indexed treeNumber,
        uint256 indexed nullifier
    );

    event TokenAddedToGroup(
        uint256 indexed vaultId,
        uint256 indexed tokenUniqueId,
        uint256 indexed groupId
    );

    event VaultAddedToGroup(uint256 indexed vaultId, uint256 indexed groupId);

    // event AuctionInitialized(
    //     uint256 indexed auctionId,
    //     uint256 indexed vaultId,
    //     uint256 indexed bidVaultId,
    //     uint256 itemUniqueId,
    //     uint256 sellerFundCoinPublicKey
    // );
    // event AuctionConcluded(
    //     uint256 indexed auctionId,
    //     uint256 indexed winningBlindedBid,
    //     uint256 indexed winningBlockNumber,
    //     uint256 winningBid,
    //     uint256 winningRandom,
    //     uint256 bidCommitment1,
    //     uint256 bidCommitment2,
    //     uint256 itemCommitment
    // );

    // event AuctionBidSubmitted(
    //     uint256 indexed auctionId,
    //     uint256 blindedBid
    // );

    // event AuctionBidOpenedPublicly(
    //     uint256 indexed auctionId,
    //     uint256 indexed blindedBid,
    //     uint256 indexed bidAmount,
    //     uint256 bidRandom
    // );

    // event AuctionBidOpenedPrivately(
    //     uint256 indexed auctionId,
    //     uint256 indexed blindedBid
    // );

    event PendingProofAddedToVault(
        uint256 indexed vaultId,
        uint256 indexed groupId,
        uint256 indexed targetReceiptId,
        IEnygmaDvp.ProofReceipt pendingProof
    );

    event Settled(uint256 indexed receiptId1, uint256 indexed receiptId2);
    event SwapTimedOut(uint256 indexed pendingReceiptId);

    // Emitted when Alice submits the first leg. Contains swap_id so Bob can reference it.
    event SwapInitiated(
        uint256 indexed swapId,
        uint256 indexed commitA,
        uint256 indexed commitB,
        uint256 deadline
    );

    event AuditorRegistered(
        uint256 indexed onchainId,
        uint256 indexed offchainId,
        uint256 indexed groupId,
        uint256[2] publicKey
    );

    event AuditorUnregistered(uint256 indexed onchainId);

    // The owner flagged a vault as open (or closed) to privateMint.
    event VaultMintableSet(uint256 indexed vaultId, bool mintable);

    // An owner call that has no event of its own succeeded: caller made it,
    // selector names the function, and data is the whole calldata (selector
    // included), so the ABI decodes it as the call itself.
    event OwnerCall(address indexed caller, bytes4 indexed selector, bytes data);

    event PrivateMint(
        uint256 indexed vaultId,
        uint256 indexed commitment,
        uint256 indexed cipherText
    );

    // Emitted when Alice sends a note to Bob via the private payment flow.
    // ctxt        — ML-KEM-768 capsule (1088 bytes): Bob runs Decapsulate(sk_view, ctxt)
    //               to recover ss, then derives salt_B = HKDF(ss,"note salt") and
    //               encKey = HKDF(ss,"encryption key").
    // encTxData   — AES-256-GCM ciphertext of (tokenId || amount) keyed by encKey.
    //               An authentication failure means this payment is not addressed to Bob.
    event Payment(
        uint256 indexed vaultId,
        uint256 indexed commitment,
        bytes ctxt,
        bytes encTxData
    );

    // Emitted for a channel payment (channelPayment and its fee forms,
    // channelPaymentWith*, #451/#452). The payee finds
    // it by its tag: for block blockNumber they compute
    // tag = Poseidon("enygma-tag-v1", ss mod p, blockNumber, pk_spend) for
    // every tag channel secret ss they hold. ctxt seals the note's opening
    // (amount, tokenId, salt) under that channel's block key.
    event ChannelPayment(
        uint256 indexed vaultId,
        uint256 indexed blockNumber,
        bytes32 indexed tag,
        uint256 commitment,
        bytes ctxt
    );
    ///////////////////////////////////////////////
    //              Getters
    //////////////////////////////////////////////

    function erc721Vault() external view returns (address);

    function erc20Vault() external view returns (address);

    function erc1155Vault() external view returns (address);

    function enygmaVault() external view returns (address);

    function vaultById(uint256) external view returns (address);

    function name() external view returns (string memory);

    function hashContractAddress() external view returns (address);

    function verifierContractAddress() external view returns (address);

    ///////////////////////////////////////////////
    //         Initialization  Functions
    //////////////////////////////////////////////

    function initializeDvp(address verifierAddress) external returns (bool);

    function registerVault(
        address vaultContractAddress,
        address assetContractAddress,
        uint256 vaultIdentifiersCount,
        uint256 treeDepth
    ) external returns (bool);

    function registerNewVerificationKey(
        VerifyingKey memory vk
    ) external returns (bool);

    function registerEnygmaAuction(
        address enygmaAuctionContractAddress
    ) external returns (bool);

    function registerPrivateMintVerifier(
        address privateMintVerifierAddress
    ) external returns (bool);

    ///////////////////////////////////////////////
    //         Auditor functions
    //////////////////////////////////////////////

    function registerAuditor(
        uint256 auditorOffchainId,
        uint256 auditorGroupId,
        uint256[2] memory auditorPublicKey
    ) external returns (bool);

    function unregisterAuditor(
        uint256 auditorOnchainId
    ) external returns (bool);

    function isAuditorRegistered(
        uint256[2] memory publicKey
    ) external view returns (bool);

    ///////////////////////////////////////////////
    //         Asset Group functions
    //////////////////////////////////////////////

    function registerAssetGroup(
        address assetGroupContractAddress,
        string memory assetGroupName,
        bool isAssetGroupFungible,
        uint256 treeDepth
    ) external returns (bool);

    function addTokenToGroup(
        uint256 vaultId, // id of the vault that the asset belongs to
        uint256[] memory uniqueIdParams, // params that is needed for uniqueId generation
        uint256 groupId
    ) external returns (bool);

    function addVaultToGroup(
        uint256 vaultId, // id of the vault
        uint256 groupId
    ) external returns (bool);

    function isTokenMemberOf(
        uint256 vaultId,
        uint256[] memory uniqueIdParams,
        uint256 groupId
    ) external view returns (bool);

    function isVaultMemberOf(
        uint256 vaultId,
        uint256 groupId
    ) external view returns (bool);

    function isMemberOfFromProofReceipt(
        uint256 vaultId,
        ProofReceipt memory receipt,
        uint256 groupId
    ) external view returns (bool);
    ///////////////////////////////////////////////
    //          Random Oracle functions
    //////////////////////////////////////////////
    function checkAndRegisterChallenge(
        uint256 challenge
    ) external returns (bool);

    ///////////////////////////////////////////////
    //          Swap/mix functions
    //////////////////////////////////////////////
    function swapOnGroupPair(
        ProofReceipt memory paymentProof,
        ProofReceipt memory deliveryProof,
        uint256 paymentVaultId,
        uint256 deliveryVaultId,
        uint256 paymentGroupId,
        uint256 deliveryGroupId
    ) external returns (bool);

    function exchangeOnGroupPair(
        ProofReceipt memory paymentProof,
        ProofReceipt memory deliveryProof,
        uint256 paymentVaultId,
        uint256 deliveryVaultId,
        uint256 paymentGroupId,
        uint256 deliveryGroupId
    ) external returns (bool);

    // HIGH-11 fix: SwapRelayer calls this to verify the vault pair is registered
    // before settling, preventing the second submitter from routing through an
    // arbitrary delivery vault.
    function isRegisteredSwapGroupPair(
        uint256 paymentVaultId,
        uint256 deliveryVaultId
    ) external view returns (bool);

    function swap(
        ProofReceipt memory paymentProof,
        ProofReceipt memory deliveryProof,
        uint256 paymentVaultId,
        uint256 deliveryVaultId
    ) external returns (bool);

    function exchange(
        ProofReceipt memory paymentProof1,
        ProofReceipt memory paymentProof2,
        uint256 paymentVaultId1,
        uint256 paymentVaultId2
    ) external returns (bool);

    function submitPartialSettlement(
        ProofReceipt memory receipt,
        uint256 vaultId,
        uint256 groupId,
        uint256 deadline
    ) external returns (bool);

    // Reclaim a timed-out pending swap. Callable by anyone once deadline has passed.
    // Unlocks the initiator's nullifiers so the original note can be re-spent.
    function claimSwapTimeout(uint256 pendingReceiptId) external returns (bool);

    // payment nullifies Alice's input note(s) and inserts all output commitments.
    // One Payment event is emitted, for the payee's output (index 0).
    //
    // receipt   — a Payment (1 input) or Payment2in (2 inputs) receipt, 2
    //             outputs; every fee-carrying shape has its own entry point.
    // vaultId   — which CoinVault to apply the proof to (e.g. VAULT_ID_ERC20).
    // ctxt      — ML-KEM-768 capsule for output 0 (1088 bytes).
    // encTxData — AES-256-GCM ciphertext of (tokenId || amount) for output 0.
    function payment(
        ProofReceipt memory receipt,
        uint256 vaultId,
        bytes calldata ctxt,
        bytes calldata encTxData
    ) external returns (bool);

    // channelPayment settles a payment over a tag channel as one authorised
    // payload p = (t, C_dest, C_chg, ctxt, nf, π) (#451): a Payment or
    // Payment2in receipt whose StCiphertextHash binds blockNumber, tag and
    // ctxt (CiphertextHash.ofChannelPayment). It settles only in blocks
    // blockNumber … blockNumber + CHANNEL_PAYMENT_WINDOW and emits
    // ChannelPayment for the payee's output (index 0).
    function channelPayment(
        ProofReceipt memory receipt,
        uint256 vaultId,
        uint256 blockNumber,
        bytes32 tag,
        bytes calldata ctxt
    ) external returns (bool);

    // The channel forms of the fee variants below (#452): each settles one
    // shape with that variant's fee checks, binds blockNumber, tag and ctxt
    // as channelPayment does, and emits ChannelPayment for the payee:
    //   - channelPaymentWithFee: a PaymentFee receipt, its StFee == protocolFee;
    //   - channelPaymentWithRelayerFee: a PaymentRelayerFee receipt, its
    //     StFee == relayerFixedFeeAmount;
    //   - channelPaymentWithUsdrFee: a Payment or Payment2in receipt with a
    //     UsdrFee leg checked as paymentWithUsdrFee checks it.
    function channelPaymentWithFee(
        ProofReceipt memory receipt,
        uint256 vaultId,
        uint256 protocolFee,
        uint256 blockNumber,
        bytes32 tag,
        bytes calldata ctxt
    ) external returns (bool);

    function channelPaymentWithRelayerFee(
        ProofReceipt memory receipt,
        uint256 vaultId,
        uint256 blockNumber,
        bytes32 tag,
        bytes calldata ctxt
    ) external returns (bool);

    function channelPaymentWithUsdrFee(
        ProofReceipt memory receipt,
        uint256 vaultId,
        uint256 blockNumber,
        bytes32 tag,
        bytes calldata ctxt,
        ProofReceipt memory usdrReceipt,
        uint256 usdrVaultId,
        bytes calldata usdrCtxt,
        bytes calldata usdrEncTxData
    ) external returns (bool);

    // paymentWithFee is the fee-aware variant of payment(), for a PaymentFee
    // receipt only. The circuit enforces valueIn == Σ(valuesOut) + StFee; the
    // onchain call confirms the statement's fee == protocolFee before
    // accepting the proof. protocolFee is the caller's expectation of the
    // fee, not a protocol policy: no fee is stored for this path, and the fee
    // stays in the vault, with no note to spend it.
    function paymentWithFee(
        ProofReceipt memory receipt,
        uint256 vaultId,
        uint256 protocolFee,
        bytes calldata ctxt,
        bytes calldata encTxData
    ) external returns (bool);

    // paymentWithRelayerFee is the 3-output variant of payment(): Alice pays
    // Bob (output 0), keeps change (output 1), and the relayer earns a
    // spendable fee note (output 2) whose amount is bound in-circuit to the
    // public StFee signal and enforced on-chain against relayerFixedFeeAmount.
    // It takes only a PaymentRelayerFee receipt. relayerFixedFeeAmount binds
    // this route and its channel form only: it is not a protocol-wide fee.
    function paymentWithRelayerFee(
        ProofReceipt memory receipt,
        uint256 vaultId,
        bytes calldata ctxt,
        bytes calldata encTxData
    ) external returns (bool);

    // setRelayerFixedFee (owner-only) configures the fee amount that every
    // paymentWithRelayerFee() proof's public StFee signal must equal.
    function setRelayerFixedFee(uint256 amount) external returns (bool);

    // relayerFixedFeeAmount is the current governance-configured fixed fee —
    // see setRelayerFixedFee.
    function relayerFixedFeeAmount() external view returns (uint256);

    // paymentWithUsdrFee settles a payment (a Payment or Payment2in receipt,
    // against vaultId) and its USDr fee leg, a UsdrFeeCircuit proof (against
    // usdrVaultId, a second, independent relayer-fee asset — its own
    // token/vault/circuit), atomically in one call. The USDr leg's public
    // StFee/StTokenId signals are checked against
    // usdrFixedFeeAmount/usdrTokenId, and its StCiphertextHash against
    // CiphertextHash.ofUsdrFeeLeg(the payment's statement, usdrCtxt,
    // usdrEncTxData), so the leg settles only next to that payment.
    function paymentWithUsdrFee(
        ProofReceipt memory receipt,
        uint256 vaultId,
        bytes calldata ctxt,
        bytes calldata encTxData,
        ProofReceipt memory usdrReceipt,
        uint256 usdrVaultId,
        bytes calldata usdrCtxt,
        bytes calldata usdrEncTxData
    ) external returns (bool);

    // setUsdrFixedFee / setUsdrTokenId (owner-only) configure the two values
    // paymentWithUsdrFee() checks the USDr proof's public signals against.
    function setUsdrFixedFee(uint256 amount) external returns (bool);
    function setUsdrTokenId(uint256 tokenId) external returns (bool);
    // setUsdrFeeVaultId (owner-only) pins the vault paymentWithUsdrFee() accepts
    // for its USDr leg.
    function setUsdrFeeVaultId(uint256 vaultId) external returns (bool);
    function usdrFeeVaultId() external view returns (uint256);
    function usdrFeeVaultSet() external view returns (bool);
    function usdrFixedFeeAmount() external view returns (uint256);
    function usdrTokenId() external view returns (uint256);

    // lockReceiptNullifiers / unlockReceiptNullifiers are used by SwapRelayer
    // to hold a leg's note while awaiting the counterparty's leg. A lock is
    // taken only for a leg that passes its vault's DvP checks (proof, Merkle
    // root, unspent nullifier), and only the relayer that took it, with the
    // same receipt, can release it before it expires.
    function lockReceiptNullifiers(
        ProofReceipt calldata receipt,
        uint256 vaultId
    ) external returns (bool);

    function unlockReceiptNullifiers(
        ProofReceipt calldata receipt,
        uint256 vaultId
    ) external returns (bool);

    // A relayer lock expires MAX_SWAP_DURATION after it is taken; from then on
    // anyone can release it, whether or not its relayer is still authorized.
    function releaseExpiredRelayerLock(
        ProofReceipt calldata receipt,
        uint256 vaultId
    ) external returns (bool);

    // Whether relayer still holds the lock it took on receipt's note.
    function relayerLockHeld(
        address relayer,
        ProofReceipt calldata receipt,
        uint256 vaultId
    ) external view returns (bool);

    ///////////////////////////////////////////////
    //          Private Mint functions
    //////////////////////////////////////////////
    function privateMint(
        uint256 vaultId,
        uint256 commitment,
        EnygmaPrivateMintProof calldata proof
    ) external returns (bool);
}
