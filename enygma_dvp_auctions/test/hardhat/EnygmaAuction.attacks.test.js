// Attack scenarios against EnygmaAuction. Each test states a property the
// contract should keep; a failure message starting with "VULNERABLE:" means the
// property does not hold. Each block is a regression test for one audit finding. Uses the same mocks as EnygmaAuction.test.js.
const { expect } = require("chai");
const { ethers, network } = require("hardhat");
const { time, takeSnapshot } = require("@nomicfoundation/hardhat-network-helpers");

const BIDDING = 1;
const PENDING_SETTLEMENT = 2;
const SETTLED = 3;
const ZERO_PROOF = Array(8).fill(0);
const DAY = 24 * 3600;

// The seller's payout key the auctions in this file are opened with, and a
// bidder's own key.
const SELLER_PK = 4242;
const BIDDER_PK = 9999;

// keccak256(abi.encode(auctionId, deadline, settlementDeadline, floorPrice, sellerPk)) mod Fr — the lock proof's StParamsHash.
const paramsHash = (auctionId, deadline, settlementDeadline, floorPrice, sellerPk) =>
  BigInt(ethers.keccak256(ethers.AbiCoder.defaultAbiCoder().encode(
    ["uint256", "uint256", "uint256", "uint256", "uint256"], [auctionId, deadline, settlementDeadline, floorPrice, sellerPk]))) % FR;

// A lock statement whose proof was made for (deadline, settlementDeadline, floorPrice, sellerPk).
const lockStatement = ({ auctionId, nullifier, commitLocked, nftTokenId = 77, deadline = 0, settlementDeadline = 0, floorPrice = 0, sellerPk = SELLER_PK }) =>
  [auctionId, 0, 1, nullifier, commitLocked, nftTokenId, 0, paramsHash(auctionId, deadline, settlementDeadline, floorPrice, sellerPk)];
const FR = 21888242871839275222246405745257275088548364400416034343698204186575808495617n;
// keccak256(abi.encodePacked(keccak256(ctxt1), keccak256(ctxt2))) mod Fr — the bid's StCtxtHash.
const ctxtHash = (c1 = "0x", c2 = "0x") =>
  BigInt(ethers.keccak256(ethers.concat([ethers.keccak256(c1), ethers.keccak256(c2)]))) % FR;
const bidStatement = ({ auctionId, nullifier, commitA, commitB, ctxt1 = "0x", ctxt2 = "0x", floorPrice = 10, sellerPk = SELLER_PK }) =>
  [auctionId, 0, 1, nullifier, commitA, commitB, 0, ctxtHash(ctxt1, ctxt2), floorPrice, sellerPk];
const batchStatement = ({ auctionId, commits, winnerCommit, winnerPk, winnerAmount }) => {
  const c = Array(100).fill(0);
  commits.forEach((v, i) => { c[i] = v; });
  return [auctionId, ...c, winnerCommit, winnerPk, winnerAmount];
};
const finalStatement = ({ auctionId, batches, winner, winnerPk, winnerCommitB, winnerNftCommit = 5678, nftTokenId = 77, winningAmount, floorPrice = 10 }) => {
  const commits = Array(10).fill(0), pks = Array(10).fill(0), amts = Array(10).fill(0);
  batches.forEach((b, i) => { commits[i] = b.commit; pks[i] = b.pk; amts[i] = b.amount; });
  return [auctionId, ...commits, ...pks, ...amts, winner, winnerPk, winnerCommitB, winnerNftCommit, nftTokenId, winningAmount, floorPrice];
};
const batchIdsArr = (ids) => { const a = Array(10).fill(0); ids.forEach((v, i) => { a[i] = v; }); return a; };

async function deploy(verifierFactoryName = "MockVerifier", verifierArgs = [], vkIds = [1, 2, 3, 4, 5, 6]) {
  const verifier = await (await ethers.getContractFactory(verifierFactoryName)).deploy(...verifierArgs);
  const Vault = await ethers.getContractFactory("MockCoinVault");
  const erc20Vault = await Vault.deploy();
  const erc721Vault = await Vault.deploy();
  const auction = await (await ethers.getContractFactory("EnygmaAuction")).deploy(
    await verifier.getAddress(), await erc20Vault.getAddress(), await erc721Vault.getAddress(), ...vkIds);
  return { verifier, erc20Vault, erc721Vault, auction };
}

async function openAuction(auction, { auctionId = 1, deadlineDelta = 3600, floorPrice = 10 } = {}) {
  const deadline = (await time.latest()) + deadlineDelta;
  const settlementDeadline = deadline + 2 * DAY + 3600;
  await auction.initAuction(ZERO_PROOF,
    lockStatement({ auctionId, nullifier: 1000 + auctionId, commitLocked: 200, deadline, settlementDeadline, floorPrice }),
    deadline, settlementDeadline, floorPrice, SELLER_PK);
  return deadline;
}

