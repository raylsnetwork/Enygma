// EnygmaErc20CoinVault.addEnygma grants the vault's bridge role, which has
// no admin: a holder can never be revoked, and every holder inserts and
// spends bridge notes with no tokens and no proof. So addEnygma grants it
// once; a second call reverts and leaves the first holder the only one.
const { expect } = require("chai");
const { ethers } = require("hardhat");
const { expectRevert } = require("./helpers.js");

describe("EnygmaErc20CoinVault.addEnygma", function () {
  it("grants the bridge role once and refuses a second holder", async function () {
    const [owner, enygma, other] = await ethers.getSigners();
    const vault = await (await ethers.getContractFactory("EnygmaErc20CoinVault")).deploy(owner.address);
    const role = await vault.DEFAULT_ENYGMA_ROLE();

    await (await vault.addEnygma(enygma.address)).wait();
    expect(await vault.hasRole(role, enygma.address)).to.equal(true);

    await expectRevert(vault, vault.addEnygma(other.address), "EnygmaAlreadyAdded");
    await expectRevert(vault, vault.addEnygma(enygma.address), "EnygmaAlreadyAdded");
    expect(await vault.hasRole(role, other.address)).to.equal(false);
    expect(await vault.hasRole(role, enygma.address)).to.equal(true);
  });
});
