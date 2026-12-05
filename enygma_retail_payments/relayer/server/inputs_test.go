package server

import (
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

	"enygma_retail_payments/layout"
	"enygma_retail_payments/relayer/config"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/ethclient"
)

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
	salt := big.NewInt(777)
	cases := map[string]func(f *feeFixture, t *testing.T) (string, interface{}){
		"payment vaultId 2^256": func(f *feeFixture, t *testing.T) (string, interface{}) {
			req := paymentRequest(paymentSignal(f.vaultAddr))
			req.VaultId = uint256Limit.String()
			return "/relay/payment", req
		},
		"payment proof[0] q": func(f *feeFixture, t *testing.T) (string, interface{}) {
			req := paymentRequest(paymentSignal(f.vaultAddr))
			req.Proof[0] = q.String()
			return "/relay/payment", req
		},
		"payment nullifier + 2^256": func(f *feeFixture, t *testing.T) (string, interface{}) {
			sig := paymentSignal(f.vaultAddr)
			sig[layout.PaymentNullifiersOffset] = plus(sig[layout.PaymentNullifiersOffset], uint256Limit)
			return "/relay/payment", paymentRequest(sig)
		},
		"payment nullifier + r": func(f *feeFixture, t *testing.T) (string, interface{}) {
			sig := paymentSignal(f.vaultAddr)
			sig[layout.PaymentNullifiersOffset] = plus(sig[layout.PaymentNullifiersOffset], r)
			return "/relay/payment", paymentRequest(sig)
		},
		"payment tree number - 1": func(f *feeFixture, t *testing.T) (string, interface{}) {
			sig := paymentSignal(f.vaultAddr)
			sig[layout.PaymentTreeNumbersOffset] = "-1"
			return "/relay/payment", paymentRequest(sig)
		},
		"relayer fee salt - r": func(f *feeFixture, t *testing.T) (string, interface{}) {
			req := f.relayerFeeRequest(t, "0", big.NewInt(6), salt)
			req.FeeSalt = new(big.Int).Sub(salt, r).String()
			return "/relay/payment_relayer_fee", req
		},
		"relayer fee salt + r": func(f *feeFixture, t *testing.T) (string, interface{}) {
			req := f.relayerFeeRequest(t, "0", big.NewInt(6), salt)
			req.FeeSalt = plus(req.FeeSalt, r)
			return "/relay/payment_relayer_fee", req
		},
		"relayer fee tokenId r": func(f *feeFixture, t *testing.T) (string, interface{}) {
			req := f.relayerFeeRequest(t, "0", big.NewInt(6), salt)
			req.TokenId = r.String()
			return "/relay/payment_relayer_fee", req
		},
		"relayer fee vaultId 2^256": func(f *feeFixture, t *testing.T) (string, interface{}) {
			req := f.relayerFeeRequest(t, "0", big.NewInt(6), salt)
			req.VaultId = uint256Limit.String()
			return "/relay/payment_relayer_fee", req
		},
		"relayer fee proof[7] q": func(f *feeFixture, t *testing.T) (string, interface{}) {
			req := f.relayerFeeRequest(t, "0", big.NewInt(6), salt)
			req.Proof[7] = q.String()
			return "/relay/payment_relayer_fee", req
		},
		"relayer fee nullifier + 2^256": func(f *feeFixture, t *testing.T) (string, interface{}) {
			req := f.relayerFeeRequest(t, "0", big.NewInt(6), salt)
			req.PublicSignal[layout.PaymentRelayerFeeNullifiersOffset] = plus(req.PublicSignal[layout.PaymentRelayerFeeNullifiersOffset], uint256Limit)
			return "/relay/payment_relayer_fee", req
		},
		"channel relayer fee salt - r": func(f *feeFixture, t *testing.T) (string, interface{}) {
			req := f.channelRelayerFeeRequest(t, salt)
			req.FeeSalt = new(big.Int).Sub(salt, r).String()
			return "/relay/channel_payment_relayer_fee", req
		},
		"partial withdraw amount r": func(f *feeFixture, t *testing.T) (string, interface{}) {
			req := f.partialWithdrawRequest(t, salt)
			req.Amount = r.String()
			return "/relay/partial_withdraw", req
		},
		"usdr fee usdrVaultId 4 + 2^256": func(f *feeFixture, t *testing.T) (string, interface{}) {
			req := f.usdrFeeRequest(t, salt)
			req.UsdrVaultId = plus(req.UsdrVaultId, uint256Limit)
			return "/relay/payment_usdr_fee", req
		},
		"usdr fee vaultId 2^256": func(f *feeFixture, t *testing.T) (string, interface{}) {
			req := f.usdrFeeRequest(t, salt)
			req.VaultId = uint256Limit.String()
			return "/relay/payment_usdr_fee", req
		},
		"usdr fee usdrProof[0] q": func(f *feeFixture, t *testing.T) (string, interface{}) {
			req := f.usdrFeeRequest(t, salt)
			req.UsdrProof[0] = q.String()
			return "/relay/payment_usdr_fee", req
		},
		"usdr fee usdr nullifier + 2^256": func(f *feeFixture, t *testing.T) (string, interface{}) {
			req := f.usdrFeeRequest(t, salt)
			req.UsdrPublicSignal[layout.UsdrFeeNullifiersOffset] = plus(req.UsdrPublicSignal[layout.UsdrFeeNullifiersOffset], uint256Limit)
			return "/relay/payment_usdr_fee", req
		},
		"usdr fee usdrFeeSalt + r": func(f *feeFixture, t *testing.T) (string, interface{}) {
			req := f.usdrFeeRequest(t, salt)
			req.UsdrFeeSalt = plus(req.UsdrFeeSalt, r)
			return "/relay/payment_usdr_fee", req
		},
		"channel usdr fee usdrFeeSalt - r": func(f *feeFixture, t *testing.T) (string, interface{}) {
			req := f.channelUsdrFeeRequest(t, salt)
			req.UsdrFeeSalt = new(big.Int).Sub(salt, r).String()
			return "/relay/channel_payment_usdr_fee", req
		},
	}
	for name, build := range cases {
		t.Run(name, func(t *testing.T) {
			f := newFeeFixture(t, filepath.Join(t.TempDir(), "fee_notes.jsonl"))
			route, req := build(f, t)
			if w := postJSON(f.r, route, req); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "invalid ") {
				t.Fatalf("got %d, want 400 naming the value: %s", w.Code, w.Body.String())
			}
			if len(f.node.calls) != 0 {
				t.Fatalf("the relayer called the chain before refusing the request: %v", f.node.calls)
			}
		})
	}
}

