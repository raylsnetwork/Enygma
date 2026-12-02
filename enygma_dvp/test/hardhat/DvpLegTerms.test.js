// A DvP leg's proof names the terms it settles under, and EnygmaDvp and the
// vaults hold every settlement path to them:
//
//   - a destination leg (the NFT side) proves a deadline and a group, like the
//     initiator leg: it settles only up to that deadline, so a leg handed over
//     for one swap cannot complete another one later, through a relayer or on
//     the direct path;
//   - both legs prove the vault their note is spent in, and that vault refuses
//     a leg that names another one, so a leg cannot be opened in a second vault
//     of its group whose tree has the same root.
//
// Commitments and nullifiers are the circuits' formulas over real deposits;
// the verifier is AcceptAllVerifier, so only the contracts' own checks decide.
const { expect } = require("chai");
const { ethers, network } = require("hardhat");
const { buildPoseidon } = require("circomlibjs");
const { expectRevert } = require("./helpers.js");
const { deployPoseidonWrapper } = require("./poseidonWrapper.js");

const TREE_DEPTH = 16; // layout.MerkleTreeDepth
const ZERO_PROOF = { a: { x: 0, y: 0 }, b: { x: [0, 0], y: [0, 0] }, c: { x: 0, y: 0 } };
const HOUR = 60 * 60;
const DAY = 24 * HOUR;
const GROUP_FUNGIBLE = 0;
const GROUP_NON_FUNGIBLE = 1;
const PRICE = 100n;
const NFT_ID = 42n;

function receipt(statement) {
  return { proof: ZERO_PROOF, statement: statement.map((x) => x.toString()), numberOfInputs: 1, numberOfOutputs: 1 };
}

async function now() {
  return (await ethers.provider.getBlock("latest")).timestamp;
}

async function increaseTime(seconds) {
  await network.provider.send("evm_increaseTime", [seconds]);
  await network.provider.send("evm_mine");
}

