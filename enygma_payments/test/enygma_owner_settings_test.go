package enygma_test

// Owner settings on Enygma.sol: replacing an already-set verifier (or the
// ZkDvp bridge) waits verifierChangeDelay between proposal and execution,
// while first-time setup applies at once; setUsdrFixedFee is bounded below
// 2^64; addZkDvp needs a contract; registerAccount refuses the zero address
// and an address that already has an account, takes no starting commitment
// (every account starts at the identity) and refuses a public key no proof
// can carry (0, or P and above); mintUsdrSupply keeps the USDr total below
// 2^64, the range every circuit opens a balance in.
//
// Runs on go-ethereum's simulated backend against the Hardhat artifacts:
//
//	cd enygma_payments/contracts/enygma && npx hardhat compile

import (
	"context"
	"crypto/ecdsa"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/accounts/abi/bind"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/eth/ethconfig"
	"github.com/ethereum/go-ethereum/ethclient/simulated"
	"github.com/ethereum/go-ethereum/node"
	"github.com/ethereum/go-ethereum/rpc"
	"github.com/iden3/go-iden3-crypto/poseidon"
)

// VerifierKind values (Enygma.VerifierKind).
const (
	kindTransfer uint8 = 0
	kindWithdraw uint8 = 1
	kindZkDvp    uint8 = 6
)

type ownerEnv struct {
	t       *testing.T
	backend *simulated.Backend
	key     *ecdsa.PrivateKey
	enygma  common.Address
	abi     abi.ABI
}

func loadEnygmaArtifact(t *testing.T, rel string) (abi.ABI, []byte) {
	t.Helper()
	data, err := os.ReadFile("../contracts/enygma/artifacts/contracts/" + rel)
	if err != nil {
		t.Skipf("artifact %s missing (run `npx hardhat compile` in contracts/enygma): %v", rel, err)
	}
	var a struct {
		ABI      json.RawMessage `json:"abi"`
		Bytecode string          `json:"bytecode"`
	}
	if err := json.Unmarshal(data, &a); err != nil {
		t.Fatalf("parse %s: %v", rel, err)
	}
	parsed, err := abi.JSON(strings.NewReader(string(a.ABI)))
	if err != nil {
		t.Fatalf("parse ABI %s: %v", rel, err)
	}
	return parsed, common.FromHex(a.Bytecode)
}

func newOwnerEnv(t *testing.T, options ...func(*node.Config, *ethconfig.Config)) *ownerEnv {
	t.Helper()
	key, err := crypto.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	backend := simulated.NewBackend(types.GenesisAlloc{
		crypto.PubkeyToAddress(key.PublicKey): {Balance: new(big.Int).Lsh(big.NewInt(1), 100)},
	}, options...)
	t.Cleanup(func() { backend.Close() })
	e := &ownerEnv{t: t, backend: backend, key: key}
	e.abi, _ = loadEnygmaArtifact(t, "Enygma.sol/Enygma.json")
	return e
}

func (e *ownerEnv) auth() *bind.TransactOpts {
	auth, err := bind.NewKeyedTransactorWithChainID(e.key, big.NewInt(1337))
	if err != nil {
		e.t.Fatal(err)
	}
	auth.GasLimit = 15_000_000
	return auth
}

// deploy deploys a contract and returns its address, or the revert reason.
func (e *ownerEnv) deploy(rel string, args ...interface{}) (common.Address, error) {
	e.t.Helper()
	a, bin := loadEnygmaArtifact(e.t, rel)
	addr, tx, _, err := bind.DeployContract(e.auth(), a, bin, e.backend.Client(), args...)
	if err != nil {
		return common.Address{}, err
	}
	e.backend.Commit()
	rcpt, err := e.backend.Client().TransactionReceipt(context.Background(), tx.Hash())
	if err != nil {
		e.t.Fatal(err)
	}
	if rcpt.Status != types.ReceiptStatusSuccessful {
		return common.Address{}, errors.New("deployment reverted")
	}
	return addr, nil
}

