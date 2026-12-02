package tests

// 37_v2_erc721_legacy_receipts_retired_test.go
//
// Erc721CoinVault's transfer, withdraw, verifyOwnership and
// checkReceiptConditions took receipts of the legacy ERC721 ownership
// circuit (VK slot 1), which has no source, prover route or keygen in the
// repo and skips its Merkle membership check for token id 0. Those paths are
// retired (docs/adr/0010): each reverts Erc721LegacyReceiptRetired, so no
// legacy receipt spends a note, inserts one or moves a token, whatever key
// slot 1 holds. checkReceiptConditions is what EnygmaDvp's payment entry
// points call on a vault before nullifying, so it refuses too. deposit and
// the DvP leg checks stay.
//
// The vault is deployed against AcceptAllVerifier, so a receipt reaching the
// verifier would pass: a refusal is the vault's own. Runs on go-ethereum's
// simulated backend; needs `npx hardhat compile` and the circomlibjs Poseidon
// artifacts (node scripts/regen_poseidon.js).

import (
	"math/big"
	"testing"

	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
)

const erc721LegacyReceiptRetired = "Erc721LegacyReceiptRetired"

type erc721RetiredEnv struct {
	*lockEnv
	tABI, vABI   abi.ABI
	token, vault common.Address
	nftId        *big.Int
}

// newErc721RetiredEnv deploys a RaylsERC721 and an Erc721CoinVault for it,
// and deposits token 5 into the vault: deposit still takes tokens.
func newErc721RetiredEnv(t *testing.T) *erc721RetiredEnv {
	e := newLockEnv(t)
	tABI, tBin := loadArtifact(t, "erc721/contracts/RaylsERC721.sol/RaylsERC721.json")
	token := e.deploy(tABI, tBin, "NFT", "NFT")
	vABI, vault := e.newVault(erc721VaultArtifact, token)
	nftId := big.NewInt(5)
	e.mustSend(tABI, token, "mint", e.auth.From, nftId)
	e.mustSend(tABI, token, "approve", vault, nftId)
	e.mustSend(vABI, vault, "deposit", []*big.Int{nftId, big.NewInt(123), big.NewInt(456)})
	if got := e.call(tABI, token, "ownerOf", nftId).(common.Address); got != vault {
		t.Fatalf("deposited NFT owned by %s, want the vault", got.Hex())
	}
	return &erc721RetiredEnv{lockEnv: e, tABI: tABI, vABI: vABI, token: token, vault: vault, nftId: nftId}
}

// ownershipReceipt is the legacy ownership layout, [message, tree 0, root,
// nf, output0], against the vault's current root.
func (e *erc721RetiredEnv) ownershipReceipt(message, nf, output0 *big.Int) onchainProofReceipt {
	root := e.call(e.vABI, e.vault, "getRoot").(*big.Int)
	return legacyReceipt([]*big.Int{message, big.NewInt(0), root, nf, output0}, 1, 1)
}

// opening is H(uid, holder), the output the legacy withdraw and
// verifyOwnership compared against.
func (e *erc721RetiredEnv) opening(holder common.Address) *big.Int {
	uid := e.call(e.vABI, e.vault, "generateUniqueId", []*big.Int{e.nftId}).(*big.Int)
	wABI, _ := loadLinkedArtifact(e.t, "core/contracts/PoseidonWrapper.sol/PoseidonWrapper.json",
		map[string]common.Address{"PoseidonT3": {}, "PoseidonT5": {}})
	return e.call(wABI, e.wrapper, "poseidon", [2]*big.Int{uid, new(big.Int).SetBytes(holder.Bytes())}).(*big.Int)
}

// requireUnspent fails if nf was spent or the vault's tree changed.
func (e *erc721RetiredEnv) requireUnspent(nf, rootBefore *big.Int) {
	e.t.Helper()
	if e.call(e.vABI, e.vault, "isValidNullifier", big.NewInt(0), nf).(bool) {
		e.t.Fatal("a refused legacy receipt spent its nullifier")
	}
	if root := e.call(e.vABI, e.vault, "getRoot").(*big.Int); root.Cmp(rootBefore) != 0 {
		e.t.Fatal("a refused legacy receipt changed the vault's tree")
	}
}

func TestV2Erc721Vault_RefusesLegacyTransfer(t *testing.T) {
	e := newErc721RetiredEnv(t)
	nf := big.NewInt(777)
	root := e.call(e.vABI, e.vault, "getRoot").(*big.Int)
	for _, message := range []int64{0, 42} {
		rcpt := e.ownershipReceipt(big.NewInt(message), nf, big.NewInt(999))
		if r := e.send(e.vABI, e.vault, "transfer", rcpt); r != erc721LegacyReceiptRetired {
			t.Errorf("transfer with StMessage %d: got %q, want %s", message, r, erc721LegacyReceiptRetired)
		}
	}
	e.requireUnspent(nf, root)
}

// The receipt carries the opening the legacy withdraw checked, so only the
// retirement stops it paying the NFT out.
func TestV2Erc721Vault_RefusesLegacyWithdraw(t *testing.T) {
	e := newErc721RetiredEnv(t)
	recipient := common.HexToAddress("0x00000000000000000000000000000000000000b0")
	nf := big.NewInt(777)
	root := e.call(e.vABI, e.vault, "getRoot").(*big.Int)
	rcpt := e.ownershipReceipt(big.NewInt(0), nf, e.opening(recipient))
	if r := e.send(e.vABI, e.vault, "withdraw", []*big.Int{e.nftId}, recipient, rcpt); r != erc721LegacyReceiptRetired {
		t.Errorf("withdraw: got %q, want %s", r, erc721LegacyReceiptRetired)
	}
	if got := e.call(e.tABI, e.token, "ownerOf", e.nftId).(common.Address); got != e.vault {
		t.Fatalf("NFT owned by %s after a refused withdraw, want the vault", got.Hex())
	}
	e.requireUnspent(nf, root)
}

func TestV2Erc721Vault_RefusesLegacyVerifyOwnership(t *testing.T) {
	e := newErc721RetiredEnv(t)
	rcpt := e.ownershipReceipt(big.NewInt(42), big.NewInt(777), e.opening(common.Address{}))
	if r := e.send(e.vABI, e.vault, "verifyOwnership", []*big.Int{e.nftId, big.NewInt(42)}, rcpt); r != erc721LegacyReceiptRetired {
		t.Errorf("verifyOwnership: got %q, want %s", r, erc721LegacyReceiptRetired)
	}
}

// Every shape, the legacy 5-signal ownership receipt in tree 0 under the
// current root included.
func TestV2Erc721Vault_RefusesLegacyReceiptConditions(t *testing.T) {
	e := newErc721RetiredEnv(t)
	cases := map[string]onchainProofReceipt{
		"legacy ownership": e.ownershipReceipt(big.NewInt(0), big.NewInt(777), big.NewInt(999)),
		"empty statement":  legacyReceipt(nil, 1, 1),
		"payment shape":    legacyReceipt(make([]*big.Int, 8), 1, 2),
	}
	for name, rcpt := range cases {
		for i, v := range rcpt.Statement {
			if v == nil {
				rcpt.Statement[i] = big.NewInt(0)
			}
		}
		if r := e.send(e.vABI, e.vault, "checkReceiptConditions", rcpt); r != erc721LegacyReceiptRetired {
			t.Errorf("checkReceiptConditions on %s: got %q, want %s", name, r, erc721LegacyReceiptRetired)
		}
	}
}
