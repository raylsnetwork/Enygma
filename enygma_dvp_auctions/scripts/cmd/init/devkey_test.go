package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"enygma_localchain/localchain/localchaintest"
)

// The committed enygma_auction.config.json's first account, which init signs with, is a
// development account whose key this repository publishes: init refuses it
// before sending anything unless the node is a local chain (chain id 1337 or
// 31337 on a loopback host), and on one it gets past the check to its first
// deployment.
func TestInitRefusesTheCommittedKeyOffALocalChain(t *testing.T) {
	committed := filepath.Join(initProjectRoot, "enygma_auction.config.json")
	saved := initProjectRoot
	t.Cleanup(func() { initProjectRoot = saved })
	for name, tc := range map[string]struct {
		chainID uint64
		refused bool
	}{
		"chain id 1":     {1, true},
		"chain id 1337":  {1337, false},
		"chain id 31337": {31337, false},
	} {
		t.Run(name, func(t *testing.T) {
			node := localchaintest.Start(t, tc.chainID)
			dir := t.TempDir()
			node.PointConfig(t, committed, dir, "enygma_auction.config.json", fmt.Sprint(tc.chainID))
			// init reads the deployment's receipts before it dials the node.
			if err := os.MkdirAll(filepath.Join(dir, "build"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "build", "receipts.json"), []byte("{}"), 0o644); err != nil {
				t.Fatal(err)
			}
			initProjectRoot = dir
			err := initContracts()
			refused := err != nil && strings.Contains(err.Error(), "refusing to sign with development account")
			if refused != tc.refused {
				t.Fatalf("initContracts() = %v, want refused=%v", err, tc.refused)
			}
			if tc.refused {
				node.RequireOnly(t, "eth_chainId")
			}
		})
	}
}