func (e *ownerEnv) mustDeploy(rel string, args ...interface{}) common.Address {
	e.t.Helper()
	addr, err := e.deploy(rel, args...)
	if err != nil {
		e.t.Fatalf("deploy %s: %v", rel, err)
	}
	return addr
}

// send simulates the call to read a custom error, then mines it. It returns
// the custom error's name, or "" on success.
func (e *ownerEnv) send(method string, args ...interface{}) string {
	e.t.Helper()
	data, err := e.abi.Pack(method, args...)
	if err != nil {
		e.t.Fatalf("pack %s: %v", method, err)
	}
	auth := e.auth()
	msg := ethereum.CallMsg{From: auth.From, To: &e.enygma, Gas: auth.GasLimit, Data: data}
	if _, err := e.backend.Client().CallContract(context.Background(), msg, nil); err != nil {
		var de rpc.DataError
		if errors.As(err, &de) {
			if s, ok := de.ErrorData().(string); ok {
				raw, _ := hex.DecodeString(strings.TrimPrefix(s, "0x"))
				for name, ce := range e.abi.Errors {
					if len(raw) >= 4 && string(ce.ID[:4]) == string(raw[:4]) {
						return name
					}
				}
			}
		}
		return err.Error()
	}
	tx, err := bind.NewBoundContract(e.enygma, e.abi, nil, e.backend.Client(), nil).RawTransact(auth, data)
	if err != nil {
		e.t.Fatalf("send %s: %v", method, err)
	}
	e.backend.Commit()
	rcpt, err := e.backend.Client().TransactionReceipt(context.Background(), tx.Hash())
	if err != nil || rcpt.Status != types.ReceiptStatusSuccessful {
		e.t.Fatalf("%s mined but reverted (%v)", method, err)
	}
	return ""
}

func (e *ownerEnv) mustSend(method string, args ...interface{}) {
	e.t.Helper()
	if r := e.send(method, args...); r != "" {
		e.t.Fatalf("%s: %s", method, r)
	}
}

func (e *ownerEnv) call(method string, args ...interface{}) []interface{} {
	e.t.Helper()
	var out []interface{}
	if err := bind.NewBoundContract(e.enygma, e.abi, e.backend.Client(), nil, nil).Call(nil, &out, method, args...); err != nil {
		e.t.Fatalf("call %s: %v", method, err)
	}
	return out
}

func (e *ownerEnv) addr(method string, args ...interface{}) common.Address {
	e.t.Helper()
	return e.call(method, args...)[0].(common.Address)
}

func (e *ownerEnv) runtimeHash(target common.Address) common.Hash {
	e.t.Helper()
	code, err := e.backend.Client().CodeAt(context.Background(), target, nil)
	if err != nil || len(code) == 0 {
		e.t.Fatalf("read fixture runtime at %s: code length %d, error %v", target, len(code), err)
	}
	return crypto.Keccak256Hash(code)
}

func (e *ownerEnv) wait(d time.Duration) {
	e.t.Helper()
	if err := e.backend.AdjustTime(d); err != nil {
		e.t.Fatal(err)
	}
	e.backend.Commit()
}

const hour = int64(3600)

