package userregistry_test

// Contract tests of UserRegistry's attestation, pkSpend and import checks.
// They deploy the shipped artifact (contracts/user_registry/UserRegistry.json,
// which `npx hardhat run scripts/retail_artifacts.js` in enygma_dvp builds;
// or the one USER_REGISTRY_ARTIFACT names) on go-ethereum's simulated chain, so
// they need no node. They attest with the auditor's own code, so the Go
// digest and the contract's are checked against each other at every
// registration.
//
// Run:
//
//	cd enygma_retail_payments/src && go test ./core/user_registry/ -v

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/mlkem"
	"encoding/json"
	"errors"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/raylsnetwork/enygma_retail_payments/src/core/auditor"
	ur "github.com/raylsnetwork/enygma_retail_payments/src/core/user_registry"

	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/accounts/abi/bind"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/eth/ethconfig"
	"github.com/ethereum/go-ethereum/ethclient"
	"github.com/ethereum/go-ethereum/ethclient/simulated"
	"github.com/ethereum/go-ethereum/node"
	"github.com/ethereum/go-ethereum/rpc"
)

// simChainID is the chain id of go-ethereum's simulated chain.
var simChainID = big.NewInt(1337)

// fieldModulus is the BN254 scalar field modulus, the registry's bound on pkSpend.
var fieldModulus, _ = new(big.Int).SetString("21888242871839275222246405745257275088548364400416034343698204186575808495617", 10)

// env is one simulated chain with a deployed registry, its owner, the
// auditor whose signer it takes attestations from, and two users' accounts.
type env struct {
	t        *testing.T
	sim      *simulated.Backend
	client   simulated.Client
	ipc      string // the chain's IPC endpoint, which node serves
	abi      abi.ABI
	bytecode []byte
	registry common.Address
	reg      *bind.BoundContract
	auditor  *auditor.AuditorKeyPair
	owner    *ecdsa.PrivateKey
	alice    *ecdsa.PrivateKey
	bob      *ecdsa.PrivateKey
}

// user is one user's account and keys, with the audit ciphertexts they register.
type user struct {
	key     *ecdsa.PrivateKey
	addr    common.Address
	pkSpend *big.Int
	view    *mlkem.DecapsulationKey768
	pkView  []byte
	mlKemCt []byte
	aesCt   []byte
}

// artifactPath is the artifact the tests deploy.
func artifactPath() string {
	if p := os.Getenv("USER_REGISTRY_ARTIFACT"); p != "" {
		return p
	}
	return filepath.Join("..", "..", "..", "contracts", "user_registry", "UserRegistry.json")
}

func newEnv(t *testing.T) *env {
	t.Helper()
	data, err := os.ReadFile(artifactPath())
	if err != nil {
		t.Fatal(err)
	}
	var artifact struct {
		ABI      json.RawMessage `json:"abi"`
		Bytecode string          `json:"bytecode"`
	}
	if err := json.Unmarshal(data, &artifact); err != nil {
		t.Fatal(err)
	}
	a, err := abi.JSON(strings.NewReader(string(artifact.ABI)))
	if err != nil {
		t.Fatal(err)
	}
	e := &env{t: t, abi: a, bytecode: common.FromHex(artifact.Bytecode)}
	if len(e.bytecode) == 0 {
		t.Fatalf("%s holds no bytecode", artifactPath())
	}
	alloc := types.GenesisAlloc{}
	for _, k := range []**ecdsa.PrivateKey{&e.owner, &e.alice, &e.bob} {
		if *k, err = crypto.GenerateKey(); err != nil {
			t.Fatal(err)
		}
		alloc[crypto.PubkeyToAddress((*k).PublicKey)] = types.Account{Balance: new(big.Int).Lsh(big.NewInt(1), 100)}
	}
	if e.auditor, err = auditor.NewAuditorKeyPair(); err != nil {
		t.Fatal(err)
	}
	// The node serves its IPC endpoint in a directory of its own with a short
	// path: a Unix socket's path is limited to about 100 bytes.
	dir, err := os.MkdirTemp("", "ur")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	e.ipc = filepath.Join(dir, "chain.ipc")
	e.sim = simulated.NewBackend(alloc, func(n *node.Config, _ *ethconfig.Config) { n.IPCPath = e.ipc })
	t.Cleanup(func() { e.sim.Close() })
	e.client = e.sim.Client()
	e.registry = e.deploy(e.auditor.Signer)
	e.reg = bind.NewBoundContract(e.registry, e.abi, e.client, e.client, e.client)
	return e
}

