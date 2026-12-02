package localchain

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeNode reports id as its chain id, or fails with err, and counts calls.
type fakeNode struct {
	id    int64
	err   error
	calls int
}

func (n *fakeNode) ChainID(context.Context) (*big.Int, error) {
	n.calls++
	if n.err != nil {
		return nil, n.err
	}
	return big.NewInt(n.id), nil
}

// mustAddress parses a 0x-prefixed 20-byte hex address.
func mustAddress(t *testing.T, s string) [20]byte {
	t.Helper()
	b, err := hex.DecodeString(strings.TrimPrefix(s, "0x"))
	if err != nil || len(b) != 20 {
		t.Fatalf("%q is not an address", s)
	}
	return [20]byte(b)
}

// The committed configs whose first account the deploy and init commands
// sign with.
var committedConfigs = []string{
	"enygma_dvp/enygmadvp.config.json",
	"enygma_dvp/enygmadvp_payment.config.json",
	"enygma_retail_payments/enygmapayment.config.json",
	"enygma_dvp_auctions/enygma_auction.config.json",
}

// devAccounts is the set of accounts the committed configs hold, no more
// and no less: an account added to a config is refused off a local chain,
// and an entry no config holds any more is not kept.
func TestDevAccountsAreTheCommittedConfigsAccounts(t *testing.T) {
	inConfigs := map[string]bool{}
	for _, rel := range committedConfigs {
		raw, err := os.ReadFile(filepath.Join("..", "..", rel))
		if err != nil {
			t.Fatal(err)
		}
		var cfg struct {
			Network struct {
				Accounts []struct {
					Address string `json:"address"`
				} `json:"accounts"`
			} `json:"network"`
		}
		if err := json.Unmarshal(raw, &cfg); err != nil {
			t.Fatalf("%s: %v", rel, err)
		}
		if len(cfg.Network.Accounts) == 0 {
			t.Fatalf("%s has no network.accounts to read", rel)
		}
		for i, a := range cfg.Network.Accounts {
			addr := mustAddress(t, a.Address)
			if !IsDevAccount(addr) {
				t.Errorf("%s network.accounts[%d] %s is not in devAccounts", rel, i, a.Address)
			}
			inConfigs[hexAddress(addr)] = true
		}
	}
	for addr := range devAccounts {
		if !inConfigs[addr] {
			t.Errorf("devAccounts lists %s, which no committed config holds", addr)
		}
	}
}

func TestIsLoopbackHost(t *testing.T) {
	for host, want := range map[string]bool{
		"127.0.0.1": true, "localhost": true, "LOCALHOST": true, "127.0.0.2": true, "::1": true, "[::1]": true,
		"10.0.0.1": false, "rpc.example.com": false, "localhost.example.com": false, "0.0.0.0": false, "": false,
	} {
		if got := IsLoopbackHost(host); got != want {
			t.Errorf("IsLoopbackHost(%q) = %v, want %v", host, got, want)
		}
	}
}

func TestIsLocalChainID(t *testing.T) {
	for id, want := range map[int64]bool{1337: true, 31337: true, 1: false, 11155111: false, 0: false} {
		if got := IsLocalChainID(big.NewInt(id)); got != want {
			t.Errorf("IsLocalChainID(%d) = %v, want %v", id, got, want)
		}
	}
	if IsLocalChainID(nil) {
		t.Error("IsLocalChainID(nil) = true")
	}
}

func TestRefuseDevKeyOffLocal(t *testing.T) {
	dev := mustAddress(t, "0x0F1013e0e46B97144b25b3131668EF99858BD8D0")
	own := mustAddress(t, "0x1111111111111111111111111111111111111111")
	for name, tc := range map[string]struct {
		host      string
		node      *fakeNode
		signer    [20]byte
		refused   bool
		nodeCalls int
	}{
		"dev key, loopback, 1337":       {"127.0.0.1", &fakeNode{id: 1337}, dev, false, 1},
		"dev key, localhost, 31337":     {"localhost", &fakeNode{id: 31337}, dev, false, 1},
		"dev key, loopback, chain id 1": {"127.0.0.1", &fakeNode{id: 1}, dev, true, 1},
		"dev key, remote host, 1337":    {"rpc.example.com", &fakeNode{id: 1337}, dev, true, 0},
		"dev key, node does not answer": {"127.0.0.1", &fakeNode{err: errors.New("connection refused")}, dev, true, 1},
		"own key, remote host, chain 1": {"rpc.example.com", &fakeNode{id: 1}, own, false, 0},
		"own key, loopback, chain id 1": {"127.0.0.1", &fakeNode{id: 1}, own, false, 0},
	} {
		t.Run(name, func(t *testing.T) {
			err := RefuseDevKeyOffLocal(context.Background(), tc.host, tc.node, tc.signer)
			if refused := err != nil; refused != tc.refused {
				t.Fatalf("RefuseDevKeyOffLocal = %v, want refused=%v", err, tc.refused)
			}
			if tc.refused && !strings.Contains(err.Error(), "0x0f1013e0e46b97144b25b3131668ef99858bd8d0") {
				t.Fatalf("the refusal %q does not name the account", err)
			}
			if tc.node.calls != tc.nodeCalls {
				t.Fatalf("the node was asked its chain id %d times, want %d", tc.node.calls, tc.nodeCalls)
			}
		})
	}
}
