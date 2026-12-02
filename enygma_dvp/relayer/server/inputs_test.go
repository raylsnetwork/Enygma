package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"enygma_dvp/layout"
	"enygma_dvp/relayer/config"

	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/ethclient"
	"github.com/gin-gonic/gin"
	"github.com/iden3/go-iden3-crypto/poseidon"
)

// relayABI is the part of EnygmaDvp's and the vaults' ABIs the relay routes
// call, so these tests need no Hardhat artifacts.
func relayABI(t *testing.T) abi.ABI {
	t.Helper()
	receipt := `{"name":"receipt","type":"tuple","components":[
	  {"name":"proof","type":"tuple","components":[
	    {"name":"a","type":"tuple","components":[{"name":"x","type":"uint256"},{"name":"y","type":"uint256"}]},
	    {"name":"b","type":"tuple","components":[{"name":"x","type":"uint256[2]"},{"name":"y","type":"uint256[2]"}]},
	    {"name":"c","type":"tuple","components":[{"name":"x","type":"uint256"},{"name":"y","type":"uint256"}]}]},
	  {"name":"statement","type":"uint256[]"},
	  {"name":"numberOfInputs","type":"uint256"},
	  {"name":"numberOfOutputs","type":"uint256"}]}`
	fn := func(name string, inputs ...string) string {
		return `{"type":"function","name":"` + name + `","stateMutability":"nonpayable","outputs":[],"inputs":[` + strings.Join(inputs, ",") + `]}`
	}
	u, b := `{"name":"","type":"uint256"}`, `{"name":"","type":"bytes"}`
	a, err := abi.JSON(strings.NewReader(`[
	 {"type":"function","name":"vaultById","stateMutability":"view","inputs":[{"name":"id","type":"uint256"}],"outputs":[{"name":"","type":"address"}]},
	 {"type":"function","name":"rootHistory","stateMutability":"view","inputs":[{"name":"t","type":"uint256"},{"name":"r","type":"uint256"}],"outputs":[{"name":"","type":"bool"}]},
	 {"type":"function","name":"nullifiers","stateMutability":"view","inputs":[{"name":"t","type":"uint256"},{"name":"n","type":"uint256"}],"outputs":[{"name":"","type":"bool"}]},
	 ` + fn("payment", receipt, u, b, b) + `,
	 ` + fn("paymentWithRelayerFee", receipt, u, b, b) + `,
	 ` + fn("paymentWithUsdrFee", receipt, u, b, b, receipt, u, b, b) + `,
	 ` + fn("partialWithdrawWithRelayerFee", `{"name":"","type":"uint256[]"}`, `{"name":"","type":"address"}`, receipt, b, b) + `,
	 ` + fn("swap", receipt, receipt, u, u) + `,
	 ` + fn("exchange", receipt, receipt, u, u) + `
	]`))
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// relayFixture is a handler with every relay route, paid with fee notes under
// fee key Poseidon(424242), on a mockNode that maps every vault id to vault,
// knows every root, has spent no nullifier and mines what it is sent.
type relayFixture struct {
	h     *Handler
	node  *mockNode
	r     *gin.Engine
	url   string // the node's
	vault common.Address
}

func newRelayFixture(t *testing.T) *relayFixture {
	t.Helper()
	a := relayABI(t)
	vault := common.HexToAddress("0x00000000000000000000000000000000000000a1")
	word := func(b []byte) string { return "0x" + common.Bytes2Hex(common.LeftPadBytes(b, 32)) }
	node := &mockNode{callReply: func(data []byte) (string, bool) {
		if len(data) < 4 {
			return "", false
		}
		switch {
		case bytes.Equal(data[:4], a.Methods["vaultById"].ID):
			return word(vault.Bytes()), true
		case bytes.Equal(data[:4], a.Methods["rootHistory"].ID):
			return word([]byte{1}), true
		case bytes.Equal(data[:4], a.Methods["nullifiers"].ID):
			return word([]byte{0}), true
		}
		return "", false
	}}
	srv := node.serve(t)
	t.Cleanup(srv.Close)
	h := newTestHandler(t, srv.URL, 8_000_000)
	h.dvpABI, h.vaultABI, h.erc20VaultABI = a, a, a
	var err error
	if h.feeSpendPubKey, err = poseidon.Hash([]*big.Int{big.NewInt(424242)}); err != nil {
		t.Fatal(err)
	}
	notes := filepath.Join(t.TempDir(), "fee_notes.jsonl")
	h.cfg = &config.Config{MinFee: big.NewInt(0), FeeNotesPath: notes}
	h.feeNotes = newFeeNoteStore(notes)
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.POST("/relay/payment", h.RelayPayment)
	r.POST("/relay/payment_relayer_fee", h.RelayPaymentRelayerFee)
	r.POST("/relay/payment_usdr_fee", h.RelayPaymentUsdrFee)
	r.POST("/relay/partial_withdraw", h.RelayPartialWithdraw)
	r.POST("/relay/swap", h.RelaySwap)
	r.POST("/relay/exchange", h.RelayExchange)
	node.mu.Lock()
	node.calls = nil // dialling may have asked for the chain id
	node.mu.Unlock()
	return &relayFixture{h: h, node: node, r: r, url: srv.URL, vault: vault}
}

func (f *relayFixture) post(path string, v interface{}) *httptest.ResponseRecorder {
	body, _ := json.Marshal(v)
	w := httptest.NewRecorder()
	f.r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body)))
	return w
}

