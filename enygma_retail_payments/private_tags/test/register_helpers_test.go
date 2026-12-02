package tags_test

import (
	"crypto/mlkem"
	"math/big"
	"testing"

	rpcore "github.com/raylsnetwork/enygma_retail_payments/src/core"

	"github.com/ethereum/go-ethereum/accounts/abi/bind"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/ethclient"
)

// registerAudited registers auth's account in the UserRegistry at
// registryAddr as a wallet does: it encrypts the user's view key to an
// auditor, has that auditor attest the registration, and registers with the
// attestation. These tests audit nothing, so each call plays an auditor of
// its own, whose signing address the registry's owner (Hardhat account 0,
// which deploys every registry these tests use) first makes the registry's
// auditor signer. It returns Register's error, for the caller to judge.
func registerAudited(t *testing.T, client *ethclient.Client, auth *bind.TransactOpts, registryAddr common.Address,
	pkSpend *big.Int, view *mlkem.DecapsulationKey768) error {
	t.Helper()
	auditor, err := rpcore.NewAuditorKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	if err := rpcore.SetAuditorSigner(client, hardhatAuthFromKey(t, alicePrivKeyHex), registryAddr, auditor.Signer); err != nil {
		t.Fatalf("setAuditorSigner: %v", err)
	}
	mlKemCt, aesCt, err := rpcore.EncryptViewKeyForAuditor(auditor.EncapsKey, view)
	if err != nil {
		t.Fatal(err)
	}
	pkView := view.EncapsulationKey().Bytes()
	attestation, err := rpcore.AttestEscrow(auditor, big.NewInt(hardhatChainID), registryAddr, auth.From, pkSpend, pkView, mlKemCt, aesCt)
	if err != nil {
		t.Fatalf("AttestEscrow: %v", err)
	}
	return rpcore.Register(client, auth, registryAddr, pkSpend, pkView, mlKemCt, aesCt, attestation)
}