// auth is a transactor for key that leaves the gas limit to an estimate, so
// a call that would revert is refused before it is sent, with its error.
func auth(t *testing.T, key *ecdsa.PrivateKey) *bind.TransactOpts {
	t.Helper()
	opts, err := bind.NewKeyedTransactorWithChainID(key, simChainID)
	if err != nil {
		t.Fatal(err)
	}
	return opts
}

// deploy deploys a registry owned by e.owner that takes signer's attestations.
func (e *env) deploy(signer common.Address) common.Address {
	e.t.Helper()
	addr, err := e.tryDeploy(signer)
	if err != nil {
		e.t.Fatalf("deploy: %v", err)
	}
	return addr
}

// tryDeploy deploys a registry owned by e.owner with signer as its auditor
// signer, and returns the constructor's revert, if any.
func (e *env) tryDeploy(signer common.Address) (common.Address, error) {
	e.t.Helper()
	addr, tx, _, err := bind.DeployContract(auth(e.t, e.owner), e.abi, e.bytecode, e.client, signer)
	if err != nil {
		return common.Address{}, err
	}
	if r := e.mined(tx); r.Status != types.ReceiptStatusSuccessful {
		return common.Address{}, errors.New("deployment reverted")
	}
	return addr, nil
}

// mined commits the pending block and returns tx's receipt.
func (e *env) mined(tx *types.Transaction) *types.Receipt {
	e.t.Helper()
	e.sim.Commit()
	r, err := e.client.TransactionReceipt(context.Background(), tx.Hash())
	if err != nil {
		e.t.Fatalf("receipt of %s: %v", tx.Hash().Hex(), err)
	}
	return r
}

// send calls method on the registry from key. It returns the mined
// transaction's receipt, or the error the call reverts with.
func (e *env) send(key *ecdsa.PrivateKey, method string, args ...interface{}) (*types.Receipt, error) {
	return e.sendTo(e.reg, key, method, args...)
}

func (e *env) sendTo(c *bind.BoundContract, key *ecdsa.PrivateKey, method string, args ...interface{}) (*types.Receipt, error) {
	e.t.Helper()
	tx, err := c.Transact(auth(e.t, key), method, args...)
	if err != nil {
		return nil, err // the gas estimate runs the call and returns its revert
	}
	r := e.mined(tx)
	if r.Status != types.ReceiptStatusSuccessful {
		return nil, errors.New("reverted")
	}
	return r, nil
}

// ok fails the test unless the call succeeded.
func (e *env) ok(_ *types.Receipt, err error) {
	e.t.Helper()
	if err != nil {
		e.t.Fatalf("the call was refused: %v", err)
	}
}

// call reads one value from a registry view function.
func (e *env) call(method string, args ...interface{}) interface{} {
	e.t.Helper()
	var out []interface{}
	if err := e.reg.Call(&bind.CallOpts{}, &out, method, args...); err != nil {
		e.t.Fatalf("%s: %v", method, err)
	}
	return out[0]
}

// attester is the auditor signer the registry holds for u.
func (e *env) attester(u *user) common.Address {
	e.t.Helper()
	return e.call("attesterOf", u.addr).(common.Address)
}

// registered says the registry holds a registration for u's address.
func (e *env) registered(u *user) bool {
	e.t.Helper()
	return e.call("isRegistered", u.addr).(bool)
}

// wantRevert fails unless the call reverted with the registry's custom
// error name.
func (e *env) wantRevert(name string, _ *types.Receipt, err error) {
	e.t.Helper()
	if err == nil {
		e.t.Fatalf("the call succeeded, want it to revert with %s", name)
	}
	var de rpc.DataError
	if !errors.As(err, &de) {
		e.t.Fatalf("want a revert with %s, got %v", name, err)
	}
	data, _ := de.ErrorData().(string)
	id := e.abi.Errors[name].ID
	if selector := hexutil.Encode(id[:4]); !strings.HasPrefix(data, selector) {
		e.t.Fatalf("want a revert with %s (%s), got %v (data %s)", name, selector, err, data)
	}
}

// events names the registry's events in r's logs, in order.
func (e *env) events(r *types.Receipt) []string {
	e.t.Helper()
	var names []string
	for _, l := range r.Logs {
		ev, err := e.abi.EventByID(l.Topics[0])
		if err != nil {
			e.t.Fatalf("log with topic %s is no event of the registry", l.Topics[0].Hex())
		}
		names = append(names, ev.Name)
	}
	return names
}