// While a note's transaction is pending, the same note written with its
// nullifier or tree number plus 2^256 (the same calldata) is refused, so the
// relayer sends one transaction for it, not one per spelling.
func TestRelayPayment_ANotePendingCannotBeResentInAnotherSpelling(t *testing.T) {
	f := newFeeFixture(t, filepath.Join(t.TempDir(), "fee_notes.jsonl"))
	f.node.pending = true
	saved := txTimeout
	txTimeout = 300 * time.Millisecond
	t.Cleanup(func() { txTimeout = saved })

	first := paymentSignal(f.vaultAddr)
	if w := postJSON(f.r, "/relay/payment", paymentRequest(first)); w.Code != http.StatusAccepted {
		t.Fatalf("first request: got %d, want 202 (sent, still pending): %s", w.Code, w.Body.String())
	}
	if w := postJSON(f.r, "/relay/payment", paymentRequest(first)); w.Code != http.StatusConflict {
		t.Fatalf("the same request while the first is pending: got %d, want 409: %s", w.Code, w.Body.String())
	}
	for name, offset := range map[string]int{"nullifier": layout.PaymentNullifiersOffset, "tree number": layout.PaymentTreeNumbersOffset} {
		sig := paymentSignal(f.vaultAddr)
		sig[offset] = plus(sig[offset], uint256Limit)
		if w := postJSON(f.r, "/relay/payment", paymentRequest(sig)); w.Code != http.StatusBadRequest {
			t.Fatalf("%s + 2^256 while the first is pending: got %d, want 400: %s", name, w.Code, w.Body.String())
		}
	}
	if f.node.sentCount != 1 {
		t.Fatalf("the relayer sent %d transactions for one note, want 1", f.node.sentCount)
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
		"120,000-byte note":  {capsuleLen, 120_000},
	}
	routes := map[string]func(f *feeFixture, t *testing.T, s sizes) (string, interface{}){
		"/relay/payment": func(f *feeFixture, t *testing.T, s sizes) (string, interface{}) {
			req := paymentRequest(paymentSignal(f.vaultAddr))
			req.CipherText, req.EncTxData = hexOf(s.capsule), hexOf(s.sealed)
			return "/relay/payment", req
		},
		"/relay/payment_relayer_fee": func(f *feeFixture, t *testing.T, s sizes) (string, interface{}) {
			req := f.relayerFeeRequest(t, "0", big.NewInt(6), big.NewInt(42))
			req.CipherText, req.EncTxData = hexOf(s.capsule), hexOf(s.sealed)
			return "/relay/payment_relayer_fee", req
		},
		"/relay/partial_withdraw": func(f *feeFixture, t *testing.T, s sizes) (string, interface{}) {
			req := f.partialWithdrawRequest(t, big.NewInt(42))
			req.CipherText, req.EncTxData = hexOf(s.capsule), hexOf(s.sealed)
			return "/relay/partial_withdraw", req
		},
		"/relay/payment_usdr_fee main leg": func(f *feeFixture, t *testing.T, s sizes) (string, interface{}) {
			req := f.usdrFeeRequest(t, big.NewInt(42))
			req.CipherText, req.EncTxData = hexOf(s.capsule), hexOf(s.sealed)
			return "/relay/payment_usdr_fee", req
		},
		"/relay/payment_usdr_fee usdr leg": func(f *feeFixture, t *testing.T, s sizes) (string, interface{}) {
			req := f.usdrFeeRequest(t, big.NewInt(42))
			req.UsdrCipherText, req.UsdrEncTxData = hexOf(s.capsule), hexOf(s.sealed)
			return "/relay/payment_usdr_fee", req
		},
		"/relay/channel_payment_usdr_fee usdr leg": func(f *feeFixture, t *testing.T, s sizes) (string, interface{}) {
			req := f.channelUsdrFeeRequest(t, big.NewInt(42))
			req.UsdrCipherText, req.UsdrEncTxData = hexOf(s.capsule), hexOf(s.sealed)
			return "/relay/channel_payment_usdr_fee", req
		},
	}
	for name, build := range routes {
		usdrLeg := strings.HasSuffix(name, "usdr leg")
		for sizeName, s := range refused {
			if usdrLeg && s == (sizes{0, 0}) {
				continue // the USDr leg publishes no note
			}
			t.Run(name+"/"+sizeName, func(t *testing.T) {
				f := newFeeFixture(t, filepath.Join(t.TempDir(), "fee_notes.jsonl"))
				route, req := build(f, t, s)
				if w := postJSON(f.r, route, req); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), " must be ") {
					t.Fatalf("got %d, want 400 naming the size: %s", w.Code, w.Body.String())
				}
				if len(f.node.calls) != 0 {
					t.Fatalf("the relayer called the chain before refusing the request: %v", f.node.calls)
				}
			})
		}
		accepted := []sizes{{capsuleLen, 92}, {capsuleLen, 1}, {capsuleLen, maxSealedNote}}
		if usdrLeg {
			accepted = append(accepted, sizes{0, 0})
		}
		for _, s := range accepted {
			t.Run(fmt.Sprintf("%s/accepts %d+%d", name, s.capsule, s.sealed), func(t *testing.T) {
				f := newFeeFixture(t, filepath.Join(t.TempDir(), "fee_notes.jsonl"))
				route, req := build(f, t, s)
				if w := postJSON(f.r, route, req); w.Code != http.StatusOK {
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
// connection) is answered with a fixed message naming the step, on every
// route and at every step, never with go-ethereum's error, which quotes the
// RPC URL and the provider key in it. (A failed receipt read is not among
// them: bind.WaitMined retries it until the wait times out, answered 202.)
func TestRelayRoutes_AnswerChainFailuresWithoutTheRPCURL(t *testing.T) {
	type tc struct {
		route  string
		step   string
		status int
	}
	cases := []tc{
		{"/relay/payment", "vaultById", http.StatusInternalServerError},
		{"/relay/payment", "rootHistory", http.StatusInternalServerError},
		{"/relay/payment", "nullifiers", http.StatusInternalServerError},
		{"/relay/payment", "simulate", http.StatusInternalServerError},
		{"/relay/payment", "eth_sendRawTransaction", http.StatusInternalServerError},
		{"/relay/payment_relayer_fee", "nullifiers", http.StatusInternalServerError},
		{"/relay/payment_usdr_fee", "rootHistory", http.StatusInternalServerError},
		{"/relay/partial_withdraw", "eth_sendRawTransaction", http.StatusInternalServerError},
		{"/relay/tag", "eth_sendRawTransaction", http.StatusInternalServerError},
		{"/relay/channel", "eth_sendRawTransaction", http.StatusInternalServerError},
	}
	for _, c := range cases {
		t.Run(c.route+" at "+c.step, func(t *testing.T) {
			f := newFeeFixture(t, filepath.Join(t.TempDir(), "fee_notes.jsonl"))
			client, err := ethclient.Dial(f.url + "/v3/" + rpcKey)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(client.Close)
			f.h.client = client
			addRegistryRoutes(t, f)
			f.node.dropOn = c.step

			var req interface{}
			switch c.route {
			case "/relay/payment":
				req = paymentRequest(paymentSignal(f.vaultAddr))
			case "/relay/payment_relayer_fee":
				req = f.relayerFeeRequest(t, "0", big.NewInt(6), big.NewInt(42))
			case "/relay/payment_usdr_fee":
				req = f.usdrFeeRequest(t, big.NewInt(42))
			case "/relay/partial_withdraw":
				req = f.partialWithdrawRequest(t, big.NewInt(42))
			case "/relay/tag":
				req = RelayTagRequest{Tag: "0x" + strings.Repeat("ab", 32), Ctxt: "0x01"}
			case "/relay/channel":
				req = RelayChannelRequest{C1: capsuleHex, C2: "0x01", Bitmap: "0x01"}
			}
			w := postJSON(f.r, c.route, req)
			if w.Code != c.status || strings.Contains(w.Body.String(), rpcKey) || !strings.Contains(w.Body.String(), chainUnavailable) {
				t.Fatalf("got %d %s, want %d with the fixed message and no RPC URL", w.Code, w.Body.String(), c.status)
			}
		})
	}
}

// addRegistryRoutes gives f's handler a tag and a channel registry and routes
// /relay/tag and /relay/channel to it.
func addRegistryRoutes(t *testing.T, f *feeFixture) {
	t.Helper()
	tagABI, err := loadABIFromFile("../../private_tags/contracts/TagRegistry.json")
	if err != nil {
		t.Fatal(err)
	}
	chanABI, err := loadABIFromFile("../../private_tags/contracts/TagChannelRegistry.json")
	if err != nil {
		t.Fatal(err)
	}
	f.h.tagRegistryAddr, f.h.tagRegistryABI = common.HexToAddress("0x00000000000000000000000000000000000000c3"), tagABI
	f.h.tagChannelRegistryAddr, f.h.tagChannelRegistryABI = common.HexToAddress("0x00000000000000000000000000000000000000c4"), chanABI
	registryAuth := *f.h.auth
	registryAuth.GasPrice = big.NewInt(1)
	f.h.registryAuth = &registryAuth
	reservation := new(big.Int).SetUint64(registryAuth.GasLimit)
	f.h.registryBudget = newRegistrySpendBudget(filepath.Join(t.TempDir(), "registry_spend.jsonl"),
		new(big.Int).Mul(new(big.Int).Set(reservation), big.NewInt(100)), reservation)
	f.r.POST("/relay/tag", f.h.RelayTag)
	f.r.POST("/relay/channel", f.h.RelayChannel)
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
