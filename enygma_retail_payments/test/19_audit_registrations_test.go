package tests

// TestAuditRegistrations has an auditor check every registration in the
// registry (#434) on a registry that holds both kinds: a user registered on
// the auditor's attestation, and three the owner imported, as from an
// earlier registry, which the registry holds unattested: one whose audit
// ciphertexts open to the view key its user registered, one whose are
// well-sized junk, and one whose open to another view key. The auditor
// attests neither of the last two, and without its attestation the registry
// takes neither through register. The check reports each registration with
// its attester, and the auditor then attests the import it can read.
//
// Run (on the shield_demo/run.sh stack, any chain whose UserRegistry the
// stack's deployer owns, with its import open):
//
//	cd test && CC=/usr/bin/clang go test -run TestAuditRegistrations -v -timeout 120s

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/mlkem"
	"errors"
	"math/big"
	"testing"

	rpcore "github.com/raylsnetwork/enygma_retail_payments/src/core"

	"github.com/ethereum/go-ethereum/accounts/abi/bind"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"
)

func TestAuditRegistrations(t *testing.T) {
	if !chainAvailable() {
		t.Skip("hardhat node not available — run: npx hardhat node")
	}
	ctx := context.Background()
	client := mustDial(t)
	defer client.Close()
	registryAddr := common.HexToAddress(loadOnchainReceipts(t)["UserRegistry"].ContractAddress)
	owner := hardhatAuth(t, client)

	auditor, err := rpcore.NewAuditorKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	// registration is a fresh, funded account's registration: a fresh spend
	// key, the view key pkView and the audit ciphertexts mlKemCt and aesCt.
	type registration struct {
		key            *ecdsa.PrivateKey
		auth           *bind.TransactOpts
		pkSpend        *big.Int
		pkView         []byte
		mlKemCt, aesCt []byte
	}
	newRegistration := func(pkView, mlKemCt, aesCt []byte) registration {
		t.Helper()
		key, err := crypto.GenerateKey()
		if err != nil {
			t.Fatal(err)
		}
		fundAccount(t, ctx, client, crypto.PubkeyToAddress(key.PublicKey))
		auth, err := bind.NewKeyedTransactorWithChainID(key, big.NewInt(hardhatChainID))
		if err != nil {
			t.Fatal(err)
		}
		spend, err := rpcore.NewSpendKeyPair()
		if err != nil {
			t.Fatal(err)
		}
		return registration{key, auth, spend.PublicKey, pkView, mlKemCt, aesCt}
	}
	encrypt := func(view *mlkem.DecapsulationKey768) (mlKemCt, aesCt []byte) {
		t.Helper()
		mlKemCt, aesCt, err := rpcore.EncryptViewKeyForAuditor(auditor.EncapsKey, view)
		if err != nil {
			t.Fatal(err)
		}
		return mlKemCt, aesCt
	}
	honestRegistration := func(view *mlkem.DecapsulationKey768) registration {
		mlKemCt, aesCt := encrypt(view)
		return newRegistration(view.EncapsulationKey().Bytes(), mlKemCt, aesCt)
	}
	// attestation is the auditor's for r, or the error it refuses r with.
	attestation := func(r registration) ([]byte, error) {
		return rpcore.AttestEscrow(auditor, big.NewInt(hardhatChainID), registryAddr, r.auth.From, r.pkSpend, r.pkView, r.mlKemCt, r.aesCt)
	}

	registeredView, importedView, otherView := newTestViewKey(t), newTestViewKey(t), newTestViewKey(t)
	registered, imported := honestRegistration(registeredView), honestRegistration(importedView)
	junk := newRegistration(newTestViewKey(t).EncapsulationKey().Bytes(), bytes.Repeat([]byte{0xab}, 1088), bytes.Repeat([]byte{0xcd}, 92))
	otherKem, otherAes := encrypt(otherView)
	mismatch := newRegistration(newTestViewKey(t).EncapsulationKey().Bytes(), otherKem, otherAes)

	// The registered user: the auditor attests the registration, and the
	// registry takes it. attest makes this auditor the registry's.
	sig := attest(t, client, registryAddr, auditor, registered.auth.From, registered.pkSpend, registered.pkView, registered.mlKemCt, registered.aesCt)
	if err := rpcore.Register(client, registered.auth, registryAddr, registered.pkSpend, registered.pkView, registered.mlKemCt, registered.aesCt, sig); err != nil {
		t.Fatalf("register with the auditor's attestation: %v", err)
	}

	// Junk, and the audit ciphertexts of another view key: the auditor
	// attests neither, and the registry takes neither without.
	for _, tc := range []struct {
		name string
		r    registration
		want error
	}{
		{"junk", junk, rpcore.ErrEscrowUnreadable},
		{"another view key", mismatch, rpcore.ErrEscrowMismatch},
	} {
		if _, err := attestation(tc.r); !errors.Is(err, tc.want) {
			t.Errorf("%s: AttestEscrow = %v, want %v", tc.name, err, tc.want)
		}
		// Signed by the user in the auditor's place.
		digest := rpcore.AttestationDigest(big.NewInt(hardhatChainID), registryAddr, tc.r.auth.From, tc.r.pkSpend, tc.r.pkView, tc.r.mlKemCt, tc.r.aesCt)
		self, err := crypto.Sign(digest.Bytes(), tc.r.key)
		if err != nil {
			t.Fatal(err)
		}
		self[64] += 27
		if err := rpcore.Register(client, tc.r.auth, registryAddr, tc.r.pkSpend, tc.r.pkView, tc.r.mlKemCt, tc.r.aesCt, self); err == nil {
			t.Errorf("%s: the registry took the registration without the auditor's attestation", tc.name)
		}
	}

	// The owner imports the three, as from an earlier registry.
	for _, r := range []registration{imported, junk, mismatch} {
		if err := rpcore.ImportUser(client, owner, registryAddr, r.auth.From, r.pkSpend, r.pkView, r.mlKemCt, r.aesCt); err != nil {
			t.Fatalf("importUser %s: %v", r.auth.From.Hex(), err)
		}
	}

	audit := func() map[common.Address]rpcore.AuditedRegistration {
		t.Helper()
		regs, err := rpcore.AuditRegistrations(client, registryAddr, auditor.DecapsKey)
		if err != nil {
			t.Fatalf("AuditRegistrations: %v", err)
		}
		count, err := rpcore.GetUserCount(client, registryAddr)
		if err != nil {
			t.Fatal(err)
		}
		if len(regs) != count {
			t.Fatalf("%d registrations audited, the registry holds %d", len(regs), count)
		}
		got := map[common.Address]rpcore.AuditedRegistration{}
		for _, r := range regs {
			got[r.User] = r
		}
		return got
	}
	got := audit()
	none := common.Address{}
	for _, tc := range []struct {
		name           string
		user           common.Address
		attester       common.Address
		opens, matches bool
		view           *mlkem.DecapsulationKey768
	}{
		{"registered", registered.auth.From, auditor.Signer, true, true, registeredView},
		{"imported", imported.auth.From, none, true, true, importedView},
		{"imported junk", junk.auth.From, none, false, false, nil},
		{"imported with another view key", mismatch.auth.From, none, true, false, otherView},
	} {
		r, ok := got[tc.user]
		if !ok {
			t.Errorf("%s registration %s not audited", tc.name, tc.user.Hex())
			continue
		}
		if r.Attester != tc.attester {
			t.Errorf("%s registration: attester %s, want %s", tc.name, r.Attester.Hex(), tc.attester.Hex())
		}
		if r.Opens() != tc.opens || r.Matches != tc.matches {
			t.Errorf("%s registration: opens %v, matches %v; want %v, %v", tc.name, r.Opens(), r.Matches, tc.opens, tc.matches)
			continue
		}
		if tc.view != nil && !bytes.Equal(r.ViewKey.Bytes(), tc.view.Bytes()) {
			t.Errorf("%s registration opened to a view key other than the one encrypted", tc.name)
		}
	}

	// The auditor attests the import it can read, and any account sends it.
	sig, err = attestation(imported)
	if err != nil {
		t.Fatalf("AttestEscrow of the readable import: %v", err)
	}
	if err := rpcore.Attest(client, registered.auth, registryAddr, imported.auth.From, sig); err != nil {
		t.Fatalf("attest: %v", err)
	}
	got = audit()
	if a := got[imported.auth.From].Attester; a != auditor.Signer {
		t.Errorf("the readable import's attester is %s after attest, want the auditor's signer", a.Hex())
	}
	for _, r := range []registration{junk, mismatch} {
		if a := got[r.auth.From].Attester; a != none {
			t.Errorf("the unreadable import %s is attested by %s", r.auth.From.Hex(), a.Hex())
		}
	}
}

func newTestViewKey(t *testing.T) *mlkem.DecapsulationKey768 {
	t.Helper()
	k, err := mlkem.GenerateKey768()
	if err != nil {
		t.Fatal(err)
	}
	return k
}
