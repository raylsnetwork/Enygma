// Copyright 2024-2025, Parity Holding Ltd.
// SPDX-License-Identifier: BUSL-1.1

pragma solidity ^0.8.0;

import {IEnygmaDvp} from "../IEnygmaDvp.sol";

interface IAbstractCoinVault {
    // Getting fired whenever a new nullifier is set
    // treeId: the ID of the asset and degisnated merkleTree
    // treeNumber: the sub-tree number.
    // nullifier: the nullifier value that has been registered.
    event Nullifier(
        uint256 indexed vaultId,
        uint256 indexed treeNumber,
        uint256 indexed nullifier
    );

    // Getting fired Whenever a new commitment
    // is generated and added to on-chain merkleTree
    // It carries no position: IMerkle's LeafInserted, logged beside it,
    // gives the tree and index the leaf went to.
    event Commitment(uint256 indexed vaultId, uint256 indexed commitment);

    // Getting fired alongside Commitment for the non-interactive flow.
    // ciphertextI  — ML-KEM-768 capsule (1088 bytes): recipient runs
    //                ss = Decapsulate(sk_view, ciphertextI), then derives
    //                salt_B = HKDF(ss,"note salt") and encKey = HKDF(ss,"encryption key").
    // ciphertextII — AES-256-GCM ciphertext of tokenId||amount keyed by encKey;
    //                an auth failure means the note is not addressed to this key.
    // A change note, output 1 of a Payment-family receipt (a withdrawal's
    // change, or transferV2's output 1), is the exception: its salt is
    // Poseidon(sk, nullifier0), not salt_B, so a scan does not credit it even
    // when its payload opens. Its owner rebuilds it with
    // core.WithdrawChangeNote (see Erc20CoinVault.partialWithdraw).
    event EncryptedNote(
        uint256 indexed vaultId,
        uint256 indexed commitment,
        bytes ciphertextI,
        bytes ciphertextII
    );

    event CoinLocked(
        uint256 indexed vaultId,
        uint256 indexed treeNumber,
        uint256 indexed nullifier
    );

    event CoinUnlocked(
        uint256 indexed vaultId,
        uint256 indexed treeNumber,
        uint256 indexed nullifier
    );

    event OwnershipVerificationReceipt(
        uint256 indexed challenge,
        uint256 indexed vaultId,
        uint256 indexed tokenId,
        uint256 amount
    );

    event PendingProofAdded(IEnygmaDvp.ProofReceipt pendingProof);

    // Fired by Erc20CoinVault's partialWithdraw, partialWithdrawWithRelayerFee
    // and withdrawV2: `amount` left the vault to `recipient` and the rest of
    // the spent note came back as `changeCommitment` (any relayer fee note is
    // only in its Commitment event).
    event PartialWithdrawal(
        uint256 indexed vaultId,
        address indexed recipient,
        uint256 amount,
        uint256 indexed changeCommitment
    );

    error RottenChallenge();
    error InvalidOpening();
    // SECURITY: IVerifier.verifyProof() returns false (rather than reverting)
    // for a well-formed-but-invalid Groth16 proof. Every call site must check
    // this return value and revert with InvalidProof() itself — silently
    // discarding it would let a syntactically valid but unproven "proof"
    // pass as if it were genuine.
    error InvalidProof();
    error InvalidErc721Transfer();
    error InvalidErc20Transfer();
    error InvalidErc1155Transfer();
    error InvalidErc1155BatchTransfer();
    error JoinSplitWithSameCommitments();
    error InvalidMerkleRoot();
    error InvalidNullifier();
    error InvalidNumberOfInputs();
    error InvalidNumberOfOutputs();
    // A legacy ERC721 ownership proof for a note outside tree 0 (see
    // Erc721CoinVault.checkReceiptConditions).
    error LegacyProofOutsideFirstTree();
    error WrongNumberOfIdentifiers();
    error NotImplemented();
    error FungibilityMismatch();

