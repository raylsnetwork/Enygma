package server

// The relay routes over the relayer's production wiring (NewHandler) against
// a mock JSON-RPC node: the gas limit a transfer is signed with, and the fee
// route's refusal while the relayer charges.

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"enygma_payments/layout"
	"enygma_payments/relayer/config"
	enygma "enygma_payments/relayer/contracts"
	"enygma_payments/relayer/gas"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/math"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/ethclient"
)

// mockNode answers what bind.Transact and bind.WaitMined ask, answers
// TotalRegisteredBanks() with registered (or an error when registered is
// nil), and records the transactions it is sent.
type mockNode struct {
	mu         sync.Mutex
	estimate   uint64
	registered *big.Int
	estimated  int
	sent       []*types.Transaction
}

func (n *mockNode) serve(t *testing.T) string {
	t.Helper()
	zero32 := "0x" + strings.Repeat("00", 32)
	header := map[string]any{
		"parentHash": zero32, "sha3Uncles": zero32, "miner": "0x" + strings.Repeat("00", 20),
		"stateRoot": zero32, "transactionsRoot": zero32, "receiptsRoot": zero32,
		"logsBloom": "0x" + strings.Repeat("00", 256), "difficulty": "0x0", "number": "0x1",
		"gasLimit": "0x1c9c380", "gasUsed": "0x0", "timestamp": "0x1", "extraData": "0x",
		"baseFeePerGas": "0x1", "hash": zero32,
	}
	totalRegistered := common.Bytes2Hex(crypto.Keccak256([]byte("TotalRegisteredBanks()"))[:4])
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req struct {
			ID     json.RawMessage   `json:"id"`
			Method string            `json:"method"`
			Params []json.RawMessage `json:"params"`
		}
		_ = json.Unmarshal(body, &req)
		out := map[string]any{"jsonrpc": "2.0", "id": req.ID}
		fail := func(msg string) { out["error"] = map[string]any{"code": -32000, "message": msg} }
		n.mu.Lock()
		switch req.Method {
		case "eth_chainId":
			out["result"] = "0x539"
		case "eth_getCode":
			out["result"] = "0x60006000"
		case "eth_estimateGas":
			n.estimated++
			out["result"] = "0x" + new(big.Int).SetUint64(n.estimate).Text(16)
		case "eth_call":
			var call struct {
				Input string `json:"input"`
				Data  string `json:"data"`
			}
			_ = json.Unmarshal(req.Params[0], &call)
			input := call.Input + call.Data
			switch {
			case !strings.HasPrefix(strings.TrimPrefix(input, "0x"), totalRegistered):
				fail("mock node: unexpected eth_call " + input)
			case n.registered == nil:
				fail("mock node: eth_call failed")
			default:
				out["result"] = "0x" + common.Bytes2Hex(math.U256Bytes(new(big.Int).Set(n.registered)))
			}
		case "eth_getTransactionCount":
			out["result"] = "0x0"
		case "eth_gasPrice", "eth_maxPriorityFeePerGas":
			out["result"] = "0x1"
		case "eth_getBlockByNumber":
			out["result"] = header
		case "eth_sendRawTransaction":
			var raw string
			_ = json.Unmarshal(req.Params[0], &raw)
			tx := new(types.Transaction)
			if err := tx.UnmarshalBinary(common.FromHex(raw)); err != nil {
				t.Errorf("bad raw tx: %v", err)
			}
			n.sent = append(n.sent, tx)
			out["result"] = tx.Hash().Hex()
		case "eth_getTransactionReceipt":
			out["result"] = map[string]any{
				"transactionHash": zero32, "transactionIndex": "0x0", "blockHash": zero32, "blockNumber": "0x2",
				"cumulativeGasUsed": "0x5208", "gasUsed": "0x5208", "status": "0x1",
				"logs": []any{}, "logsBloom": "0x" + strings.Repeat("00", 256), "type": "0x2",
				"effectiveGasPrice": "0x1", "contractAddress": nil,
			}
		default:
			fail("mock node: unsupported method " + req.Method)
		}
		n.mu.Unlock()
		data, _ := json.Marshal(out)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(data)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

const mockNodeAPIKey = "bank-a-token"

// mockNodeRouter is the relayer as NewHandler wires it, with
// RELAYER_GAS_LIMIT at its default of 0, pointed at node.
func mockNodeRouter(t *testing.T, node *mockNode, verifyFeeSlot bool) http.Handler {
	t.Helper()
	key, err := crypto.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		RPCURL:               node.serve(t),
		ChainID:              big.NewInt(1337),
		RelayerPrivateKeyHex: common.Bytes2Hex(crypto.FromECDSA(key)),
		APIKeys:              map[string]string{mockNodeAPIKey: "bank-a"},
		ContractAddr:         "0x00000000000000000000000000000000000000E1",
		VerifyFeeSlot:        verifyFeeSlot,
	}
	h, err := NewHandler(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return NewWithHandler(cfg.APIKeys, h)
}

func postJSON(t *testing.T, router http.Handler, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(data))
	req.Header.Set("Authorization", "Bearer "+mockNodeAPIKey)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w
}

func mockSignal(n int) []string {
	s := make([]string, n)
	for i := range s {
		s[i] = big.NewInt(int64(1000 + i)).String()
	}
	return s
}

func mockPairs() [][]string {
	out := make([][]string, maxParticipants)
	for i := range out {
		out[i] = []string{"0", "1"}
	}
	return out
}

var mockProof = [8]string{"1", "2", "3", "4", "5", "6", "7", "8"}

