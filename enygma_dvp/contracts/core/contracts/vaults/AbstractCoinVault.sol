// Copyright 2024-2025, Parity Holding Ltd.
// SPDX-License-Identifier: BUSL-1.1

pragma solidity ^0.8.0;

import {AccessControl} from "@openzeppelin/contracts/access/AccessControl.sol";
import {ReentrancyGuard} from "@openzeppelin/contracts/security/ReentrancyGuard.sol";

import {IEnygmaDvp} from "../../interfaces/IEnygmaDvp.sol";
import {
    IAbstractCoinVault
} from "../../interfaces/vaults/IAbstractCoinVault.sol";
import {Merkle} from "./Merkle.sol";
import {DvpReceipt} from "../DvpReceipt.sol";

abstract contract AbstractCoinVault is
    IAbstractCoinVault,
    Merkle,
    AccessControl,
    ReentrancyGuard
{
    bytes32 public constant DEFAULT_DVP_ROLE =
        keccak256(abi.encodePacked("DvpRole"));

    bytes32 public constant DEFAULT_AUCTION_ROLE =
        keccak256(abi.encodePacked("AuctionRole"));

    bytes32 public constant DEFAULT_OWNER_ROLE =
        keccak256(abi.encodePacked("ownerRole"));

    // SECURITY FIX: previously the auction contract was granted the full
    // DEFAULT_DVP_ROLE in initializeVault() below — the same role the DVP
    // contract itself holds, covering every DVP-gated function on this vault
    // (insertCommitmentsFromReceipt, nullifyFromReceipt, the DvP-receipt
    // functions, addPendingProofReceipt, even initializeVault itself), when
    // the auction contract only ever calls
    // lockCoin/unlockCoin/nullifyCoin/registerCoins.
    // DEFAULT_AUCTION_ROLE already existed as a declared-but-unused constant
    // here and on EnygmaDvp — wiring it up now to actually scope the auction
    // contract down to just those 4 functions via onlyDvpOrAuction() below,
    // instead of the full DVP role.
    modifier onlyDvpOrAuction() {
        require(
            hasRole(DEFAULT_DVP_ROLE, msg.sender) ||
                hasRole(DEFAULT_AUCTION_ROLE, msg.sender),
            "AbstractCoinVault: caller is not DVP or authorized auction"
        );
        _;
    }

    ///////////////////////////////////////////////
    //           Private attributes
    //////////////////////////////////////////////

    // name identifier for ZkDvp smart contract
    string internal _name;

    // the address of PoseidonWrapper smart contract
    address internal _hashContractAddress;

    // address of non-generic verifier that pack the proofs
    // and utilizes the generic Gorth16 verifier smart contract
    address internal _verifierContractAddress;

    address internal _zkDvpContractAddress;

    address internal _assetContractAddress;

    // Set for good by closeDeposits, when EnygmaDvp flags the vault mintable:
    // from then on the vault takes no deposits (DepositsClosed). Declared next
    // to _assetContractAddress, so the two share a storage slot, which every
    // deposit path reads right after checking this flag.
    bool public depositsClosed;

    address internal _zkAuctionContractAddress;

    uint256 internal _vaultId;

    uint256 internal _numberOfIdentifiers;

    error ValueOutOfField(uint256 value);

    // A value must fit in the field before it enters a note. Erc721CoinVault
    // checks its token ids with this; Erc20CoinVault checks tighter bounds
    // (MAX_VALUE, TOKEN_ID).
    function _requireFieldElement(uint256 value) internal pure {
        if (value >= SNARK_SCALAR_FIELD) revert ValueOutOfField(value);
    }

    // utxo's uniqueId to proofReceipt
    mapping(uint256 => IEnygmaDvp.ProofReceipt) _pendingProofReceipts;

    function getVaultId() public view returns (uint256) {
        return _vaultId;
    }
    function getAssetContractAddress() public view returns (address) {
        return _assetContractAddress;
    }
    function getHashContractAddress() public view returns (address) {
        return _hashContractAddress;
    }
    function getVerifierContractAddress() public view returns (address) {
        return _verifierContractAddress;
    }

    function getNumberOfAssetIdentifiers() public view returns (uint256) {
        return _numberOfIdentifiers;
    }

    function getRoot() public view returns (uint256 root) {
        return currentRoot();
    }
    function verifyRoot(
        uint256 treeNumber,
        uint256 root
    ) public view returns (bool) {
        return isValidRoot(treeNumber, root);
    }

    constructor(address zkDvpAddress) Merkle() AccessControl() ReentrancyGuard() {
        // _hashContractAddress = hashContractAddress;
        _setupRole(DEFAULT_OWNER_ROLE, msg.sender);
        _setupRole(DEFAULT_DVP_ROLE, zkDvpAddress);
    }

    // initializeVault without a verifier, as EnygmaDvp.registerVault passes
    // before initializeDvp.
    error ZeroVerifierAddress();

    function initializeVault(
        uint256 vaultId,
        uint256 numberOfAssetIdentifiers,
        address assetContractAddress,
        uint256 treeDepth,
        address hashContractAddress,
        address verifierContractAddress,
        address zkAuctionContractAddress
    ) public onlyRole(DEFAULT_DVP_ROLE) returns (bool) {
        // H-5 fix: initializeVault runs once, so no later call (by any holder
        // of DEFAULT_DVP_ROLE) can replace the verifier or hash contract with
        // a malicious one and bypass every proof check.
        require(_hashContractAddress == address(0), "Vault: already initialized");
        // The vault keeps this verifier for good (this runs once), and a
        // vault that settles receipts checks every proof with it: with none,
        // deposits would go in and nothing could come out.
        if (verifierContractAddress == address(0)) {
            revert ZeroVerifierAddress();
        }
        _vaultId = vaultId;
        _zkDvpContractAddress = msg.sender;
        _hashContractAddress = hashContractAddress;
        _verifierContractAddress = verifierContractAddress;
        _assetContractAddress = assetContractAddress;
        _zkAuctionContractAddress = zkAuctionContractAddress;
        _numberOfIdentifiers = numberOfAssetIdentifiers;

        // SECURITY FIX: grant the narrower DEFAULT_AUCTION_ROLE instead of
        // DEFAULT_DVP_ROLE — see the matching comment where the role is
        // declared above. Only an auction contract gets it: a vault
        // registered while EnygmaDvp stores none (address 0, as nothing calls
        // registerEnygmaAuction) grants the role to no account. A grant is
        // for good: the role has no admin to revoke it.
        if (zkAuctionContractAddress != address(0)) {
            _setupRole(DEFAULT_AUCTION_ROLE, zkAuctionContractAddress);
        }

        initializeMerkle(treeDepth, _vaultId, _hashContractAddress);

        return true;
    }

    // _insertCommitmentsFromReceipt and _nullifyFromReceipt walk the legacy
    // joinsplit statement, [message, trees[nIn], roots[nIn], nullifiers[nIn],
    // commitments[nOut], ...], by the caller-supplied numberOfInputs and
    // numberOfOutputs. Only the legacy circuits with no generated layout use
    // them: the ERC721 and ERC1155 transfers and EnygmaErc20CoinVault.
    // Erc20CoinVault overrides both to read through its Payment-family
    // layouts, and a DvP leg goes through the *FromDvpReceipt functions.
    function _insertCommitmentsFromReceipt(
        IEnygmaDvp.ProofReceipt memory receipt
    ) internal virtual returns (bool) {
        uint256 inputSize = receipt.numberOfInputs;
        uint256 outputSize = receipt.numberOfOutputs;
        uint nullifiersIndex = 1 + (2 * inputSize);
        uint commitmentsIndex = nullifiersIndex + inputSize;

        uint numberOfCommitments = 0;
        for (uint256 i = 0; i < outputSize; i++) {
            if (receipt.statement[commitmentsIndex + i] != 0) {
                numberOfCommitments++;
            }
        }

        uint256[] memory commitments = new uint256[](numberOfCommitments);

        // Zero output slots are empty: skip them wherever they sit.
        uint256 j = 0;
        for (uint256 i = 0; i < outputSize; i++) {
            uint256 commitment = receipt.statement[commitmentsIndex + i];
            if (commitment != 0) {
                commitments[j++] = commitment;
                emit Commitment(_vaultId, commitment);
            }
        }

        insertLeaves(commitments);

        return true;
    }

    // publicly only accessible by ZkDvp
    function insertCommitmentsFromReceipt(
        IEnygmaDvp.ProofReceipt memory receipt
    ) public onlyRole(DEFAULT_DVP_ROLE) returns (bool) {
        return _insertCommitmentsFromReceipt(receipt);
    }

    function _nullifyFromReceipt(
        IEnygmaDvp.ProofReceipt memory receipt
    ) internal virtual returns (bool) {
        uint256 inputSize = receipt.numberOfInputs;

        uint rootsIndex = 1 + (1 * inputSize);
        uint nullifiersIndex = 1 + (2 * inputSize);
        for (uint i = 0; i < inputSize; i++) {
            uint256 treeNumber = receipt.statement[1 + i];
            uint256 nullifier = receipt.statement[nullifiersIndex + i];
            if (receipt.statement[rootsIndex + i] != 0) {
                _spendNullifier(treeNumber, nullifier);
            }
        }
        // BUG FIX: falling off the end of a function declared `returns
        // (bool)` implicitly returns the type's zero value — false — not an
        // error, just an easy thing to miss. Every call site in this
        // codebase currently ignores this return value (Slither:
        // unused-return), so this was silently dormant, but the function's
        // own declared contract says "true means success", and it could
        // never actually return that.
        return true;
    }

    // Marks one input note spent. A note locked in a pending swap or auction
    // (lockCoin) cannot be spent until it is unlocked: every path that sets a
    // nullifier from a receipt, including the legacy withdraw functions, goes
    // through here.
    function _spendNullifier(uint256 treeNumber, uint256 nullifier) internal {
        if (isLocked(treeNumber, nullifier)) {
            revert CantSpendLockedCoin();
        }
        setNullifier(treeNumber, nullifier);
        emit Nullifier(_vaultId, treeNumber, nullifier);
    }

    // public access is only allowed for ZkDvp
    function nullifyFromReceipt(
        IEnygmaDvp.ProofReceipt memory receipt
    ) public onlyRole(DEFAULT_DVP_ROLE) returns (bool) {
        return _nullifyFromReceipt(receipt);
    }

    // Checks a DvP leg (see IAbstractCoinVault). Only the vaults that settle
    // one, Erc20CoinVault and Erc721CoinVault, override it.
    function checkDvpReceiptConditions(
        IEnygmaDvp.ProofReceipt memory
    ) public view virtual returns (bool) {
        revert DvpLegNotSupported();
    }

    // A DvP leg's receipt is read through DvpReceipt (which reverts with
    // InvalidStatementSize unless it is DvpInitiator- or DvpDestination-
    // shaped), never by numberOfInputs/numberOfOutputs: those are
    // caller-supplied, and the leg spends exactly one note and inserts exactly
    // one commitment.

    // Spends the note a DvP leg spends; publicly only accessible by ZkDvp.
    function nullifyFromDvpReceipt(
        IEnygmaDvp.ProofReceipt memory receipt
    ) public onlyRole(DEFAULT_DVP_ROLE) returns (bool) {
        DvpReceipt.Leg memory leg = DvpReceipt.read(receipt.statement);
        if (leg.merkleRoot != 0) {
            _spendNullifier(leg.treeNumber, leg.nullifier);
        }
        return true;
    }

    // Inserts the commitment a DvP leg's settlement inserts; publicly only
    // accessible by ZkDvp.
    function insertCommitmentFromDvpReceipt(
        IEnygmaDvp.ProofReceipt memory receipt
    ) public onlyRole(DEFAULT_DVP_ROLE) returns (bool) {
        DvpReceipt.Leg memory leg = DvpReceipt.read(receipt.statement);
        if (leg.commitment != 0) {
            uint256[] memory commitments = new uint256[](1);
            commitments[0] = leg.commitment;
            emit Commitment(_vaultId, leg.commitment);
            insertLeaves(commitments);
        }
        return true;
    }

    // Releases the lock on the note a DvP leg spends; publicly only
    // accessible by ZkDvp.
    function unlockFromDvpReceipt(
        IEnygmaDvp.ProofReceipt memory receipt
    ) public onlyRole(DEFAULT_DVP_ROLE) returns (bool) {
        DvpReceipt.Leg memory leg = DvpReceipt.read(receipt.statement);
        if (leg.merkleRoot != 0) {
            if (isLocked(leg.treeNumber, leg.nullifier)) {
                unlockCoin(leg.treeNumber, leg.nullifier);
                emit CoinUnlocked(_vaultId, leg.treeNumber, leg.nullifier);
            } else {
                revert CoinAlreadyUnlocked();
            }
        }
        return true;
    }

    function lockCoin(
        uint256 treeNumber,
        uint256 nullifier
    ) public onlyDvpOrAuction returns (bool) {
        lock(treeNumber, nullifier);
        emit CoinLocked(_vaultId, treeNumber, nullifier);

        return true;
    }

    function unlockCoin(
        uint256 treeNumber,
        uint256 nullifier
    ) public onlyDvpOrAuction returns (bool) {
        unlock(treeNumber, nullifier);
        emit CoinUnlocked(_vaultId, treeNumber, nullifier);

        return true;
    }

    function nullifyCoin(
        uint256 treeNumber,
        uint256 nullifier
    ) public onlyDvpOrAuction returns (bool) {
        setNullifier(treeNumber, nullifier);
        emit Nullifier(_vaultId, treeNumber, nullifier);

        return true;
    }

    function registerCoins(
        uint256[] memory commitments
    ) public onlyDvpOrAuction returns (bool) {
        uint numberOfCommitments = 0;
        for (uint256 i = 0; i < commitments.length; i++) {
            if (commitments[i] != 0) {
                numberOfCommitments++;
            }
        }

        uint256[] memory commitmentsToInsert = new uint256[](
            numberOfCommitments
        );

        // Zero entries are empty: skip them wherever they sit.
        uint256 j = 0;
        for (uint256 i = 0; i < commitments.length; i++) {
            if (commitments[i] != 0) {
                commitmentsToInsert[j++] = commitments[i];
                emit Commitment(_vaultId, commitments[i]);
            }
        }

        insertLeaves(commitmentsToInsert);

        return true;
    }

    // A private mint adds a note that no deposit backs, so a vault takes
    // mints or deposits, never both: a minted note would otherwise be paid
    // out of other users' deposits. EnygmaDvp calls this when it flags the
    // vault mintable. It closes the vault to deposits for good, and refuses
    // (VaultHoldsNotes) while deposits are open and the vault holds a note,
    // which may be a deposit's. nextLeafIndex is 0 only until the vault's
    // first leaf: a batch that starts a new tree goes into it at once
    // (Merkle.insertLeaves). Once deposits are closed it does nothing, so the
    // owner can flag the vault again after clearing the flag.
    function closeDeposits() public onlyRole(DEFAULT_DVP_ROLE) {
        if (!depositsClosed) {
            if (nextLeafIndex != 0) {
                revert VaultHoldsNotes();
            }
            depositsClosed = true;
        }
    }

    // Each deposit path calls this before it takes the asset.
    function _requireDepositsOpen() internal view {
        if (depositsClosed) {
            revert DepositsClosed();
        }
    }

    // Parks a DvP initiator's leg under the commitment it inserts (its
    // CommitB) and locks the note it spends.
    function addPendingProofReceipt(
        IEnygmaDvp.ProofReceipt memory receipt
    ) public onlyRole(DEFAULT_DVP_ROLE) returns (bool) {
        DvpReceipt.Leg memory leg = DvpReceipt.read(receipt.statement);

        if (_pendingProofReceipts[leg.commitment].statement.length != 0) {
            // proofReceipt has been already added to the vault
            revert ProofReceiptAlreadyAdded();
        } else {
            _pendingProofReceipts[leg.commitment] = receipt;

            // lock the nullifier to avoid potential front-running cases
            lockCoin(leg.treeNumber, leg.nullifier);
        }

        return true;
    }

    function getPendingProofReceipt(
        uint256 proofUniqueId
    ) public view returns (IEnygmaDvp.ProofReceipt memory proofReceipt) {
        return _pendingProofReceipts[proofUniqueId];
    }

}