func TestEnygmaOwner_VerifierRegistrationRequiresReviewedRuntime(t *testing.T) {
	e := newOwnerEnv(t)
	e.enygma = e.mustDeploy("Enygma.sol/Enygma.json", big.NewInt(1), big.NewInt(hour))
	match := e.mustDeploy("mocks/MockTransferVerifier.sol/MockTransferVerifier.json")
	other := e.mustDeploy("mocks/MockFalseVerifier.sol/MockFalseVerifier.json")
	reviewedHash := e.runtimeHash(match)
	for _, tc := range []struct {
		method string
		kind   uint8
		split  int64
	}{
		{"addVerifier", kindTransfer, 0},
		{"addWithdrawVerifier", kindWithdraw, 6},
		{"addDepositVerifier", 2, 0},
		{"addFeeVerifier", 3, 0},
		{"addBurnVerifier", 4, 0},
		{"addUsdrVerifier", 5, 0},
	} {
		t.Run(tc.method, func(t *testing.T) {
			split := big.NewInt(tc.split)
			register := func(target common.Address) string {
				if tc.kind == kindWithdraw {
					return e.send(tc.method, target, split)
				}
				return e.send(tc.method, target)
			}
			if got := register(match); got != "VerifierRuntimeMismatch" {
				t.Fatalf("registration without approval: got %q, want VerifierRuntimeMismatch", got)
			}
			e.mustSend("approveVerifierRuntime", tc.kind, split, reviewedHash)
			if got := register(other); got != "VerifierRuntimeMismatch" {
				t.Fatalf("unreviewed initial registration: got %q, want VerifierRuntimeMismatch", got)
			}
			if got := register(match); got != "" {
				t.Fatalf("reviewed registration: %s", got)
			}
			if got := register(other); got != "VerifierRuntimeMismatch" {
				t.Fatalf("unreviewed replacement: got %q, want VerifierRuntimeMismatch", got)
			}
		})
	}
}

