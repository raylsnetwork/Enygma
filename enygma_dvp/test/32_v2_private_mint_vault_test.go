package tests

// 32_v2_private_mint_vault_test.go
//
// EnygmaDvp.privateMint inserts a note that no deposit backs, so it only
// accepts a vault the owner has flagged with setVaultMintable; every vault
// starts unflagged. Deploys the real EnygmaDvp and Erc20CoinVault with
// AcceptAllPrivateMintVerifier, so only EnygmaDvp's own checks apply. Runs on
// go-ethereum's simulated backend; needs `npx hardhat compile` and the
// circomlibjs Poseidon artifacts (node scripts/regen_poseidon.js).

import (
	"math/big"
	"testing"

	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
)

// mintEnv is the real EnygmaDvp with AcceptAllPrivateMintVerifier and one
// registered Erc20CoinVault, vault 0, not yet flagged mintable.
type mintEnv struct {
	*lockEnv
	dvpABI, vABI abi.ABI
	dvp, vault   common.Address
	vaultID      *big.Int
}

func newMintEnv(t *testing.T) *mintEnv {
	t.Helper()
	e := newLockEnv(t)
	dvpABI, dvpBin := loadArtifact(t, "core/contracts/EnygmaDvp.sol/EnygmaDvp.json")
	dvp := e.deploy(dvpABI, dvpBin, e.wrapper, e.verifier)
	e.mustSend(dvpABI, dvp, "initializeDvp", e.verifier)
	pmABI, pmBin := loadArtifact(t, "test/AcceptAllPrivateMintVerifier.sol/AcceptAllPrivateMintVerifier.json")
	e.mustSend(dvpABI, dvp, "registerPrivateMintVerifier", e.deploy(pmABI, pmBin))

	tABI, tBin := loadArtifact(t, "erc20/contracts/RaylsERC20.sol/RaylsERC20.json")
	token := e.deploy(tABI, tBin, "Token", "TKN")
	vABI, vBin := loadArtifact(t, "core/contracts/vaults/Erc20CoinVault.sol/Erc20CoinVault.json")
	vault := e.deploy(vABI, vBin, dvp)
	e.mustSend(dvpABI, dvp, "registerVault", vault, token, big.NewInt(1), big.NewInt(8))
	return &mintEnv{lockEnv: e, dvpABI: dvpABI, vABI: vABI, dvp: dvp, vault: vault, vaultID: big.NewInt(0)}
}

// mint calls privateMint into vault 0 with a statement of commitment and
// tokenId, and returns the revert's error name, "" when it succeeds.
func (m *mintEnv) mint(commitment, tokenId int64) string {
	var p onchainPrivateMintProof
	for i := range p.Proof {
		p.Proof[i] = big.NewInt(0)
	}
	p.PublicSignal = [4]*big.Int{big.NewInt(commitment), new(big.Int).SetBytes(m.dvp.Bytes()), big.NewInt(tokenId), big.NewInt(9)}
	return m.send(m.dvpABI, m.dvp, "privateMint", m.vaultID, big.NewInt(commitment), p)
}

func (m *mintEnv) root() *big.Int { return m.call(m.vABI, m.vault, "getRoot").(*big.Int) }

func TestV2PrivateMint_OnlyIntoMintableVaults(t *testing.T) {
	m := newMintEnv(t)

	before := m.root()
	if r := m.mint(4242, 0); r != "VaultNotMintable" {
		t.Fatalf("mint into an unflagged vault: got %q, want VaultNotMintable", r)
	}
	if m.root().Cmp(before) != 0 {
		t.Fatal("a refused mint changed the vault's tree")
	}

	if r := m.send(m.dvpABI, m.dvp, "setVaultMintable", big.NewInt(5), true); r != "InvalidVaultId" {
		t.Fatalf("flagging an unregistered vault: got %q, want InvalidVaultId", r)
	}

	m.mustSend(m.dvpABI, m.dvp, "setVaultMintable", m.vaultID, true)
	if !m.call(m.dvpABI, m.dvp, "mintableVaults", m.vaultID).(bool) {
		t.Fatal("mintableVaults(0) is false after setVaultMintable(0, true)")
	}
	if r := m.mint(4242, 0); r != "" {
		t.Fatalf("mint into a flagged vault: %s", r)
	}
	if m.root().Cmp(before) == 0 {
		t.Fatal("the mint did not insert a note")
	}

	m.mustSend(m.dvpABI, m.dvp, "setVaultMintable", m.vaultID, false)
	if r := m.mint(4343, 0); r != "VaultNotMintable" {
		t.Fatalf("mint after unflagging: got %q, want VaultNotMintable", r)
	}
}

// A mint's note carries the PrivateMint statement's public TokenId, and an
// ERC20 vault's notes all carry token id 0 (#592): the spending circuits carry
// an input note's token id into its outputs, so the mint is where it is fixed.
func TestV2PrivateMint_RefusesNonZeroTokenId(t *testing.T) {
	m := newMintEnv(t)
	m.mustSend(m.dvpABI, m.dvp, "setVaultMintable", m.vaultID, true)

	before := m.root()
	if r := m.mint(4242, 7); r != "InvalidTokenId" {
		t.Fatalf("mint with token id 7: got %q, want InvalidTokenId", r)
	}
	if m.root().Cmp(before) != 0 {
		t.Fatal("a refused mint changed the vault's tree")
	}

	if r := m.mint(4242, 0); r != "" {
		t.Fatalf("mint with token id 0: %s", r)
	}
	if m.root().Cmp(before) == 0 {
		t.Fatal("the mint did not insert a note")
	}
}