describe("EnygmaAuction — attack scenarios", function () {
  // ── A. initAuction's timing/floor parameters must be the seller's ─────────
  describe("A: a front-runner cannot choose the parameters of Bob's auction", function () {
    // Bob's lock proof was made for these parameters (its StParamsHash).
    const bobParams = async () => {
      const deadline = (await time.latest()) + 3600;
      return { deadline, settlementDeadline: deadline + 3 * DAY, floorPrice: 10, sellerPk: SELLER_PK };
    };
    const bobStmt = (p) => lockStatement({ auctionId: 1, nullifier: 1001, commitLocked: 200, ...p });

    it("A1: replaying Bob's proof with other parameters is rejected", async function () {
      const [, , attacker] = await ethers.getSigners();
      const { auction } = await deploy();
      const p = await bobParams();
      // The attacker copies Bob's proof and statement from the mempool and
      // submits them first with a zero floor price, deadlines of its own, or
      // its own payout key (which every bid's commitB would then pay).
      for (const [deadline, settlementDeadline, floorPrice, sellerPk] of [
        [p.deadline, p.settlementDeadline, 0, p.sellerPk],
        [p.deadline - 3000, p.settlementDeadline, p.floorPrice, p.sellerPk],
        [p.deadline, p.settlementDeadline + 20 * DAY, p.floorPrice, p.sellerPk],
        [p.deadline, p.settlementDeadline, p.floorPrice, BIDDER_PK],
      ]) {
        await expect(
          auction.connect(attacker).initAuction(ZERO_PROOF, bobStmt(p), deadline, settlementDeadline, floorPrice, sellerPk),
          "VULNERABLE: Bob's proof opened the auction with the attacker's parameters",
        ).to.be.revertedWithCustomError(auction, "ParamsMismatch");
      }
      expect(Number((await auction.getAuctionCore(1)).state)).to.equal(0); // still INACTIVE
    });

    it("A2: Bob's own parameters go through, even when a third party submits them", async function () {
      const [, , attacker] = await ethers.getSigners();
      const { auction } = await deploy();
      const p = await bobParams();
      await auction.connect(attacker).initAuction(ZERO_PROOF, bobStmt(p), p.deadline, p.settlementDeadline, p.floorPrice, p.sellerPk);
      const core = await auction.getAuctionCore(1);
      expect(core.floorPrice).to.equal(BigInt(p.floorPrice));
      expect(core.deadline).to.equal(BigInt(p.deadline));
      expect(core.settlementDeadline).to.equal(BigInt(p.settlementDeadline));
      expect(await auction.getSellerPk(1)).to.equal(BigInt(p.sellerPk));
    });

    it("A3: a proof cannot open the same auction twice", async function () {
      const { auction } = await deploy();
      const p = await bobParams();
      await auction.initAuction(ZERO_PROOF, bobStmt(p), p.deadline, p.settlementDeadline, p.floorPrice, p.sellerPk);
      await expect(auction.initAuction(ZERO_PROOF, bobStmt(p), p.deadline, p.settlementDeadline, p.floorPrice, p.sellerPk))
        .to.be.revertedWithCustomError(auction, "AuctionAlreadyExists");
    });

    it("A4: settlementDeadline is capped at deadline + 30 days", async function () {
      const { auction } = await deploy();
      const deadline = (await time.latest()) + 3600;
      const tooFar = deadline + 30 * DAY + 1;
      await expect(auction.initAuction(ZERO_PROOF, bobStmt({ deadline, settlementDeadline: tooFar, floorPrice: 10 }), deadline, tooFar, 10, SELLER_PK))
        .to.be.revertedWithCustomError(auction, "InvalidSettlementDeadline");
      const ok = deadline + 30 * DAY;
      await auction.initAuction(ZERO_PROOF, bobStmt({ deadline, settlementDeadline: ok, floorPrice: 10 }), deadline, ok, 10, SELLER_PK);
    });
  });

  describe("A5: Bob can cancel only while bidding is open", function () {
    it("cancels before the deadline", async function () {
      const { auction } = await deploy();
      await openAuction(auction, { deadlineDelta: 3600 });
      await auction.revertAuction(ZERO_PROOF, [1, 200, 77, 999]);
      expect(Number((await auction.getAuctionCore(1)).state)).to.equal(4); // CANCELED
    });

    it("cannot cancel after the deadline, even before the first batch is mined", async function () {
      // The auctioneer's submitBatch carries the batch winners' amounts and sits in
      // the mempool before it is mined: a seller still allowed to cancel could read
      // the result there and front-run it.
      const { auction } = await deploy();
      await openAuction(auction, { deadlineDelta: 10 });
      await auction.submitBid(ZERO_PROOF, bidStatement({ auctionId: 1, nullifier: 500, commitA: 600, commitB: 700 }), "0x", "0x");
      await time.increase(20);
      expect((await auction.getAuctionCore(1)).batchCount).to.equal(0n);
      await expect(auction.revertAuction(ZERO_PROOF, [1, 200, 77, 999]),
        "VULNERABLE: the seller cancelled after the deadline, with the batch result already public")
        .to.be.revertedWithCustomError(auction, "BiddingClosed");
    });

    it("cannot cancel once a batch has been submitted", async function () {
      const { auction } = await deploy();
      await openAuction(auction, { deadlineDelta: 10 });
      await auction.submitBid(ZERO_PROOF, bidStatement({ auctionId: 1, nullifier: 500, commitA: 600, commitB: 700 }), "0x", "0x");
      await time.increase(20);
      await auction.submitBatch(1, ZERO_PROOF, batchStatement({ auctionId: 1, commits: [600], winnerCommit: 600, winnerPk: 900, winnerAmount: 1000 }));
      await expect(auction.revertAuction(ZERO_PROOF, [1, 200, 77, 999]))
        .to.be.revertedWithCustomError(auction, "BiddingClosed");
    });
  });

  // ── B. A claim that cannot be applied must not lock the auction ───────────
  describe("B: stuck settlement claims", function () {
    async function upToBatch(auction) {
      await openAuction(auction, { deadlineDelta: 10 });
      await auction.submitBid(ZERO_PROOF, bidStatement({ auctionId: 1, nullifier: 500, commitA: 600, commitB: 700 }), "0x", "0x");
      await time.increase(20);
      await auction.submitBatch(1, ZERO_PROOF, batchStatement({ auctionId: 1, commits: [600], winnerCommit: 600, winnerPk: 900, winnerAmount: 1000 }));
    }
    const claim = (over = {}) => finalStatement({ auctionId: 1, batches: [{ commit: 600, pk: 900, amount: 1000 }],
      winner: 600, winnerPk: 900, winnerCommitB: 700, winningAmount: 1000, ...over });

    it("B1: a payout commitment that is not the winner's commitB is refused at proposal", async function () {
      const { auction } = await deploy();
      await upToBatch(auction);
      await expect(auction.settleOptimistic(ZERO_PROOF, claim({ winnerCommitB: 12345 }), batchIdsArr([1])))
        .to.be.revertedWithCustomError(auction, "PayoutCommitMismatch");
      expect(Number((await auction.getAuctionCore(1)).state)).to.equal(BIDDING);
    });

    it("B2: a claim that can never finalize can be cancelled after a grace period", async function () {
      const { auction, erc20Vault } = await deploy();
      await upToBatch(auction);
      await auction.settleOptimistic(ZERO_PROOF, claim(), batchIdsArr([1]));
      expect(Number((await auction.getAuctionCore(1)).state)).to.equal(PENDING_SETTLEMENT);

      // The USDC vault cannot apply the settlement, so no path finalizes it.
      await erc20Vault.setNullifyReverts(true);
      await time.increase(2 * DAY);
      await expect(auction.finalizeSettlement(1)).to.be.reverted;
      // Too early to cancel: the claim's challenge window plus the grace period is not over.
      await expect(auction.recoverAuction(1)).to.be.revertedWithCustomError(auction, "SettlementDeadlineNotReached");

      await time.increase(30 * DAY);
      await auction.recoverAuction(1);
      expect(Number((await auction.getAuctionCore(1)).state)).to.equal(4); // CANCELED
      expect((await auction.getOptimisticClaim(1)).pending).to.equal(false);

      // Bidders get their notes back once the vault works again.
      await erc20Vault.setNullifyReverts(false);
      await auction.reclaimBid(1, 600);
    });

    it("B4: a healthy claim nobody finalized is settled, not cancelled, after the grace period", async function () {
      const { auction } = await deploy();
      await upToBatch(auction);
      await auction.settleOptimistic(ZERO_PROOF, claim(), batchIdsArr([1]));
      await time.increase(40 * DAY);
      // recoverAuction once cancelled any claim past the grace period, taking the
      // auction from its winner; a claim that can be applied must be applied.
      await auction.recoverAuction(1);
      const core = await auction.getAuctionCore(1);
      expect(Number(core.state), "VULNERABLE: an unfinalized but valid claim was cancelled").to.equal(SETTLED);
      expect(core.overallWinnerCommit).to.equal(600n);
      await expect(auction.reclaimBid(1, 600)).to.be.revertedWithCustomError(auction, "BidAlreadyClaimed"); // paid out to the seller
    });

    it("B5: recoverAuction cannot be starved of gas to make a healthy claim look stuck", async function () {
      const { auction } = await deploy();
      await upToBatch(auction);
      await auction.settleOptimistic(ZERO_PROOF, claim(), batchIdsArr([1]));
      await time.increase(40 * DAY);
      await expect(auction.recoverAuction(1, { gasLimit: 1_000_000 })).to.be.reverted;
      expect(Number((await auction.getAuctionCore(1)).state)).to.equal(PENDING_SETTLEMENT);
      await auction.recoverAuction(1);
      expect(Number((await auction.getAuctionCore(1)).state)).to.equal(SETTLED);
    });

    it("B3: a healthy claim can still be finalized by anyone once its window closes", async function () {
      const { auction } = await deploy();
      await upToBatch(auction);
      await auction.settleOptimistic(ZERO_PROOF, claim(), batchIdsArr([1]));
      await expect(auction.recoverAuction(1)).to.be.revertedWithCustomError(auction, "SettlementDeadlineNotReached");
      await time.increase(2 * DAY);
      await auction.finalizeSettlement(1);
      expect(Number((await auction.getAuctionCore(1)).state)).to.equal(SETTLED);
    });
  });

  // ── C. Settlement must cover every live bid ───────────────────────────────
  describe("C: no bid can be left out", function () {
    it("C1: a claim that omits a live bid is refused", async function () {
      const { auction } = await deploy();
      await openAuction(auction, { deadlineDelta: 10 });
      await auction.submitBid(ZERO_PROOF, bidStatement({ auctionId: 1, nullifier: 500, commitA: 600, commitB: 700 }), "0x", "0x");
      await auction.submitBid(ZERO_PROOF, bidStatement({ auctionId: 1, nullifier: 501, commitA: 601, commitB: 701 }), "0x", "0x"); // the higher bid
      await time.increase(20);
      await auction.submitBatch(1, ZERO_PROOF, batchStatement({ auctionId: 1, commits: [600], winnerCommit: 600, winnerPk: 900, winnerAmount: 50 }));
      const stmt = finalStatement({ auctionId: 1, batches: [{ commit: 600, pk: 900, amount: 50 }],
        winner: 600, winnerPk: 900, winnerCommitB: 700, winningAmount: 50 });
      await expect(auction.settleOptimistic(ZERO_PROOF, stmt, batchIdsArr([1])))
        .to.be.revertedWithCustomError(auction, "BidsNotAllBatched");
    });

    it("C2: a withdrawn bid does not have to be batched", async function () {
      const { auction } = await deploy();
      await openAuction(auction, { deadlineDelta: 3600 });
      await auction.submitBid(ZERO_PROOF, bidStatement({ auctionId: 1, nullifier: 500, commitA: 600, commitB: 700 }), "0x", "0x");
      await auction.submitBid(ZERO_PROOF, bidStatement({ auctionId: 1, nullifier: 501, commitA: 601, commitB: 701 }), "0x", "0x");
      await auction.withdrawBid(ZERO_PROOF, [1, 601]);
      await time.increase(3700);
      await auction.submitBatch(1, ZERO_PROOF, batchStatement({ auctionId: 1, commits: [600], winnerCommit: 600, winnerPk: 900, winnerAmount: 50 }));
      await auction.settleOptimistic(ZERO_PROOF, finalStatement({ auctionId: 1, batches: [{ commit: 600, pk: 900, amount: 50 }],
        winner: 600, winnerPk: 900, winnerCommitB: 700, winningAmount: 50 }), batchIdsArr([1]));
    });

    // A bid whose ciphertext the auctioneer cannot open could never be batched,
    // so without excludeBid it would hold up settlement until recoverAuction.
    it("C4: a bid the auctioneer excludes does not block settlement and is refunded", async function () {
      const { auction, erc20Vault } = await deploy();
      const [, outsider] = await ethers.getSigners();
      await openAuction(auction, { deadlineDelta: 10 });
      await auction.submitBid(ZERO_PROOF, bidStatement({ auctionId: 1, nullifier: 500, commitA: 600, commitB: 700 }), "0x", "0x");
      await auction.submitBid(ZERO_PROOF, bidStatement({ auctionId: 1, nullifier: 501, commitA: 601, commitB: 701, ctxt2: "0xdead" }),
        "0x", "0xdead"); // does not open
      // Only the auctioneer, and only once bidding has closed.
      await expect(auction.excludeBid(1, 601, "0x01")).to.be.revertedWithCustomError(auction, "BidsStillOpen");
      await time.increase(20);
      await expect(auction.connect(outsider).excludeBid(1, 601, "0x01")).to.be.reverted;

      await expect(auction.excludeBid(1, 601, "0x01")).to.emit(auction, "BidExcluded").withArgs(1, 601, "0x01");
      await expect(auction.excludeBid(1, 601, "0x01")).to.be.revertedWithCustomError(auction, "BidIsExcluded");
      // An excluded bid cannot be put back into a batch.
      await expect(auction.submitBatch(2, ZERO_PROOF, batchStatement({ auctionId: 1, commits: [601], winnerCommit: 601, winnerPk: 901, winnerAmount: 90 })))
        .to.be.revertedWithCustomError(auction, "BidIsExcluded");
      // Its bidder gets the funds back at once.
      await auction.reclaimBid(1, 601);
      expect(await erc20Vault.nullified(501n)).to.equal(true);

      await auction.submitBatch(1, ZERO_PROOF, batchStatement({ auctionId: 1, commits: [600], winnerCommit: 600, winnerPk: 900, winnerAmount: 50 }));
      await auction.settleOptimistic(ZERO_PROOF, finalStatement({ auctionId: 1, batches: [{ commit: 600, pk: 900, amount: 50 }],
        winner: 600, winnerPk: 900, winnerCommitB: 700, winningAmount: 50 }), batchIdsArr([1]));
      expect(await auction.getAuctionState(1)).to.equal(PENDING_SETTLEMENT);
    });

    it("C5: a batched bid cannot be excluded, and a bid is not reclaimable early unless excluded", async function () {
      const { auction } = await deploy();
      await openAuction(auction, { deadlineDelta: 10 });
      await auction.submitBid(ZERO_PROOF, bidStatement({ auctionId: 1, nullifier: 500, commitA: 600, commitB: 700 }), "0x", "0x");
      await auction.submitBid(ZERO_PROOF, bidStatement({ auctionId: 1, nullifier: 501, commitA: 601, commitB: 701 }), "0x", "0x");
      await time.increase(20);
      await auction.submitBatch(1, ZERO_PROOF, batchStatement({ auctionId: 1, commits: [600], winnerCommit: 600, winnerPk: 900, winnerAmount: 50 }));
      await expect(auction.excludeBid(1, 600, "0x")).to.be.revertedWithCustomError(auction, "BidAlreadyBatched");
      await expect(auction.excludeBid(1, 999, "0x")).to.be.revertedWithCustomError(auction, "UnknownBid");
      await expect(auction.reclaimBid(1, 601)).to.be.revertedWithCustomError(auction, "AuctionStateMismatch");
    });

    it("C3: bids stop at MAX_BIDS so all of them can always be batched", async function () {
      this.timeout(300000);
      const { auction } = await deploy();
      await openAuction(auction, { deadlineDelta: 100000 });
      const max = Number(await auction.MAX_BIDS());
      for (let i = 0; i < max; i++) {
        await auction.submitBid(ZERO_PROOF, bidStatement({ auctionId: 1, nullifier: 10000 + i, commitA: 20000 + i, commitB: 30000 + i }), "0x", "0x");
      }
      await expect(auction.submitBid(ZERO_PROOF, bidStatement({ auctionId: 1, nullifier: 99999, commitA: 99998, commitB: 99997 }), "0x", "0x"))
        .to.be.revertedWithCustomError(auction, "MaxBidsReached");
    });
  });

  // ── D. The claim must name the highest batch winner ───────────────────────
  describe("D: winner selection is checked on-chain", function () {
    async function twoBatches(auction, { lowAmount = 50, highAmount = 5000, floorPrice = 10 } = {}) {
      await openAuction(auction, { deadlineDelta: 10, floorPrice });
      await auction.submitBid(ZERO_PROOF, bidStatement({ auctionId: 1, nullifier: 500, commitA: 600, commitB: 700 }), "0x", "0x");
      await auction.submitBid(ZERO_PROOF, bidStatement({ auctionId: 1, nullifier: 501, commitA: 601, commitB: 701 }), "0x", "0x");
      await time.increase(20);
      await auction.submitBatch(1, ZERO_PROOF, batchStatement({ auctionId: 1, commits: [600], winnerCommit: 600, winnerPk: 900, winnerAmount: lowAmount }));
      await auction.submitBatch(2, ZERO_PROOF, batchStatement({ auctionId: 1, commits: [601], winnerCommit: 601, winnerPk: 901, winnerAmount: highAmount }));
    }
    const batches = (low = 50, high = 5000) => [{ commit: 600, pk: 900, amount: low }, { commit: 601, pk: 901, amount: high }];

    it("D1: a lower batch winner cannot be crowned", async function () {
      const { auction } = await deploy();
      await twoBatches(auction);
      const stmt = finalStatement({ auctionId: 1, batches: batches(), winner: 600, winnerPk: 900, winnerCommitB: 700, winningAmount: 50 });
      await expect(auction.settleOptimistic(ZERO_PROOF, stmt, batchIdsArr([1, 2])))
        .to.be.revertedWithCustomError(auction, "WinnerNotHighest");
    });

    it("D2: the highest batch winner is accepted", async function () {
      const { auction } = await deploy();
      await twoBatches(auction);
      const stmt = finalStatement({ auctionId: 1, batches: batches(), winner: 601, winnerPk: 901, winnerCommitB: 701, winningAmount: 5000 });
      await auction.settleOptimistic(ZERO_PROOF, stmt, batchIdsArr([1, 2]));
    });

    it("D3: the claimed winning amount must be the winner's batch amount", async function () {
      const { auction } = await deploy();
      await twoBatches(auction);
      const stmt = finalStatement({ auctionId: 1, batches: batches(), winner: 601, winnerPk: 901, winnerCommitB: 701, winningAmount: 4000 });
      await expect(auction.settleOptimistic(ZERO_PROOF, stmt, batchIdsArr([1, 2])))
        .to.be.revertedWithCustomError(auction, "WinnerAmountMismatch");
    });

    it("D4: the claimed winner key must be the winner's batch key", async function () {
      const { auction } = await deploy();
      await twoBatches(auction);
      const stmt = finalStatement({ auctionId: 1, batches: batches(), winner: 601, winnerPk: 999, winnerCommitB: 701, winningAmount: 5000 });
      await expect(auction.settleOptimistic(ZERO_PROOF, stmt, batchIdsArr([1, 2])))
        .to.be.revertedWithCustomError(auction, "BatchResultMismatch");
    });

    it("D5: a winning amount below the floor price is refused", async function () {
      const { auction } = await deploy();
      await twoBatches(auction, { lowAmount: 5, highAmount: 8, floorPrice: 10 });
      const stmt = finalStatement({ auctionId: 1, batches: batches(5, 8), winner: 601, winnerPk: 901, winnerCommitB: 701, winningAmount: 8, floorPrice: 10 });
      await expect(auction.settleOptimistic(ZERO_PROOF, stmt, batchIdsArr([1, 2])))
        .to.be.revertedWithCustomError(auction, "BelowFloorPrice");
    });
  });

  // ── F. batchId 0 ──────────────────────────────────────────────────────────
  it("F: batchId 0 is refused", async function () {
    const { auction } = await deploy();
    await openAuction(auction, { deadlineDelta: 10 });
    await auction.submitBid(ZERO_PROOF, bidStatement({ auctionId: 1, nullifier: 500, commitA: 600, commitB: 700 }), "0x", "0x");
    await time.increase(20);
    await expect(auction.submitBatch(0, ZERO_PROOF, batchStatement({ auctionId: 1, commits: [600], winnerCommit: 600, winnerPk: 900, winnerAmount: 1000 })))
      .to.be.revertedWithCustomError(auction, "InvalidBatchId");
  });

  // ── G. Bid ciphertexts are bound to the proof ─────────────────────────────
  // ── H. Bids must reach the floor price ─────────────────────────────────────
  describe("H: bid floor", function () {
    it("H1: a bid proven against another floor price is rejected", async function () {
      // The AuctionBid circuit proves bidAmount >= StFloorPrice; the contract
      // makes StFloorPrice this auction's floor, so a dust bid (proven against a
      // floor of 0) cannot take one of the auction's MAX_BIDS slots.
      const { auction } = await deploy();
      await openAuction(auction, { floorPrice: 10 });
      await expect(
        auction.submitBid(ZERO_PROOF, bidStatement({ auctionId: 1, nullifier: 500, commitA: 600, commitB: 700, floorPrice: 0 }), "0x", "0x"),
        "VULNERABLE: a bid proven against a zero floor was accepted",
      ).to.be.revertedWithCustomError(auction, "FloorPriceMismatch");
      await auction.submitBid(ZERO_PROOF, bidStatement({ auctionId: 1, nullifier: 500, commitA: 600, commitB: 700, floorPrice: 10 }), "0x", "0x");
      expect((await auction.getAuctionCore(1)).bidCount).to.equal(1n);
    });
  });

  // ── I. Bids must pay the seller's payout key ──────────────────────────────
  describe("I: seller payout key", function () {
    it("I1: a bid whose commitB pays any key but the auction's sellerPk is rejected", async function () {
      // The AuctionBid circuit builds commitB from StSellerPk, and settlement
      // pays out exactly the winning commitB. If StSellerPk were not this
      // auction's sellerPk, the winner could prove a commitB paying their own
      // key and take the NFT and their money back.
      const [, bidder] = await ethers.getSigners();
      const { auction } = await deploy();
      await openAuction(auction);
      for (const sellerPk of [BIDDER_PK, 0, SELLER_PK + 1]) {
        await expect(
          auction.connect(bidder).submitBid(ZERO_PROOF, bidStatement({ auctionId: 1, nullifier: 500, commitA: 600, commitB: 700, sellerPk }), "0x", "0x"),
          `VULNERABLE: a bid paying key ${sellerPk} instead of the seller's was accepted`,
        ).to.be.revertedWithCustomError(auction, "SellerPkMismatch");
      }
      expect((await auction.getAuctionCore(1)).bidCount).to.equal(0n);
      await auction.connect(bidder).submitBid(ZERO_PROOF, bidStatement({ auctionId: 1, nullifier: 500, commitA: 600, commitB: 700 }), "0x", "0x");
      expect((await auction.getAuctionCore(1)).bidCount).to.equal(1n);
    });

    it("I2: an auction cannot open with a zero or out-of-field sellerPk", async function () {
      const { auction } = await deploy();
      const deadline = (await time.latest()) + 3600;
      const settlementDeadline = deadline + 3 * DAY;
      for (const sellerPk of [0n, FR, FR + 1n]) {
        await expect(auction.initAuction(ZERO_PROOF,
          lockStatement({ auctionId: 1, nullifier: 1001, commitLocked: 200, deadline, settlementDeadline, floorPrice: 10, sellerPk }),
          deadline, settlementDeadline, 10, sellerPk)).to.be.revertedWithCustomError(auction, "InvalidSellerPk");
      }
    });
  });

  describe("G: bid ciphertexts", function () {
    it("G1: a front-runner cannot register the bid with ciphertexts of its own", async function () {
      const [, bidder, attacker] = await ethers.getSigners();
      const { auction } = await deploy();
      await openAuction(auction);
      const real1 = "0x1111", real2 = "0x2222";
      const stmt = bidStatement({ auctionId: 1, nullifier: 500, commitA: 600, commitB: 700, ctxt1: real1, ctxt2: real2 });
      await expect(auction.connect(attacker).submitBid(ZERO_PROOF, stmt, "0xdeadbeef", "0xdeadbeef"))
        .to.be.revertedWithCustomError(auction, "CiphertextMismatch");
      // The bidder's own submission still goes through.
      await auction.connect(bidder).submitBid(ZERO_PROOF, stmt, real1, real2);
      expect((await auction.getBid(1, 600)).active).to.equal(true);
    });

    it("G2: the hash is over both ciphertexts, in order", async function () {
      const { auction } = await deploy();
      await openAuction(auction);
      const stmt = bidStatement({ auctionId: 1, nullifier: 500, commitA: 600, commitB: 700, ctxt1: "0x11", ctxt2: "0x22" });
      await expect(auction.submitBid(ZERO_PROOF, stmt, "0x22", "0x11")).to.be.revertedWithCustomError(auction, "CiphertextMismatch");
      await expect(auction.submitBid(ZERO_PROOF, stmt, "0x1122", "0x")).to.be.revertedWithCustomError(auction, "CiphertextMismatch");
    });
  });
});

