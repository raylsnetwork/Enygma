package server

// transact() must simulate a submission before sending it. These tests run it
// against a mock JSON-RPC node that records which methods were called:
//
//   - a call the node says would revert is refused with errWouldRevert and no
//     transaction is sent (before, the relayer sent it with a fixed 8M gas limit
//     and paid for the revert);
//   - a call that simulates fine is sent, and the simulation ran at the same gas
//     cap the transaction uses, so a pass really means it fits.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/accounts/abi/bind"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/ethclient"
)

type mockNode struct {
	mu       sync.Mutex
	calls    []string
	revert   bool
	failWith string // if set, eth_call fails with this message instead of a revert
	callGas  uint64
	sentGas  uint64
	unmined  bool // if set, eth_getTransactionReceipt reports the tx as not mined yet
	// callReply, if set, answers eth_call for the calldata it recognises
	// (ok=true); anything else gets the default empty result.
	callReply func(data []byte) (result string, ok bool)
	// drop, if set, picks the requests (by method, and calldata for an
	// eth_call) on which the node drops the connection, as an unreachable
	// node would.
	drop func(method string, data []byte) bool
}

func (m *mockNode) setUnmined(v bool) {
	m.mu.Lock()
	m.unmined = v
	m.mu.Unlock()
}

func (m *mockNode) called(method string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, c := range m.calls {
		if c == method {
			return true
		}
	}
	return false
}

func (m *mockNode) serve(t *testing.T) *httptest.Server {
	zero32 := "0x" + strings.Repeat("00", 32)
	header := map[string]interface{}{
		"parentHash": zero32, "sha3Uncles": zero32, "miner": "0x" + strings.Repeat("00", 20),
		"stateRoot": zero32, "transactionsRoot": zero32, "receiptsRoot": zero32,
		"logsBloom": "0x" + strings.Repeat("00", 256), "difficulty": "0x0", "number": "0x1",
		"gasLimit": "0x1c9c380", "gasUsed": "0x0", "timestamp": "0x1", "extraData": "0x",
		"baseFeePerGas": "0x1", "hash": zero32,
	}
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req struct {
			ID     json.RawMessage   `json:"id"`
			Method string            `json:"method"`
			Params []json.RawMessage `json:"params"`
		}
		_ = json.Unmarshal(body, &req)
		m.mu.Lock()
		m.calls = append(m.calls, req.Method)
		m.mu.Unlock()
		if m.drop != nil {
			var data []byte
			if req.Method == "eth_call" && len(req.Params) > 0 {
				var msg struct {
					Data  string `json:"data"`
					Input string `json:"input"`
				}
				_ = json.Unmarshal(req.Params[0], &msg)
				data = common.FromHex(msg.Input + msg.Data)
			}
			if m.drop(req.Method, data) {
				if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
					_ = conn.Close()
				}
				return
			}
		}

		reply := func(result interface{}) {
			out, _ := json.Marshal(map[string]interface{}{"jsonrpc": "2.0", "id": req.ID, "result": result})
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(out)
		}
		fail := func(msg string) {
			out, _ := json.Marshal(map[string]interface{}{"jsonrpc": "2.0", "id": req.ID,
				"error": map[string]interface{}{"code": 3, "message": msg}})
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(out)
		}

		switch req.Method {
		case "eth_chainId":
			reply("0x539")
		case "eth_call":
			var msg struct {
				Gas   string `json:"gas"`
				Data  string `json:"data"`
				Input string `json:"input"`
			}
			_ = json.Unmarshal(req.Params[0], &msg)
			if m.callReply != nil {
				data := msg.Input
				if data == "" {
					data = msg.Data
				}
				if res, ok := m.callReply(common.FromHex(data)); ok {
					reply(res)
					return
				}
			}
			m.mu.Lock()
			m.callGas = new(big.Int).SetBytes(common.FromHex(msg.Gas)).Uint64()
			m.mu.Unlock()
			if m.failWith != "" {
				fail(m.failWith)
				return
			}
			if m.revert {
				fail("execution reverted: InvalidProof()")
				return
			}
			reply("0x")
		case "eth_getTransactionCount":
			reply("0x0")
		case "eth_gasPrice", "eth_maxPriorityFeePerGas":
			reply("0x1")
		case "eth_getBlockByNumber":
			reply(header)
		case "eth_sendRawTransaction":
			var raw string
			_ = json.Unmarshal(req.Params[0], &raw)
			var tx types.Transaction
			if err := tx.UnmarshalBinary(common.FromHex(raw)); err != nil {
				fail("bad tx: " + err.Error())
				return
			}
			m.mu.Lock()
			m.sentGas = tx.Gas()
			m.mu.Unlock()
			reply(tx.Hash().Hex())
		case "eth_getTransactionReceipt":
			m.mu.Lock()
			unmined := m.unmined
			m.mu.Unlock()
			if unmined {
				reply(nil)
				return
			}
			reply(map[string]interface{}{
				"transactionHash": zero32, "transactionIndex": "0x0", "blockHash": zero32, "blockNumber": "0x2",
				"cumulativeGasUsed": "0x5208", "gasUsed": "0x5208", "status": "0x1",
				"logs": []interface{}{}, "logsBloom": "0x" + strings.Repeat("00", 256), "type": "0x2",
				"effectiveGasPrice": "0x1", "contractAddress": nil,
			})
		default:
			fail("mock node: unsupported method " + req.Method)
		}
	}))
}