func (f *relayFixture) calls() []string {
	f.node.mu.Lock()
	defer f.node.mu.Unlock()
	return append([]string(nil), f.node.calls...)
}

func (f *relayFixture) sent() int {
	n := 0
	for _, c := range f.calls() {
		if c == "eth_sendRawTransaction" {
			n++
		}
	}
	return n
}

func (f *relayFixture) feeCmt(t *testing.T, salt, fee, tokenId *big.Int) string {
	t.Helper()
	c, err := poseidon.Hash([]*big.Int{f.h.feeSpendPubKey, salt, fee, tokenId})
	if err != nil {
		t.Fatal(err)
	}
	return c.String()
}

var proof8 = [8]string{"1", "2", "3", "4", "5", "6", "7", "8"}

// paymentReceipt is a Payment receipt spending nullifier 5 of tree 0.
func (f *relayFixture) paymentReceipt() ReceiptPayload {
	sig := make([]string, layout.PaymentLen)
	for i := range sig {
		sig[i] = "0"
	}
	sig[layout.PaymentMerkleRootsOffset], sig[layout.PaymentNullifiersOffset] = "1", "5"
	sig[layout.PaymentCommitmentsOutOffset], sig[layout.PaymentCommitmentsOutOffset+1] = "6", "7"
	sig[layout.PaymentContractAddressOffset] = new(big.Int).SetBytes(f.vault.Bytes()).String()
	return ReceiptPayload{Proof: proof8, PublicSignal: sig, NumberOfInputs: 1, NumberOfOutputs: 2}
}

func (f *relayFixture) paymentRequest() RelayPaymentRequest {
	return RelayPaymentRequest{VaultId: "0", Receipt: f.paymentReceipt(), CipherText: capsuleHex, EncTxData: sealedHex}
}

// relayerFeeReceipt is a PaymentRelayerFee receipt with message msg and
// output 0 out0, paying fee 5 to this relayer with salt.
func (f *relayFixture) relayerFeeReceipt(t *testing.T, msg, out0 string, salt *big.Int) ReceiptPayload {
	sig := make([]string, layout.PaymentRelayerFeeLen)
	for i := range sig {
		sig[i] = "0"
	}
	sig[layout.PaymentRelayerFeeMessageOffset] = msg
	sig[layout.PaymentRelayerFeeMerkleRootsOffset], sig[layout.PaymentRelayerFeeNullifiersOffset] = "1", "15"
	sig[layout.PaymentRelayerFeeCommitmentsOutOffset], sig[layout.PaymentRelayerFeeCommitmentsOutOffset+1] = out0, "7"
	sig[layout.PaymentRelayerFeeCommitmentsOutOffset+2] = f.feeCmt(t, salt, big.NewInt(5), big.NewInt(0))
	sig[layout.PaymentRelayerFeeContractAddressOffset] = new(big.Int).SetBytes(f.vault.Bytes()).String()
	sig[layout.PaymentRelayerFeeFeeOffset] = "5"
	return ReceiptPayload{Proof: proof8, PublicSignal: sig, NumberOfInputs: 1, NumberOfOutputs: 3}
}