// newUser makes a user of key's account with fresh keys and honest audit
// ciphertexts: their view key, encrypted to the auditor.
func (e *env) newUser(key *ecdsa.PrivateKey) *user {
	e.t.Helper()
	view, err := mlkem.GenerateKey768()
	if err != nil {
		e.t.Fatal(err)
	}
	mlKemCt, aesCt, err := auditor.EncryptViewKeyForAuditor(e.auditor.EncapsKey, view)
	if err != nil {
		e.t.Fatal(err)
	}
	// Any field element stands in for a spend key: the registry never opens it.
	random, err := crypto.GenerateKey()
	if err != nil {
		e.t.Fatal(err)
	}
	return &user{key: key, addr: crypto.PubkeyToAddress(key.PublicKey), pkSpend: new(big.Int).Mod(random.D, fieldModulus),
		view: view, pkView: view.EncapsulationKey().Bytes(), mlKemCt: mlKemCt, aesCt: aesCt}
}

// attest has the auditor attest u's registration on e's registry.
func (e *env) attest(u *user) []byte {
	e.t.Helper()
	sig, err := auditor.AttestEscrow(e.auditor, simChainID, e.registry, u.addr, u.pkSpend, u.pkView, u.mlKemCt, u.aesCt)
	if err != nil {
		e.t.Fatalf("AttestEscrow: %v", err)
	}
	return sig
}

// digest is the digest the auditor signs for u's registration on e's registry.
func (e *env) digest(u *user) common.Hash {
	return auditor.AttestationDigest(simChainID, e.registry, u.addr, u.pkSpend, u.pkView, u.mlKemCt, u.aesCt)
}

// register sends u's registration with attestation sig, from u's account.
func (e *env) register(u *user, sig []byte) (*types.Receipt, error) {
	return e.send(u.key, "register", u.pkSpend, u.pkView, u.mlKemCt, u.aesCt, sig)
}

// importUser has the owner import u's registration.
func (e *env) importUser(u *user) (*types.Receipt, error) {
	return e.send(e.owner, "importUser", u.addr, u.pkSpend, u.pkView, u.mlKemCt, u.aesCt)
}

// sign signs digest with key, whatever key it is: a 65-byte signature with v
// 27 or 28.
func sign(t *testing.T, digest common.Hash, key *ecdsa.PrivateKey) []byte {
	t.Helper()
	sig, err := crypto.Sign(digest.Bytes(), key)
	if err != nil {
		t.Fatal(err)
	}
	sig[64] += 27
	return sig
}

// junk are well-sized audit ciphertexts that open to nothing.
func junk() (mlKemCt, aesCt []byte) {
	return bytes.Repeat([]byte{0xab}, 1088), bytes.Repeat([]byte{0xcd}, 92)
}

// The registry takes a registration only on the auditor's attestation, and
// the auditor attests only audit ciphertexts that open to the view key being
// registered. So an honest registration is accepted, and one with junk, or
// with the audit ciphertexts of another view key (a decoy), is refused.
func TestRegistryTakesARegistrationOnlyOnTheAuditorsAttestation(t *testing.T) {
	t.Run("an honest registration the auditor attests is accepted", func(t *testing.T) {
		e := newEnv(t)
		alice := e.newUser(e.alice)
		r, err := e.register(alice, e.attest(alice))
		if err != nil {
			t.Fatalf("the attested registration was refused: %v", err)
		}
		if got := e.attester(alice); got != e.auditor.Signer {
			t.Errorf("attesterOf = %s, want the auditor's signer %s", got.Hex(), e.auditor.Signer.Hex())
		}
		if got := e.call("userOfPkSpend", alice.pkSpend).(common.Address); got != alice.addr {
			t.Errorf("userOfPkSpend = %s, want Alice's address", got.Hex())
		}
		if got := strings.Join(e.events(r), ","); got != "UserRegistered,UserAttested" {
			t.Errorf("the registration logged %s, want UserRegistered then UserAttested", got)
		}
		// What the registry now holds opens, for the auditor, to Alice's view key.
		check := auditor.CheckAuditCiphertexts(e.auditor.DecapsKey, alice.mlKemCt, alice.aesCt, alice.pkView)
		if !check.Opens() || !check.Matches || !bytes.Equal(check.ViewKey.Bytes(), alice.view.Bytes()) {
			t.Error("the auditor cannot recover Alice's view key from her registration")
		}
	})

	t.Run("junk audit ciphertexts are refused", func(t *testing.T) {
		e := newEnv(t)
		mallory := e.newUser(e.alice)
		mallory.mlKemCt, mallory.aesCt = junk()
		// The auditor attests no junk.
		if _, err := auditor.AttestEscrow(e.auditor, simChainID, e.registry, mallory.addr, mallory.pkSpend, mallory.pkView, mallory.mlKemCt, mallory.aesCt); !errors.Is(err, auditor.ErrEscrowUnreadable) {
			t.Fatalf("AttestEscrow(junk) = %v, want ErrEscrowUnreadable", err)
		}
		// So Mallory has no attestation, a made-up one, or one she signed herself.
		for name, sig := range map[string][]byte{
			"no attestation":       nil,
			"65 zero bytes":        make([]byte, 65),
			"signed by the user":   sign(t, e.digest(mallory), mallory.key),
			"signed by a stranger": sign(t, e.digest(mallory), e.bob),
		} {
			r, err := e.register(mallory, sig)
			if err == nil {
				t.Errorf("%s: the registry took a registration whose audit ciphertexts are junk", name)
				continue
			}
			e.wantRevert("InvalidAttestation", r, err)
		}
		if e.registered(mallory) {
			t.Error("Mallory is registered")
		}
	})

	t.Run("the audit ciphertexts of another view key are refused", func(t *testing.T) {
		e := newEnv(t)
		// Mallory escrows a decoy view key, honestly, and has that attested.
		decoy := e.newUser(e.alice)
		decoySig := e.attest(decoy)
		// She registers her real view key over the decoy's audit ciphertexts.
		mallory := *decoy
		mallory.pkView = e.newUser(e.alice).pkView
		if _, err := auditor.AttestEscrow(e.auditor, simChainID, e.registry, mallory.addr, mallory.pkSpend, mallory.pkView, mallory.mlKemCt, mallory.aesCt); !errors.Is(err, auditor.ErrEscrowMismatch) {
			t.Fatalf("AttestEscrow(decoy) = %v, want ErrEscrowMismatch", err)
		}
		r, err := e.register(&mallory, decoySig)
		if err == nil {
			t.Fatal("the registry took a registration whose audit ciphertexts open to another view key")
		}
		e.wantRevert("InvalidAttestation", r, err)
		if e.registered(&mallory) {
			t.Error("Mallory is registered")
		}
	})
}

