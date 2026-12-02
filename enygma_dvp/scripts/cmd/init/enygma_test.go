package main

// EnygmaErc20CoinVault's bridge role (addEnygma) cannot be revoked, and its
// holder inserts and spends the vault's bridge notes. init grants it only to
// the Enygma contract the config names as enygma-contract, and only when
// that address has code; with none named it grants it to nobody.

import (
	"context"
	"encoding/json"
	"errors"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum/common"

	"enygma_localchain/localchain/localchaintest"
)

// codeTable is a codeReader answering from a table, or failing with err.
type codeTable struct {
	code  map[common.Address][]byte
	err   error
	calls int
}

func (c *codeTable) CodeAt(_ context.Context, account common.Address, _ *big.Int) ([]byte, error) {
	c.calls++
	return c.code[account], c.err
}

func TestEnygmaBridge(t *testing.T) {
	deployed := common.HexToAddress("0x5000000000000000000000000000000000000005")
	codeless := common.HexToAddress("0x7000000000000000000000000000000000000007")
	// An EIP-55 address with one letter's case flipped.
	mixed := "0x5aAeb6053F3E94C9b9A09f33669435E7Ef1BeAed"
	badChecksum := "0x5aAeb6053F3E94C9b9A09f33669435E7Ef1BeAeD"
	chain := func() *codeTable {
		return &codeTable{code: map[common.Address][]byte{deployed: {0x60}, common.HexToAddress(mixed): {0x60}}}
	}
	for name, tc := range map[string]struct {
		configured string
		chain      *codeTable
		want       common.Address
		bridged    bool
		refusal    string
	}{
		"none configured":      {"", chain(), common.Address{}, false, ""},
		"a deployed contract":  {deployed.Hex(), chain(), deployed, true, ""},
		"lower case":           {strings.ToLower(deployed.Hex()), chain(), deployed, true, ""},
		"a checksummed one":    {mixed, chain(), common.HexToAddress(mixed), true, ""},
		"no code":              {codeless.Hex(), chain(), common.Address{}, false, "has no code"},
		"not an address":       {"0x1234", chain(), common.Address{}, false, "is not an address"},
		"a failed checksum":    {badChecksum, chain(), common.Address{}, false, "fails its EIP-55 checksum"},
		"the node cannot tell": {deployed.Hex(), &codeTable{err: errors.New("connection refused")}, common.Address{}, false, "read enygma-contract's code"},
	} {
		t.Run(name, func(t *testing.T) {
			got, bridged, err := enygmaBridge(tc.configured, tc.chain)
			if tc.refusal != "" {
				if err == nil || !strings.Contains(err.Error(), tc.refusal) {
					t.Fatalf("enygmaBridge(%q) = %v, want a refusal containing %q", tc.configured, err, tc.refusal)
				}
				return
			}
			if err != nil || got != tc.want || bridged != tc.bridged {
				t.Fatalf("enygmaBridge(%q) = %s, %v, %v; want %s, %v", tc.configured, got.Hex(), bridged, err, tc.want.Hex(), tc.bridged)
			}
			if tc.configured == "" && tc.chain.calls != 0 {
				t.Fatalf("enygmaBridge read the chain %d times with no enygma-contract configured", tc.chain.calls)
			}
		})
	}
}

// With no enygma-contract configured, init's last vault step sends nothing:
// d has no node and no artifacts to reach one with.
func TestAddEnygmaToVaultSendsNothingWithoutAnEnygmaContract(t *testing.T) {
	saved := initProjectRoot
	t.Cleanup(func() { initProjectRoot = saved })
	initProjectRoot = t.TempDir()
	if err := (&dvpInitializer{}).addEnygmaToVault(common.Address{}, false); err != nil {
		t.Fatalf("addEnygmaToVault with no enygma-contract = %v, want nil and nothing sent", err)
	}
}

// setEnygmaContract sets the enygma-contract of the config in root.
func setEnygmaContract(t *testing.T, root, value string) {
	t.Helper()
	path := filepath.Join(root, "enygmadvp.config.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var cfg map[string]any
	if err := json.Unmarshal(data, &cfg); err != nil {
		t.Fatal(err)
	}
	cfg["enygma-contract"] = value
	if data, err = json.Marshal(cfg); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

// The audit's proof of concept, turned round: init no longer hands the
// bridge role to a fixed address. An enygma-contract with no code on the
// chain is refused before init sends anything; one with code gets past the
// check to loading the EnygmaDvp ABI (projectRoot ships no artifacts).
func TestInitChecksTheEnygmaContractBeforeSendingAnything(t *testing.T) {
	enygma := "0x5000000000000000000000000000000000000005"
	for name, tc := range map[string]struct {
		code string
		want string
	}{
		"no code":   {"0x", "enygma-contract " + common.HexToAddress(enygma).Hex() + " has no code"},
		"with code": {"0x60", "failed to load EnygmaDvp ABI"},
	} {
		t.Run(name, func(t *testing.T) {
			root := projectRoot(t, func([]map[string]any) {})
			setEnygmaContract(t, root, enygma)
			node := localchaintest.Start(t, 1337)
			node.PointConfig(t, filepath.Join(root, "enygmadvp.config.json"), root, "enygmadvp.config.json", "1337")
			node.Code[enygma] = tc.code
			initProjectRoot = root
			err := initializeDvp()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("initializeDvp = %v, want an error containing %q", err, tc.want)
			}
			node.RequireOnly(t, "eth_chainId", "eth_getCode")
		})
	}
}