func TestEnygmaOwner_VerifierReplacementRechecksRuntimeAtActivation(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "enygma-verifier-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	socket := filepath.Join(dir, "eth.ipc")
	e := newOwnerEnv(t, func(config *node.Config, _ *ethconfig.Config) { config.IPCPath = socket })
	e.enygma = e.mustDeploy("Enygma.sol/Enygma.json", big.NewInt(1), big.NewInt(hour))
	first := e.mustDeploy("mocks/MockTransferVerifier.sol/MockTransferVerifier.json")
	second := e.mustDeploy("mocks/MockTransferVerifier.sol/MockTransferVerifier.json")
	e.mustSend("approveVerifierRuntime", kindTransfer, big.NewInt(0), e.runtimeHash(first))
	e.mustSend("addVerifier", first)
	e.mustSend("addVerifier", second)
	e.wait(time.Duration(hour+1) * time.Second)

	ctx := context.Background()
	client, err := rpc.DialIPC(ctx, socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	input, err := e.abi.Pack("executeVerifierChange", kindTransfer, big.NewInt(0))
	if err != nil {
		t.Fatal(err)
	}
	call := map[string]string{
		"from": e.auth().From.Hex(), "to": e.enygma.Hex(), "data": "0x" + hex.EncodeToString(input),
	}
	// Model a runtime change after proposal, without modifying the fixture chain.
	override := map[string]map[string]string{second.Hex(): {"code": "0x60006000fd"}}
	var result string
	err = client.CallContext(ctx, &result, "eth_call", call, "latest", override)
	var revert rpc.DataError
	mismatch := e.abi.Errors["VerifierRuntimeMismatch"]
	if !errors.As(err, &revert) || revert.ErrorData() != "0x"+hex.EncodeToString(mismatch.ID[:4]) {
		t.Fatalf("activate after runtime changed: got result %q, error %v, want VerifierRuntimeMismatch", result, err)
	}

	e.mustSend("approveVerifierRuntime", kindTransfer, big.NewInt(0), common.Hash{})
	if got := e.send("executeVerifierChange", kindTransfer, big.NewInt(0)); got != "VerifierRuntimeMismatch" {
		t.Fatalf("activate after approval revoked: got %q, want VerifierRuntimeMismatch", got)
	}
	e.mustSend("approveVerifierRuntime", kindTransfer, big.NewInt(0), e.runtimeHash(second))
	e.mustSend("executeVerifierChange", kindTransfer, big.NewInt(0))
	if got := e.addr("VerifierAddress"); got != second {
		t.Fatalf("activate reviewed runtime: got %s, want %s", got, second)
	}
}

func TestEnygmaOwner_VerifierReplacementWaitsForDelay(t *testing.T) {
	e := newOwnerEnv(t)
	e.enygma = e.mustDeploy("Enygma.sol/Enygma.json", big.NewInt(1), big.NewInt(hour))
	first := e.mustDeploy("mocks/MockTransferVerifier.sol/MockTransferVerifier.json")
	second := e.mustDeploy("mocks/MockTransferVerifier.sol/MockTransferVerifier.json")
	third := e.mustDeploy("mocks/MockTransferVerifier.sol/MockTransferVerifier.json")

	// First-time setup applies at once.
	e.mustSend("approveVerifierRuntime", kindTransfer, big.NewInt(0), e.runtimeHash(first))
	e.mustSend("addVerifier", first)
	if got := e.addr("VerifierAddress"); got != first {
		t.Fatalf("first addVerifier: verifier %s, want %s", got.Hex(), first.Hex())
	}

	// A replacement is only proposed.
	e.mustSend("addVerifier", second)
	if got := e.addr("VerifierAddress"); got != first {
		t.Fatalf("replacement applied at once: verifier %s, want %s until the delay passes", got.Hex(), first.Hex())
	}
	pending := e.call("pendingVerifierChange", kindTransfer, big.NewInt(0))
	if pending[2].([32]byte) != e.runtimeHash(second) {
		t.Fatal("pending change did not retain the reviewed runtime hash")
	}
	if pending[0].(common.Address) != second {
		t.Fatalf("pending target %s, want %s", pending[0].(common.Address).Hex(), second.Hex())
	}
	if r := e.send("executeVerifierChange", kindTransfer, big.NewInt(0)); r != "VerifierChangeNotReady" {
		t.Fatalf("execute before the delay: got %q, want VerifierChangeNotReady", r)
	}

	e.wait(time.Duration(hour+1) * time.Second)
	e.mustSend("executeVerifierChange", kindTransfer, big.NewInt(0))
	if got := e.addr("VerifierAddress"); got != second {
		t.Fatalf("after execute: verifier %s, want %s", got.Hex(), second.Hex())
	}
	if r := e.send("executeVerifierChange", kindTransfer, big.NewInt(0)); r != "NoPendingVerifierChange" {
		t.Fatalf("second execute: got %q, want NoPendingVerifierChange", r)
	}

	// A cancelled proposal never applies.
	e.mustSend("addVerifier", third)
	e.mustSend("cancelVerifierChange", kindTransfer, big.NewInt(0))
	e.wait(time.Duration(hour+1) * time.Second)
	if r := e.send("executeVerifierChange", kindTransfer, big.NewInt(0)); r != "NoPendingVerifierChange" {
		t.Fatalf("execute after cancel: got %q, want NoPendingVerifierChange", r)
	}
	if got := e.addr("VerifierAddress"); got != second {
		t.Fatalf("after cancel: verifier %s, want %s", got.Hex(), second.Hex())
	}

	// Withdraw slots are per split count: a new split count is first-time setup.
	w1 := e.mustDeploy("mocks/MockWithdrawVerifier.sol/MockWithdrawVerifier.json")
	w2 := e.mustDeploy("mocks/MockWithdrawVerifier.sol/MockWithdrawVerifier.json")
	e.mustSend("approveVerifierRuntime", kindWithdraw, big.NewInt(6), e.runtimeHash(w1))
	e.mustSend("addWithdrawVerifier", w1, big.NewInt(6))
	e.mustSend("addWithdrawVerifier", w2, big.NewInt(6))
	if got := e.addr("WithdrawVerifierAddress"); got != w1 {
		t.Fatalf("withdraw replacement applied at once: %s, want %s", got.Hex(), w1.Hex())
	}
	if p := e.call("pendingVerifierChange", kindWithdraw, big.NewInt(6)); p[0].(common.Address) != w2 {
		t.Fatalf("pending withdraw target %s, want %s", p[0].(common.Address).Hex(), w2.Hex())
	}

	// The ZkDvp bridge is delayed the same way, and must be a contract.
	if r := e.send("addZkDvp", common.HexToAddress("0x00000000000000000000000000000000000000d1")); r != "VerifierHasNoCode" {
		t.Fatalf("addZkDvp with no code: got %q, want VerifierHasNoCode", r)
	}
	z1 := e.mustDeploy("mocks/MockZkDvp.sol/MockZkDvp.json")
	z2 := e.mustDeploy("mocks/MockZkDvp.sol/MockZkDvp.json")
	e.mustSend("addZkDvp", z1)
	e.mustSend("addZkDvp", z2)
	if got := e.addr("ZkdvpAddress"); got != z1 {
		t.Fatalf("ZkDvp replacement applied at once: %s, want %s", got.Hex(), z1.Hex())
	}
	if p := e.call("pendingVerifierChange", kindZkDvp, big.NewInt(0)); p[0].(common.Address) != z2 {
		t.Fatalf("pending ZkDvp target %s, want %s", p[0].(common.Address).Hex(), z2.Hex())
	}
}

func TestEnygmaOwner_DelayIsSetAtDeploy(t *testing.T) {
	e := newOwnerEnv(t)
	if _, err := e.deploy("Enygma.sol/Enygma.json", big.NewInt(1), big.NewInt(31*24*hour)); err == nil {
		t.Fatal("deployed with a verifierChangeDelay above MAX_VERIFIER_CHANGE_DELAY")
	}

	// A zero delay (local development) applies replacements at once.
	e.enygma = e.mustDeploy("Enygma.sol/Enygma.json", big.NewInt(1), big.NewInt(0))
	first := e.mustDeploy("mocks/MockTransferVerifier.sol/MockTransferVerifier.json")
	second := e.mustDeploy("mocks/MockTransferVerifier.sol/MockTransferVerifier.json")
	e.mustSend("approveVerifierRuntime", kindTransfer, big.NewInt(0), e.runtimeHash(first))
	e.mustSend("addVerifier", first)
	e.mustSend("addVerifier", second)
	if got := e.addr("VerifierAddress"); got != second {
		t.Fatalf("zero delay: verifier %s, want %s", got.Hex(), second.Hex())
	}
}

func TestEnygmaOwner_UsdrFixedFeeBound(t *testing.T) {
	e := newOwnerEnv(t)
	e.enygma = e.mustDeploy("Enygma.sol/Enygma.json", big.NewInt(1), big.NewInt(hour))
	limit := new(big.Int).Lsh(big.NewInt(1), 64)
	if r := e.send("setUsdrFixedFee", limit); r != "InvalidFeeAmount" {
		t.Fatalf("setUsdrFixedFee(2^64): got %q, want InvalidFeeAmount", r)
	}
	max := new(big.Int).Sub(limit, big.NewInt(1))
	e.mustSend("setUsdrFixedFee", max)
	if got := e.call("usdrFixedFeeAmount")[0].(*big.Int); got.Cmp(max) != 0 {
		t.Fatalf("usdrFixedFeeAmount %s, want %s", got, max)
	}
}

func TestEnygmaOwner_RegisterAccountAddressChecks(t *testing.T) {
	e := newOwnerEnv(t)
	e.enygma = e.mustDeploy("Enygma.sol/Enygma.json", big.NewInt(1), big.NewInt(hour))
	e.mustSend("initialize")

	register := func(addr common.Address, id int64) string {
		return e.send("registerAccount", addr, big.NewInt(id), big.NewInt(1000+id), []byte{})
	}
	if r := register(common.Address{}, 1); r != "ZeroAddress" {
		t.Fatalf("registerAccount(0x0): got %q, want ZeroAddress", r)
	}
	bank := common.HexToAddress("0x00000000000000000000000000000000000000b1")
	if r := register(bank, 1); r != "" {
		t.Fatalf("registerAccount: %s", r)
	}
	if r := register(bank, 2); r != "AlreadyRegistered" {
		t.Fatalf("second account for the same address: got %q, want AlreadyRegistered", r)
	}
	if got := e.call("addressToAccountId", bank)[0].(*big.Int); got.Int64() != 1 {
		t.Fatalf("addressToAccountId = %s, want 1", got)
	}
	if r := register(common.HexToAddress("0x00000000000000000000000000000000000000b2"), 2); r != "" {
		t.Fatalf("registerAccount for another address: %s", r)
	}
}

// curvePOrder is CurveBabyJubJub.P, the prime subgroup order: every circuit
// proves PublicKey == Poseidon(sk, sk) mod P.
var curvePOrder = bigFromDecimal("2736030358979909402780800718157159386076813972158567259200215660948447373041")

// registerBank registers id under an address of its own with publicKey.
func (e *ownerEnv) registerBank(id int64, publicKey *big.Int) string {
	e.t.Helper()
	return e.send("registerAccount", common.BigToAddress(big.NewInt(0xb000+id)), big.NewInt(id), publicKey, []byte{})
}

// point reads a getter that returns (x, y).
func (e *ownerEnv) point(method string, args ...interface{}) [2]*big.Int {
	e.t.Helper()
	out := e.call(method, args...)
	return [2]*big.Int{out[0].(*big.Int), out[1].(*big.Int)}
}

func TestEnygmaOwner_RegisterAccountStartsAtIdentity(t *testing.T) {
	e := newOwnerEnv(t)
	e.enygma = e.mustDeploy("Enygma.sol/Enygma.json", big.NewInt(1), big.NewInt(hour))
	e.mustSend("initialize")

	// The caller supplies no point: the ABI takes only the address, the id,
	// the spend key and the view key, and there is no USDr initialisation.
	method, ok := e.abi.Methods["registerAccount"]
	if !ok {
		t.Fatal("registerAccount is missing from the ABI")
	}
	var inputTypes []string
	for _, in := range method.Inputs {
		inputTypes = append(inputTypes, in.Type.String())
	}
	if got := strings.Join(inputTypes, ","); got != "address,uint256,uint256,bytes" {
		t.Fatalf("registerAccount inputs (%s), want (address,uint256,uint256,bytes)", got)
	}
	if _, ok := e.abi.Methods["initializeUsdrBalance"]; ok {
		t.Fatal("initializeUsdrBalance is still in the ABI: it takes a caller-supplied USDr starting point")
	}

	for id := int64(1); id <= 2; id++ {
		if r := e.registerBank(id, big.NewInt(1000+id)); r != "" {
			t.Fatalf("registerAccount(%d): %s", id, r)
		}
	}
	identity := [2]*big.Int{big.NewInt(0), big.NewInt(1)}
	same := func(a, b [2]*big.Int) bool { return a[0].Cmp(b[0]) == 0 && a[1].Cmp(b[1]) == 0 }
	for id := int64(1); id <= 2; id++ {
		if got := e.point("getBalance", big.NewInt(id)); !same(got, identity) {
			t.Fatalf("account %d starts with balance (%s, %s), want the identity (0, 1)", id, got[0], got[1])
		}
		if got := e.point("getUsdrBalance", big.NewInt(id)); !same(got, identity) {
			t.Fatalf("account %d starts with USDr balance (%s, %s), want the identity (0, 1)", id, got[0], got[1])
		}
	}
	supply := [2]*big.Int{e.call("totalSupplyX")[0].(*big.Int), e.call("totalSupplyY")[0].(*big.Int)}
	usdrSupply := [2]*big.Int{e.call("usdrTotalSupplyX")[0].(*big.Int), e.call("usdrTotalSupplyY")[0].(*big.Int)}
	if !same(supply, identity) || !same(usdrSupply, identity) {
		t.Fatalf("registration moved a supply point: main (%s, %s), USDr (%s, %s)", supply[0], supply[1], usdrSupply[0], usdrSupply[1])
	}
	if e.call("check")[0] != true || e.call("checkUsdr")[0] != true {
		t.Fatal("check() or checkUsdr() is false after registration")
	}
}

func TestEnygmaOwner_RegisterAccountRefusesKeysNoProofCarries(t *testing.T) {
	e := newOwnerEnv(t)
	e.enygma = e.mustDeploy("Enygma.sol/Enygma.json", big.NewInt(1), big.NewInt(hour))
	e.mustSend("initialize")

	// Poseidon(sk, sk) before the reduction mod P: what a client that skips
	// "mod P" would submit (7 keys in 8 hash to P or above).
	unreduced, err := poseidon.Hash([]*big.Int{big.NewInt(424242), big.NewInt(424242)})
	if err != nil {
		t.Fatal(err)
	}
	if unreduced.Cmp(curvePOrder) < 0 {
		t.Fatalf("test fixture: Poseidon(424242, 424242) = %s is below P", unreduced)
	}
	q := bigFromDecimal("21888242871839275222246405745257275088548364400416034343698204186575808495617")
	for _, tc := range []struct {
		name string
		key  *big.Int
	}{
		{"0", big.NewInt(0)},
		{"P", curvePOrder},
		{"Poseidon(sk, sk) unreduced", unreduced},
		{"Q + 5, above the proof field", new(big.Int).Add(q, big.NewInt(5))},
	} {
		if r := e.registerBank(1, tc.key); r != "InvalidPublicKey" {
			t.Fatalf("registerAccount with key %s: got %q, want InvalidPublicKey", tc.name, r)
		}
	}
	if r := e.registerBank(1, new(big.Int).Sub(curvePOrder, big.NewInt(1))); r != "" {
		t.Fatalf("registerAccount with key P - 1: %s", r)
	}
	reduced := new(big.Int).Mod(unreduced, curvePOrder)
	if r := e.registerBank(2, reduced); r != "" {
		t.Fatalf("registerAccount with key Poseidon(sk, sk) mod P: %s", r)
	}
}

func TestEnygmaOwner_UsdrSupplyStaysBelow2To64(t *testing.T) {
	e := newOwnerEnv(t)
	e.enygma = e.mustDeploy("Enygma.sol/Enygma.json", big.NewInt(1), big.NewInt(hour))
	e.mustSend("initialize")
	if r := e.registerBank(1, big.NewInt(1001)); r != "" {
		t.Fatalf("registerAccount: %s", r)
	}
	limit := new(big.Int).Lsh(big.NewInt(1), 64)
	if got := e.call("MAX_USDR_SUPPLY")[0].(*big.Int); got.Cmp(limit) != 0 {
		t.Fatalf("MAX_USDR_SUPPLY = %s, want 2^64", got)
	}
	one := big.NewInt(1)
	if r := e.send("mintUsdrSupply", limit, one); r != "UsdrSupplyTooLarge" {
		t.Fatalf("mintUsdrSupply(2^64): got %q, want UsdrSupplyTooLarge", r)
	}
	max := new(big.Int).Sub(limit, one)
	e.mustSend("mintUsdrSupply", max, one)
	if r := e.send("mintUsdrSupply", one, one); r != "UsdrSupplyTooLarge" {
		t.Fatalf("mintUsdrSupply(1) on a total of 2^64 - 1: got %q, want UsdrSupplyTooLarge", r)
	}
	// 2^256 - 1 on a total of 2^64 - 1 wraps to 2^64 - 2 in unchecked
	// arithmetic, below the bound: the addition must revert instead.
	huge := new(big.Int).Sub(new(big.Int).Lsh(one, 256), one)
	if r := e.send("mintUsdrSupply", huge, one); !strings.Contains(r, "overflow") {
		t.Fatalf("mintUsdrSupply(2^256 - 1) on a total of 2^64 - 1: got %q, want an arithmetic overflow revert", r)
	}
	if got := e.call("usdrTotalSupplyAmount")[0].(*big.Int); got.Cmp(max) != 0 {
		t.Fatalf("usdrTotalSupplyAmount = %s, want 2^64 - 1", got)
	}
	if e.call("checkUsdr")[0] != true {
		t.Fatal("checkUsdr() is false after the mints")
	}
}