func (f *relayFixture) relayerFeeRequest(t *testing.T) RelayPaymentRelayerFeeRequest {
	salt := big.NewInt(777)
	return RelayPaymentRelayerFeeRequest{VaultId: "0", Receipt: f.relayerFeeReceipt(t, "0", "6", salt),
		CipherText: capsuleHex, EncTxData: sealedHex, FeeSalt: salt.String(), TokenId: "0"}
}

func (f *relayFixture) partialWithdrawRequest(t *testing.T) RelayPartialWithdrawRequest {
	salt, amount := big.NewInt(777), big.NewInt(10)
	recipient := common.HexToAddress("0x00000000000000000000000000000000000000e5")
	out0, err := poseidon.Hash([]*big.Int{new(big.Int).SetBytes(recipient.Bytes()), big.NewInt(0), amount, big.NewInt(0)})
	if err != nil {
		t.Fatal(err)
	}
	return RelayPartialWithdrawRequest{VaultId: "0", Receipt: f.relayerFeeReceipt(t, "1", out0.String(), salt),
		Recipient: recipient.Hex(), Amount: amount.String(), TokenId: "0", FeeSalt: salt.String(),
		CipherText: capsuleHex, EncTxData: sealedHex}
}

func (f *relayFixture) usdrFeeRequest(t *testing.T) RelayPaymentUsdrFeeRequest {
	salt := big.NewInt(888)
	sig := make([]string, layout.UsdrFeeLen)
	for i := range sig {
		sig[i] = "0"
	}
	sig[layout.UsdrFeeMerkleRootsOffset], sig[layout.UsdrFeeNullifiersOffset] = "1", "25"
	sig[layout.UsdrFeeCommitmentsOutOffset] = f.feeCmt(t, salt, big.NewInt(5), big.NewInt(0))
	sig[layout.UsdrFeeCommitmentsOutOffset+1] = "8"
	sig[layout.UsdrFeeContractAddressOffset] = new(big.Int).SetBytes(f.vault.Bytes()).String()
	sig[layout.UsdrFeeFeeOffset] = "5"
	return RelayPaymentUsdrFeeRequest{VaultId: "0", Receipt: f.paymentReceipt(), CipherText: capsuleHex, EncTxData: sealedHex,
		UsdrVaultId: "1", UsdrReceipt: ReceiptPayload{Proof: proof8, PublicSignal: sig, NumberOfInputs: 1, NumberOfOutputs: 2},
		UsdrCipherText: "0x", UsdrEncTxData: "0x", UsdrFeeSalt: salt.String()}
}

// plus returns the decimal s + d.
func plus(s string, d *big.Int) string {
	n, _ := new(big.Int).SetString(s, 10)
	return n.Add(n, d).String()
}

func TestParseUint_TakesOnlyValuesBelowTheLimit(t *testing.T) {
	limit := big.NewInt(100)
	for _, s := range []string{"0", "99", "007"} {
		if _, err := parseUint("x", s, limit); err != nil {
			t.Errorf("%q: %v", s, err)
		}
	}
	for _, s := range []string{"-1", "100", "101", "", "0x1", "1e3", " 1"} {
		if n, err := parseUint("x", s, limit); err == nil {
			t.Errorf("%q: got %v, want an error", s, n)
		}
	}
}

