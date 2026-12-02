package tests

// 37_v2_payment_deployment_no_mint_test.go
//
// The dedicated Payment deployment (scripts/cmd/deploy_payment and
// init_payment) has two vaults, the main token's and USDr's, and both take
// deposits. A private mint adds a note that no deposit backs, so the
// deployment ships no PrivateMintVerifier unless enygmadvp_payment.config.json
// turns "private-mint" on, which the committed config does not. Needs the
// chain make dvp-stack brings up; no test mints on this deployment.

import (
	"context"
	"testing"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/ethclient"
)

func TestV2PaymentDeployment_RegistersNoMintVerifier(t *testing.T) {
	if !chainAvailable() {
		t.Skip("Hardhat node not running on localhost:8545 — skipping onchain test")
	}
	receipts := loadPaymentReceipts(t)
	dvp, ok := receipts["EnygmaDvp"]
	if !ok {
		t.Fatalf("payment_receipts.json has no EnygmaDvp: %v", receipts)
	}
	if pm, ok := receipts["PrivateMintVerifier"]; ok {
		t.Errorf("deploy_payment deployed a PrivateMintVerifier (%s)", pm.ContractAddress)
	}

	// EnygmaDvp has no getter for its mint verifier, but every
	// registerPrivateMintVerifier call logs OwnerCall(caller, selector,
	// data), as init_payment's other owner calls do.
	dvpABI := loadOnchainABI(t, "core/contracts/EnygmaDvp.sol/EnygmaDvp.json")
	ownerCall := dvpABI.Events["OwnerCall"]
	register, initializeDvp := dvpABI.Methods["registerPrivateMintVerifier"], dvpABI.Methods["initializeDvp"]
	if ownerCall.ID == (common.Hash{}) || register.ID == nil || initializeDvp.ID == nil {
		t.Fatal("EnygmaDvp's ABI lacks OwnerCall, registerPrivateMintVerifier or initializeDvp")
	}

	client, err := ethclient.Dial(hardhatRPC)
	if err != nil {
		t.Fatalf("ethclient.Dial: %v", err)
	}
	defer client.Close()
	dvpAddr := common.HexToAddress(dvp.ContractAddress)
	logs, err := client.FilterLogs(context.Background(), ethereum.FilterQuery{
		Addresses: []common.Address{dvpAddr},
		Topics:    [][]common.Hash{{ownerCall.ID}},
	})
	if err != nil {
		t.Fatalf("OwnerCall logs of the payment EnygmaDvp %s: %v", dvpAddr.Hex(), err)
	}
	// The selector is OwnerCall's second indexed field, a bytes4 at the front
	// of its topic.
	calls := map[[4]byte]int{}
	for _, l := range logs {
		if len(l.Topics) != 3 {
			t.Fatalf("OwnerCall log with %d topics, want 3: %v", len(l.Topics), l)
		}
		selector := [4]byte(l.Topics[2][:4])
		calls[selector]++
		if selector != [4]byte(register.ID) {
			continue
		}
		verifier := "an address the log does not decode to"
		if fields, err := ownerCall.Inputs.NonIndexed().Unpack(l.Data); err == nil {
			if args, err := register.Inputs.Unpack(fields[0].([]byte)[4:]); err == nil {
				verifier = args[0].(common.Address).Hex()
			}
		}
		t.Errorf("the payment EnygmaDvp logged registerPrivateMintVerifier(%s) in block %d", verifier, l.BlockNumber)
	}
	// init_payment's initializeDvp logs OwnerCall too: a query that misses
	// the deployment's owner calls finds neither.
	if calls[[4]byte(initializeDvp.ID)] == 0 {
		t.Fatalf("no OwnerCall for initializeDvp from the payment EnygmaDvp %s: the query misses its owner calls (found %d)", dvpAddr.Hex(), len(logs))
	}
}
