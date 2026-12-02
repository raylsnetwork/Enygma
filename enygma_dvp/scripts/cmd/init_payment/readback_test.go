package main

// Init reads back what each vault is bound to, and every role holder, relayer
// and mintable flag around the handover (readback.go), on the harness of
// chain_test.go.

import (
	"context"
	"math/big"
	"slices"
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/accounts/abi/bind"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
)

// An account other than the deployer and governance, which the tests grant
// roles to and register as a relayer. It sends nothing.
var testOtherAccount = common.HexToAddress("0x8000000000000000000000000000000000000008")

// The creation code of a contract that returns the word 1 (true) to every
// call: PUSH1 1, PUSH1 0, MSTORE, PUSH1 32, PUSH1 0, RETURN, as its runtime.
// EnygmaDvp.registerEnygmaAuction takes it as an auction.
const testAlwaysTrueCode = "0x69600160005260206000f3600052600a6016f3"

// deployAlwaysTrue deploys testAlwaysTrueCode from the deployer.
func (d *testDeployment) deployAlwaysTrue(t *testing.T) common.Address {
	t.Helper()
	key, err := crypto.HexToECDSA(testDeployerKey)
	if err != nil {
		t.Fatal(err)
	}
	auth, err := bind.NewKeyedTransactorWithChainID(key, big.NewInt(1337))
	if err != nil {
		t.Fatal(err)
	}
	addr, tx, _, err := bind.DeployContract(auth, abi.ABI{}, common.FromHex(testAlwaysTrueCode), d.chain)
	if err != nil {
		t.Fatal(err)
	}
	if r, err := bind.WaitMined(context.Background(), d.chain, tx); err != nil || r.Status != types.ReceiptStatusSuccessful {
		t.Fatalf("deploy the always-true contract: %v, %+v", err, r)
	}
	d.chain.sent = nil
	return addr
}

// checkNotHandedOver fails unless governance holds no role on EnygmaDvp and
// the Verifier.
func (d *testDeployment) checkNotHandedOver(t *testing.T) {
	t.Helper()
	for _, c := range []struct {
		name string
		abi  abi.ABI
		addr common.Address
	}{{"EnygmaDvp", d.dvpABI, d.dvp}, {"Verifier", d.verifierABI, d.verifier}} {
		for _, role := range []common.Hash{paymentOwnerRole, paymentAdminRole} {
			if d.view(t, c.abi, c.addr, "hasRole", role, testGovernance) == true {
				t.Errorf("governance holds %s on %s after the refusal", paymentRoleName(role), c.name)
			}
		}
	}
}

// A vault found registered, or one init registers, is read back before the
// handover: one on another verifier, with another asset, or that granted
// DEFAULT_AUCTION_ROLE to an auction set before init is refused, and nothing
// is handed over.
func TestInitRefusesAVaultBoundToAnythingElse(t *testing.T) {
	for name, tc := range map[string]struct {
		setUp func(t *testing.T, d *testDeployment) (want string)
	}{
		"a vault on another verifier": {func(t *testing.T, d *testDeployment) string {
			d.send(t, d.dvpABI, d.dvp, "initializeDvp", testOtherContract)
			d.send(t, d.dvpABI, d.dvp, "registerVault", d.vault0, testToken, big.NewInt(1), big.NewInt(int64(committedTreeDepth(t))))
			d.send(t, d.dvpABI, d.dvp, "initializeDvp", d.verifier)
			return "Erc20CoinVault (vault id 0) verifies against " + testOtherContract.Hex()
		}},
		"a vault with another asset": {func(t *testing.T, d *testDeployment) string {
			d.send(t, d.dvpABI, d.dvp, "initializeDvp", d.verifier)
			d.send(t, d.dvpABI, d.dvp, "registerVault", d.vault0, testOtherContract, big.NewInt(1), big.NewInt(int64(committedTreeDepth(t))))
			return "Erc20CoinVault (vault id 0) holds the asset " + testOtherContract.Hex()
		}},
		"an auction registered before init": {func(t *testing.T, d *testDeployment) string {
			auction := d.deployAlwaysTrue(t)
			d.send(t, d.dvpABI, d.dvp, "registerEnygmaAuction", auction)
			return auction.Hex() + " holds DEFAULT_AUCTION_ROLE on Erc20CoinVault (vault id 0)"
		}},
	} {
		t.Run(name, func(t *testing.T) {
			d := deployForInit(t, withGovernance(fees("7", "3")))
			want := tc.setUp(t, d)
			err := initializePayment()
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("initializePayment = %v, want a refusal containing %q", err, want)
			}
			d.checkNotHandedOver(t)
		})
	}
}