// register(uint256,bytes,bytes,bytes), the registration without an
// attestation, is no function of the registry.
func TestRegistryHasNoRegisterWithoutAnAttestation(t *testing.T) {
	e := newEnv(t)
	alice := e.newUser(e.alice)
	fourArgs, err := abi.JSON(strings.NewReader(`[{"type":"function","name":"register","stateMutability":"payable","inputs":[{"name":"pkSpend","type":"uint256"},{"name":"pkView","type":"bytes"},{"name":"mlKemAuditCt","type":"bytes"},{"name":"aesAuditCt","type":"bytes"}],"outputs":[]}]`))
	if err != nil {
		t.Fatal(err)
	}
	old := bind.NewBoundContract(e.registry, fourArgs, e.client, e.client, e.client)
	if _, err := e.sendTo(old, alice.key, "register", alice.pkSpend, alice.pkView, alice.mlKemCt, alice.aesCt); err == nil {
		t.Fatal("register(uint256,bytes,bytes,bytes) succeeded")
	}
	if e.registered(alice) {
		t.Error("Alice is registered")
	}
}

// An attestation is the auditor's signature over one registration: one
// address, one spend key, one view key and one pair of audit ciphertexts.
func TestAnAttestationCoversOneRegistrationOnly(t *testing.T) {
	e := newEnv(t)
	alice, bob := e.newUser(e.alice), e.newUser(e.bob)
	aliceSig := e.attest(alice)

	// Bob sends Alice's registration and attestation from his own address
	// (front-running hers): the signature names Alice.
	stolen := *alice
	stolen.key, stolen.addr = bob.key, bob.addr
	// Alice registers another view key (Bob's, which her audit ciphertexts
	// do not open to), another spend key, or other audit ciphertexts.
	otherView, otherSpend, otherCts := *alice, *alice, *alice
	otherView.pkView = bob.pkView
	otherSpend.pkSpend = new(big.Int).Add(alice.pkSpend, big.NewInt(1))
	otherCts.mlKemCt, otherCts.aesCt = bob.mlKemCt, bob.aesCt
	for name, u := range map[string]*user{
		"from another address":     &stolen,
		"with another view key":    &otherView,
		"with another spend key":   &otherSpend,
		"with other audit ciphers": &otherCts,
	} {
		t.Run(name, func(t *testing.T) {
			r, err := e.register(u, aliceSig)
			if err == nil {
				t.Fatalf("the registry took Alice's attestation %s", name)
			}
			e.wantRevert("InvalidAttestation", r, err)
		})
	}

	t.Run("for the registration it names", func(t *testing.T) {
		e.ok(e.register(alice, aliceSig))
	})
}

