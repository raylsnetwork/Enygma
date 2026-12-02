// Package handlertest drives a prove handler end to end in tests: throwaway
// keys from a fresh setup, a request over httptest, and checks that the
// public signals the handler returns are the public witness it proved.
package handlertest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"enygma_gnark_shared/statement"

	"github.com/consensys/gnark-crypto/ecc"
	"github.com/consensys/gnark-crypto/ecc/bn254/fr"
	"github.com/consensys/gnark/backend/groth16"
	groth16_bn254 "github.com/consensys/gnark/backend/groth16/bn254"
	"github.com/consensys/gnark/backend/witness"
	"github.com/consensys/gnark/frontend"
	"github.com/consensys/gnark/frontend/cs/r1cs"
	"github.com/gin-gonic/gin"
	"github.com/iden3/go-iden3-crypto/poseidon"

	utils "enygma_retail_payments/gnark_circuits/utils"
)

// Keys compiles circuit, runs a throwaway setup and saves the keys where a
// handler can load them.
func Keys(t *testing.T, circuit frontend.Circuit) (pkPath, vkPath string, vk groth16.VerifyingKey) {
	t.Helper()
	ccs, err := frontend.Compile(ecc.BN254.ScalarField(), r1cs.NewBuilder, circuit)
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	pk, vk, err := groth16.Setup(ccs)
	if err != nil {
		t.Fatalf("setup: %v", err)
	}
	dir := t.TempDir()
	pkPath, vkPath = filepath.Join(dir, "pk.key"), filepath.Join(dir, "vk.key")
	writeKey(t, pkPath, pk)
	writeKey(t, vkPath, vk)
	return pkPath, vkPath, vk
}

func writeKey(t *testing.T, path string, key io.WriterTo) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := key.WriteTo(f); err != nil {
		t.Fatal(err)
	}
}

// Post sends request to handler and returns the proof and public signals it
// responds with. Both are accepted as JSON numbers or decimal strings.
func Post(t *testing.T, handler gin.HandlerFunc, request any) (proof, signals []*big.Int) {
	t.Helper()
	proof, signals, err := tryPost(router(handler), request)
	if err != nil {
		t.Fatal(err)
	}
	return proof, signals
}

// Case is one prove request and the assignment whose public witness its
// proof must carry.
type Case struct {
	Request    any
	Assignment frontend.Circuit
}

// AssertConcurrentProofs sends every case's request to one handler at the
// same time, and checks each response proves its own case's witness: the
// handler's shared compiled circuit and keys must not mix up requests.
func AssertConcurrentProofs(t *testing.T, handler gin.HandlerFunc, vk groth16.VerifyingKey, cases []Case) {
	t.Helper()
	r := router(handler)
	type result struct {
		proof, signals []*big.Int
		err            error
	}
	results := make([]result, len(cases))
	var wg sync.WaitGroup
	for i := range cases {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i].proof, results[i].signals, results[i].err = tryPost(r, cases[i].Request)
		}(i)
	}
	wg.Wait()
	for i, res := range results {
		if res.err != nil {
			t.Fatalf("request %d: %v", i, res.err)
		}
		AssertProvedWitness(t, cases[i].Assignment, vk, res.proof, res.signals)
	}
}

// AssertStats sends request to handler and checks the stats its response
// carries: they name the circuit, count as many constraints as circuit
// compiles to, and time compiling, proving and verifying.
func AssertStats(t *testing.T, handler gin.HandlerFunc, request any, name string, circuit frontend.Circuit) {
	t.Helper()
	body, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	router(handler).ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/proof", bytes.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	var out struct {
		Stats *utils.ProveStats `json:"stats"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if out.Stats == nil {
		t.Fatalf("response has no stats: %s", rec.Body)
	}
	ccs, err := frontend.Compile(ecc.BN254.ScalarField(), r1cs.NewBuilder, circuit)
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	s := out.Stats
	if s.Circuit != name || s.Constraints != ccs.GetNbConstraints() {
		t.Errorf("stats name %s with %d constraints, want %s with %d", s.Circuit, s.Constraints, name, ccs.GetNbConstraints())
	}
	if s.CompileMs <= 0 || s.ProveMs <= 0 || s.VerifyMs <= 0 {
		t.Errorf("stats times compile %v ms, prove %v ms, verify %v ms; want each above 0", s.CompileMs, s.ProveMs, s.VerifyMs)
	}
}

func router(handler gin.HandlerFunc) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.POST("/proof", handler)
	return r
}

func tryPost(r *gin.Engine, request any) (proof, signals []*big.Int, err error) {
	body, err := json.Marshal(request)
	if err != nil {
		return nil, nil, fmt.Errorf("marshal request: %w", err)
	}
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/proof", bytes.NewReader(body)))
	if rec.Code != http.StatusOK {
		return nil, nil, fmt.Errorf("status %d: %s", rec.Code, rec.Body)
	}
	var out struct {
		Proof        []json.Number `json:"proof"`
		PublicSignal []json.Number `json:"publicSignal"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		return nil, nil, fmt.Errorf("decode response %s: %w", rec.Body, err)
	}
	if proof, err = bigInts(out.Proof); err != nil {
		return nil, nil, fmt.Errorf("proof: %w", err)
	}
	if signals, err = bigInts(out.PublicSignal); err != nil {
		return nil, nil, fmt.Errorf("public signal: %w", err)
	}
	return proof, signals, nil
}

func bigInts(ns []json.Number) ([]*big.Int, error) {
	out := make([]*big.Int, len(ns))
	for i, n := range ns {
		v, ok := new(big.Int).SetString(n.String(), 10)
		if !ok {
			return nil, fmt.Errorf("element %d: %q is not a decimal integer", i, n)
		}
		out[i] = v
	}
	return out, nil
}