    error ProofReceiptAlreadyAdded();
    error CantSpendLockedCoin();
    error CoinAlreadyUnlocked();
    error InvalidStatmentSize();
    // A receipt whose (numberOfInputs, numberOfOutputs, statement length) is
    // not the exact shape of a circuit this vault accepts.
    error ReceiptShapeMismatch();
    // checkDvpReceiptConditions on a vault that settles no DvP leg.
    error DvpLegNotSupported();
    // A DvP leg whose proof names another vault as the one its note is
    // spent in.
    error DvpLegVaultMismatch();
    error ZeroWithdrawAmount();
    // A deposit into a vault closed to deposits (closeDeposits).
    error DepositsClosed();
    // closeDeposits on a vault, still open to deposits, that holds a note.
    error VaultHoldsNotes();

    error InvalidAuditorPublicKey();

    function getVaultId() external view returns (uint256);
    function getAssetContractAddress() external view returns (address);
    function getHashContractAddress() external view returns (address);
    function getVerifierContractAddress() external view returns (address);
    function getNumberOfAssetIdentifiers() external view returns (uint256);
    function getRoot() external view returns (uint256 root);
    function verifyRoot(
        uint256 treeNumber,
        uint256 root
    ) external view returns (bool);

    function initializeVault(
        // string memory assetSymbol,
        // string memory assetStandard,
        uint256 vaultId,
        uint256 numberOfAssetIdentifiers,
        address assetContractAddress,
        uint256 treeDepth,
        address hashContractAddress,
        address verifierContractAddress,
        address zkAuctionContractAddress
    ) external returns (bool);

    function nullifyFromReceipt(
        IEnygmaDvp.ProofReceipt memory receipt
    ) external returns (bool);

    function registerCoins(
        uint256[] memory commitments
    ) external returns (bool);

    // Closes the vault to deposits for good: EnygmaDvp calls it when it flags
    // the vault mintable (setVaultMintable).
    function closeDeposits() external;

    function lockCoin(
        uint256 treeNumber,
        uint256 nullifier
    ) external returns (bool);

    function unlockCoin(
        uint256 treeNumber,
        uint256 nullifier
    ) external returns (bool);

    function nullifyCoin(
        uint256 treeNumber,
        uint256 nullifier
    ) external returns (bool);

    function insertCommitmentsFromReceipt(
        IEnygmaDvp.ProofReceipt memory receipt
    ) external returns (bool);

    // DvP legs (DvpInitiator or DvpDestination receipts), read by name.
    function nullifyFromDvpReceipt(
        IEnygmaDvp.ProofReceipt memory receipt
    ) external returns (bool);

    function insertCommitmentFromDvpReceipt(
        IEnygmaDvp.ProofReceipt memory receipt
    ) external returns (bool);

    function unlockFromDvpReceipt(
        IEnygmaDvp.ProofReceipt memory receipt
    ) external returns (bool);
    /////////////////////////////////
    // Virtual functions
    /////////////////////////////////

    function deposit(uint256[] memory depositParams) external returns (bool);

    function transfer(
        IEnygmaDvp.ProofReceipt memory receipt
    ) external returns (bool);

    function withdraw(
        uint256[] memory withdrawParams,
        address recipient,
        IEnygmaDvp.ProofReceipt memory receipt
    ) external returns (bool);

    function generateUniqueId(
        uint256[] memory assetIdentifiers
    ) external view returns (uint256);

    // Checks a receipt that is not a DvP leg (for Erc20CoinVault, a
    // Payment-family receipt): a DvP leg goes to checkDvpReceiptConditions.
    function checkReceiptConditions(
        IEnygmaDvp.ProofReceipt memory receipt
    ) external view returns (bool);

    // Checks a DvP leg, read through DvpReceipt: that its proof names this
    // vault as the one its note is spent in, its root, its unspent nullifier
    // and its proof. Each vault takes only its own side's leg
    // (Erc20CoinVault a DvpInitiator, Erc721CoinVault a DvpDestination);
    // any other vault reverts with DvpLegNotSupported.
    function checkDvpReceiptConditions(
        IEnygmaDvp.ProofReceipt memory receipt
    ) external view returns (bool);

    function verifyOwnership(
        uint256[] memory params,
        IEnygmaDvp.ProofReceipt memory receipt
    ) external returns (bool);

    function addPendingProofReceipt(
        IEnygmaDvp.ProofReceipt memory receipt
    ) external returns (bool);

    function getPendingProofReceipt(
        uint256 receiptUniqueId
    ) external view returns (IEnygmaDvp.ProofReceipt memory receipt);

}