// paymentLogsFrom is a node that keeps no logs before block from.
type paymentLogsFrom struct {
	*simChain
	from uint64
}

func (c paymentLogsFrom) FilterLogs(ctx context.Context, q ethereum.FilterQuery) ([]types.Log, error) {
	logs, err := c.simChain.FilterLogs(ctx, q)
	var kept []types.Log
	for _, l := range logs {
		if l.BlockNumber >= c.from {
			kept = append(kept, l)
		}
	}
	return kept, err
}

// Init reads who holds a role from the logs, so a node that keeps none from
// a contract's deployment block, where the constructor's grants are, makes
// init refuse rather than find no holder.
func TestInitRefusesANodeWithoutTheDeploymentsLogs(t *testing.T) {
	d := deployForInit(t, fees("7", "3"))
	head, err := d.chain.BlockNumber(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	dialPaymentChain = func(string) (paymentChain, error) { return paymentLogsFrom{d.chain, head + 1}, nil }
	err = initializePayment()
	want := d.deployer.Hex() + " holds DEFAULT_OWNER_ROLE on Erc20CoinVault (vault id 0), but the node returns no log of the grant"
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("initializePayment = %v, want a refusal containing %q", err, want)
	}
}

// An account granted a role before the handover (here after a first run
// with no governance) would keep it through the handover: init refuses to
// hand over, and the deployer keeps its roles to revoke it.
func TestInitRefusesAHandoverWithAnotherRoleHolder(t *testing.T) {
	for name, tc := range map[string]struct {
		contract func(d *testDeployment) (abi.ABI, common.Address)
		role     common.Hash
		want     string
	}{
		"admin on EnygmaDvp": {func(d *testDeployment) (abi.ABI, common.Address) { return d.dvpABI, d.dvp }, paymentAdminRole, "DEFAULT_ADMIN_ROLE on EnygmaDvp"},
		"owner on EnygmaDvp": {func(d *testDeployment) (abi.ABI, common.Address) { return d.dvpABI, d.dvp }, paymentOwnerRole, "DEFAULT_OWNER_ROLE on EnygmaDvp"},
		"admin on Verifier":  {func(d *testDeployment) (abi.ABI, common.Address) { return d.verifierABI, d.verifier }, paymentAdminRole, "DEFAULT_ADMIN_ROLE on Verifier"},
	} {
		t.Run(name, func(t *testing.T) {
			d := deployForInit(t, fees("7", "3"))
			if err := initializePayment(); err != nil {
				t.Fatalf("initializePayment without governance = %v", err)
			}
			contractABI, contract := tc.contract(d)
			d.send(t, contractABI, contract, "grantRole", tc.role, testOtherAccount)
			editConfig(t, d.root, func(cfg map[string]any) { cfg["owner"] = withGovernance(fees("7", "3")) })
			err := initializePayment()
			want := "refusing the handover: " + testOtherAccount.Hex() + " holds " + tc.want
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("initializePayment = %v, want a refusal containing %q", err, want)
			}
			d.checkNotHandedOver(t)
		})
	}
}

