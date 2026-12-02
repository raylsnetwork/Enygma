package keygate

import (
	"errors"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"enygma_vkslots/keygate/keygatetest"
)

// repoRoot is the repository, from this package's directory.
const repoRoot = "../.."

func TestIsLoopback(t *testing.T) {
	for host, want := range map[string]bool{
		"127.0.0.1": true, "localhost": true, "LOCALHOST": true, "::1": true, "[::1]": true, "127.0.0.2": true,
		"10.0.0.1": false, "rpc.example.com": false, "localhost.example.com": false, "": false,
	} {
		if got := IsLoopback(host); got != want {
			t.Errorf("IsLoopback(%q) = %v, want %v", host, got, want)
		}
	}
}

func TestIsLocalNeedsALoopbackHostAndALocalChainID(t *testing.T) {
	for _, tc := range []struct {
		host    string
		chainID int64
		want    bool
	}{
		{"127.0.0.1", 1337, true},
		{"localhost", 31337, true},
		{"127.0.0.1", 1, false},
		{"127.0.0.1", 7295799, false},
		{"rpc.example.com", 1337, false},
	} {
		asked := false
		got, err := IsLocal(tc.host, func() (*big.Int, error) { asked = true; return big.NewInt(tc.chainID), nil })
		if err != nil || got != tc.want {
			t.Errorf("IsLocal(%q, chain id %d) = %v, %v; want %v", tc.host, tc.chainID, got, err, tc.want)
		}
		if asked != IsLoopback(tc.host) {
			t.Errorf("IsLocal(%q) asked the node: %v, want %v (only a loopback host's node is asked)", tc.host, asked, IsLoopback(tc.host))
		}
	}
	if _, err := IsLocal("127.0.0.1", func() (*big.Int, error) { return nil, errors.New("no node") }); err == nil || !strings.Contains(err.Error(), "no node") {
		t.Errorf("IsLocal with no node = %v, want the node's error", err)
	}
}

// Require and VerifiedKeys never run the check for a local chain, and always
// for any other.
func TestRequireRunsTheCheckOffALocalChainOnly(t *testing.T) {
	var ran [][]string
	saved := Run
	Run = func(_ string, args ...string) error { ran = append(ran, args); return errors.New("refused") }
	t.Cleanup(func() { Run = saved })
	local := func() (*big.Int, error) { return big.NewInt(1337), nil }
	mainnet := func() (*big.Int, error) { return big.NewInt(1), nil }

	if err := Require(repoRoot, "enygma_dvp", "127.0.0.1", local); err != nil || len(ran) != 0 {
		t.Fatalf("Require on a local chain = %v, ran %v; want nil, nothing run", err, ran)
	}
	if dir, err := VerifiedKeys(repoRoot, "enygma_dvp", "export_vk_init", "127.0.0.1", local); dir != "" || err != nil || len(ran) != 0 {
		t.Fatalf("VerifiedKeys on a local chain = %q, %v, ran %v; want no directory, nothing run", dir, err, ran)
	}
	if err := Require(repoRoot, "enygma_dvp", "127.0.0.1", mainnet); err == nil || !strings.Contains(err.Error(), "refused") {
		t.Fatalf("Require on chain id 1 = %v, want the check's refusal", err)
	}
	dir, err := VerifiedKeys(repoRoot, "enygma_dvp", "export_vk_init", "rpc.example.com", local)
	if dir != "" || err == nil || !strings.Contains(err.Error(), "refused") {
		t.Fatalf("VerifiedKeys on a remote host = %q, %v; want the check's refusal", dir, err)
	}
	if len(ran) != 2 || strings.Join(ran[0], " ") != "enygma_dvp" || len(ran[1]) != 3 || ran[1][1] != "export_vk_init" {
		t.Fatalf("ran %v, want the check for enygma_dvp, then with export_vk_init and a directory", ran)
	}
	if _, err := os.Stat(ran[1][2]); !os.IsNotExist(err) {
		t.Errorf("VerifiedKeys left %s behind after the check refused", ran[1][2])
	}
}

// The check itself, for each module whose deploy and init it gates: without
// its settings it stops at once; with them, ceremony verify-keys refuses the
// repository's development keys, which no Phase 2 seal record covers.
func TestTheCheckRefusesTheDevelopmentKeys(t *testing.T) {
	for _, module := range []string{"enygma_retail_payments", "enygma_dvp", "enygma_dvp_auctions"} {
		t.Run(module, func(t *testing.T) {
			keygatetest.NoSettings(t)
			if err := Run(repoRoot, module); err == nil || !strings.Contains(err.Error(), "set CEREMONY_SRS") {
				t.Fatalf("the check without settings = %v, want it to ask for CEREMONY_SRS", err)
			}
			keygatetest.Settings(t)
			if err := Run(repoRoot, module); err == nil || !strings.Contains(err.Error(), keygatetest.KeyRootRefusal) {
				t.Fatalf("the check with settings = %v, want verify-keys to refuse with %q", err, keygatetest.KeyRootRefusal)
			}
		})
	}
}

// enygma_dvp's key root holds retail's keys too, so its check needs retail's
// Phase 2 digest as well.
func TestTheCheckForDvPNeedsRetailsSealDigest(t *testing.T) {
	keygatetest.Settings(t)
	t.Setenv("CEREMONY_RETAIL_PHASE2_SEAL_SHA256", "")
	if err := Run(repoRoot, "enygma_dvp"); err == nil || !strings.Contains(err.Error(), "set CEREMONY_RETAIL_PHASE2_SEAL_SHA256") {
		t.Fatalf("the check for enygma_dvp without retail's digest = %v, want it to ask for it", err)
	}
}

// The check exports into a new or empty directory only, so an init never
// registers a file it did not write.
func TestTheCheckRefusesAnExportDirectoryThatIsNotEmpty(t *testing.T) {
	keygatetest.Settings(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "Payment.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Run(repoRoot, "enygma_retail_payments", "export_vk", dir); err == nil || !strings.Contains(err.Error(), "is not empty") {
		t.Fatalf("the check into a directory holding a file = %v, want it refused", err)
	}
}

func TestTheCheckRefusesAnExportOtherThanTheModules(t *testing.T) {
	keygatetest.Settings(t)
	err := Run(repoRoot, "enygma_retail_payments", "export_vk_payment", t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "enygma_retail_payments has no export export_vk_payment") {
		t.Fatalf("the check with another module's export = %v, want it refused", err)
	}
}
