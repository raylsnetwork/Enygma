// Copyright 2024-2025, Parity Holding Ltd.
// SPDX-License-Identifier: BUSL-1.1

pragma solidity ^0.8.0;
// pragma abicoder v2;

import {IERC721} from "@openzeppelin/contracts/token/ERC721/IERC721.sol";
import {AccessControl} from "@openzeppelin/contracts/access/AccessControl.sol";

import {IEnygmaDvp} from "../../interfaces/IEnygmaDvp.sol";
import {IPoseidonWrapper} from "../../interfaces/IPoseidonWrapper.sol";
import {IVerifier} from "../../interfaces/IVerifier.sol";
import {AbstractCoinVault} from "./AbstractCoinVault.sol";
import {DVP_DESTINATION_LEN} from "../DvpStatementLayout.sol";
import {DvpReceipt} from "../DvpReceipt.sol";

contract Erc721CoinVault is AbstractCoinVault {
    error Erc721LegacyReceiptRetired();

    ///////////////////////////////////////////////
    //              Constants
    //////////////////////////////////////////////

    // DvP Destination circuit: circuit id=25 in enygmadvp.config.json → VK slot 24 (0-indexed)
    uint256 public constant VK_ID_DVP_DESTINATION = 24;
    ///////////////////////////////////////////////
    //              Constructor
    //////////////////////////////////////////////

    constructor(
        address zkDvpContractAddress
    ) AbstractCoinVault(zkDvpContractAddress) {
        _name = "ZkDvp - ERC20 Coin Vault";
        // _setupRole(DEFAULT_OWNER_ROLE, msg.sender);
    }

    // C-1 fix: commitment is now computed on-chain from the caller-supplied key material
    // so the actual deposited tokenId is binding.  Previously the caller could pass any
    // commitment encoding a different tokenId, allowing theft of any other NFT in the vault.
    //
    // params[0] = tokenId to deposit
    // params[1] = pkSpend — recipient's BabyJubJub spend public key (x-coordinate)
    // params[2] = salt    — random field element chosen by the depositor
    // Commitment = Poseidon4(pkSpend, salt, 1, tokenId) — matches Erc721Commitment circuit formula.
    // Amount is always 1 for non-fungible tokens.
    function deposit(uint256[] memory params) public override returns (bool) {
        uint256 tokenId = params[0];
        uint256 pkSpend = params[1];
        uint256 salt    = params[2];

        _requireFieldElement(tokenId);
        IERC721(_assetContractAddress).transferFrom(
            msg.sender,
            address(this),
            tokenId
        );

        // Commitment = Poseidon4(pkSpend, salt, 1, tokenId) — amount=1 for NFTs.
        uint256 commitment = IPoseidonWrapper(_hashContractAddress).poseidon4(
            [pkSpend, salt, 1, tokenId]
        );

        uint256[] memory commitments = new uint256[](1);
        commitments[0] = commitment;

        insertLeaves(commitments);

        emit Commitment(_vaultId, commitment);

        return true;
    }

    // The legacy ERC721 receipt paths are retired
    // (docs/adr/0010-retire-the-legacy-erc721-receipt-paths.md). They took
    // receipts of the legacy ERC721 ownership circuit (VK slot 1), which has
    // no source, prover route or keygen in the repo and skips its Merkle
    // membership check for token id 0. transfer, withdraw, verifyOwnership
    // and checkReceiptConditions (which EnygmaDvp's payment entry points call
    // before nullifying) revert Erc721LegacyReceiptRetired. NFTs enter
    // through deposit and move only as DvP legs (checkDvpReceiptConditions).
    function transfer(
        IEnygmaDvp.ProofReceipt memory
    ) public pure override returns (bool) {
        revert Erc721LegacyReceiptRetired();
    }

    function withdraw(
        uint256[] memory,
        address,
        IEnygmaDvp.ProofReceipt memory
    ) public pure override returns (bool) {
        revert Erc721LegacyReceiptRetired();
    }

    function verifyOwnership(
        uint256[] memory,
        IEnygmaDvp.ProofReceipt memory
    ) public pure override returns (bool) {
        revert Erc721LegacyReceiptRetired();
    }

    ///////////////////////////////////////////////
    //       Generic functions
    //////////////////////////////////////////////
    function generateUniqueId(
        uint256[] memory params
    ) public view override returns (uint256) {
        uint256 nftId = params[0];
        return
            IPoseidonWrapper(_hashContractAddress).poseidon(
                [uint256(uint160(_assetContractAddress)), nftId]
            );
    }

    // Refuses every non-DvP receipt: see transfer. A DvP leg goes to
    // checkDvpReceiptConditions.
    function checkReceiptConditions(
        IEnygmaDvp.ProofReceipt memory
    ) public pure override returns (bool) {
        revert Erc721LegacyReceiptRetired();
    }

    // Checks a DvpDestination leg: the non-fungible side of a swap. It is
    // read only through DvpReceipt, never by numberOfInputs or
    // numberOfOutputs, and any other receipt is refused before a field is
    // read. Its CounterVault is checked by EnygmaDvp at settlement.
    function checkDvpReceiptConditions(
        IEnygmaDvp.ProofReceipt memory receipt
    ) public view override returns (bool) {
        if (receipt.statement.length != DVP_DESTINATION_LEN) revert InvalidStatmentSize();
        DvpReceipt.Leg memory leg = DvpReceipt.read(receipt.statement);

        if (!isValidRoot(leg.treeNumber, leg.merkleRoot)) {
            revert InvalidMerkleRoot();
        }
        if (isValidNullifier(leg.treeNumber, leg.nullifier)) {
            revert InvalidNullifier();
        }
        if (!IVerifier(_verifierContractAddress).verifyProof(
            VK_ID_DVP_DESTINATION,
            receipt.proof,
            receipt.statement
        )) revert InvalidProof();
        return true;
    }
}