describe("DvP leg terms: each leg's deadline, group and vault are its proof's", function () {
  let H; // Poseidon over field elements, as BigInt
  let aliceEoa, bobEoa, relayer, stranger;

  before(async function () {
    const poseidon = await buildPoseidon();
    H = (...xs) => poseidon.F.toObject(poseidon(xs));
    [, aliceEoa, bobEoa, relayer, stranger] = await ethers.getSigners();
  });

  // The main deployment as scripts/cmd/init wires it (vault 0 Erc20CoinVault
  // in the fungible group 0, vault 1 Erc721CoinVault in the non-fungible group
  // 1, one registered relayer), with `extraErc20` more Erc20CoinVaults (ids 2,
  // 3, ...) in the fungible group, each paired with the NFT vault.
  async function deploy(extraErc20 = 0) {
    const wrapper = await deployPoseidonWrapper();
    const verifier = await (await ethers.getContractFactory("AcceptAllVerifier")).deploy();
    const dvp = await (await ethers.getContractFactory("EnygmaDvp")).deploy(wrapper.address, verifier.address);
    await (await dvp.initializeDvp(verifier.address)).wait();

    const Erc20 = await ethers.getContractFactory("RaylsERC20");
    const Erc20Vault = await ethers.getContractFactory("Erc20CoinVault");
    const token = await Erc20.deploy("Test Token 1", "TT1");
    const nft = await (await ethers.getContractFactory("RaylsERC721")).deploy("Test NFT 1", "NFT1");
    const erc20Vault = await Erc20Vault.deploy(dvp.address);
    await (await dvp.registerVault(erc20Vault.address, token.address, 1, TREE_DEPTH)).wait();
    const nftVault = await (await ethers.getContractFactory("Erc721CoinVault")).deploy(dvp.address);
    await (await dvp.registerVault(nftVault.address, nft.address, 1, TREE_DEPTH)).wait();
    const others = [];
    for (let i = 0; i < extraErc20; i++) {
      const otherToken = await Erc20.deploy(`Other ${i}`, `OT${i}`);
      const vault = await Erc20Vault.deploy(dvp.address);
      await (await dvp.registerVault(vault.address, otherToken.address, 1, TREE_DEPTH)).wait();
      others.push({ token: otherToken, vault, id: 2 + i });
    }

    const AssetGroup = await ethers.getContractFactory("AssetGroup");
    await (await dvp.registerAssetGroup((await AssetGroup.deploy(dvp.address)).address, "Fungibles", true, TREE_DEPTH)).wait();
    await (await dvp.registerAssetGroup((await AssetGroup.deploy(dvp.address)).address, "NonFungibles", false, TREE_DEPTH)).wait();
    await (await dvp.registerSwapGroupPair(GROUP_FUNGIBLE, GROUP_NON_FUNGIBLE)).wait();
    await (await dvp.registerVaultSwapPair(0, 1)).wait();
    await (await dvp.addVaultToGroup(0, GROUP_FUNGIBLE)).wait();
    await (await dvp.addVaultToGroup(1, GROUP_NON_FUNGIBLE)).wait();
    for (const o of others) {
      await (await dvp.registerVaultSwapPair(o.id, 1)).wait();
      await (await dvp.addVaultToGroup(o.id, GROUP_FUNGIBLE)).wait();
    }
    await (await dvp.registerRelayer(relayer.address)).wait();
    return { dvp, token, nft, erc20Vault, nftVault, others };
  }

  // Alice's 100 of the ERC-20 at leaf 0 of vault 0, Bob's NFT 42 at leaf 0 of
  // the NFT vault.
  async function fund(d) {
    const alice = { sk: 1111n, saltIn: 2222n };
    const bob = { sk: 3333n, saltIn: 4444n };
    alice.pk = H(alice.sk);
    bob.pk = H(bob.sk);
    alice.opening = [PRICE, alice.pk, alice.saltIn, 0];

    await (await d.token.mint(aliceEoa.address, PRICE)).wait();
    await (await d.token.connect(aliceEoa).approve(d.erc20Vault.address, PRICE)).wait();
    await (await d.erc20Vault.connect(aliceEoa).deposit(alice.opening)).wait();

    await (await d.nft.mint(bobEoa.address, NFT_ID)).wait();
    await (await d.nft.connect(bobEoa).approve(d.nftVault.address, NFT_ID)).wait();
    await (await d.nftVault.connect(bobEoa).deposit([NFT_ID, bob.pk, bob.saltIn])).wait();
    return { alice, bob };
  }

  // nf = Poseidon(sk, treeNumber * 2^depth + leafIndex, vault): NullifierTree.
  const nullifier = (sk, tree, index, vault) => H(sk, BigInt(tree) * 2n ** BigInt(TREE_DEPTH) + BigInt(index), BigInt(vault.address));

  // The swap's two commitments: commitB pays Bob 100 of the ERC-20, commitA
  // gives Alice NFT 42.
  function terms(alice, bob, saltB, saltA) {
    return { commitB: H(bob.pk, saltB, PRICE, 0n), commitA: H(alice.pk, saltA, 1n, NFT_ID) };
  }

  // Alice's DvpInitiator statement over her note at (tree 0, leafIndex) of
  // `vault`, paid from the NFT vault.
  async function initiatorLeg(d, alice, t, leafIndex, deadline, vault = d.erc20Vault) {
    const nf = nullifier(alice.sk, 0, leafIndex, vault);
    const revertCommitA = H(alice.pk, H(alice.sk, nf, 7n), PRICE, 0n);
    // [message, tree, root, nullifier, commitB, commitA, revertCommitA, counterVault, deadline, groupId, vault]
    const leg = receipt([t.commitA, 0, await vault.merkleRoot(), nf, t.commitB, t.commitA, revertCommitA,
      BigInt(d.nftVault.address), deadline, GROUP_FUNGIBLE, BigInt(vault.address)]);
    return { leg, nf };
  }

  // Bob's DvpDestination statement over his NFT note at (tree 0, leaf 0),
  // paid from vault 0, settling up to `deadline` in the non-fungible group.
  async function destinationLeg(d, bob, t, deadline) {
    const nf = nullifier(bob.sk, 0, 0, d.nftVault);
    // [message, tree, root, nullifier, commitA, counterVault, deadline, groupId, vault]
    const leg = receipt([t.commitB, 0, await d.nftVault.merkleRoot(), nf, t.commitA,
      BigInt(d.erc20Vault.address), deadline, GROUP_NON_FUNGIBLE, BigInt(d.nftVault.address)]);
    return { leg, nf };
  }

  describe("a destination leg settles only up to its own deadline", function () {
    it("is refused through a relayer after the swap it answered timed out", async function () {
      const d = await deploy();
      const { alice, bob } = await fund(d);
      const t = terms(alice, bob, 5555n, 6666n);

      // Alice opens the swap with a one-hour deadline; Bob answers for the
      // same hour, but his leg lands after it.
      const deadline1 = (await now()) + HOUR;
      const first = await initiatorLeg(d, alice, t, 0, deadline1);
      await (await d.dvp.connect(aliceEoa).submitPartialSettlement(first.leg, 0, GROUP_FUNGIBLE, deadline1)).wait();
      const bobLeg = await destinationLeg(d, bob, t, deadline1);
      await increaseTime(HOUR + 1);
      await expectRevert(d.dvp, d.dvp.connect(bobEoa).submitPartialSettlement(bobLeg.leg, 1, GROUP_NON_FUNGIBLE, deadline1), "SwapDeadlineExpired");
      await (await d.dvp.connect(stranger).claimSwapTimeout(t.commitB)).wait();

      // Ninety days later Alice proves a fresh initiator leg over her refund
      // note (leaf 1) with the same commitments; a relayer cannot settle Bob's
      // old leg beside it.
      await increaseTime(90 * DAY);
      const deadline2 = (await now()) + HOUR;
      const second = await initiatorLeg(d, alice, t, 1, deadline2);
      await expectRevert(d.dvp, d.dvp.connect(relayer).swap(second.leg, bobLeg.leg, 0, 1), "SwapDeadlineExpired");
      expect(await d.nftVault.isValidNullifier(0, bobLeg.nf)).to.equal(false);
    });

    it("is refused on the direct path once its deadline has passed, and settles before it", async function () {
      const d = await deploy();
      const { alice, bob } = await fund(d);
      const t = terms(alice, bob, 7777n, 8888n);

      // Bob hands over a leg for a swap that was to settle within the hour.
      const bobDeadline = (await now()) + HOUR;
      const late = await destinationLeg(d, bob, t, bobDeadline);

      // A year later Alice opens the swap herself: Bob's leg is refused.
      await increaseTime(365 * DAY);
      const deadline = (await now()) + HOUR;
      const aliceLeg = await initiatorLeg(d, alice, t, 0, deadline);
      await (await d.dvp.connect(aliceEoa).submitPartialSettlement(aliceLeg.leg, 0, GROUP_FUNGIBLE, deadline)).wait();
      await expectRevert(d.dvp, d.dvp.connect(stranger).submitPartialSettlement(late.leg, 1, GROUP_NON_FUNGIBLE, bobDeadline), "SwapDeadlineExpired");
      expect(await d.nftVault.isValidNullifier(0, late.nf)).to.equal(false);

      // The same leg proved for the open swap's window settles it.
      const fresh = await destinationLeg(d, bob, t, deadline);
      await (await d.dvp.connect(stranger).submitPartialSettlement(fresh.leg, 1, GROUP_NON_FUNGIBLE, deadline)).wait();
      expect(await d.nftVault.isValidNullifier(0, fresh.nf)).to.equal(true);
    });

    it("is refused when the call names another deadline or group than its proof", async function () {
      const d = await deploy();
      const { alice, bob } = await fund(d);
      const t = terms(alice, bob, 1212n, 3434n);
      const deadline = (await now()) + HOUR;
      const aliceLeg = await initiatorLeg(d, alice, t, 0, deadline);
      await (await d.dvp.connect(aliceEoa).submitPartialSettlement(aliceLeg.leg, 0, GROUP_FUNGIBLE, deadline)).wait();
      const bobLeg = await destinationLeg(d, bob, t, deadline);

      await expectRevert(d.dvp, d.dvp.submitPartialSettlement(bobLeg.leg, 1, GROUP_NON_FUNGIBLE, 0), "SwapDeadlineMismatch");
      await expectRevert(d.dvp, d.dvp.submitPartialSettlement(bobLeg.leg, 1, GROUP_FUNGIBLE, deadline), "SwapGroupMismatch");
      await (await d.dvp.submitPartialSettlement(bobLeg.leg, 1, GROUP_NON_FUNGIBLE, deadline)).wait();
      expect(await d.nftVault.isValidNullifier(0, bobLeg.nf)).to.equal(true);
    });
  });

  describe("a leg is checked only by the vault its proof names", function () {
    it("cannot be opened in a look-alike vault of the same group", async function () {
      const d = await deploy(1);
      const { alice, bob } = await fund(d);
      const lookAlike = d.others[0];

      // Mallory copies Alice's deposit opening into vault 2: same root.
      await (await lookAlike.token.mint(stranger.address, PRICE)).wait();
      await (await lookAlike.token.connect(stranger).approve(lookAlike.vault.address, PRICE)).wait();
      await (await lookAlike.vault.connect(stranger).deposit(alice.opening)).wait();
      expect((await lookAlike.vault.merkleRoot()).toString()).to.equal((await d.erc20Vault.merkleRoot()).toString());

      const t = terms(alice, bob, 5656n, 7878n);
      const deadline = (await now()) + DAY;
      const aliceLeg = await initiatorLeg(d, alice, t, 0, deadline);

      // Alice's leg, sent against vault 2, is refused there.
      await expectRevert(lookAlike.vault, d.dvp.connect(stranger).submitPartialSettlement(aliceLeg.leg, lookAlike.id, GROUP_FUNGIBLE, deadline), "DvpLegVaultMismatch");
      await expectRevert(lookAlike.vault, d.dvp.connect(relayer).lockReceiptNullifiers(aliceLeg.leg, lookAlike.id), "DvpLegVaultMismatch");
      expect(await lookAlike.vault.isLocked(0, aliceLeg.nf)).to.equal(false);

      // A leg proved for vault 2 is refused by vault 0 the same way.
      const otherLeg = await initiatorLeg(d, alice, t, 0, deadline, lookAlike.vault);
      await expectRevert(d.erc20Vault, d.dvp.connect(stranger).submitPartialSettlement(otherLeg.leg, 0, GROUP_FUNGIBLE, deadline), "DvpLegVaultMismatch");

      // Alice's own submission opens the swap, and Bob settles it.
      await (await d.dvp.connect(aliceEoa).submitPartialSettlement(aliceLeg.leg, 0, GROUP_FUNGIBLE, deadline)).wait();
      const bobLeg = await destinationLeg(d, bob, t, deadline);
      await (await d.dvp.connect(bobEoa).submitPartialSettlement(bobLeg.leg, 1, GROUP_NON_FUNGIBLE, deadline)).wait();
      expect(await d.erc20Vault.isValidNullifier(0, aliceLeg.nf)).to.equal(true);
      expect(await d.nftVault.isValidNullifier(0, bobLeg.nf)).to.equal(true);
    });

    it("cannot be checked by the NFT vault when it names another one", async function () {
      const d = await deploy();
      const { alice, bob } = await fund(d);
      const t = terms(alice, bob, 9090n, 1010n);
      const deadline = (await now()) + HOUR;
      const aliceLeg = await initiatorLeg(d, alice, t, 0, deadline);
      await (await d.dvp.connect(aliceEoa).submitPartialSettlement(aliceLeg.leg, 0, GROUP_FUNGIBLE, deadline)).wait();

      const bobLeg = await destinationLeg(d, bob, t, deadline);
      const elsewhere = { ...bobLeg.leg, statement: [...bobLeg.leg.statement] };
      elsewhere.statement[8] = BigInt(d.erc20Vault.address).toString(); // DvpDestination Vault
      await expectRevert(d.nftVault, d.dvp.connect(bobEoa).submitPartialSettlement(elsewhere, 1, GROUP_NON_FUNGIBLE, deadline), "DvpLegVaultMismatch");
      expect(await d.nftVault.isValidNullifier(0, bobLeg.nf)).to.equal(false);
    });
  });
});
