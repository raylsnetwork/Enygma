package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"enygma_payments/layout"
	"enygma_payments/relayer/config"
	enygma "enygma_payments/relayer/contracts"

	"github.com/ethereum/go-ethereum/accounts/abi/bind"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/ethclient"
)

// rpcKey stands in for the account key a hosted RPC provider puts in its
// endpoint's URL.
const rpcKey = "RPC-PROVIDER-KEY-0123456789"

const upstreamTestAPIKey = "bank-a-token"

// upstreamRouter is the relayer's production wiring (the abigen binding over
// an ethclient, gas estimated by the node) pointed at rpcURL.
func upstreamRouter(t *testing.T, rpcURL string, verifyFeeSlot bool) http.Handler {
	t.Helper()
	client, err := ethclient.Dial(rpcURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	key, err := crypto.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	auth, err := bind.NewKeyedTransactorWithChainID(key, big.NewInt(1337))
	if err != nil {
		t.Fatal(err)
	}
	auth.Value = big.NewInt(0)
	cfg := &config.Config{ChainID: big.NewInt(1337), APIKeys: map[string]string{upstreamTestAPIKey: "bank-a"}, VerifyFeeSlot: verifyFeeSlot}
	const contractAddr = "0x00000000000000000000000000000000000000E1"
	instance, err := enygma.NewEnygma(common.HexToAddress(contractAddr), client)
	if err != nil {
		t.Fatal(err)
	}
	return NewWithHandler(cfg.APIKeys, newHandlerDeps(cfg, contractAddr, auth, client, instance))
}

func upstreamPost(t *testing.T, router http.Handler, path string, body interface{}) *httptest.ResponseRecorder {
	t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(data))
	req.Header.Set("Authorization", "Bearer "+upstreamTestAPIKey)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w
}

func upstreamSignal(n int) []string {
	s := make([]string, n)
	for i := range s {
		s[i] = big.NewInt(int64(1000 + i)).String()
	}
	return s
}

func upstreamPairs() [][]string {
	out := make([][]string, maxParticipants)
	for i := range out {
		out[i] = []string{"0", "1"}
	}
	return out
}

func upstreamTransfer() RelayTransferRequest {
	return RelayTransferRequest{
		Proof: proofOf8, PublicSignal: upstreamSignal(layout.TransferLen), Commitments: upstreamPairs(),
		UsdrProof: proofOf8, UsdrPublicSignal: upstreamSignal(layout.UsdrLen), UsdrCommitments: upstreamPairs(),
		KIndex: []int64{1, 2, 3, 4, 5, 6},
	}
}

func upstreamTransferFee() RelayTransferFeeRequest {
	return RelayTransferFeeRequest{Proof: proofOf8, PublicSignal: upstreamSignal(layout.TransferFeeLen),
		Commitments: upstreamPairs(), KIndex: []int64{1, 2, 3, 4, 5, 6}}
}

var proofOf8 = [8]string{"1", "2", "3", "4", "5", "6", "7", "8"}

// A relay whose call to the chain node fails in transport (here nothing
// listens at the RPC URL) is answered with a fixed message, never with
// go-ethereum's error, which quotes the RPC URL and the provider key in it.
func TestRelayRoutes_AnswerChainFailuresWithoutTheRPCURL(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	rpcURL := "http://" + ln.Addr().String() + "/v3/" + rpcKey
	_ = ln.Close() // nothing listens here now: the node is unreachable

	withRandomness := upstreamTransfer()
	withRandomness.UsdrFeeRandomness = "7"
	for _, tc := range []struct {
		name          string
		verifyFeeSlot bool
		path          string
		body          interface{}
		status        int
	}{
		{"transfer fee slot lookup", true, "/relay/transfer", withRandomness, http.StatusBadGateway},
		{"transfer submit", false, "/relay/transfer", upstreamTransfer(), http.StatusInternalServerError},
		{"transfer_fee submit", false, "/relay/transfer_fee", upstreamTransferFee(), http.StatusInternalServerError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := upstreamPost(t, upstreamRouter(t, rpcURL, tc.verifyFeeSlot), tc.path, tc.body)
			if w.Code != tc.status || strings.Contains(w.Body.String(), rpcKey) || !strings.Contains(w.Body.String(), chainUnavailable) {
				t.Fatalf("got %d %s, want %d with the fixed message and no RPC URL", w.Code, w.Body.String(), tc.status)
			}
		})
	}
}

// A submission the node's gas estimate says would revert is answered with the
// revert's reason: it is the request's fault, and quotes no URL.
func TestRelayRoutes_AnswerARevertWithItsReason(t *testing.T) {
	const reason = "execution reverted: InvalidProof()"
	node := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		_ = json.Unmarshal(body, &req)
		resp := map[string]interface{}{"jsonrpc": "2.0", "id": req.ID}
		switch req.Method {
		case "eth_chainId":
			resp["result"] = "0x539"
		case "eth_getTransactionCount", "eth_gasPrice", "eth_maxPriorityFeePerGas":
			resp["result"] = "0x1"
		case "eth_getBlockByNumber":
			zero32 := "0x" + strings.Repeat("00", 32)
			resp["result"] = map[string]interface{}{
				"parentHash": zero32, "sha3Uncles": zero32, "miner": "0x" + strings.Repeat("00", 20),
				"stateRoot": zero32, "transactionsRoot": zero32, "receiptsRoot": zero32,
				"logsBloom": "0x" + strings.Repeat("00", 256), "difficulty": "0x0", "number": "0x1",
				"gasLimit": "0x1c9c380", "gasUsed": "0x0", "timestamp": "0x1", "extraData": "0x",
				"baseFeePerGas": "0x1", "hash": zero32,
			}
		case "eth_getCode":
			resp["result"] = "0x60006000"
		default: // eth_estimateGas
			resp["error"] = map[string]interface{}{"code": 3, "message": reason, "data": "0x"}
		}
		out, _ := json.Marshal(resp)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(out)
	}))
	t.Cleanup(node.Close)
	for path, body := range map[string]interface{}{"/relay/transfer": upstreamTransfer(), "/relay/transfer_fee": upstreamTransferFee()} {
		w := upstreamPost(t, upstreamRouter(t, node.URL, false), path, body)
		if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), reason) {
			t.Fatalf("%s: got %d %s, want 500 with the revert's reason", path, w.Code, w.Body.String())
		}
	}
}

type codedErr struct {
	msg  string
	code int
}

func (e codedErr) Error() string  { return e.msg }
func (e codedErr) ErrorCode() int { return e.code }

type netTimeout struct{}

func (netTimeout) Error() string   { return "request timed out; upstream said: execution reverted" }
func (netTimeout) Timeout() bool   { return true }
func (netTimeout) Temporary() bool { return true }

func TestIsRevertError(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"execution error code 3", codedErr{"custom error 0x1234", 3}, true},
		{"a node that says so in its message", errors.New("VM Exception while processing transaction: reverted"), true},
		{"a network error, whatever its text", netTimeout{}, false},
		{"a refused connection", errors.New(`Post "http://node/v3/key": dial tcp: connection refused`), false},
		{"another JSON-RPC error", codedErr{"header not found", -32000}, false},
	} {
		if got := isRevertError(tc.err); got != tc.want {
			t.Errorf("%s: isRevertError = %v, want %v", tc.name, got, tc.want)
		}
	}
}