// ── E. A challenge's gas cannot turn an honest claim into a voided one ──────
// challengeSettlement() reads a verifier call that fails as "proof invalid" and
// voids the claim. verifyFinalProof() therefore gives the verifier a fixed
// stipend (1,500,000 gas, about twice what the AuctionFinal proof costs) and
// reverts when it cannot give all of it, so the verifier never fails for lack
// of gas. The tests use the real Verifier + GenericGroth16Verifier through
// RoutingVerifier (the real gas cost of verification, result read as valid),
// or a probe that reverts unless it received the whole stipend.
describe("EnygmaAuction — challengeSettlement gas", function () {
  const FINAL = 3;
  const STIPEND = 1_500_000;
  const G1 = ["1", "2"];
  const G2 = [
    ["11559732032986387107991004021392285783925812861821192530917403151452391805634",
     "10857046999023057135944570762232829481370756359578518086990519993285655852781"],
    ["4082367875863433681332203403145435568316851327593401208105741076214120093531",
     "8495653923123431417604973247489272438418190587263600148770280649306958101930"],
  ];
  // [ax, ay, bx1, bx0, by1, by0, cx, cy] with b off the G2 curve: the pairing
  // precompile fails on it, spending all the gas it was given, and the
  // verifier reverts.
  const MALFORMED_PROOF = [0, 0, 1, 2, 3, 4, 0, 0];

  async function realVerifierWithFinalVk() {
    const generic = await (await ethers.getContractFactory("GenericGroth16Verifier")).deploy();
    const real = await (await ethers.getContractFactory("Verifier")).deploy();
    await real.initializeVerifier(await generic.getAddress());
    const mkVk = (nIc) => ({ alpha1: G1, beta2: G2, gamma2: G2, delta2: G2, ic: Array.from({ length: nIc }, () => G1) });
    for (let i = 0; i <= FINAL; i++) await real.addVerificationKey(mkVk(i === FINAL ? 39 : 2));
    return real;
  }

  // An auction ready for its claim, mirroring EnygmaAuction.test.js's honest
  // single-batch path, and the claim's arguments: 38 public inputs, so the
  // real verifier performs all 38 scalar multiplications.
  async function readyForClaim(verifierFactoryName, verifierArgs) {
    const deployed = await deploy(verifierFactoryName, verifierArgs, [10, 11, 12, FINAL, 14, 15]);
    const { auction } = deployed;
    await openAuction(auction, { deadlineDelta: 10 });
    await auction.submitBid(ZERO_PROOF, bidStatement({ auctionId: 1, nullifier: 500, commitA: 600, commitB: 700 }), "0x", "0x");
    await time.increase(20);
    await auction.submitBatch(1, ZERO_PROOF, batchStatement({ auctionId: 1, commits: [600], winnerCommit: 600, winnerPk: 900, winnerAmount: 1000 }));
    const stmt = finalStatement({ auctionId: 1, batches: [{ commit: 600, pk: 900, amount: 1000 }],
      winner: 600, winnerPk: 900, winnerCommitB: 700, winningAmount: 1000 });
    return { ...deployed, claimArgs: [ZERO_PROOF, stmt, batchIdsArr([1])] };
  }

  const honestRouting = async () => readyForClaim("RoutingVerifier", [await (await realVerifierWithFinalVk()).getAddress(), FINAL]);

  // The outcome of one challenge sent as its own transaction, from `snap`.
  const challengeOutcome = (auction, snap) => async (gasLimit) => {
    try {
      await auction.challengeSettlement(1, { gasLimit });
      const s = Number((await auction.getAuctionCore(1)).state);
      return s === SETTLED ? "finalized" : s === BIDDING ? "VOIDED" : `state ${s}`;
    } catch (e) {
      return e.message.includes("insufficient gas for verification") ? "rejected(gas)" : "reverted";
    } finally { await snap.restore(); }
  };

  // Runs outcome(g) for g in [from, to] by step; returns the first gas limit of each outcome.
  async function scan(outcome, from, to, step) {
    const firstAt = {};
    for (let g = from; g <= to; g += step) {
      const r = await outcome(g);
      if (!(r in firstAt)) firstAt[r] = g;
    }
    return firstAt;
  }

  it("E1: a challenge sent on its own never voids an honest claim, whatever its gas", async function () {
    this.timeout(300000);
    const { auction, claimArgs } = await honestRouting();
    await auction.settleOptimistic(...claimArgs);
    const snap = await takeSnapshot();
    const firstAt = await scan(challengeOutcome(auction, snap), 700_000, 2_400_000, 5_000);
    console.log(`      first gas limit of each outcome: ${JSON.stringify(firstAt)}`);
    expect(firstAt.VOIDED, `VULNERABLE: an honest claim was voided by a challenge with gasLimit ${firstAt.VOIDED}`).to.equal(undefined);
    expect(firstAt["rejected(gas)"], "too little gas is refused").to.equal(700_000);
    expect(firstAt.finalized, "enough gas proves the claim and settles").to.not.equal(undefined);
    // Below the stipend's requirement the verdict is a revert, never "false".
    const data = auction.interface.encodeFunctionData("verifyFinalProof", [1]);
    await expect(ethers.provider.call({ to: await auction.getAddress(), data, gasLimit: 1_000_000 }))
      .to.be.revertedWith("EnygmaAuction: insufficient gas for verification");
  });

  it("E2: a challenge in the claim's own transaction never voids an honest claim, whatever its gas", async function () {
    this.timeout(300000);
    // In the transaction that wrote the claim, clearing its slots costs 100 gas
    // each instead of 2,900, so the void branch fits in very little gas.
    const { auction, claimArgs } = await honestRouting();
    const bundle = await (await ethers.getContractFactory("SameTxChallenger")).deploy();
    await auction.grantAuctioneer(await bundle.getAddress());
    const claimData = auction.interface.encodeFunctionData("settleOptimistic", claimArgs);
    const challengeData = auction.interface.encodeFunctionData("challengeSettlement", [1]);
    const snap = await takeSnapshot();
    const outcome = async (challengeGas) => {
      await (await bundle.claimThenChallenge(await auction.getAddress(), claimData, challengeGas, challengeData, { gasLimit: 12_000_000 })).wait();
      const s = Number((await auction.getAuctionCore(1)).state);
      await snap.restore();
      return s === SETTLED ? "finalized" : s === BIDDING ? "VOIDED" : s === PENDING_SETTLEMENT ? "claim stands" : `state ${s}`;
    };
    const firstAt = await scan(outcome, 700_000, 1_900_000, 2_000);
    console.log(`      first challenge gas of each outcome: ${JSON.stringify(firstAt)}`);
    expect(firstAt.VOIDED, `VULNERABLE: an honest claim was voided in its own transaction by a ${firstAt.VOIDED}-gas challenge`).to.equal(undefined);
    expect(firstAt["claim stands"]).to.equal(700_000);
    expect(firstAt.finalized, "enough gas proves the claim and settles").to.not.equal(undefined);
  });

  it("E3: the verifier is always called with the whole stipend", async function () {
    this.timeout(300000);
    const { auction, claimArgs } = await readyForClaim("StipendProbeVerifier", [FINAL, STIPEND, 1_000]);
    await auction.settleOptimistic(...claimArgs);
    const snap = await takeSnapshot();
    const outcome = challengeOutcome(auction, snap);
    // The smallest gas limit the challenge accepts, then every 100 gas above it.
    let lo = 1_000_000, hi = 2_400_000;
    expect(await outcome(hi)).to.equal("finalized");
    while (hi - lo > 100) {
      const mid = Math.floor((lo + hi) / 2);
      if ((await outcome(mid)) === "rejected(gas)") lo = mid; else hi = mid;
    }
    const firstAt = await scan(outcome, hi, hi + 30_000, 100);
    console.log(`      challenge accepted from gasLimit ${hi}; first gas limit of each outcome above it: ${JSON.stringify(firstAt)}`);
    expect(firstAt.VOIDED, `VULNERABLE: the verifier ran with less than the stipend at gasLimit ${firstAt.VOIDED}`).to.equal(undefined);
    expect(firstAt["rejected(gas)"]).to.equal(undefined);
  });

  it("E4: a claim whose proof makes the verifier revert is still voided, for the stipend's gas", async function () {
    this.timeout(300000);
    const { auction, claimArgs } = await honestRouting();
    await auction.settleOptimistic(MALFORMED_PROOF, ...claimArgs.slice(1));
    const [, challenger] = await ethers.getSigners();
    const tx = auction.connect(challenger).challengeSettlement(1, { gasLimit: 3_000_000 });
    await expect(tx).to.emit(auction, "AuctionSettlementChallenged").withArgs(1, challenger.address, true);
    const { gasUsed } = await (await tx).wait();
    console.log(`      gas used by the challenge that voids it: ${gasUsed}`);
    // The pairing precompile spends all the gas it is given on the malformed
    // point: the stipend caps that, whatever gas limit the challenger sends.
    expect(Number(gasUsed)).to.be.lessThan(STIPEND + 200_000);
    expect(Number((await auction.getAuctionCore(1)).state)).to.equal(BIDDING);
    expect((await auction.getOptimisticClaim(1)).pending).to.equal(false);
  });
});
