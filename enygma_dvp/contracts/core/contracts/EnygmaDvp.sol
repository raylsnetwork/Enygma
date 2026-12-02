// Copyright 2024-2025, Parity Holding Ltd.
// SPDX-License-Identifier: BUSL-1.1

pragma solidity ^0.8.0;
// pragma abicoder v2;

import {IERC721} from "@openzeppelin/contracts/token/ERC721/IERC721.sol";
import {IERC1155} from "@openzeppelin/contracts/token/ERC1155/IERC1155.sol";
import {IERC20} from "@openzeppelin/contracts/token/ERC20/IERC20.sol";
import {AccessControl} from "@openzeppelin/contracts/access/AccessControl.sol";
import {ReentrancyGuard} from "@openzeppelin/contracts/security/ReentrancyGuard.sol";

import {IEnygmaDvp, WITHDRAW_MESSAGE, ERC20_TOKEN_ID} from "../interfaces/IEnygmaDvp.sol";
import {
    PaymentStatementLayout as Psl,
    PAYMENT_LEN,
    PAYMENT2IN_LEN,
    PAYMENT_FEE_LEN,
    PAYMENT_RELAYER_FEE_LEN,
    USDR_FEE_LEN
} from "./PaymentStatementLayout.sol";
import {DvpStatementLayout as Dsl, DVP_INITIATOR_LEN} from "./DvpStatementLayout.sol";
import {DvpReceipt} from "./DvpReceipt.sol";
import {CiphertextHash} from "./CiphertextHash.sol";
import {IEnygmaAuction} from "../interfaces/IEnygmaAuction.sol";
import {IAbstractCoinVault} from "../interfaces/vaults/IAbstractCoinVault.sol";
import {IMerkle} from "../interfaces/vaults/IMerkle.sol";
import {IAssetGroup} from "../interfaces/vaults/IAssetGroup.sol";
import {IPoseidonWrapper} from "../interfaces/IPoseidonWrapper.sol";
import {IVerifier} from "../interfaces/IVerifier.sol";
import {IPrivateMintVerifier} from "../interfaces/IPrivateMintVerifier.sol";