func newTestHandler(t *testing.T, url string, maxGas uint64) *Handler {
	t.Helper()
	client, err := ethclient.Dial(url)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	key, err := crypto.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	auth, err := bind.NewKeyedTransactorWithChainID(key, big.NewInt(1337))
	if err != nil {
		t.Fatal(err)
	}
	auth.GasLimit = maxGas
	dvpABI, err := abi.JSON(strings.NewReader(`[{"type":"function","name":"ping","inputs":[],"outputs":[],"stateMutability":"nonpayable"}]`))
	if err != nil {
		t.Fatal(err)
	}
	return &Handler{dvpABI: dvpABI, dvpAddr: common.HexToAddress("0x00000000000000000000000000000000000000d1"), auth: auth, client: client}
}

func TestTransact_DoesNotSendACallThatWouldRevert(t *testing.T) {
	node := &mockNode{revert: true}
	srv := node.serve(t)
	defer srv.Close()
	h := newTestHandler(t, srv.URL, 8_000_000)

	_, err := h.transact(httptest.NewRecorder(), "ping")
	var wr *errWouldRevert
	if !errors.As(err, &wr) {
		t.Fatalf("expected errWouldRevert, got: %v", err)
	}
	if node.called("eth_sendRawTransaction") {
		t.Fatal("VULNERABLE: the relayer sent a transaction that the node's simulation said would revert")
	}
}

func TestTransact_SendsAPassingCallAndSimulatesAtTheGasCap(t *testing.T) {
	node := &mockNode{}
	srv := node.serve(t)
	defer srv.Close()
	h := newTestHandler(t, srv.URL, 8_000_000)

	if _, err := h.transact(httptest.NewRecorder(), "ping"); err != nil {
		t.Fatalf("transact: %v", err)
	}
	if !node.called("eth_sendRawTransaction") {
		t.Fatal("a call that simulates fine was not sent")
	}
	if node.callGas != 8_000_000 {
		t.Fatalf("simulation ran with gas %d, want the cap 8000000", node.callGas)
	}
	if node.sentGas != 8_000_000 {
		t.Fatalf("sent gas limit = %d, want the cap 8000000", node.sentGas)
	}
}

func TestTransact_RunningOutOfGasInTheSimulationIsRefused(t *testing.T) {
	node := &mockNode{failWith: "out of gas"}
	srv := node.serve(t)
	defer srv.Close()
	h := newTestHandler(t, srv.URL, 8_000_000)

	_, err := h.transact(httptest.NewRecorder(), "ping")
	var wr *errWouldRevert
	if !errors.As(err, &wr) {
		t.Fatalf("expected errWouldRevert, got: %v", err)
	}
	if node.called("eth_sendRawTransaction") {
		t.Fatal("sent a transaction whose simulation ran out of gas")
	}
}

