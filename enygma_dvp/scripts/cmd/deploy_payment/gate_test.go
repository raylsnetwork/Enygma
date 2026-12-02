package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"enygma_vkslots/keygate/keygatetest"
)

// Off a local chain (a node on 127.0.0.1 answering chain id 1), the deploy
// runs the production key check before it sends anything: without the
// ceremony settings it stops there, and with them ceremony verify-keys
// refuses the repository's development keys.
func TestDeployOffALocalChainRunsTheProductionKeyCheckFirst(t *testing.T) {
	node := keygatetest.NewNode(t, 1)
	saved := paymentProjectRoot
	t.Cleanup(func() { paymentProjectRoot = saved })
	paymentProjectRoot = t.TempDir()
	config, err := json.Marshal(map[string]any{"network": map[string]any{
		"host": node.Host, "port": node.Port, "chain-id": "1",
		"accounts": []map[string]string{{"private": "0x34d091c661db4c814d65c8ae9277b7055c0dde5a752ce5a3fdfd4ea11a8f7154"}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(paymentProjectRoot, "enygmadvp_payment.config.json"), config, 0o644); err != nil {
		t.Fatal(err)
	}
	keygatetest.NoSettings(t)
	if err := deployPayment(); err == nil || !strings.Contains(err.Error(), "set CEREMONY_SRS") {
		t.Fatalf("deployPayment without the settings = %v, want it to ask for CEREMONY_SRS", err)
	}
	keygatetest.Settings(t)
	if err := deployPayment(); err == nil || !strings.Contains(err.Error(), keygatetest.KeyRootRefusal) {
		t.Fatalf("deployPayment with the settings = %v, want verify-keys to refuse with %q", err, keygatetest.KeyRootRefusal)
	}
	if node.Sent() {
		t.Fatalf("the deploy sent a transaction before the check passed: %v", node.Methods())
	}
}