// The registry takes a signature as 65 bytes, r, s and v, with s in the lower
// half of the curve order and v 27 or 28, or the bare recovery id 0 or 1.
func TestRegistryTakesOnlyAWellFormedSignature(t *testing.T) {
	e := newEnv(t)
	alice := e.newUser(e.alice)
	sig := e.attest(alice)
	with := func(change func(s []byte) []byte) []byte { return change(append([]byte(nil), sig...)) }

	// The same signature's twin: s → n − s with the other v. It recovers to
	// the auditor's signer too, so only the check on s refuses it.
	n := crypto.S256().Params().N
	twin := with(func(s []byte) []byte {
		copy(s[32:64], common.LeftPadBytes(new(big.Int).Sub(n, new(big.Int).SetBytes(s[32:64])).Bytes(), 32))
		s[64] = 55 - s[64] // 27 ↔ 28
		return s
	})
	for name, bad := range map[string][]byte{
		"its high-s twin":    twin,
		"one byte more":      with(func(s []byte) []byte { return append(s, 0) }),
		"one byte less":      with(func(s []byte) []byte { return s[:64] }),
		"another v":          with(func(s []byte) []byte { s[64] += 2; return s }),
		"the other parity v": with(func(s []byte) []byte { s[64] = 55 - s[64]; return s }),
	} {
		t.Run(name, func(t *testing.T) {
			r, err := e.register(alice, bad)
			if err == nil {
				t.Fatalf("the registry took the attestation as %s", name)
			}
			e.wantRevert("InvalidAttestation", r, err)
		})
	}

	t.Run("v as the recovery id 0 or 1", func(t *testing.T) {
		raw := with(func(s []byte) []byte { s[64] -= 27; return s })
		e.ok(e.register(alice, raw))
	})
}

// An attestation is for one registry on one chain: its EIP-712 domain holds
// both.
func TestAnAttestationIsForOneChainAndOneRegistry(t *testing.T) {
	t.Run("the contract's digest is the auditor's", func(t *testing.T) {
		e := newEnv(t)
		alice := e.newUser(e.alice)
		got := e.call("attestationDigest", alice.addr, alice.pkSpend, alice.pkView, alice.mlKemCt, alice.aesCt).([32]byte)
		if want := e.digest(alice); common.Hash(got) != want {
			t.Fatalf("the contract's digest is %x, the auditor signs %x", got, want)
		}
	})

	t.Run("signed for another chain", func(t *testing.T) {
		e := newEnv(t)
		alice := e.newUser(e.alice)
		otherChain := auditor.AttestationDigest(big.NewInt(1), e.registry, alice.addr, alice.pkSpend, alice.pkView, alice.mlKemCt, alice.aesCt)
		r, err := e.register(alice, sign(t, otherChain, e.auditor.SignKey))
		if err == nil {
			t.Fatal("the registry took an attestation signed for chain 1")
		}
		e.wantRevert("InvalidAttestation", r, err)
	})

	t.Run("signed for another registry", func(t *testing.T) {
		e := newEnv(t)
		alice := e.newUser(e.alice)
		// A second registry that takes the same auditor's attestations.
		second := e.deploy(e.auditor.Signer)
		secondSig, err := auditor.AttestEscrow(e.auditor, simChainID, second, alice.addr, alice.pkSpend, alice.pkView, alice.mlKemCt, alice.aesCt)
		if err != nil {
			t.Fatal(err)
		}
		r, err := e.register(alice, secondSig)
		if err == nil {
			t.Fatal("the registry took an attestation signed for another registry")
		}
		e.wantRevert("InvalidAttestation", r, err)
		secondReg := bind.NewBoundContract(second, e.abi, e.client, e.client, e.client)
		e.ok(e.sendTo(secondReg, alice.key, "register", alice.pkSpend, alice.pkView, alice.mlKemCt, alice.aesCt, secondSig))
	})
}

// A spend key belongs to one address, and is a field element. The auditor
// signs pkSpend as given (it cannot check it), so the registry checks both.
func TestRegistryKeepsEachSpendKeyToOneAddressAndInTheField(t *testing.T) {
	t.Run("a spend key another address holds", func(t *testing.T) {
		e := newEnv(t)
		alice, bob := e.newUser(e.alice), e.newUser(e.bob)
		e.ok(e.register(alice, e.attest(alice)))
		// Bob registers Alice's pkSpend with his own view key, attested.
		bob.pkSpend = alice.pkSpend
		r, err := e.register(bob, e.attest(bob))
		if err == nil {
			t.Fatal("the registry took a second address's registration of Alice's pkSpend")
		}
		e.wantRevert("PkSpendTaken", r, err)
		if got := e.call("userOfPkSpend", alice.pkSpend).(common.Address); got != alice.addr {
			t.Errorf("userOfPkSpend = %s, want Alice's address", got.Hex())
		}
	})

	t.Run("the field modulus", func(t *testing.T) {
		e := newEnv(t)
		bob := e.newUser(e.bob)
		bob.pkSpend = new(big.Int).Set(fieldModulus)
		r, err := e.register(bob, e.attest(bob))
		if err == nil {
			t.Fatal("the registry took pkSpend = p")
		}
		e.wantRevert("PkSpendOutOfField", r, err)
	})

	t.Run("the largest field element", func(t *testing.T) {
		e := newEnv(t)
		bob := e.newUser(e.bob)
		bob.pkSpend = new(big.Int).Sub(fieldModulus, big.NewInt(1))
		e.ok(e.register(bob, e.attest(bob)))
	})
}

