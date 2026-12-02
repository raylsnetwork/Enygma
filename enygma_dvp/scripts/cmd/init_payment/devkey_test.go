package main

import (
	"path/filepath"
	"strings"
	"testing"

	"enygma_localchain/localchain/localchaintest"
)

// The audit's proof of concept for the Payment deployment's init, turned
// round: the committed config's development key (accounts[0], whose key this
// repository publishes) on a node reporting chain id 1 is refused before init
// sends anything. projectRoot's run on a local node (chain id 1337) gets past
// the check (TestInitGetsPastAManifestThatPinsItsKeys).
func TestInitRefusesTheCommittedKeyOnChainId1(t *testing.T) {
	node := localchaintest.Start(t, 1)
	root := projectRoot(t, func([]map[string]any) {})
	node.PointConfig(t, filepath.Join(root, "enygmadvp_payment.config.json"), root, "enygmadvp_payment.config.json", "1")
	initPaymentProjectRoot = root
	err := initializePayment()
	if err == nil || !strings.Contains(err.Error(), "refusing to sign with development account 0x0f1013e0e46b97144b25b3131668ef99858bd8d0") {
		t.Fatalf("initializePayment() = %v, want it to refuse the committed development key on chain id 1", err)
	}
	node.RequireOnly(t, "eth_chainId")
}
