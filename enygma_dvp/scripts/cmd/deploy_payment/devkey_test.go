package main

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"enygma_localchain/localchain/localchaintest"
)

// The committed enygmadvp_payment.config.json's first account, which deploy_payment signs with, is a
// development account whose key this repository publishes: deploy_payment refuses it
// before sending anything unless the node is a local chain (chain id 1337 or
// 31337 on a loopback host), and on one it gets past the check to its first
// deployment.
func TestDeployPaymentRefusesTheCommittedKeyOffALocalChain(t *testing.T) {
	committed := filepath.Join(paymentProjectRoot, "enygmadvp_payment.config.json")
	saved := paymentProjectRoot
	t.Cleanup(func() { paymentProjectRoot = saved })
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
			node.PointConfig(t, committed, dir, "enygmadvp_payment.config.json", fmt.Sprint(tc.chainID))
			paymentProjectRoot = dir
			err := deployPayment()
			refused := err != nil && strings.Contains(err.Error(), "refusing to sign with development account")
			if refused != tc.refused {
				t.Fatalf("deployPayment() = %v, want refused=%v", err, tc.refused)
			}
			if tc.refused {
				node.RequireOnly(t, "eth_chainId")
			}
		})
	}
}