// The registry still checks the sizes of the view key and the audit
// ciphertexts itself, whatever the auditor signed.
func TestRegistryChecksSizesUnderAnAttestation(t *testing.T) {
	e := newEnv(t)
	for name, tc := range map[string]struct {
		change func(u *user)
		revert string
	}{
		"view key":     {func(u *user) { u.pkView = u.pkView[:1183] }, "InvalidPkViewLength"},
		"capsule":      {func(u *user) { u.mlKemCt = append(u.mlKemCt, 0) }, "InvalidMlKemAuditCtLength"},
		"sealed seed":  {func(u *user) { u.aesCt = u.aesCt[:91] }, "InvalidAesAuditCtLength"},
		"import, view": {func(u *user) { u.pkView = append(u.pkView, 0) }, "InvalidPkViewLength"},
	} {
		t.Run(name, func(t *testing.T) {
			u := e.newUser(e.alice)
			tc.change(u)
			if strings.HasPrefix(name, "import") {
				r, err := e.importUser(u)
				e.wantRevert(tc.revert, r, err)
				return
			}
			r, err := e.register(u, sign(t, e.digest(u), e.auditor.SignKey))
			e.wantRevert(tc.revert, r, err)
		})
	}
}

// The registry always has an auditor signer, which only its owner replaces.
// A replaced signer's attestations register nobody, and a user keeps the
// attester they registered under.
func TestOnlyTheOwnerReplacesTheAuditorSigner(t *testing.T) {
	e := newEnv(t)
	alice, bob := e.newUser(e.alice), e.newUser(e.bob)
	e.ok(e.register(alice, e.attest(alice)))
	first := e.auditor.Signer
	bobUnderFirst := e.attest(bob)
	next, err := auditor.NewAuditorKeyPair()
	if err != nil {
		t.Fatal(err)
	}

	t.Run("a registry is not deployed without a signer", func(t *testing.T) {
		if addr, err := e.tryDeploy(common.Address{}); err == nil {
			t.Fatalf("deployed a registry with no auditor signer at %s", addr.Hex())
		}
	})
	t.Run("not another account", func(t *testing.T) {
		r, err := e.send(e.alice, "setAuditorSigner", next.Signer)
		e.wantRevert("NotOwner", r, err)
	})
	t.Run("not to the zero address", func(t *testing.T) {
		r, err := e.send(e.owner, "setAuditorSigner", common.Address{})
		e.wantRevert("ZeroAuditorSigner", r, err)
	})
	if got := e.call("auditorSigner").(common.Address); got != first {
		t.Fatalf("auditorSigner = %s after the refused calls, want it unchanged", got.Hex())
	}

	t.Run("the owner replaces it", func(t *testing.T) {
		r, err := e.send(e.owner, "setAuditorSigner", next.Signer)
		e.ok(r, err)
		if got := e.call("auditorSigner").(common.Address); got != next.Signer {
			t.Fatalf("auditorSigner = %s, want the new signer", got.Hex())
		}
		if got := strings.Join(e.events(r), ","); got != "AuditorSignerUpdated" {
			t.Errorf("setAuditorSigner logged %s, want AuditorSignerUpdated", got)
		}
		// The replaced signer's attestation registers nobody.
		r, err = e.register(bob, bobUnderFirst)
		if err == nil {
			t.Fatal("the registry took an attestation by the replaced signer")
		}
		e.wantRevert("InvalidAttestation", r, err)
		if got := e.attester(alice); got != first {
			t.Errorf("attesterOf(Alice) = %s after the change, want the signer she registered under", got.Hex())
		}
		// The new auditor attests Alice's registration as the registry holds
		// it: her audit ciphertexts are to the first auditor, so this signs
		// the digest directly.
		byNext := sign(t, e.digest(alice), next.SignKey)
		e.ok(e.send(e.bob, "attest", alice.addr, byNext))
		if got := e.attester(alice); got != next.Signer {
			t.Errorf("attesterOf(Alice) = %s after the new signer attested her, want it", got.Hex())
		}
	})
}