// A relayer registered, or a vault flagged mintable, before the handover
// would outlive it: init refuses to hand over until it is undone, and then
// hands over.
func TestInitRefusesAHandoverWithARelayerOrAMintableVault(t *testing.T) {
	for name, tc := range map[string]struct {
		set, unset []interface{}
		want       string
	}{
		"a relayer":          {[]interface{}{"registerRelayer", testOtherAccount}, []interface{}{"deregisterRelayer", testOtherAccount}, testOtherAccount.Hex() + " is a registered relayer on EnygmaDvp"},
		"a mintable vault 0": {[]interface{}{"setVaultMintable", big.NewInt(0), true}, []interface{}{"setVaultMintable", big.NewInt(0), false}, "vault id 0 is flagged mintable on EnygmaDvp"},
		"a mintable vault 1": {[]interface{}{"setVaultMintable", big.NewInt(1), true}, []interface{}{"setVaultMintable", big.NewInt(1), false}, "vault id 1 is flagged mintable on EnygmaDvp"},
	} {
		t.Run(name, func(t *testing.T) {
			d := deployForInit(t, fees("7", "3"))
			if err := initializePayment(); err != nil {
				t.Fatalf("initializePayment without governance = %v", err)
			}
			d.send(t, d.dvpABI, d.dvp, tc.set[0].(string), tc.set[1:]...)
			editConfig(t, d.root, func(cfg map[string]any) { cfg["owner"] = withGovernance(fees("7", "3")) })
			err := initializePayment()
			if err == nil || !strings.Contains(err.Error(), "refusing the handover: "+tc.want) {
				t.Fatalf("initializePayment = %v, want a refusal containing %q", err, tc.want)
			}
			d.checkNotHandedOver(t)
			d.send(t, d.dvpABI, d.dvp, tc.unset[0].(string), tc.unset[1:]...)
			if err := initializePayment(); err != nil {
				t.Fatalf("initializePayment once undone = %v", err)
			}
			d.checkInitialized(t, 7, 3, &testGovernance)
		})
	}
}

// Init reads the role holders again after the handover: a grant the
// deployer key makes while init hands over (here between the deployer's two
// renounces on EnygmaDvp, as a second holder of a leaked key could) is
// reported.
func TestInitChecksTheRoleHoldersAfterTheHandover(t *testing.T) {
	d := deployForInit(t, withGovernance(fees("7", "3")))
	raced := false
	d.chain.answer = func(method string, _ []interface{}) ([]interface{}, bool) {
		if method == "hasRole" && !raced && slices.Contains(d.chain.sent, "renounceRole") {
			raced = true
			d.send(t, d.dvpABI, d.dvp, "grantRole", paymentAdminRole, testOtherAccount)
		}
		return nil, false
	}
	err := initializePayment()
	want := "after the handover: " + testOtherAccount.Hex() + " holds DEFAULT_ADMIN_ROLE on EnygmaDvp"
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("initializePayment = %v, want a refusal containing %q", err, want)
	}
	if !raced {
		t.Fatal("the grant never raced the handover")
	}
}

// A run that only finishes a handover reads the vaults back first: a vault
// on another verifier is refused, and the handover is not finished.
func TestInitChecksTheVaultsBeforeFinishingAHandover(t *testing.T) {
	d := deployForInit(t, withGovernance(fees("7", "3")))
	d.send(t, d.dvpABI, d.dvp, "initializeDvp", testOtherContract)
	d.send(t, d.dvpABI, d.dvp, "registerVault", d.vault0, testToken, big.NewInt(1), big.NewInt(int64(committedTreeDepth(t))))
	d.send(t, d.dvpABI, d.dvp, "initializeDvp", d.verifier)
	d.send(t, d.dvpABI, d.dvp, "grantRole", paymentOwnerRole, testGovernance)
	d.send(t, d.dvpABI, d.dvp, "grantRole", paymentAdminRole, testGovernance)
	d.send(t, d.dvpABI, d.dvp, "renounceRole", paymentOwnerRole, d.deployer)
	err := initializePayment()
	want := "refusing the handover: Erc20CoinVault (vault id 0) verifies against " + testOtherContract.Hex()
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("initializePayment = %v, want a refusal containing %q", err, want)
	}
	if d.view(t, d.verifierABI, d.verifier, "hasRole", paymentAdminRole, testGovernance) == true {
		t.Fatal("init handed the Verifier over after the refusal")
	}
}