// Every number a relay request carries is refused past its limit before any
// call to the chain: a vault id at or past 2^256, a proof coordinate at or
// past q, any other number at or past r or below zero. go-ethereum's encoder
// keeps a uint256's low 256 bits, so each of these would be relayed as
// another value than the one the relayer checked, claimed and recorded.
func TestRelayRoutes_RefuseANumberPastItsLimit(t *testing.T) {
	r, q := snarkScalarField, snarkBaseField
	dvpInitiator := func() ReceiptPayload { return receiptOf(layout.DvpInitiatorLen, 1, 1) }
	dvpDestination := func() ReceiptPayload { return receiptOf(layout.DvpDestinationLen, 1, 1) }
	cases := map[string]func(f *relayFixture, t *testing.T) (string, interface{}){
		"payment vaultId 2^256": func(f *relayFixture, t *testing.T) (string, interface{}) {
			req := f.paymentRequest()
			req.VaultId = uint256Limit.String()
			return "/relay/payment", req
		},
		"payment proof[0] q": func(f *relayFixture, t *testing.T) (string, interface{}) {
			req := f.paymentRequest()
			req.Receipt.Proof[0] = q.String()
			return "/relay/payment", req
		},
		"payment nullifier + 2^256": func(f *relayFixture, t *testing.T) (string, interface{}) {
			req := f.paymentRequest()
			req.Receipt.PublicSignal[layout.PaymentNullifiersOffset] = plus("5", uint256Limit)
			return "/relay/payment", req
		},
		"payment tree number + r": func(f *relayFixture, t *testing.T) (string, interface{}) {
			req := f.paymentRequest()
			req.Receipt.PublicSignal[layout.PaymentTreeNumbersOffset] = r.String()
			return "/relay/payment", req
		},
		"relayer fee vaultId 2^256": func(f *relayFixture, t *testing.T) (string, interface{}) {
			req := f.relayerFeeRequest(t)
			req.VaultId = uint256Limit.String()
			return "/relay/payment_relayer_fee", req
		},
		"relayer fee salt - r": func(f *relayFixture, t *testing.T) (string, interface{}) {
			req := f.relayerFeeRequest(t)
			req.FeeSalt = new(big.Int).Sub(big.NewInt(777), r).String()
			return "/relay/payment_relayer_fee", req
		},
		"relayer fee salt + r": func(f *relayFixture, t *testing.T) (string, interface{}) {
			req := f.relayerFeeRequest(t)
			req.FeeSalt = plus(req.FeeSalt, r)
			return "/relay/payment_relayer_fee", req
		},
		"relayer fee tokenId r": func(f *relayFixture, t *testing.T) (string, interface{}) {
			req := f.relayerFeeRequest(t)
			req.TokenId = r.String()
			return "/relay/payment_relayer_fee", req
		},
		"partial withdraw vaultId 2^256": func(f *relayFixture, t *testing.T) (string, interface{}) {
			req := f.partialWithdrawRequest(t)
			req.VaultId = uint256Limit.String()
			return "/relay/partial_withdraw", req
		},
		"partial withdraw amount r": func(f *relayFixture, t *testing.T) (string, interface{}) {
			req := f.partialWithdrawRequest(t)
			req.Amount = r.String()
			return "/relay/partial_withdraw", req
		},
		"partial withdraw tokenId r": func(f *relayFixture, t *testing.T) (string, interface{}) {
			req := f.partialWithdrawRequest(t)
			req.TokenId = r.String()
			return "/relay/partial_withdraw", req
		},
		"partial withdraw salt + r": func(f *relayFixture, t *testing.T) (string, interface{}) {
			req := f.partialWithdrawRequest(t)
			req.FeeSalt = plus(req.FeeSalt, r)
			return "/relay/partial_withdraw", req
		},
		"usdr fee vaultId 2^256": func(f *relayFixture, t *testing.T) (string, interface{}) {
			req := f.usdrFeeRequest(t)
			req.VaultId = uint256Limit.String()
			return "/relay/payment_usdr_fee", req
		},
		"usdr fee usdrVaultId 1 + 2^256": func(f *relayFixture, t *testing.T) (string, interface{}) {
			req := f.usdrFeeRequest(t)
			req.UsdrVaultId = plus("1", uint256Limit)
			return "/relay/payment_usdr_fee", req
		},
		"usdr fee usdrFeeSalt - r": func(f *relayFixture, t *testing.T) (string, interface{}) {
			req := f.usdrFeeRequest(t)
			req.UsdrFeeSalt = new(big.Int).Sub(big.NewInt(888), r).String()
			return "/relay/payment_usdr_fee", req
		},
		"usdr fee usdrFeeSalt + r": func(f *relayFixture, t *testing.T) (string, interface{}) {
			req := f.usdrFeeRequest(t)
			req.UsdrFeeSalt = plus(req.UsdrFeeSalt, r)
			return "/relay/payment_usdr_fee", req
		},
		"swap paymentVaultId 2^256": func(f *relayFixture, t *testing.T) (string, interface{}) {
			return "/relay/swap", RelaySwapRequest{PaymentReceipt: dvpInitiator(), DeliveryReceipt: dvpDestination(),
				PaymentVaultId: uint256Limit.String(), DeliveryVaultId: "1"}
		},
		"swap deliveryVaultId 2^256": func(f *relayFixture, t *testing.T) (string, interface{}) {
			return "/relay/swap", RelaySwapRequest{PaymentReceipt: dvpInitiator(), DeliveryReceipt: dvpDestination(),
				PaymentVaultId: "0", DeliveryVaultId: uint256Limit.String()}
		},
		"exchange vaultId1 2^256": func(f *relayFixture, t *testing.T) (string, interface{}) {
			return "/relay/exchange", RelayExchangeRequest{Receipt1: dvpInitiator(), Receipt2: dvpInitiator(),
				VaultId1: uint256Limit.String(), VaultId2: "1"}
		},
		"exchange vaultId2 2^256": func(f *relayFixture, t *testing.T) (string, interface{}) {
			return "/relay/exchange", RelayExchangeRequest{Receipt1: dvpInitiator(), Receipt2: dvpInitiator(),
				VaultId1: "0", VaultId2: uint256Limit.String()}
		},
	}
	for name, build := range cases {
		t.Run(name, func(t *testing.T) {
			f := newRelayFixture(t)
			route, req := build(f, t)
			if w := f.post(route, req); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "invalid ") {
				t.Fatalf("got %d, want 400 naming the value: %s", w.Code, w.Body.String())
			}
			if calls := f.calls(); len(calls) != 0 {
				t.Fatalf("the relayer called the chain before refusing the request: %v", calls)
			}
		})
	}
}