// Moving to this registry from an earlier one: the owner imports each
// registration, which the registry holds unattested until the auditor
// attests it, and closes the import for good.
func TestOwnerImportsRegistrationsTheAuditorThenAttests(t *testing.T) {
	e := newEnv(t)
	alice, bob := e.newUser(e.alice), e.newUser(e.bob)

	t.Run("only the owner imports", func(t *testing.T) {
		r, err := e.send(e.bob, "importUser", alice.addr, alice.pkSpend, alice.pkView, alice.mlKemCt, alice.aesCt)
		e.wantRevert("NotOwner", r, err)
	})

	r, err := e.importUser(alice)
	e.ok(r, err)
	if got := strings.Join(e.events(r), ","); got != "UserRegistered" {
		t.Errorf("the import logged %s, want UserRegistered alone", got)
	}
	if got := e.attester(alice); got != (common.Address{}) {
		t.Fatalf("the imported registration is attested by %s, want no attester", got.Hex())
	}
	if got := e.call("userOfPkSpend", alice.pkSpend).(common.Address); got != alice.addr {
		t.Errorf("userOfPkSpend = %s, want Alice's address", got.Hex())
	}

	t.Run("an address registers once, by either way", func(t *testing.T) {
		// Alice cannot register over her imported registration, attested or not.
		r, err := e.register(alice, e.attest(alice))
		e.wantRevert("AlreadyRegistered", r, err)
		// The owner cannot import other keys over a registration.
		other := e.newUser(e.alice)
		r, err = e.importUser(other)
		e.wantRevert("AlreadyRegistered", r, err)
		keys := e.call("userOfPkSpend", other.pkSpend).(common.Address)
		if keys != (common.Address{}) {
			t.Errorf("the refused import's pkSpend is held by %s", keys.Hex())
		}
	})

	t.Run("an import's spend key is one no address holds", func(t *testing.T) {
		copycat := e.newUser(e.bob)
		copycat.pkSpend = alice.pkSpend
		r, err := e.importUser(copycat)
		e.wantRevert("PkSpendTaken", r, err)
	})

	t.Run("only the auditor's attestation counts, whoever sends it", func(t *testing.T) {
		r, err := e.send(e.bob, "attest", alice.addr, sign(t, e.digest(alice), e.bob))
		e.wantRevert("InvalidAttestation", r, err)
		r, err = e.send(e.bob, "attest", bob.addr, e.attest(bob))
		e.wantRevert("NotRegistered", r, err)
		if got := e.attester(alice); got != (common.Address{}) {
			t.Fatalf("attesterOf(Alice) = %s after the refused calls, want none", got.Hex())
		}

		r, err = e.send(e.bob, "attest", alice.addr, e.attest(alice))
		e.ok(r, err)
		if got := e.attester(alice); got != e.auditor.Signer {
			t.Errorf("attesterOf(Alice) = %s after attest, want the auditor's signer", got.Hex())
		}
		if got := strings.Join(e.events(r), ","); got != "UserAttested" {
			t.Errorf("attest logged %s, want UserAttested", got)
		}
	})

	t.Run("the owner closes the import for good", func(t *testing.T) {
		r, err := e.send(e.bob, "closeImport")
		e.wantRevert("NotOwner", r, err)
		if !e.call("importOpen").(bool) {
			t.Fatal("the import is closed after a stranger's closeImport")
		}
		r, err = e.send(e.owner, "closeImport")
		e.ok(r, err)
		if got := strings.Join(e.events(r), ","); got != "ImportClosed" {
			t.Errorf("closeImport logged %s, want ImportClosed", got)
		}
		r, err = e.importUser(bob)
		e.wantRevert("ImportIsClosed", r, err)
		// Registration goes on.
		e.ok(e.register(bob, e.attest(bob)))
	})
}

// dial connects the registry client's kind of client, an ethclient.Client,
// to the simulated chain, and mines its transactions: while send runs, a
// block is committed every few milliseconds, as a node would.
func (e *env) dial() (client *ethclient.Client, mining func(send func() error) error) {
	e.t.Helper()
	client, err := ethclient.Dial(e.ipc)
	if err != nil {
		e.t.Fatalf("dial the simulated chain: %v", err)
	}
	e.t.Cleanup(client.Close)
	return client, func(send func() error) error {
		done := make(chan error, 1)
		go func() { done <- send() }()
		for {
			select {
			case err := <-done:
				return err
			case <-time.After(5 * time.Millisecond):
				e.sim.Commit()
			}
		}
	}
}