// AssertProvedWitness checks that signals are exactly assignment's public
// witness, and that proof verifies against them under vk.
func AssertProvedWitness(t *testing.T, assignment frontend.Circuit, vk groth16.VerifyingKey, proof, signals []*big.Int) {
	t.Helper()
	pub, err := frontend.NewWitness(assignment, ecc.BN254.ScalarField(), frontend.PublicOnly())
	if err != nil {
		t.Fatalf("public witness: %v", err)
	}
	want := pub.Vector().(fr.Vector)
	if len(signals) != len(want) {
		t.Fatalf("got %d public signals, want %d", len(signals), len(want))
	}
	for i := range want {
		if signals[i].Cmp(want[i].BigInt(new(big.Int))) != 0 {
			t.Errorf("public signal %d = %s, want %s", i, signals[i], want[i].String())
		}
	}
	if err := groth16.Verify(proofFromRemix(t, proof), vk, publicWitness(t, signals)); err != nil {
		t.Fatalf("returned proof and signals do not verify: %v", err)
	}
}

// AssertStatementLen checks that a handler returned a statement of its
// circuit's statement length.
func AssertStatementLen(t *testing.T, signals []*big.Int, layout statement.Layout) {
	t.Helper()
	if len(signals) != layout.Len {
		t.Errorf("got %d public signals, %s statement length is %d", len(signals), layout.Circuit, layout.Len)
	}
}

// proofFromRemix rebuilds a proof from the handlers' 8-element Remix order:
// A.x, A.y, B.x.A1, B.x.A0, B.y.A1, B.y.A0, C.x, C.y.
func proofFromRemix(t *testing.T, p []*big.Int) groth16.Proof {
	t.Helper()
	if len(p) != 8 {
		t.Fatalf("proof has %d elements, want 8", len(p))
	}
	var proof groth16_bn254.Proof
	proof.Ar.X.SetBigInt(p[0])
	proof.Ar.Y.SetBigInt(p[1])
	proof.Bs.X.A1.SetBigInt(p[2])
	proof.Bs.X.A0.SetBigInt(p[3])
	proof.Bs.Y.A1.SetBigInt(p[4])
	proof.Bs.Y.A0.SetBigInt(p[5])
	proof.Krs.X.SetBigInt(p[6])
	proof.Krs.Y.SetBigInt(p[7])
	return &proof
}

func publicWitness(t *testing.T, signals []*big.Int) witness.Witness {
	t.Helper()
	w, err := witness.New(ecc.BN254.ScalarField())
	if err != nil {
		t.Fatalf("new witness: %v", err)
	}
	values := make(chan any, len(signals))
	for _, s := range signals {
		values <- s
	}
	close(values)
	if err := w.Fill(len(signals), 0, values); err != nil {
		t.Fatalf("fill public witness: %v", err)
	}
	return w
}

// Hash is Poseidon over inputs, the hash every retail circuit uses.
func Hash(t *testing.T, inputs ...*big.Int) *big.Int {
	t.Helper()
	h, err := poseidon.Hash(inputs)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// Note is a spendable input note: leaf 0 of tree 0 of a depth-Depth Merkle
// tree, with its root and tree-bound nullifier.
type Note struct {
	Sk, Pk, Salt, Value, TokenId *big.Int
	Siblings                     []*big.Int
	Root, Nullifier              *big.Int
	// ChangeSalt is the salt the Payment-family circuits require of the
	// change note of a proof spending this note first: Poseidon(sk, nullifier).
	ChangeSalt *big.Int
}

// NewNote builds the note sk owns holding value of tokenId at depth, at
// leaf 0 of tree 0 of vault, whose nullifier names the vault.
func NewNote(t *testing.T, sk, value, tokenId int64, depth int, vault *big.Int) Note {
	t.Helper()
	n := Note{
		Sk:      big.NewInt(sk),
		Salt:    big.NewInt(111),
		Value:   big.NewInt(value),
		TokenId: big.NewInt(tokenId),
	}
	n.Pk = Hash(t, n.Sk)
	n.Root = Commitment(t, n.Pk, n.Salt, n.Value, n.TokenId)
	for i := 0; i < depth; i++ {
		sibling := big.NewInt(int64(200 + i))
		n.Siblings = append(n.Siblings, sibling)
		n.Root = Hash(t, n.Root, sibling) // path index 0: the leaf is always left
	}
	// Poseidon(sk, treeNumber*2^depth + pathIndex) with tree 0, index 0.
	n.Nullifier = Hash(t, n.Sk, big.NewInt(0), vault)
	n.ChangeSalt = Hash(t, n.Sk, n.Nullifier)
	return n
}

// Commitment is a note commitment, Poseidon(pk, salt, value, tokenId).
func Commitment(t *testing.T, pk, salt, value, tokenId *big.Int) *big.Int {
	t.Helper()
	return Hash(t, pk, salt, value, tokenId)
}

// Strings renders values as the decimal strings requests carry.
func Strings(values ...*big.Int) []string {
	out := make([]string, len(values))
	for i, v := range values {
		out[i] = v.String()
	}
	return out
}

// Vault is the vault address the tests bind proofs to. Requests carry it in
// hex, which the witness accepts, so a handler that echoed the request
// field instead of reading its witness would return something else.
var Vault = big.NewInt(0xABCD)

// VaultHex is Vault as a request carries it.
const VaultHex = "0xabcd"

// CiphertextHash is the StCiphertextHash the tests prove for, in hex in
// requests for the same reason as Vault.
var CiphertextHash = big.NewInt(0xC1F7)

// CiphertextHashHex is CiphertextHash as a request carries it.
const CiphertextHashHex = "0xc1f7"