// While a note's transaction is pending, the same receipt with its nullifier
// or tree number plus 2^256 (the same calldata) is refused, so the relayer
// sends one transaction for it, not one per spelling.
func TestRelayPayment_ANotePendingCannotBeResentInAnotherSpelling(t *testing.T) {
	f := newRelayFixture(t)
	f.node.setUnmined(true)
	f.h.txTimeout = 300 * time.Millisecond

	if w := f.post("/relay/payment", f.paymentRequest()); w.Code != http.StatusAccepted {
		t.Fatalf("first request: got %d, want 202 (sent, still pending): %s", w.Code, w.Body.String())
	}
	if w := f.post("/relay/payment", f.paymentRequest()); w.Code != http.StatusConflict {
		t.Fatalf("the same request while the first is pending: got %d, want 409: %s", w.Code, w.Body.String())
	}
	for name, offset := range map[string]int{"nullifier": layout.PaymentNullifiersOffset, "tree number": layout.PaymentTreeNumbersOffset} {
		req := f.paymentRequest()
		req.Receipt.PublicSignal[offset] = plus(req.Receipt.PublicSignal[offset], uint256Limit)
		if w := f.post("/relay/payment", req); w.Code != http.StatusBadRequest {
			t.Fatalf("%s + 2^256 while the first is pending: got %d, want 400: %s", name, w.Code, w.Body.String())
		}
	}
	if n := f.sent(); n != 1 {
		t.Fatalf("the relayer sent %d transactions for one note, want 1", n)
	}
}

