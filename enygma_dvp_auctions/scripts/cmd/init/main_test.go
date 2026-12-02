package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"enygma_vkslots/keygate"
	"enygma_vkslots/keygate/keygatetest"
)

// offLocalChain points initProjectRoot, until the test ends, at a project
// root with an (empty) Verifier ABI, no receipts and a config naming a node
// on 127.0.0.1 that answers chain id 1: not a local development chain.
func offLocalChain(t *testing.T) *keygatetest.Node {
	t.Helper()
	node := keygatetest.NewNode(t, 1)
	saved := initProjectRoot
	t.Cleanup(func() { initProjectRoot = saved })
	initProjectRoot = t.TempDir()
	files := map[string]any{
		"enygma_auction.config.json": map[string]any{"network": map[string]any{
			"host": node.Host, "port": node.Port, "chain-id": "1",
			"accounts": []map[string]string{{"private": "0x34d091c661db4c814d65c8ae9277b7055c0dde5a752ce5a3fdfd4ea11a8f7154"}},
		}},
		filepath.Join("build", "receipts.json"):                                                       map[string]string{},
		filepath.Join("artifacts", "contracts", "core", "contracts", "Verifier.sol", "Verifier.json"): map[string]any{"abi": []any{}},
	}
	for rel, v := range files {
		data, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(initProjectRoot, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return node
}

// Off a local chain, init runs the production key check before it sends
// anything: without the ceremony settings it stops there, and with them
// ceremony verify-keys refuses the repository's development keys.
func TestInitOffALocalChainRunsTheProductionKeyCheckFirst(t *testing.T) {
	node := offLocalChain(t)
	keygatetest.NoSettings(t)
	if err := initContracts(); err == nil || !strings.Contains(err.Error(), "set CEREMONY_SRS") {
		t.Fatalf("initContracts without the settings = %v, want it to ask for CEREMONY_SRS", err)
	}
	keygatetest.Settings(t)
	if err := initContracts(); err == nil || !strings.Contains(err.Error(), keygatetest.KeyRootRefusal) {
		t.Fatalf("initContracts with the settings = %v, want verify-keys to refuse with %q", err, keygatetest.KeyRootRefusal)
	}
	if node.Sent() {
		t.Fatalf("init sent a transaction before the check passed: %v", node.Methods())
	}
}

// Once the check passes, init registers the keys it exported, not build/'s:
// with the check's directory empty, init stops for want of its first key,
// before it sends anything.
func TestInitOffALocalChainReadsTheVerifiedKeys(t *testing.T) {
	node := offLocalChain(t)
	var exported string
	saved := keygate.Run
	keygate.Run = func(_ string, args ...string) error {
		if len(args) != 3 || args[0] != "enygma_dvp_auctions" || args[1] != "export_vk_init_auction" {
			return fmt.Errorf("the check run with %v", args)
		}
		exported = args[2]
		return nil
	}
	t.Cleanup(func() { keygate.Run = saved })
	err := initContracts()
	if exported == "" || err == nil || !strings.Contains(err.Error(), filepath.Join(exported, "AuctionLock.json")) {
		t.Fatalf("initContracts = %v, want it to read AuctionLock.json from the check's directory %q", err, exported)
	}
	if node.Sent() || len(node.Methods()) != 1 {
		t.Fatalf("init asked the node %v, want only its chain id", node.Methods())
	}
}