contract EnygmaDvp is IEnygmaDvp, AccessControl, ReentrancyGuard {
    ///////////////////////////////////////////////
    //              Constants
    //////////////////////////////////////////////

    uint256 constant SNARK_SCALAR_FIELD =
        21888242871839275222246405745257275088548364400416034343698204186575808495617;

    // Hard-corded asset Ids
    uint256 constant VAULT_ID_ERC20 = 0;
    uint256 constant VAULT_ID_ERC721 = 1;
    uint256 constant VAULT_ID_ERC1155 = 2;
    uint256 constant VAULT_ID_ENYGMA = 3;
    uint256 constant MAX_NUMBER_OF_VAULTS = 1000;

    uint256 constant GROUP_ID_FUNGIBLES = 0;
    uint256 constant GROUP_ID_NON_FUNGIBLES = 1;

    uint256 constant MAX_NUMBER_OF_GROUPS = 1000;

    // Index of verification keys that has been
    // used directly in EnygmadDvp
    uint256 public constant VK_ID_AUCTION_INIT = 6;
    uint256 public constant VK_ID_AUCTION_BID = 7;
    uint256 public constant VK_ID_AUCTION_PRIVATE_OPENING = 8;
    uint256 public constant VK_ID_AUCTION_NOT_WINNING_BID = 9;

    // A pending swap's proof-bound deadline must be within this window,
    // measured from the transaction that opens the swap.
    uint256 public constant MAX_SWAP_DURATION = 30 days;
    uint256 public constant MIN_SWAP_DURATION = 15 minutes;

    // Exclusive upper bound on the fixed fees, Erc20CoinVault.MAX_FEE_AMOUNT:
    // the circuits' range bound on every note value and fee (10^36).
    uint256 constant MAX_FEE_AMOUNT = 10 ** 36;

    bytes32 public constant DEFAULT_OWNER_ROLE =
        keccak256(abi.encodePacked("ownerRole"));

    bytes32 public constant DEFAULT_AUCTION_ROLE =
        keccak256(abi.encodePacked("AuctionRole"));
    ///////////////////////////////////////////////
    //           Private attributes
    //////////////////////////////////////////////

    // name identifier for Enyg,aDvp smart contract
    string private _name;

    // the address of PoseidonWrapper smart contract
    address private _hashContractAddress;
    // address of generic groth16 verifier smart contract
    address private _genericVerifierContractAddress;
    // address of non-generic verifier that pack the proofs
    // and utilizes the generic Gorth16 verifier smart contract
    address private _verifierContractAddress;

    address private _enygmaAuctionContractAddress;

    // address of private mint verifier smart contract
    address private _privateMintVerifierAddress;

    // mapping from merkleTreeId to merkleTreeAddress
    // to keep track of the asset merkle trees.
    address[] private _coinVaults;
    uint256 _coinVaultsCount;

    mapping(uint256 => bool) private _rottenChallenges;

    mapping(uint256 => bool) private _swapGroupPairs;
    mapping(uint256 => bool) private _exchangeGroupPairs;
    // HIGH-11 fix: direct vault-pair registry populated alongside group-pair registration.
    mapping(uint256 => bool) private _registeredVaultPairs;

    mapping(uint256 => AuctionData) private _auctions;

    address[] private _assetGroups;
    uint256 _assetGroupsCount;

    // mapping from uniqueUTXO id and the vaultId
    // we are using the first output commitment of the receipt as the
    // uniqueId of the receipt
    mapping(uint256 => TransactionMetadata) private _pendingTransactions;

    // Swaps (keyed like _pendingTransactions, by commitB) that have settled or
    // been reclaimed via claimSwapTimeout. Deleting the pending record alone let
    // a late counterparty leg fall through to the first-leg branch and open a
    // new swap that could never settle, locking that leg's note until its own
    // deadline.
    mapping(uint256 => bool) private _closedSwaps;

    // auditor's mapping AuditorId -> AuditorData
    mapping(uint256 => AuditorData) private _registeredAuditors;

    // authorized on-chain relayer contracts (set by owner)
    mapping(address => bool) public authorizedRelayers;

    // A note locked through lockReceiptNullifiers: which relayer and receipt
    // hold it (_relayerLockId(relayer, vaultId, receipt statement)), the
    // relayer itself, and when anyone may release it
    // (releaseExpiredRelayerLock).
    struct RelayerLock {
        bytes32 id;
        address relayer;
        uint256 expiresAt;
    }

    // Each relayer lock, by vault, tree and nullifier. Notes locked by other
    // paths (a pending partial settlement, an auction) have no entry, so
    // neither unlockReceiptNullifiers nor releaseExpiredRelayerLock can
    // release them.
    mapping(uint256 => mapping(uint256 => mapping(uint256 => RelayerLock))) private _relayerLocks;

    // Governance-configured fixed fee that every paymentWithRelayerFee() proof's
    // public StFee signal must equal — see setRelayerFixedFee / paymentWithRelayerFee.
    // It binds only the relayer routes, paymentWithRelayerFee and
    // channelPaymentWithRelayerFee: EnygmaDvp settles a PaymentRelayerFee
    // receipt nowhere else, but Erc20CoinVault's transfer, transferV2 and
    // partialWithdrawWithRelayerFee settle one with the fee its prover chose.
    uint256 public relayerFixedFeeAmount;

    // USDr — a second, independent relayer-fee asset (its own vault/token,
    // its own circuit — see UsdrFeeCircuit / paymentWithUsdrFee).
    // usdrFixedFeeAmount is the governance-configured fee amount the public
    // StFee signal of every USDr fee leg (the UsdrFee receipt settled by
    // paymentWithUsdrFee or channelPaymentWithUsdrFee) must equal.
    // usdrTokenId is the fixed convention value (0, matching every other
    // circuit's WtTokenId convention in this codebase) the leg's public
    // StTokenId signal must equal — config hygiene, not a security-critical
    // check, since each vault already has its own independent tree/nullifier
    // space.
    uint256 public usdrFixedFeeAmount;
    uint256 public usdrTokenId;
    // The vault that holds the USDr asset. paymentWithUsdrFee() only accepts a
    // fee leg against this vault: the proof binds the fee note to whichever
    // vault it was built for, so without this pin a sender could pay the "USDr"
    // fee in any other vault whose proof shape matches (for instance the main
    // token's own vault), and the relayer would be paid in the wrong asset.
    // usdrFeeVaultSet distinguishes "unset" from vault id 0.
    uint256 public usdrFeeVaultId;
    bool public usdrFeeVaultSet;

    // Vaults privateMint may add notes to (setVaultMintable). A private mint
    // creates a note that no deposit backs, so it is refused in any vault not
    // flagged here; every vault starts unflagged, and a flagged vault takes no
    // deposits.
    mapping(uint256 => bool) public mintableVaults;

    // Each commitment privateMint has inserted, in any vault. A mint proof
    // binds no vault and no nonce, and a Groth16 proof can be re-randomized,
    // so the same proof, or another proof of the same commitment, would
    // otherwise mint the note again: each copy a separate leaf, with its own
    // nullifier.
    mapping(uint256 => bool) private _mintedCommitments;
    ///////////////////////////////////////////////
    //              Constructor
    //////////////////////////////////////////////

    // hashContractAddress: poseidon Wrapper contract address
    // genericVerifierContractAddress: Groth16 generic verifier address.
    constructor(
        address hashContractAddress,
        address genericVerifierContractAddress
    ) AccessControl() {
        _name = "EnygmaDVP smart contract";
        _hashContractAddress = hashContractAddress;
        _genericVerifierContractAddress = genericVerifierContractAddress;
        _coinVaults = new address[](MAX_NUMBER_OF_VAULTS);
        _assetGroups = new address[](MAX_NUMBER_OF_GROUPS);
        _setupRole(DEFAULT_OWNER_ROLE, msg.sender);
        // DEFAULT_ADMIN_ROLE administers DEFAULT_OWNER_ROLE (OpenZeppelin's
        // default), so its holder can grant the owner role to another account,
        // such as a Safe or a TimelockController, and revoke it. Without a
        // holder, the owner could only renounce.
        _setupRole(DEFAULT_ADMIN_ROLE, msg.sender);
    }

    ///////////////////////////////////////////////
    //              Public Getters
    //////////////////////////////////////////////
    function name() public view returns (string memory) {
        return _name;
    }

    // Get merkleTree by the hard-coded IDs
    function vaultById(uint256 treeId) public view returns (address) {
        return _coinVaults[treeId];
    }

    function erc721Vault() public view returns (address) {
        return _coinVaults[VAULT_ID_ERC721];
    }

    function erc20Vault() public view returns (address) {
        return _coinVaults[VAULT_ID_ERC20];
    }

    function erc1155Vault() public view returns (address) {
        return _coinVaults[VAULT_ID_ERC1155];
    }

    function enygmaVault() public view returns (address) {
        return _coinVaults[VAULT_ID_ENYGMA];
    }

    function hashContractAddress() public view returns (address) {
        return _hashContractAddress;
    }

    function verifierContractAddress() public view returns (address) {
        return _verifierContractAddress;
    }

    // onlyRole(DEFAULT_OWNER_ROLE) that also emits OwnerCall, with the caller
    // and the calldata, so the change the call makes shows in the logs. Owner
    // calls with an event of their own keep onlyRole. One event for all these
    // calls, rather than one each, keeps EnygmaDvp's code small (EIP-170).
    modifier onlyOwnerLogged() {
        _logOwnerCall();
        _;
    }

    function _logOwnerCall() private {
        _checkRole(DEFAULT_OWNER_ROLE);
        emit OwnerCall(msg.sender, msg.sig, msg.data);
    }

    ///////////////////////////////////////////////
    //       initialization functions
    //////////////////////////////////////////////
    function initializeDvp(
        address verifierAddress
    ) public onlyOwnerLogged returns (bool) {
        // DVP-1 fix: Verifier is now initialized directly by the deployer (via init.go)
        // before this function is called. initializeVerifier is no longer called here
        // because EnygmaDvp.initializeDvp was world-accessible between Verifier deployment
        // and the first initializeDvp call, allowing an attacker to front-run initialization.
        _verifierContractAddress = verifierAddress;
        return true;
    }

    function registerEnygmaAuction(
        address enygmaAuctionContractAddress
    ) public onlyOwnerLogged returns (bool) {
        _enygmaAuctionContractAddress = enygmaAuctionContractAddress;

        // initializing the verifier by registering Snark circuits' verification keys.
        // and the genericGroth16 verifier
        IEnygmaAuction(_enygmaAuctionContractAddress).initializeEnygmaAuction(
            _hashContractAddress,
            _verifierContractAddress
        );

        return true;
    }

    function registerRelayer(
        address relayer
    ) public onlyOwnerLogged returns (bool) {
        authorizedRelayers[relayer] = true;
        return true;
    }

    function deregisterRelayer(
        address relayer
    ) public onlyOwnerLogged returns (bool) {
        authorizedRelayers[relayer] = false;
        return true;
    }

    // Sets the verifier privateMint checks its proofs with, replacing any
    // earlier one; OwnerCall logs the call, and with it the address. The
    // address must hold code now: one with none could be given any code
    // later.
    function registerPrivateMintVerifier(
        address privateMintVerifierAddress
    ) public onlyOwnerLogged returns (bool) {
        if (privateMintVerifierAddress.code.length == 0) revert PrivateMintVerifierHasNoCode();
        _privateMintVerifierAddress = privateMintVerifierAddress;
        return true;
    }

    // Flags a registered vault as open (or closed) to privateMint. A minted
    // note has no deposit behind it, so flagging also closes the vault to
    // deposits for good (closeDeposits), which the vault refuses once it
    // holds a note while still open to deposits. Clearing the flag stops
    // mints only: deposits stay closed.
    function setVaultMintable(
        uint256 vaultId,
        bool mintable
    ) public onlyRole(DEFAULT_OWNER_ROLE) returns (bool) {
        address vault = _coinVaults[vaultId];
        if (vault == address(0)) revert InvalidVaultId();
        if (mintable) IAbstractCoinVault(vault).closeDeposits();
        mintableVaults[vaultId] = mintable;
        emit VaultMintableSet(vaultId, mintable);
        return true;
    }

    function registerNewVerificationKey(
        VerifyingKey memory vk_
    ) public onlyOwnerLogged returns (bool) {
        IVerifier(_verifierContractAddress).addVerificationKey(vk_);
        return true;
    }

    function registerAssetGroup(
        address assetGroupContractAddress,
        string memory assetGroupName,
        bool isAssetGroupFungible,
        uint256 treeDepth
    ) public onlyOwnerLogged nonReentrant returns (bool) {
        uint256 groupId = _assetGroupsCount;
        _assetGroups[groupId] = assetGroupContractAddress;
        IAssetGroup(assetGroupContractAddress).initializeAssetGroup(
            groupId,
            assetGroupName,
            isAssetGroupFungible,
            treeDepth
        );

        _assetGroupsCount++;
        return true;
    }

    function registerVault(
        address vaultContractAddress,
        address assetContractAddress,
        uint256 vaultIdentifiersCount,
        uint256 treeDepth
    ) public onlyOwnerLogged nonReentrant returns (bool) {
        // registering the tree smart contract address and treeId

        uint256 vaultId = _coinVaultsCount;
        _coinVaults[vaultId] = vaultContractAddress;

        // initializing CoinVault
        IAbstractCoinVault(_coinVaults[vaultId]).initializeVault(
            vaultId,
            vaultIdentifiersCount,
            assetContractAddress,
            treeDepth,
            _hashContractAddress,
            _verifierContractAddress,
            _enygmaAuctionContractAddress
        );

        _coinVaultsCount++;

        return true;
    }

    // setRelayerFixedFee configures the fixed fee every paymentWithRelayerFee()
    // proof's public StFee signal is checked against on-chain (see that
    // function below). Without this, any fee amount the prover claims in the
    // proof passes verification — the circuit only proves internal consistency
    // (WtValuesOut[2] == StFee), not that the amount matches any protocol value.
    // Both fixed fees stay below MAX_FEE_AMOUNT, the circuits' bound on every
    // note value: no proof can carry a larger fee, so a larger one would leave
    // its routes nothing they could settle. A new amount applies at once: a
    // receipt proved for the old one then reverts (InvalidRelayerFee, or
    // InvalidUsdrFee for the USDr fee).
    function setRelayerFixedFee(
        uint256 amount
    ) external onlyOwnerLogged returns (bool) {
        if (amount >= MAX_FEE_AMOUNT) revert FeeOutOfRange();
        relayerFixedFeeAmount = amount;
        return true;
    }

    // setUsdrFixedFee / setUsdrTokenId configure paymentWithUsdrFee()'s two
    // on-chain checks against the USDr proof's public StFee/StTokenId
    // signals — see that function below. setUsdrFixedFee's amount is bounded
    // as setRelayerFixedFee's is.
    function setUsdrFixedFee(
        uint256 amount
    ) external onlyOwnerLogged returns (bool) {
        if (amount >= MAX_FEE_AMOUNT) revert FeeOutOfRange();
        usdrFixedFeeAmount = amount;
        return true;
    }

    function setUsdrTokenId(
        uint256 tokenId_
    ) external onlyOwnerLogged returns (bool) {
        usdrTokenId = tokenId_;
        return true;
    }

    // setUsdrFeeVaultId pins the vault paymentWithUsdrFee() accepts for its
    // USDr leg. It must already be registered. Until it is called,
    // paymentWithUsdrFee() reverts InvalidUsdrVault.
    function setUsdrFeeVaultId(
        uint256 vaultId_
    ) external onlyOwnerLogged returns (bool) {
        if (_coinVaults[vaultId_] == address(0)) revert InvalidVaultId();
        usdrFeeVaultId = vaultId_;
        usdrFeeVaultSet = true;
        return true;
    }

    function registerAuditor(
        uint256 auditorOffchainId,
        uint256 auditorGroupId,
        uint256[2] memory auditorPublicKey
    ) public onlyRole(DEFAULT_OWNER_ROLE) returns (bool) {
        // TODO:: check auditorPublicKey be on curve.

        uint256 auditorOnchainId = uint256(
            keccak256(
                abi.encodePacked(auditorPublicKey[0], auditorPublicKey[1])
            )
        );

        // Auditor has not been registered
        if (_registeredAuditors[auditorOnchainId].auditorPublicKey[0] == 0) {
            AuditorData memory newAuditor;
            newAuditor.auditorOffchainId = auditorOffchainId;
            newAuditor.auditorGroupId = auditorGroupId;
            newAuditor.auditorPublicKey = auditorPublicKey;
            _registeredAuditors[auditorOnchainId] = newAuditor;

            emit AuditorRegistered(
                auditorOnchainId,
                auditorOffchainId,
                auditorGroupId,
                auditorPublicKey
            );
        } else {
            revert AuditorAlreadyRegistered(auditorOffchainId, auditorGroupId);
        }

        return true;
    }

    function unregisterAuditor(
        uint256 auditorOnchainId
    ) public onlyRole(DEFAULT_OWNER_ROLE) returns (bool) {
        if (_registeredAuditors[auditorOnchainId].auditorPublicKey[0] == 0) {
            revert AuditorNotRegistered(auditorOnchainId);
        } else {
            delete _registeredAuditors[auditorOnchainId];
            emit AuditorUnregistered(auditorOnchainId);
        }

        return true;
    }

    function isAuditorRegistered(
        uint256[2] memory publicKey
    ) public view returns (bool) {
        uint256 onchainAuditorId = uint256(
            keccak256(abi.encodePacked(publicKey[0], publicKey[1]))
        );

        if (_registeredAuditors[onchainAuditorId].auditorPublicKey[0] != 0) {
            return true;
        } else {
            return false;
        }
    }
    ///////////////////////////////////////////////
    //       Asset Group functions
    //////////////////////////////////////////////

    // HIGH-1 fix: restricted to owner — any caller could register arbitrary swap pairs.
    function registerSwapGroupPair(
        uint256 groupId1,
        uint256 groupId2
    ) public onlyOwnerLogged returns (bool) {
        if (groupId1 >= _assetGroupsCount || groupId2 >= _assetGroupsCount) {
            revert GroupIdOutOfRange();
        }

        // checking group 1 to be fungible
        IAssetGroup assetGroup1 = IAssetGroup(_assetGroups[groupId1]);
        if (!assetGroup1.isFungible()) {
            revert GroupFungibilityMismatch();
        }

        // checking group 2 not to be fungible
        IAssetGroup assetGroup2 = IAssetGroup(_assetGroups[groupId2]);
        if (assetGroup2.isFungible()) {
            revert GroupFungibilityMismatch();
        }

        // generating the groupPairId
        uint256 groupPairId = uint256(
            keccak256(abi.encodePacked(groupId1, groupId2))
        );

        // if already registered revert
        if (_swapGroupPairs[groupPairId]) {
            revert GroupPairAlreadyRegistered();
        } else {
            // if not already registered, register it
            _swapGroupPairs[groupPairId] = true;
        }

        return true;
    }

    function registerExchangeGroupPair(
        uint256 groupId1,
        uint256 groupId2
    ) public onlyOwnerLogged returns (bool) {
        if (groupId1 >= _assetGroupsCount || groupId2 >= _assetGroupsCount) {
            revert GroupIdOutOfRange();
        }

        // checking group 1 to be fungible
        IAssetGroup assetGroup1 = IAssetGroup(_assetGroups[groupId1]);
        if (!assetGroup1.isFungible()) {
            revert GroupFungibilityMismatch();
        }

        // checking group 2 to be fungible
        IAssetGroup assetGroup2 = IAssetGroup(_assetGroups[groupId2]);
        if (!assetGroup2.isFungible()) {
            revert GroupFungibilityMismatch();
        }

        uint256 groupPairId = groupPairId(groupId1, groupId2);
        if (_exchangeGroupPairs[groupPairId]) {
            revert GroupPairAlreadyRegistered();
        } else {
            _exchangeGroupPairs[groupPairId] = true;
        }

        return true;
    }

    function isValidSwapGroupPair(
        uint256 groupId1,
        uint256 groupId2
    ) public view returns (bool) {
        uint256 groupPairId = groupPairId(groupId1, groupId2);
        return _swapGroupPairs[groupPairId];
    }

    // HIGH-11 fix: vault-level pair check used by SwapRelayer to validate the
    // (paymentVaultId, deliveryVaultId) combination before settling.
    function isRegisteredSwapGroupPair(
        uint256 paymentVaultId,
        uint256 deliveryVaultId
    ) external view returns (bool) {
        uint256 pairKey = uint256(keccak256(abi.encodePacked(paymentVaultId, deliveryVaultId)));
        return _registeredVaultPairs[pairKey];
    }

    // registerVaultSwapPair is called by the owner after deploying a new vault pair
    // to authorise it as a valid payment→delivery combination in SwapRelayer.
    function registerVaultSwapPair(
        uint256 paymentVaultId,
        uint256 deliveryVaultId
    ) public onlyOwnerLogged {
        uint256 pairKey = uint256(keccak256(abi.encodePacked(paymentVaultId, deliveryVaultId)));
        _registeredVaultPairs[pairKey] = true;
    }

    function isValidExchangeGroupPair(
        uint256 groupId1,
        uint256 groupId2
    ) public view returns (bool) {
        uint256 groupPairId = groupPairId(groupId1, groupId2);
        return _exchangeGroupPairs[groupPairId];
    }

    function groupPairId(
        uint256 groupId1,
        uint256 groupId2
    ) public pure returns (uint256) {
        return uint256(keccak256(abi.encodePacked(groupId1, groupId2)));
    }

    function addTokenToGroup(
        uint256 vaultId,
        uint256[] memory uniqueIdParams,
        uint256 groupId
    ) public onlyRole(DEFAULT_OWNER_ROLE) returns (bool) {
        IAssetGroup assetGroupContract = IAssetGroup(_assetGroups[groupId]);
        IAbstractCoinVault vaultContract = IAbstractCoinVault(
            _coinVaults[vaultId]
        );

        uint256 uniqueId = vaultContract.generateUniqueId(uniqueIdParams);
        assetGroupContract.insertTokenMember(vaultId, uniqueId);

        emit TokenAddedToGroup(vaultId, uniqueId, groupId);
        return true;
    }

    function addVaultToGroup(
        uint256 vaultId,
        uint256 groupId
    ) public onlyRole(DEFAULT_OWNER_ROLE) returns (bool) {
        IAssetGroup assetGroupContract = IAssetGroup(_assetGroups[groupId]);
        assetGroupContract.insertVaultMember(vaultId);
        emit VaultAddedToGroup(vaultId, groupId);
        return true;
    }

    function isTokenMemberOf(
        uint256 vaultId,
        uint256[] memory uniqueIdParams,
        uint256 groupId
    ) public view returns (bool) {
        IAssetGroup assetGroupContract = IAssetGroup(_assetGroups[groupId]);

        // The same params addTokenToGroup hashes: params[0] is the token id
        // an ERC721 vault reads, so it cannot be dropped here.
        uint256 tokenUniqueId = IAbstractCoinVault(_coinVaults[vaultId])
            .generateUniqueId(uniqueIdParams);

        return assetGroupContract.isTokenMember(vaultId, tokenUniqueId);
    }

    function isVaultMemberOf(
        uint256 vaultId,
        uint256 groupId
    ) public view returns (bool) {
        IAssetGroup assetGroupContract = IAssetGroup(_assetGroups[groupId]);

        return assetGroupContract.isVaultMember(vaultId);
    }

    function isMemberOfFromProofReceipt(
        uint256 vaultId,
        ProofReceipt memory receipt,
        uint256 groupId
    ) public view returns (bool) {
        IAssetGroup assetGroupContract = IAssetGroup(_assetGroups[groupId]);

        return assetGroupContract.isMemberFromProofReceipt(vaultId, receipt);
    }

    ///////////////////////////////////////////////
    //          Swap/exchange functions
    //////////////////////////////////////////////

    // Offset of the output commitments in a receipt settled by the payment
    // entry points, read from the circuit Erc20CoinVault._paymentCircuit
    // would pick: by inputs and outputs, then by statement length where
    // Payment and PaymentFee both have 1 input and 2 outputs. Every payment
    // entry point checks its one exact shape first (the USDr fee leg reads
    // its own layout), so only these four shapes reach it; any other reverts.
    function _commitmentsOutOffset(ProofReceipt memory receipt) internal pure returns (uint256) {
        uint256 numberOfInputs = receipt.numberOfInputs;
        uint256 numberOfOutputs = receipt.numberOfOutputs;
        uint256 length = receipt.statement.length;
        if (numberOfInputs == 2 && numberOfOutputs == 2 && length == PAYMENT2IN_LEN) {
            return Psl.PAYMENT2IN_COMMITMENTS_OUT_OFFSET;
        }
        if (numberOfInputs == 1 && numberOfOutputs == 3 && length == PAYMENT_RELAYER_FEE_LEN) {
            return Psl.PAYMENT_RELAYER_FEE_COMMITMENTS_OUT_OFFSET;
        }
        if (numberOfInputs == 1 && numberOfOutputs == 2) {
            if (length == PAYMENT_LEN) return Psl.PAYMENT_COMMITMENTS_OUT_OFFSET;
            if (length == PAYMENT_FEE_LEN) return Psl.PAYMENT_FEE_COMMITMENTS_OUT_OFFSET;
        }
        revert InvalidStatementSize();
    }

    // A PaymentFee receipt's StFee. Only that exact shape (1 input, 2
    // outputs, PAYMENT_FEE_LEN) has one here: any other receipt reverts
    // InvalidStatementSize, so no other signal (a Payment receipt's
    // StCiphertextHash, say) is read as a fee.
    function _paymentFeeOf(ProofReceipt memory receipt) internal pure returns (uint256) {
        if (receipt.numberOfInputs != 1 || receipt.numberOfOutputs != 2 || receipt.statement.length != PAYMENT_FEE_LEN) {
            revert InvalidStatementSize();
        }
        return receipt.statement[Psl.PAYMENT_FEE_FEE_OFFSET];
    }

    // A PaymentRelayerFee receipt's StFee, likewise: only that exact shape
    // (1 input, 3 outputs, PAYMENT_RELAYER_FEE_LEN) has one here.
    function _relayerFeeOf(ProofReceipt memory receipt) internal pure returns (uint256) {
        if (receipt.numberOfInputs != 1 || receipt.numberOfOutputs != 3 || receipt.statement.length != PAYMENT_RELAYER_FEE_LEN) {
            revert InvalidStatementSize();
        }
        return receipt.statement[Psl.PAYMENT_RELAYER_FEE_FEE_OFFSET];
    }

    // Offset of a Payment-family receipt's StCiphertextHash, by the same
    // shape and length dispatch as _commitmentsOutOffset.
    function _ciphertextHashOffset(ProofReceipt memory receipt) internal pure returns (uint256) {
        uint256 numberOfInputs = receipt.numberOfInputs;
        uint256 numberOfOutputs = receipt.numberOfOutputs;
        uint256 length = receipt.statement.length;
        if (numberOfInputs == 2 && numberOfOutputs == 2 && length == PAYMENT2IN_LEN) {
            return Psl.PAYMENT2IN_CIPHERTEXT_HASH_OFFSET;
        }
        if (numberOfInputs == 1 && numberOfOutputs == 3 && length == PAYMENT_RELAYER_FEE_LEN) {
            return Psl.PAYMENT_RELAYER_FEE_CIPHERTEXT_HASH_OFFSET;
        }
        if (numberOfInputs == 1 && numberOfOutputs == 2) {
            if (length == PAYMENT_LEN) return Psl.PAYMENT_CIPHERTEXT_HASH_OFFSET;
            if (length == PAYMENT_FEE_LEN) return Psl.PAYMENT_FEE_CIPHERTEXT_HASH_OFFSET;
        }
        revert InvalidStatementSize();
    }

    // The ciphertexts a payment* call publishes in its Payment event must be
    // the ones the proof binds (CiphertextHash.sol). Without this check the
    // relayer, or anyone who saw the receipt before it was mined, could
    // settle it first with other ciphertexts: the sender's notes spent, the
    // recipient's note inserted, but never found by the recipient's scan.
    function _requireCiphertextHash(
        ProofReceipt memory receipt,
        bytes calldata ctxt,
        bytes calldata encTxData
    ) internal pure {
        if (receipt.statement[_ciphertextHashOffset(receipt)] != CiphertextHash.ofNote(ctxt, encTxData)) {
            revert CiphertextHashMismatch();
        }
    }

    modifier onlyRelayer() {
        require(authorizedRelayers[msg.sender], "EnygmaDvp: caller is not an authorized relayer");
        _;
    }

    // Lock the note a DvP leg spends, so its prover cannot spend it elsewhere
    // while the counterparty's leg is pending in SwapRelayer. Only callable by
    // an authorized relayer. The leg must pass its vault's DvP checks first
    // (proof, Merkle root, unspent nullifier), so a lock only ever covers a
    // note that a valid proof spends, whoever the relayer is.
    function lockReceiptNullifiers(
        ProofReceipt calldata receipt,
        uint256 vaultId
    ) public onlyRelayer returns (bool) {
        // Reverts with InvalidStatementSize unless the receipt is a DvP leg.
        DvpReceipt.Leg memory leg = DvpReceipt.read(receipt.statement);
        IAbstractCoinVault vault = _relayerLockVault(vaultId);
        vault.checkDvpReceiptConditions(receipt);
        vault.lockCoin(leg.treeNumber, leg.nullifier);
        _relayerLocks[vaultId][leg.treeNumber][leg.nullifier] = RelayerLock({
            id: _relayerLockId(msg.sender, receipt, vaultId),
            relayer: msg.sender,
            expiresAt: block.timestamp + MAX_SWAP_DURATION
        });
        return true;
    }

    // Release a lock placed by lockReceiptNullifiers, when a swap settles or
    // is cancelled. Only callable by an authorized relayer, and only for a note
    // that the same relayer locked with this same receipt.
    function unlockReceiptNullifiers(
        ProofReceipt calldata receipt,
        uint256 vaultId
    ) public onlyRelayer returns (bool) {
        DvpReceipt.Leg memory leg = DvpReceipt.read(receipt.statement);
        if (_relayerLocks[vaultId][leg.treeNumber][leg.nullifier].id != _relayerLockId(msg.sender, receipt, vaultId)) {
            revert NotLockedByCaller();
        }
        delete _relayerLocks[vaultId][leg.treeNumber][leg.nullifier];
        _relayerLockVault(vaultId).unlockFromDvpReceipt(receipt);
        return true;
    }

    // Release a relayer lock once it has expired. Callable by anyone, whether
    // or not the relayer that took the lock is still authorized: the outcome
    // is fixed (the note goes back to its owner). The receipt must be the one
    // locked: the vault unlocks by the receipt's statement, and skips a
    // statement with no Merkle root, which would drop the lock entry and
    // leave the note locked.
    function releaseExpiredRelayerLock(
        ProofReceipt calldata receipt,
        uint256 vaultId
    ) public returns (bool) {
        DvpReceipt.Leg memory leg = DvpReceipt.read(receipt.statement);
        RelayerLock storage held = _relayerLocks[vaultId][leg.treeNumber][leg.nullifier];
        // A note with no lock entry has id 0, which no lock id equals.
        if (held.id != _relayerLockId(held.relayer, receipt, vaultId)) revert NotRelayerLocked();
        if (block.timestamp < held.expiresAt) revert RelayerLockNotExpired();
        delete _relayerLocks[vaultId][leg.treeNumber][leg.nullifier];
        _relayerLockVault(vaultId).unlockFromDvpReceipt(receipt);
        return true;
    }

    // Whether relayer still holds the lock it took on receipt's note, so a
    // caller can tell a lock already released by expiry from one to unlock.
    function relayerLockHeld(
        address relayer,
        ProofReceipt calldata receipt,
        uint256 vaultId
    ) public view returns (bool) {
        DvpReceipt.Leg memory leg = DvpReceipt.read(receipt.statement);
        return _relayerLocks[vaultId][leg.treeNumber][leg.nullifier].id == _relayerLockId(relayer, receipt, vaultId);
    }

    // The registered vault a relayer lock is taken in.
    function _relayerLockVault(uint256 vaultId) private view returns (IAbstractCoinVault) {
        address vault = _coinVaults[vaultId];
        if (vault == address(0)) revert InvalidVaultId();
        return IAbstractCoinVault(vault);
    }

    // Identifies one relayer's lock on one receipt in one vault.
    function _relayerLockId(
        address relayer,
        ProofReceipt calldata receipt,
        uint256 vaultId
    ) private pure returns (bytes32) {
        return keccak256(abi.encode(relayer, vaultId, receipt.statement));
    }

    function submitPartialSettlement(
        ProofReceipt memory receipt,
        uint256 vaultId,
        uint256 groupId,
        uint256 deadline
    ) public nonReentrant returns (bool) {
        // to avoid submission of a payment (0) or withdrawal (WITHDRAW_MESSAGE)
        // proof: neither is a swap leg, and parking one here would lock its
        // note and, on timeout, insert outputs that are not swap refunds. A
        // receipt that is not DvP-shaped is refused before anything is read.
        if (!DvpReceipt.isLeg(receipt.statement)) {
            revert InvalidPartialProofReceipt();
        }
        DvpReceipt.Leg memory leg = DvpReceipt.read(receipt.statement);
        uint256 receiptMessage = leg.message;
        uint256 receiptUniqueId = leg.commitment;
        if (receiptMessage == 0 || receiptMessage == WITHDRAW_MESSAGE || receiptUniqueId == 0) {
            revert InvalidPartialProofReceipt();
        }

        // Both legs prove their deadline and group: the call must name the
        // same ones.
        if (leg.deadline != deadline) revert SwapDeadlineMismatch();
        if (leg.groupId != groupId) revert SwapGroupMismatch();

        // checking the receipt, vaultId and groupId validity
        IAbstractCoinVault(_coinVaults[vaultId]).checkDvpReceiptConditions(
            receipt
        );

        // The leg's vault must belong to the group. A DvP leg carries no
        // asset-group root, so membership is checked against the registered vault.
        if (!IAssetGroup(_assetGroups[groupId]).isVaultMember(vaultId)) {
            revert GroupMembershipMismatch();
        }

        // HIGH-2 fix: Bob's StMessage = swap_id (from DvPDestinationCircuit).
        // _pendingTransactions is now keyed by swapId so Bob's lookup finds Alice's record.
        // HIGH-10 fix: targetReceiptId = commitA (what Bob's receiptUniqueId will be).
        if (
            _pendingTransactions[receiptMessage].targetReceiptId ==
            receiptUniqueId
        ) {
            // Second leg found — check deadline and settle.
            if (block.timestamp > _pendingTransactions[receiptMessage].deadline) {
                revert SwapDeadlineExpired();
            }

            uint256 vaultId2 = _pendingTransactions[receiptMessage].vaultId;
            uint256 groupId2 = _pendingTransactions[receiptMessage].groupId;
            // HIGH-2 fix: look up vault receipt by commitB (Alice's receiptUniqueId),
            // not by receiptMessage (swap_id) which is a different value.
            uint256 commitB2 = _pendingTransactions[receiptMessage].commitB;
            ProofReceipt memory receipt2 = IAbstractCoinVault(
                _coinVaults[vaultId2]
            ).getPendingProofReceipt(commitB2);

            IAbstractCoinVault(_coinVaults[vaultId2]).unlockFromDvpReceipt(receipt2);
            delete _pendingTransactions[receiptMessage];
            _closedSwaps[receiptMessage] = true;

            // Call _settleOnGroupPair directly (bypassing onlyRelayer on the public wrappers)
            // since submitPartialSettlement is itself a permissionless entry point.
            if (!IAssetGroup(_assetGroups[groupId2]).isFungible()) {
                if (!isValidSwapGroupPair(groupId, groupId2)) revert InvalidSwapGroupPair();
                _settleOnGroupPair(receipt, receipt2, vaultId, vaultId2, groupId, groupId2);
            } else if (!IAssetGroup(_assetGroups[groupId]).isFungible()) {
                if (!isValidSwapGroupPair(groupId2, groupId)) revert InvalidSwapGroupPair();
                _settleOnGroupPair(receipt2, receipt, vaultId2, vaultId, groupId2, groupId);
            } else {
                if (!isValidExchangeGroupPair(groupId2, groupId)) revert InvalidExchangeGroupPair();
                _settleOnGroupPair(receipt2, receipt, vaultId2, vaultId, groupId2, groupId);
            }
        } else {
            // A counterparty leg carries the swap key (commitB) as its message.
            // If that swap already settled or timed out, reject the leg rather
            // than opening a new swap with it.
            if (_closedSwaps[receiptMessage]) {
                revert SwapClosed();
            }
            // Only an initiator leg (which carries commitA and revertCommitA)
            // can open a swap; a destination leg has no pending swap to
            // complete.
            if (receipt.statement.length != DVP_INITIATOR_LEN) {
                revert SwapNotFound();
            }

            // receiptUniqueId is the initiator's CommitB; its CommitA is what
            // Alice expects Bob to deliver.
            //
            // HIGH-2 fix (corrected): key _pendingTransactions by commitB.
            // The DvPDestinationCircuit enforces StMessage = commitB, so Bob's
            // receiptMessage = commitB — this is the lookup key Bob uses when settling.
            // Keying by commitB (not a derived swapId) aligns circuit and contract.
            // initiator is informational only (msg.sender of the first leg, which
            // may be a relayer or a front-runner, not the note's owner) — it is
            // deliberately NOT an authorization input for claimSwapTimeout.
            uint256 commitB          = receiptUniqueId;
            // A swap is keyed by commitB, so commitB is what must be fresh: the
            // check above reads this leg's own message (commitA for an
            // initiator), which is not the swap key. Without these, anyone who
            // knows commitB's opening (the counterparty does) could open a
            // second swap with it from another vault in the group, overwriting
            // the pending record: the first initiator's note would stay locked
            // with no record left to time it out, and a closed swap could be
            // reopened.
            if (_closedSwaps[commitB]) {
                revert SwapClosed();
            }
            if (_pendingTransactions[commitB].deadline != 0) {
                revert SwapAlreadyPending();
            }
            if (deadline <= block.timestamp) {
                revert SwapDeadlineMustBeInFuture();
            }
            if (deadline < block.timestamp + MIN_SWAP_DURATION) {
                revert SwapDeadlineTooSoon();
            }
            if (deadline > block.timestamp + MAX_SWAP_DURATION) {
                revert SwapDeadlineTooFar();
            }
            uint256 commitA_expected = receipt.statement[Dsl.DVP_INITIATOR_COMMIT_A_OFFSET];
            // CRIT-1 fix: extract revertCommitA from the circuit's public statement instead of
            // accepting it as a caller-supplied parameter. The circuit constrains it to
            // Poseidon4(pkAlice, revertSalt, valueIn, tokenIdIn) so only Alice can spend it.
            // A caller-supplied value could be front-run to redirect the timeout refund.
            uint256 revertCommitA    = receipt.statement[Dsl.DVP_INITIATOR_REVERT_COMMIT_A_OFFSET];

            _pendingTransactions[commitB].vaultId        = vaultId;
            _pendingTransactions[commitB].groupId         = groupId;
            _pendingTransactions[commitB].targetReceiptId = commitA_expected;
            _pendingTransactions[commitB].deadline        = deadline;
            _pendingTransactions[commitB].swapId          = commitB;
            _pendingTransactions[commitB].revertCommitA   = revertCommitA;
            _pendingTransactions[commitB].commitB         = commitB;
            _pendingTransactions[commitB].initiator        = msg.sender;

            IAbstractCoinVault(_coinVaults[vaultId]).addPendingProofReceipt(receipt);

            emit SwapInitiated(commitB, commitA_expected, commitB, deadline);
            emit PendingProofAddedToVault(vaultId, groupId, receiptMessage, receipt);
        }
        return true;
    }

    // Reclaim a timed-out pending swap.
    // Once the deadline stored in the pending transaction has passed,
    // anyone can call this to unlock the initiator's nullifiers so
    // the original note can be re-spent (e.g. via REVERT_COMMIT_A).
    // CRIT-2 fix: properly handle swap timeout by:
    //   1. Spending (nullifying) Alice's input nullifiers — not just unlocking.
    //   2. Inserting revertCommitA into the vault — Alice can spend this note.
    //
    // Anyone can trigger a timeout after the proof-bound deadline. The
    // refund is spendable only with the initiator's key because the proof
    // fixes the refund commitment.

    function claimSwapTimeout(uint256 pendingReceiptId) public nonReentrant returns (bool) {
        TransactionMetadata storage meta = _pendingTransactions[pendingReceiptId];

        if (meta.deadline == 0) {
            revert SwapNotFound();
        }
        if (block.timestamp <= meta.deadline) {
            revert SwapNotExpiredYet();
        }
        uint256 vaultId       = meta.vaultId;
        uint256 revertCommitA = meta.revertCommitA;

        // Look up the vault receipt using commitB (Alice's receiptUniqueId).
        ProofReceipt memory receipt = IAbstractCoinVault(_coinVaults[vaultId])
            .getPendingProofReceipt(meta.commitB);

        // CRIT-2 fix: nullify Alice's input (mark as permanently spent)
        // then insert revertCommitA so Alice can reclaim her asset.
        // The nullifier was locked by addPendingProofReceipt; unlock first so nullifyFromDvpReceipt succeeds.
        IAbstractCoinVault(_coinVaults[vaultId]).unlockFromDvpReceipt(receipt);
        IAbstractCoinVault(_coinVaults[vaultId]).nullifyFromDvpReceipt(receipt);
        uint256[] memory revertCommits = new uint256[](1);
        revertCommits[0] = revertCommitA;
        IAbstractCoinVault(_coinVaults[vaultId]).registerCoins(revertCommits);

        delete _pendingTransactions[pendingReceiptId];
        _closedSwaps[pendingReceiptId] = true;

        emit SwapTimedOut(pendingReceiptId);
        return true;
    }

    function swap(
        ProofReceipt memory paymentReceipt,
        ProofReceipt memory deliveryReceipt,
        uint256 paymentVaultId,
        uint256 deliveryVaultId
    ) public onlyRelayer returns (bool) {
        // Hard-coded groupIds
        // to enforce fungible payment
        // and non-fungible delivery
        swapOnGroupPair(
            paymentReceipt,
            deliveryReceipt,
            paymentVaultId,
            deliveryVaultId,
            GROUP_ID_FUNGIBLES,
            GROUP_ID_NON_FUNGIBLES
        );
        return true;
    }

    // BUGFIX: nonReentrant moved here from _settleOnGroupPair (see the matching
    // comment there) — this is the actual external entry point for the
    // swap/exchange call family that has no other guard on its call chain.
    function swapOnGroupPair(
        ProofReceipt memory receipt1,
        ProofReceipt memory receipt2,
        uint256 vaultId1,
        uint256 vaultId2,
        uint256 groupId1,
        uint256 groupId2
    ) public onlyRelayer nonReentrant returns (bool) {
        // checking groupId1 and groupId2
        // to be in _swapGroupPairs
        if (!isValidSwapGroupPair(groupId1, groupId2)) {
            revert InvalidSwapGroupPair();
        }

        return
            _settleOnGroupPair(
                receipt1,
                receipt2,
                vaultId1,
                vaultId2,
                groupId1,
                groupId2
            );
    }

    function exchange(
        ProofReceipt memory paymentReceipt1,
        ProofReceipt memory paymentReceipt2,
        uint256 paymentVaultId1,
        uint256 paymentVaultId2
    ) public onlyRelayer returns (bool) {
        // Hard-coded groupIds
        // to enforce fungible payment
        // and fungible payment
        exchangeOnGroupPair(
            paymentReceipt1,
            paymentReceipt2,
            paymentVaultId1,
            paymentVaultId2,
            GROUP_ID_FUNGIBLES,
            GROUP_ID_FUNGIBLES
        );

        return true;
    }

    // BUGFIX: nonReentrant moved here from _settleOnGroupPair (see the matching
    // comment there) — this is the actual external entry point for the
    // swap/exchange call family that has no other guard on its call chain.
    function exchangeOnGroupPair(
        ProofReceipt memory receipt1,
        ProofReceipt memory receipt2,
        uint256 vaultId1,
        uint256 vaultId2,
        uint256 groupId1,
        uint256 groupId2
    ) public onlyRelayer nonReentrant returns (bool) {
        // checking groupId1 and groupId2
        // to be in _exchangeGroupPairs
        if (!isValidExchangeGroupPair(groupId1, groupId2)) {
            revert InvalidExchangeGroupPair();
        }

        return
            _settleOnGroupPair(
                receipt1,
                receipt2,
                vaultId1,
                vaultId2,
                groupId1,
                groupId2
            );
    }

    // Each leg settles only in the group, and up to the deadline, its proof
    // names: a destination leg handed over for one swap cannot be settled
    // after that swap's time, on any path.
    function _checkLegTerms(DvpReceipt.Leg memory leg, uint256 groupId) private view {
        if (leg.groupId != groupId) revert SwapGroupMismatch();
        if (block.timestamp > leg.deadline) revert SwapDeadlineExpired();
    }

    // CRIT-5 fix: reentrancy protection via vault callbacks.
    // Settlement order: nullify inputs FIRST, then insert outputs — prevents
    // the double-spend window where commitments exist before nullifiers are spent.
    //
    // BUGFIX: nonReentrant was on THIS internal function, but it's called from
    // three different places on this same contract: swapOnGroupPair(),
    // exchangeOnGroupPair(), and submitPartialSettlement() (which is itself
    // already nonReentrant). Since OpenZeppelin's ReentrancyGuard tracks one
    // shared _status flag per contract (not per call site), having a guard
    // here AND on submitPartialSettlement meant a legitimate call from
    // submitPartialSettlement into this function tripped "ReentrancyGuard:
    // reentrant call" on itself — a false positive that broke the DvP full-
    // swap settlement path entirely (caught by TestV2DvP_WithDeadline/FullSwap).
    // Moved the guard instead onto swapOnGroupPair()/exchangeOnGroupPair() —
    // the two callers that had no guard elsewhere in their own call chain —
    // so every actual external entry point still has exactly one guard, with
    // no nested double-guard on the shared internal path.
    function _settleOnGroupPair(
        ProofReceipt memory receipt1,
        ProofReceipt memory receipt2,
        uint256 vaultId1,
        uint256 vaultId2,
        uint256 groupId1,
        uint256 groupId2
    ) internal returns (bool) {
        //-----------------------
        // [[VERIFICATION]]
        //-----------------------

        // Each leg's message is the commitment its counterparty's leg inserts.
        DvpReceipt.Leg memory leg1 = DvpReceipt.read(receipt1.statement);
        DvpReceipt.Leg memory leg2 = DvpReceipt.read(receipt2.statement);
        _checkLegTerms(leg1, groupId1);
        _checkLegTerms(leg2, groupId2);
        if (leg1.message != leg2.commitment) {
            revert InvalidPaymentMessage();
        }
        if (leg2.message != leg1.commitment) {
            revert InvalidDeliveryMessage();
        }

        // Every fungible-to-NFT settlement uses an owner-approved vault pair.
        if (isValidSwapGroupPair(groupId1, groupId2) &&
            !_registeredVaultPairs[groupPairId(vaultId1, vaultId2)]) {
            revert InvalidSwapGroupPair();
        }

        IAbstractCoinVault paymentCoinVault = IAbstractCoinVault(
            _coinVaults[vaultId1]
        );
        IAbstractCoinVault deliveryCoinVault = IAbstractCoinVault(
            _coinVaults[vaultId2]
        );

        // Each DvP proof names the vault its prover expects to be paid from
        // (CounterVault): receipt1's prover is paid from vault2 (where
        // receipt2's outputs are inserted) and vice versa. The commitments do
        // not name a vault, so without this a counterparty could pay from
        // another vault in the same asset group.
        if (leg1.counterVault != uint256(uint160(address(deliveryCoinVault)))) {
            revert CounterVaultMismatch();
        }
        if (leg2.counterVault != uint256(uint160(address(paymentCoinVault)))) {
            revert CounterVaultMismatch();
        }

        // Each leg's vault must belong to its group. A DvP leg carries no
        // asset-group root, so membership is checked against the registered vault.
        if (!IAssetGroup(_assetGroups[groupId1]).isVaultMember(vaultId1)) {
            revert GroupMembershipMismatch();
        }

        paymentCoinVault.checkDvpReceiptConditions(receipt1);

        if (!IAssetGroup(_assetGroups[groupId2]).isVaultMember(vaultId2)) {
            revert GroupMembershipMismatch();
        }

        // checking other conditions of the
        deliveryCoinVault.checkDvpReceiptConditions(receipt2);

        //-----------------------
        // [[SETTLEMENT]]
        //-----------------------

        // CRIT-5 fix: nullify inputs BEFORE inserting outputs.
        // This closes the double-spend window: if output insertion fails, inputs
        // are already spent so they cannot be reused in another transaction.
        paymentCoinVault.nullifyFromDvpReceipt(receipt1);
        deliveryCoinVault.nullifyFromDvpReceipt(receipt2);

        // Insert each leg's commitment after inputs are permanently spent.
        paymentCoinVault.insertCommitmentFromDvpReceipt(receipt1);
        deliveryCoinVault.insertCommitmentFromDvpReceipt(receipt2);

        emit Settled(leg2.message, leg1.message);

        return true;
    }

    ///////////////////////////////////////////////
    //          Random oracle functions
    //////////////////////////////////////////////

    function checkAndRegisterChallenge(
        uint256 challenge_
    ) public returns (bool) {
        bool isRotten = _rottenChallenges[challenge_];

        if (isRotten) {
            revert RottenChallenge();
        }

        _rottenChallenges[challenge_] = true;

        return true;
    }

    ///////////////////////////////////////////////
    //          Payment function
    //////////////////////////////////////////////

    // payment nullifies Alice's input notes and inserts all output commitments.
    //
    // Off-chain flow:
    //   ss, ctxt         = ML-KEM.Encapsulate(bob_view_pk)
    //   saltB            = HKDF(ss, "note salt")
    //   encKey           = HKDF(ss, "encryption key")
    //   Commitment_B     = Poseidon(bob_spend_pk, SaltBToField(saltB), amount_B, tokenId)
    //   saltA            = Poseidon(alice_spend_sk, nf0), nf0 = input 0's nullifier
    //   Commitment_A     = Poseidon(alice_spend_pk, saltA, amount_A, tokenId)
    //   encTxData        = AES-GCM-ENC(encKey, tokenId || amount_B)
    //
    // Both commitments are inserted atomically into the Merkle tree.
    // Only Bob's ciphertext is published onchain. Alice stores no salt for her
    // change: enygma_retail_payments' Payment-family circuits require this
    // saltA, and she rebuilds Commitment_A with core.WithdrawChangeNote from
    // her spend key, nf0 (its Nullifier event) and amount_A, which her wallet
    // keeps (no event carries it).
    // A single Payment event is emitted for Bob's commitment (output 0).
    function payment(
        ProofReceipt memory receipt,
        uint256 vaultId,
        bytes calldata ctxt,
        bytes calldata encTxData
    ) public returns (bool) {
        // Only Payment and Payment2in receipts settle here, as in
        // channelPayment: each fee-carrying shape has its own entry point,
        // with its fee checks.
        if (!_isPaymentShape(receipt)) revert InvalidStatementSize();
        if (_coinVaults[vaultId] == address(0)) revert InvalidVaultId();

        // NEW-3 fix: ERC20 JoinSplit circuit does not constrain StMessage in-circuit.
        // Enforce here that retail payment proofs carry message == 0, preventing a
        // prover from embedding arbitrary data in the message which could confuse
        // future protocol features that interpret that slot.
        if (receipt.statement[Psl.PAYMENT_MESSAGE_OFFSET] != 0) revert InvalidPaymentMessage();

        IAbstractCoinVault vault = IAbstractCoinVault(_coinVaults[vaultId]);

        // Verify ZK proof and check nullifier/root validity.
        vault.checkReceiptConditions(receipt);
        _requireCiphertextHash(receipt, ctxt, encTxData);

        // MEDIUM-5 fix: nullify inputs BEFORE inserting outputs — same order as
        // _settleOnGroupPair. Inputs are permanently spent before outputs are
        // created, preventing any double-spend window between the two calls.
        vault.nullifyFromReceipt(receipt);

        // Insert all output commitments into the Merkle tree.
        vault.insertCommitmentsFromReceipt(receipt);

        // Emit a Payment event for Bob's output (index 0) so he can scan and claim his note.
        uint256 commitmentOut = receipt.statement[_commitmentsOutOffset(receipt)];
        emit Payment(vaultId, commitmentOut, ctxt, encTxData);

        return true;
    }

    // How many blocks after its tag's block a channel payment may still land.
    uint256 public constant CHANNEL_PAYMENT_WINDOW = 100;

    // channelPayment settles a payment over a tag channel as one authorised
    // payload p = (t, C_dest, C_chg, ctxt, nf, π) (#451). There is no
    // per-payment ML-KEM capsule: the payer chose the payee's salt and sealed
    // the note's opening in ctxt under the tag channel's key for blockNumber,
    // and the proof's StCiphertextHash binds blockNumber, tag and ctxt, so the
    // payment settles with exactly those or not at all.
    //
    // The proof is made before its block is known, so the payer tags it for
    // a block blockNumber and it settles only in blocks
    // blockNumber … blockNumber + CHANNEL_PAYMENT_WINDOW; the event carries
    // blockNumber, which the payee's per-block scan computes tags for.
    //
    // Only Payment and Payment2in receipts settle here; each fee-carrying
    // shape has its own channel form below, with its variant's fee checks.
    function channelPayment(
        ProofReceipt memory receipt,
        uint256 vaultId,
        uint256 blockNumber,
        bytes32 tag,
        bytes calldata ctxt
    ) public returns (bool) {
        if (!_isPaymentShape(receipt)) revert InvalidStatementSize();
        _settleChannelPayment(receipt, vaultId, blockNumber, tag, ctxt);
        return true;
    }

    // channelPaymentWithFee is paymentWithFee's channel form (#452): a
    // PaymentFee receipt whose fee must equal protocolFee, the caller's
    // expectation as in paymentWithFee, bound to blockNumber, tag and ctxt as
    // in channelPayment. A PaymentRelayerFee receipt settles over a channel
    // through channelPaymentWithRelayerFee.
    function channelPaymentWithFee(
        ProofReceipt memory receipt,
        uint256 vaultId,
        uint256 protocolFee,
        uint256 blockNumber,
        bytes32 tag,
        bytes calldata ctxt
    ) public returns (bool) {
        require(_paymentFeeOf(receipt) == protocolFee, "EnygmaDvp: fee mismatch");
        _settleChannelPayment(receipt, vaultId, blockNumber, tag, ctxt);
        return true;
    }

    // channelPaymentWithRelayerFee is paymentWithRelayerFee's channel form
    // (#452): a PaymentRelayerFee receipt whose fee note (output 2) must hold
    // relayerFixedFeeAmount, bound to blockNumber, tag and ctxt as in
    // channelPayment.
    function channelPaymentWithRelayerFee(
        ProofReceipt memory receipt,
        uint256 vaultId,
        uint256 blockNumber,
        bytes32 tag,
        bytes calldata ctxt
    ) public returns (bool) {
        if (_relayerFeeOf(receipt) != relayerFixedFeeAmount) revert InvalidRelayerFee();
        _settleChannelPayment(receipt, vaultId, blockNumber, tag, ctxt);
        return true;
    }

    // A Payment (1 in, 2 out) or Payment2in (2 in, 2 out) receipt.
    function _isPaymentShape(ProofReceipt memory receipt) internal pure returns (bool) {
        uint256 length = receipt.statement.length;
        return (receipt.numberOfInputs == 1 && receipt.numberOfOutputs == 2 && length == PAYMENT_LEN)
            || (receipt.numberOfInputs == 2 && receipt.numberOfOutputs == 2 && length == PAYMENT2IN_LEN);
    }

    // Settles a channel payment whose shape and fee its entry point checked:
    // the window, the proof, the binding of blockNumber, tag and ctxt, then
    // the notes, and the ChannelPayment event for the payee's output 0.
    function _settleChannelPayment(
        ProofReceipt memory receipt,
        uint256 vaultId,
        uint256 blockNumber,
        bytes32 tag,
        bytes calldata ctxt
    ) internal {
        if (_coinVaults[vaultId] == address(0)) revert InvalidVaultId();
        // As in payment(): the Payment circuits do not constrain StMessage.
        // It is the first signal of every Payment-family statement.
        if (receipt.statement[Psl.PAYMENT_MESSAGE_OFFSET] != 0) revert InvalidPaymentMessage();
        if (block.number < blockNumber || block.number - blockNumber > CHANNEL_PAYMENT_WINDOW) {
            revert ChannelPaymentOutsideWindow(blockNumber, block.number);
        }

        IAbstractCoinVault vault = IAbstractCoinVault(_coinVaults[vaultId]);
        vault.checkReceiptConditions(receipt);
        if (receipt.statement[_ciphertextHashOffset(receipt)] != CiphertextHash.ofChannelPayment(blockNumber, tag, ctxt)) {
            revert CiphertextHashMismatch();
        }

        // Inputs are spent before outputs are inserted, as in payment().
        vault.nullifyFromReceipt(receipt);
        vault.insertCommitmentsFromReceipt(receipt);

        uint256 commitmentOut = receipt.statement[_commitmentsOutOffset(receipt)];
        emit ChannelPayment(vaultId, blockNumber, tag, commitmentOut, ctxt);
    }

    // paymentWithFee is the fee-aware variant of payment(), for a PaymentFee
    // receipt and only that shape, as channelPaymentWithFee takes it.
    // The ZK circuit enforces valueIn == Σ(valuesOut) + StFee, so the fee is
    // absorbed in Alice's input commitment rather than collected as an ERC-20 transfer:
    // it stays in the vault, with no note to spend it.
    // protocolFee is the caller's expectation of that fee, not a protocol
    // policy: the contract stores no fee for this path, and whoever submits
    // the receipt chooses protocolFee. The check only refuses a proof whose
    // StFee differs from it.
    function paymentWithFee(
        ProofReceipt memory receipt,
        uint256 vaultId,
        uint256 protocolFee,
        bytes calldata ctxt,
        bytes calldata encTxData
    ) public returns (bool) {
        uint256 fee = _paymentFeeOf(receipt);
        if (_coinVaults[vaultId] == address(0)) revert InvalidVaultId();
        if (receipt.statement[Psl.PAYMENT_MESSAGE_OFFSET] != 0) revert InvalidPaymentMessage();

        require(fee == protocolFee, "EnygmaDvp: fee mismatch");

        IAbstractCoinVault vault = IAbstractCoinVault(_coinVaults[vaultId]);

        // Verify ZK proof with fee VK (checkReceiptConditions picks it by shape and statement length).
        vault.checkReceiptConditions(receipt);
        _requireCiphertextHash(receipt, ctxt, encTxData);

        vault.nullifyFromReceipt(receipt);
        vault.insertCommitmentsFromReceipt(receipt);

        uint256 commitmentOut = receipt.statement[_commitmentsOutOffset(receipt)];
        emit Payment(vaultId, commitmentOut, ctxt, encTxData);

        return true;
    }

    // paymentWithRelayerFee is the 3-output variant of payment().
    // Alice pays Bob (output 0), receives change (output 1), and the relayer earns
    // a spendable note (output 2). The ZK circuit enforces:
    //   Σ(valuesIn) == valOut[0] + valOut[1] + valOut[2]   (no value burned)
    // Only output[1] is constrained to Alice's senderPk in-circuit. The
    // circuit binds the fee to valOut[2]; it is checked here against
    // relayerFixedFeeAmount so the contract (not just the circuit's internal
    // consistency) enforces the exact fee amount on this route and its
    // channel form, the only EnygmaDvp entry points that take a
    // PaymentRelayerFee receipt. It is not a protocol-wide fee: a sender can
    // pay a relayer any amount as output 0 of a plain payment, or pay none.
    //
    // ctxt / encTxData are Bob's note discovery data (ML-KEM capsule / AEAD ciphertext).
    function paymentWithRelayerFee(
        ProofReceipt memory receipt,
        uint256 vaultId,
        bytes calldata ctxt,
        bytes calldata encTxData
    ) public returns (bool) {
        uint256 fee = _relayerFeeOf(receipt);
        if (_coinVaults[vaultId] == address(0)) revert InvalidVaultId();
        if (receipt.statement[Psl.PAYMENT_RELAYER_FEE_MESSAGE_OFFSET] != 0) revert InvalidPaymentMessage();

        // Without this check any fee the prover claims in the proof would pass
        // verification — the circuit only proves valOut[2] == StFee, not that
        // StFee matches any protocol-configured value.
        if (fee != relayerFixedFeeAmount) revert InvalidRelayerFee();

        IAbstractCoinVault vault = IAbstractCoinVault(_coinVaults[vaultId]);

        vault.checkReceiptConditions(receipt);
        _requireCiphertextHash(receipt, ctxt, encTxData);
        vault.nullifyFromReceipt(receipt);
        vault.insertCommitmentsFromReceipt(receipt);

        uint256 commitmentBob = receipt.statement[_commitmentsOutOffset(receipt)];
        emit Payment(vaultId, commitmentBob, ctxt, encTxData);

        return true;
    }

    // paymentWithUsdrFee settles two proofs in one call: a payment (a
    // Payment or Payment2in receipt, the shapes payment() takes) against
    // `vaultId`, and its USDr fee leg, a UsdrFeeCircuit proof — a second,
    // independent relayer-fee asset with its own vault/token — against
    // `usdrVaultId`. Within the call both settle or neither does.
    //
    // Unlike paymentWithRelayerFee (fee note is a 3rd output of the SAME
    // proof, same token), USDr is a genuinely separate asset: its own ERC20,
    // its own Erc20CoinVault, its own circuit. The two proofs spend notes of
    // different vaults, so nothing either one spends ties it to the other;
    // the fee leg carries the binding instead: its StCiphertextHash must be
    // CiphertextHash.ofUsdrFeeLeg of the payment's statement and the fee
    // note's ciphertexts. A fee leg therefore settles only in the same call
    // as the payment it was proved for (here, or in channelPaymentWithUsdrFee
    // for a channel payment): not on its own through payment(),
    // paymentWithFee() or a vault's transfer, and not next to another
    // payment, where the payer would lose the fee while the payment never
    // settles. The payment carries no such binding and can still settle
    // alone, through payment() or channelPayment(), leaving the relayer
    // unpaid.
    //
    // usdrReceipt is a UsdrFee proof: output[0] is the relayer's fee note,
    // output[1] the sender's change. Its fee is checked against
    // usdrFixedFeeAmount and its token id against usdrTokenId (config
    // hygiene, see that state var's doc comment — not security-critical).
    // usdrVaultId must equal usdrFeeVaultId (set by setUsdrFeeVaultId).
    //
    // ctxt/encTxData are the main payment's Bob note-discovery data;
    // usdrCtxt/usdrEncTxData are the USDr fee note's (typically the relayer's
    // own — it built the proof and already knows its own note's contents,
    // but the data is threaded through uniformly with the main leg anyway).
    function paymentWithUsdrFee(
        ProofReceipt memory receipt,
        uint256 vaultId,
        bytes calldata ctxt,
        bytes calldata encTxData,
        ProofReceipt memory usdrReceipt,
        uint256 usdrVaultId,
        bytes calldata usdrCtxt,
        bytes calldata usdrEncTxData
    ) external returns (bool) {
        _requireUsdrFeeLeg(usdrReceipt, usdrVaultId);

        // ── main leg — identical checks/settlement to payment() ──
        if (!_isPaymentShape(receipt)) revert InvalidStatementSize();
        if (_coinVaults[vaultId] == address(0)) revert InvalidVaultId();
        if (receipt.statement[Psl.PAYMENT_MESSAGE_OFFSET] != 0) revert InvalidPaymentMessage();

        IAbstractCoinVault vault = IAbstractCoinVault(_coinVaults[vaultId]);
        vault.checkReceiptConditions(receipt);
        _requireCiphertextHash(receipt, ctxt, encTxData);
        vault.nullifyFromReceipt(receipt);
        vault.insertCommitmentsFromReceipt(receipt);

        emit Payment(vaultId, receipt.statement[_commitmentsOutOffset(receipt)], ctxt, encTxData);

        _settleUsdrFeeLeg(receipt.statement, usdrReceipt, usdrVaultId, usdrCtxt, usdrEncTxData);

        return true;
    }

    // channelPaymentWithUsdrFee is paymentWithUsdrFee's channel form (#452):
    // the main leg, a Payment or Payment2in receipt, settles as channelPayment
    // settles it, bound to blockNumber, tag and ctxt; the USDr fee leg is
    // checked and settled exactly as in paymentWithUsdrFee, bound to the
    // main leg's statement and its own ciphertexts. Within the call both
    // settle or neither does.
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
    ) external returns (bool) {
        _requireUsdrFeeLeg(usdrReceipt, usdrVaultId);
        if (!_isPaymentShape(receipt)) revert InvalidStatementSize();
        _settleChannelPayment(receipt, vaultId, blockNumber, tag, ctxt);
        _settleUsdrFeeLeg(receipt.statement, usdrReceipt, usdrVaultId, usdrCtxt, usdrEncTxData);
        return true;
    }

    // The USDr leg of paymentWithUsdrFee or channelPaymentWithUsdrFee, checked
    // before its main leg settles.
    function _requireUsdrFeeLeg(ProofReceipt memory usdrReceipt, uint256 usdrVaultId) internal view {
        // The USDr leg must settle in the configured USDr vault, not one the
        // caller picks — see usdrFeeVaultId.
        if (!usdrFeeVaultSet || usdrVaultId != usdrFeeVaultId) revert InvalidUsdrVault();
        // _settleUsdrFeeLeg reads it as a UsdrFee statement; any other length
        // is another circuit's receipt, refused before anything is read.
        if (usdrReceipt.statement.length != USDR_FEE_LEN) revert InvalidStatementSize();
    }

    // Settles the USDr leg _requireUsdrFeeLeg let through, after its main
    // leg, whose statement is mainStatement.
    function _settleUsdrFeeLeg(
        uint256[] memory mainStatement,
        ProofReceipt memory usdrReceipt,
        uint256 usdrVaultId,
        bytes calldata usdrCtxt,
        bytes calldata usdrEncTxData
    ) internal {
        // ── USDr leg — checked against relayerFixedFeeAmount's USDr counterpart ──
        if (usdrReceipt.numberOfOutputs != 2) revert InvalidNumberOfOutputs();
        if (_coinVaults[usdrVaultId] == address(0)) revert InvalidVaultId();
        if (usdrReceipt.statement[Psl.USDR_FEE_MESSAGE_OFFSET] != 0) revert InvalidPaymentMessage();

        if (usdrReceipt.statement[Psl.USDR_FEE_FEE_OFFSET] != usdrFixedFeeAmount) revert InvalidUsdrFee();
        if (usdrReceipt.statement[Psl.USDR_FEE_TOKEN_ID_OFFSET] != usdrTokenId) revert InvalidUsdrFee();

        IAbstractCoinVault usdrVault = IAbstractCoinVault(_coinVaults[usdrVaultId]);
        usdrVault.checkReceiptConditions(usdrReceipt);
        // The fee leg names the payment it pays for (see paymentWithUsdrFee).
        if (usdrReceipt.statement[Psl.USDR_FEE_CIPHERTEXT_HASH_OFFSET] != CiphertextHash.ofUsdrFeeLeg(mainStatement, usdrCtxt, usdrEncTxData)) {
            revert CiphertextHashMismatch();
        }
        usdrVault.nullifyFromReceipt(usdrReceipt);
        usdrVault.insertCommitmentsFromReceipt(usdrReceipt);

        emit Payment(usdrVaultId, usdrReceipt.statement[Psl.USDR_FEE_COMMITMENTS_OUT_OFFSET], usdrCtxt, usdrEncTxData);
    }

    ///////////////////////////////////////////////
    //          Private Mint functions
    //////////////////////////////////////////////

    function privateMint(
        uint256 vaultId,
        uint256 commitment,
        EnygmaPrivateMintProof calldata proof
    ) public onlyRole(DEFAULT_OWNER_ROLE) returns (bool) {
        // Validate vault exists
        if (_coinVaults[vaultId] == address(0)) {
            revert InvalidVaultId();
        }
        // Only into a vault the owner flagged as mintable (setVaultMintable).
        if (!mintableVaults[vaultId]) {
            revert VaultNotMintable();
        }
        // A named error where the call below would revert with no data.
        if (_privateMintVerifierAddress == address(0)) {
            revert PrivateMintVerifierNotRegistered();
        }

        // Verify the ZK proof. public_signal is sized to PrivateMint's
        // statement length, so its fields are read by name below.
        // Reverts with ProofInvalid if verification fails
        IPrivateMintVerifier(_privateMintVerifierAddress).verifyProof(
            proof.proof,
            proof.public_signal
        );

        // CRIT-1 fix: the caller-supplied commitment must match the proof's Commitment.
        // Without this check the owner could insert an arbitrary commitment that was
        // never constrained by the ZK circuit, allowing phantom notes to be minted.
        if (commitment != proof.public_signal[Dsl.PRIVATE_MINT_COMMITMENT_OFFSET]) {
            revert PublicSignalMismatch();
        }

        // DVP-7 fix: the circuit binds the proof to a specific deployment
        // (ContractAddress). Without this check a proof generated for a different
        // EnygmaDvp deployment can be replayed here to mint a note that was never
        // authorised for this contract.
        require(
            proof.public_signal[Dsl.PRIVATE_MINT_CONTRACT_ADDRESS_OFFSET] == uint256(uint160(address(this))),
            "PrivateMint: proof bound to wrong contract"
        );

        // The note's token id is fixed here: every spending circuit carries an
        // input note's token id into its outputs and never checks it. A minted
        // note is an ERC20 note, so it takes ERC20_TOKEN_ID, as a deposit's
        // does (#592).
        uint256 tokenId = proof.public_signal[Dsl.PRIVATE_MINT_TOKEN_ID_OFFSET];
        if (tokenId != ERC20_TOKEN_ID) {
            revert InvalidTokenId(tokenId);
        }

        // Each commitment is minted once (see _mintedCommitments), keyed on the
        // commitment itself, never on the proof's bytes.
        if (_mintedCommitments[commitment]) {
            revert CommitmentAlreadyMinted();
        }
        _mintedCommitments[commitment] = true;

        uint256 cipherText = proof.public_signal[Dsl.PRIVATE_MINT_CIPHER_TEXT_OFFSET];

        // Emit event with commitment and cipherText only
        emit PrivateMint(vaultId, commitment, cipherText);

        // Add commitment to the specified vault's merkle tree
        uint256[] memory commitments = new uint256[](1);
        commitments[0] = commitment;
        IAbstractCoinVault(_coinVaults[vaultId]).registerCoins(commitments);

        return true;
    }
}