// The capsule routes take a capsule of exactly 1,088 bytes and a sealed note
// of 1 to maxSealedNote bytes, and the USDr fee leg both of those or neither:
// the relayer pays for every byte it publishes, and its fee does not grow with
// them.
func TestCapsuleRoutes_RefuseCiphertextsOfAnotherSize(t *testing.T) {
	hexOf := func(n int) string { return "0x" + strings.Repeat("ee", n) }
	type sizes struct{ capsule, sealed int }
	refused := map[string]sizes{
		"capsule one short":  {capsuleLen - 1, 92},
		"capsule one long":   {capsuleLen + 1, 92},
		"capsule only":       {capsuleLen, 0},
		"sealed only":        {0, 92},
		"neither":            {0, 0},
		"sealed one too big": {capsuleLen, maxSealedNote + 1},
		"60,000 bytes each":  {60_000, 60_000},
	}
	routes := map[string]func(f *relayFixture, t *testing.T, s sizes) (string, interface{}){
		"/relay/payment": func(f *relayFixture, t *testing.T, s sizes) (string, interface{}) {
			req := f.paymentRequest()
			req.CipherText, req.EncTxData = hexOf(s.capsule), hexOf(s.sealed)
			return "/relay/payment", req
		},
		"/relay/payment_relayer_fee": func(f *relayFixture, t *testing.T, s sizes) (string, interface{}) {
			req := f.relayerFeeRequest(t)
			req.CipherText, req.EncTxData = hexOf(s.capsule), hexOf(s.sealed)
			return "/relay/payment_relayer_fee", req
		},
		"/relay/partial_withdraw": func(f *relayFixture, t *testing.T, s sizes) (string, interface{}) {
			req := f.partialWithdrawRequest(t)
			req.CipherText, req.EncTxData = hexOf(s.capsule), hexOf(s.sealed)
			return "/relay/partial_withdraw", req
		},
		"/relay/payment_usdr_fee main leg": func(f *relayFixture, t *testing.T, s sizes) (string, interface{}) {
			req := f.usdrFeeRequest(t)
			req.CipherText, req.EncTxData = hexOf(s.capsule), hexOf(s.sealed)
			return "/relay/payment_usdr_fee", req
		},
		"/relay/payment_usdr_fee usdr leg": func(f *relayFixture, t *testing.T, s sizes) (string, interface{}) {
			req := f.usdrFeeRequest(t)
			req.UsdrCipherText, req.UsdrEncTxData = hexOf(s.capsule), hexOf(s.sealed)
			return "/relay/payment_usdr_fee", req
		},
	}
	for name, build := range routes {
		usdrLeg := strings.HasSuffix(name, "usdr leg")
		for sizeName, s := range refused {
			if usdrLeg && s == (sizes{0, 0}) {
				continue // the USDr leg publishes no note
			}
			t.Run(name+"/"+sizeName, func(t *testing.T) {
				f := newRelayFixture(t)
				route, req := build(f, t, s)
				if w := f.post(route, req); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), " must be ") {
					t.Fatalf("got %d, want 400 naming the size: %s", w.Code, w.Body.String())
				}
				if calls := f.calls(); len(calls) != 0 {
					t.Fatalf("the relayer called the chain before refusing the request: %v", calls)
				}
			})
		}
		accepted := []sizes{{capsuleLen, 92}, {capsuleLen, 1}, {capsuleLen, maxSealedNote}}
		if usdrLeg {
			accepted = append(accepted, sizes{0, 0})
		}
		for _, s := range accepted {
			t.Run(fmt.Sprintf("%s/accepts %d+%d", name, s.capsule, s.sealed), func(t *testing.T) {
				f := newRelayFixture(t)
				route, req := build(f, t, s)
				if w := f.post(route, req); w.Code != http.StatusOK {
					t.Fatalf("got %d, want 200: %s", w.Code, w.Body.String())
				}
			})
		}
	}
}