// The registry client against the contract: Register sends the attestation
// and reports a registration that reverted, and AuditRegistrations names
// each registration's attester beside what the auditor finds in it.
func TestRegistryClientRegistersImportsAndAudits(t *testing.T) {
	e := newEnv(t)
	client, mining := e.dial()
	alice, bob := e.newUser(e.alice), e.newUser(e.bob)
	mallory := e.newUser(e.owner)
	mallory.mlKemCt, mallory.aesCt = junk()

	if signer, err := ur.AuditorSigner(client, e.registry); err != nil || signer != e.auditor.Signer {
		t.Fatalf("AuditorSigner = %s, %v; want the auditor's signer", signer.Hex(), err)
	}

	// With a gas limit set, as the demos and suites set one, nothing
	// estimates the call first: the node mines the reverting registration.
	limited := auth(t, mallory.key)
	limited.GasLimit = 3_000_000
	err := mining(func() error {
		return ur.Register(client, limited, e.registry, mallory.pkSpend, mallory.pkView, mallory.mlKemCt, mallory.aesCt, make([]byte, 65))
	})
	if err == nil || !strings.Contains(err.Error(), "reverted") {
		t.Fatalf("Register of an unattested registration = %v, want an error saying it reverted", err)
	}
	if e.registered(mallory) {
		t.Fatal("Mallory is registered")
	}

	if err := mining(func() error {
		return ur.Register(client, auth(t, alice.key), e.registry, alice.pkSpend, alice.pkView, alice.mlKemCt, alice.aesCt, e.attest(alice))
	}); err != nil {
		t.Fatalf("Register: %v", err)
	}
	// The owner imports Bob's registration, honest, and Mallory's, junk.
	for _, u := range []*user{bob, mallory} {
		if err := mining(func() error {
			return ur.ImportUser(client, auth(t, e.owner), e.registry, u.addr, u.pkSpend, u.pkView, u.mlKemCt, u.aesCt)
		}); err != nil {
			t.Fatalf("ImportUser: %v", err)
		}
	}

	audit := func() map[common.Address]ur.AuditedRegistration {
		t.Helper()
		regs, err := ur.AuditRegistrations(client, e.registry, e.auditor.DecapsKey)
		if err != nil {
			t.Fatalf("AuditRegistrations: %v", err)
		}
		if len(regs) != 3 {
			t.Fatalf("%d registrations audited, the registry holds 3", len(regs))
		}
		byUser := map[common.Address]ur.AuditedRegistration{}
		for _, r := range regs {
			byUser[r.User] = r
		}
		return byUser
	}
	none := common.Address{}
	regs := audit()
	for _, tc := range []struct {
		name     string
		u        *user
		attester common.Address
		readable bool
	}{
		{"Alice, registered", alice, e.auditor.Signer, true},
		{"Bob, imported", bob, none, true},
		{"Mallory, imported with junk", mallory, none, false},
	} {
		r := regs[tc.u.addr]
		if r.Attester != tc.attester {
			t.Errorf("%s: attester %s, want %s", tc.name, r.Attester.Hex(), tc.attester.Hex())
		}
		if got := r.Opens() && r.Matches; got != tc.readable {
			t.Errorf("%s: readable by the auditor %v, want %v", tc.name, got, tc.readable)
		}
	}

	// The auditor attests the import it can read; anyone sends it.
	if err := mining(func() error { return ur.Attest(client, auth(t, e.alice), e.registry, bob.addr, e.attest(bob)) }); err != nil {
		t.Fatalf("Attest: %v", err)
	}
	if got, err := ur.AttesterOf(client, e.registry, bob.addr); err != nil || got != e.auditor.Signer {
		t.Errorf("AttesterOf(Bob) = %s, %v; want the auditor's signer", got.Hex(), err)
	}
	if got := audit()[mallory.addr].Attester; got != none {
		t.Errorf("Mallory's junk import is attested by %s", got.Hex())
	}

	// The owner closes the import and hands the registry to another signer.
	next, err := auditor.NewAuditorKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	if err := mining(func() error { return ur.CloseImport(client, auth(t, e.owner), e.registry) }); err != nil {
		t.Fatalf("CloseImport: %v", err)
	}
	if e.call("importOpen").(bool) {
		t.Error("the import is open after CloseImport")
	}
	if err := mining(func() error { return ur.SetAuditorSigner(client, auth(t, e.owner), e.registry, next.Signer) }); err != nil {
		t.Fatalf("SetAuditorSigner: %v", err)
	}
	if signer, err := ur.AuditorSigner(client, e.registry); err != nil || signer != next.Signer {
		t.Errorf("AuditorSigner = %s, %v after SetAuditorSigner; want the new signer", signer.Hex(), err)
	}
}