func mockTransferBody() RelayTransferRequest {
	return RelayTransferRequest{
		Proof: mockProof, PublicSignal: mockSignal(layout.TransferLen), Commitments: mockPairs(),
		UsdrProof: mockProof, UsdrPublicSignal: mockSignal(layout.UsdrLen), UsdrCommitments: mockPairs(),
		KIndex: []int64{1, 2, 3, 4, 5, 6},
	}
}

func mockTransferFeeBody() RelayTransferFeeRequest {
	return RelayTransferFeeRequest{
		Proof: mockProof, PublicSignal: mockSignal(layout.TransferFeeLen), Commitments: mockPairs(),
		KIndex: []int64{1, 2, 3, 4, 5, 6},
	}
}

// TestRelay_SignsWithEpochRollHeadroom: both routes sign with the node's
// estimate plus the epoch-roll headroom for the registry's size, which covers
// what the same transfer needs on the next epoch's first block. 451,112 is a
// transfer's estimate later in an epoch at 7 accounts, measured on Hardhat
// with mock verifiers; it needs 1,073,280 on the next epoch's first block.
func TestRelay_SignsWithEpochRollHeadroom(t *testing.T) {
	const estimate, registered, neededAfterRoll = 451_112, 7, 1_073_280
	for _, tc := range []struct {
		path string
		body any
	}{
		{"/relay/transfer", mockTransferBody()},
		{"/relay/transfer_fee", mockTransferFeeBody()},
	} {
		t.Run(tc.path, func(t *testing.T) {
			node := &mockNode{estimate: estimate, registered: big.NewInt(registered)}
			w := postJSON(t, mockNodeRouter(t, node, false), tc.path, tc.body)
			if w.Code != http.StatusOK {
				t.Fatalf("relay: got %d %s", w.Code, w.Body)
			}
			node.mu.Lock()
			defer node.mu.Unlock()
			if node.estimated != 1 || len(node.sent) != 1 {
				t.Fatalf("got %d estimates and %d transactions, want one of each", node.estimated, len(node.sent))
			}
			got := node.sent[0].Gas()
			if want := gas.Limit(estimate, registered); got != want {
				t.Fatalf("signed with gas limit %d, want %d: the estimate %d plus the epoch-roll headroom for %d accounts", got, want, estimate, registered)
			}
			if got < neededAfterRoll {
				t.Fatalf("signed with gas limit %d, below the %d the transfer needs after an epoch roll", got, neededAfterRoll)
			}
		})
	}
}

// TestRelay_RegistryCountPastUint64StopsAtTheCap: a registered-account count
// too large for a uint64 gives the per-transaction cap, not the count's low
// 64 bits.
func TestRelay_RegistryCountPastUint64StopsAtTheCap(t *testing.T) {
	registered := new(big.Int).Add(new(big.Int).Lsh(big.NewInt(1), 64), big.NewInt(7))
	node := &mockNode{estimate: 451_112, registered: registered}
	w := postJSON(t, mockNodeRouter(t, node, false), "/relay/transfer", mockTransferBody())
	if w.Code != http.StatusOK {
		t.Fatalf("relay: got %d %s", w.Code, w.Body)
	}
	node.mu.Lock()
	defer node.mu.Unlock()
	if len(node.sent) != 1 || node.sent[0].Gas() != gas.TxCap {
		t.Fatalf("sent %d transaction(s); want one with gas limit %d", len(node.sent), gas.TxCap)
	}
}

// TestHeadroomBackend_RegistryReadFailureFailsTheEstimate: when the registry
// size cannot be read, the estimate fails, so nothing is signed with a limit
// that has no headroom.
func TestHeadroomBackend_RegistryReadFailureFailsTheEstimate(t *testing.T) {
	node := &mockNode{estimate: 451_112}
	client, err := ethclient.Dial(node.serve(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	addr := common.HexToAddress("0x00000000000000000000000000000000000000E1")
	registry, err := enygma.NewEnygmaCaller(addr, client)
	if err != nil {
		t.Fatal(err)
	}
	b := headroomBackend{ContractBackend: client, registry: registry}
	if got, err := b.EstimateGas(context.Background(), ethereum.CallMsg{To: &addr}); err == nil {
		t.Fatalf("EstimateGas = %d with no error, want the registry read's error", got)
	}
}

// TestRelayTransferFee_RefusedWhileTheRelayerCharges: transferWithFee pays the
// relayer nothing, so a relayer that charges (VerifyFeeSlot) answers 402 and
// signs nothing, as /relay/transfer does for a transfer that does not pay it.
// A relayer that does not charge still relays it.
func TestRelayTransferFee_RefusedWhileTheRelayerCharges(t *testing.T) {
	node := &mockNode{estimate: 1_000_000, registered: big.NewInt(7)}
	w := postJSON(t, mockNodeRouter(t, node, true), "/relay/transfer_fee", mockTransferFeeBody())
	node.mu.Lock()
	sent, estimated := len(node.sent), node.estimated
	node.mu.Unlock()
	if w.Code != http.StatusPaymentRequired || sent != 0 || estimated != 0 {
		t.Fatalf("charging relayer: got %d %s, %d estimate(s) and %d transaction(s); want 402 and nothing sent", w.Code, w.Body, estimated, sent)
	}

	node = &mockNode{estimate: 1_000_000, registered: big.NewInt(7)}
	w = postJSON(t, mockNodeRouter(t, node, false), "/relay/transfer_fee", mockTransferFeeBody())
	node.mu.Lock()
	defer node.mu.Unlock()
	if w.Code != http.StatusOK || len(node.sent) != 1 {
		t.Fatalf("relayer that does not charge: got %d %s and %d transaction(s); want 200 and one", w.Code, w.Body, len(node.sent))
	}
}