// rpcKey stands in for the account key a hosted RPC provider puts in its
// endpoint's URL.
const rpcKey = "RPC-PROVIDER-KEY-0123456789"

// A call to the chain node that fails in transport (here the node drops the
// connection) is answered with a fixed message naming the step, at every step
// a relay makes, never with go-ethereum's error, which quotes the RPC URL and
// the provider key in it. (A failed receipt read is not among them:
// bind.WaitMined retries it until the wait times out, answered 202.)
func TestRelayRoutes_AnswerChainFailuresWithoutTheRPCURL(t *testing.T) {
	a := relayABI(t)
	steps := map[string]func(method string, data []byte) bool{
		"vaultById": func(m string, d []byte) bool {
			return m == "eth_call" && len(d) >= 4 && bytes.Equal(d[:4], a.Methods["vaultById"].ID)
		},
		"rootHistory": func(m string, d []byte) bool {
			return m == "eth_call" && len(d) >= 4 && bytes.Equal(d[:4], a.Methods["rootHistory"].ID)
		},
		"nullifiers": func(m string, d []byte) bool {
			return m == "eth_call" && len(d) >= 4 && bytes.Equal(d[:4], a.Methods["nullifiers"].ID)
		},
		"simulate": func(m string, d []byte) bool {
			return m == "eth_call" && len(d) >= 4 && bytes.Equal(d[:4], a.Methods["payment"].ID)
		},
		"submit": func(m string, d []byte) bool { return m == "eth_sendRawTransaction" },
	}
	for name, drop := range steps {
		t.Run(name, func(t *testing.T) {
			f := newRelayFixture(t)
			client, err := ethclient.Dial(f.url + "/v3/" + rpcKey)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(client.Close)
			f.h.client = client
			f.node.drop = drop
			w := f.post("/relay/payment", f.paymentRequest())
			if w.Code < 400 || strings.Contains(w.Body.String(), rpcKey) || !strings.Contains(w.Body.String(), chainUnavailable) {
				t.Fatalf("got %d %s, want a refusal with the fixed message and no RPC URL", w.Code, w.Body.String())
			}
		})
	}
}

// /health answers from one chain check for healthTTL, however many requests
// come in (it needs no key and has no rate limit), and checks again once
// that check is older.
func TestHealth_CallsTheChainOncePerTTL(t *testing.T) {
	var upstream atomic.Int32
	rpcSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req struct {
			ID json.RawMessage `json:"id"`
		}
		_ = json.Unmarshal(body, &req)
		upstream.Add(1)
		out, _ := json.Marshal(map[string]interface{}{"jsonrpc": "2.0", "id": req.ID, "result": "0x1"})
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(out)
	}))
	t.Cleanup(rpcSrv.Close)
	client, err := ethclient.Dial(rpcSrv.URL)
	if err != nil {
		t.Fatal(err)
	}
	h := &Handler{client: client}
	router, err := newRouter(&config.Config{APIKey: "test"}, h)
	if err != nil {
		t.Fatal(err)
	}
	get := func() string {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/health", nil))
		if w.Code != http.StatusOK {
			t.Fatalf("/health: got %d", w.Code)
		}
		return w.Body.String()
	}
	for i := 0; i < 300; i++ {
		if body := get(); !strings.Contains(body, `"chainReachable":true`) {
			t.Fatalf("/health: %s", body)
		}
	}
	if n := upstream.Load(); n != 1 {
		t.Fatalf("300 /health requests made %d calls to the RPC endpoint, want 1", n)
	}
	h.lastHealth.mu.Lock()
	h.lastHealth.checkedAt = time.Now().Add(-healthTTL)
	h.lastHealth.mu.Unlock()
	get()
	if n := upstream.Load(); n != 2 {
		t.Fatalf("a request after the check expired made %d calls in all, want 2", n)
	}
}