func TestTransact_NodeFailureIsNotReportedAsARevert(t *testing.T) {
	// An unreachable node is the relayer's problem (500), not the caller's (422).
	node := &mockNode{}
	srv := node.serve(t)
	h := newTestHandler(t, srv.URL, 8_000_000)
	srv.Close()

	_, err := h.transact(httptest.NewRecorder(), "ping")
	if err == nil {
		t.Fatal("expected an error")
	}
	var wr *errWouldRevert
	if errors.As(err, &wr) {
		t.Fatalf("a transport failure was reported as a revert: %v", err)
	}
}

// rpcErr is a minimal go-ethereum rpc.Error.
type rpcErr struct {
	code int
	msg  string
}

func (e rpcErr) Error() string  { return e.msg }
func (e rpcErr) ErrorCode() int { return e.code }

// timeoutErr is a net.Error whose text mentions a revert.
type timeoutErr struct{}

func (timeoutErr) Error() string   { return "request timed out; upstream said: execution reverted" }
func (timeoutErr) Timeout() bool   { return true }
func (timeoutErr) Temporary() bool { return true }

var _ net.Error = timeoutErr{}

func TestIsRevertError(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"rpc code 3 with a message that has no revert wording", rpcErr{3, "call failed"}, true},
		{"geth style message", errors.New("execution reverted: InvalidProof()"), true},
		{"hardhat style message", errors.New("VM Exception while processing transaction: reverted with custom error 'X()'"), true},
		{"wrapped rpc code 3", fmt.Errorf("simulate: %w", rpcErr{3, "boom"}), true},
		{"other rpc code without revert wording", rpcErr{-32000, "nonce too low"}, false},
		{"connection refused", errors.New("dial tcp 127.0.0.1:8545: connect: connection refused"), false},
		{"network error whose text mentions a revert", timeoutErr{}, false},
	}
	for _, c := range cases {
		if got := isRevertError(c.err); got != c.want {
			t.Errorf("%s: isRevertError = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestTransact_StuckTransactionTimesOutAndKeepsClaims(t *testing.T) {
	// A transaction that is never mined must not hold the relayer forever: transact
	// returns errTxPending after txTimeout, releasing txMu, and the request's
	// nullifier claims stay held until the transaction is finally mined.
	node := &mockNode{unmined: true}
	srv := node.serve(t)
	defer srv.Close()
	h := newTestHandler(t, srv.URL, 8_000_000)
	h.txTimeout = 300 * time.Millisecond

	start := time.Now()
	_, err := h.transact(httptest.NewRecorder(), "ping")
	var pending *errTxPending
	if !errors.As(err, &pending) {
		t.Fatalf("expected errTxPending, got: %v", err)
	}
	if waited := time.Since(start); waited > 5*time.Second {
		t.Fatalf("transact waited %v for a stuck transaction", waited)
	}
	if !h.txMu.TryLock() {
		t.Fatal("txMu still held after the timeout")
	}
	h.txMu.Unlock()

	key := "vault:0:42"
	h.inFlight.Store(key, struct{}{})
	h.settleClaims([]string{key}, err)
	time.Sleep(200 * time.Millisecond)
	if _, held := h.inFlight.Load(key); !held {
		t.Fatal("claim released while the transaction is still pending")
	}

	node.setUnmined(false) // the transaction lands
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, held := h.inFlight.Load(key); !held {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("claim not released after the transaction was mined")
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func TestSettleClaims_ReleasesImmediatelyWhenNotPending(t *testing.T) {
	h := &Handler{}
	for _, err := range []error{nil, errors.New("boom"), &errWouldRevert{cause: errors.New("x")}} {
		h.inFlight.Store("k", struct{}{})
		h.settleClaims([]string{"k"}, err)
		if _, held := h.inFlight.Load("k"); held {
			t.Fatalf("claim still held after err=%v", err)
		}
	}
}
