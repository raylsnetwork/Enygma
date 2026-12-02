// Package localchaintest serves a stand-in JSON-RPC node on a loopback port,
// for tests of the deploy and init commands' refusals: it answers
// eth_chainId, and eth_getCode from a table, records every method it is
// asked, and answers any other method with an error, so a command that gets
// past its checks fails at its first other call.
package localchaintest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// Node is a stand-in node. Code maps a lower-case 0x address to the code
// eth_getCode returns for it ("0x" for any other).
type Node struct {
	Host, Port string
	ChainID    uint64
	Code       map[string]string

	mu    sync.Mutex
	calls []string
}

// Start serves a Node reporting chainID until the test ends.
func Start(t testing.TB, chainID uint64) *Node {
	t.Helper()
	n := &Node{ChainID: chainID, Code: map[string]string{}}
	srv := httptest.NewServer(http.HandlerFunc(n.serve))
	t.Cleanup(srv.Close)
	host, port, err := net.SplitHostPort(strings.TrimPrefix(srv.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	n.Host, n.Port = host, port
	return n
}

// Calls returns the methods the node was asked, in order.
func (n *Node) Calls() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([]string(nil), n.calls...)
}

// RequireOnly fails the test unless every method the node was asked is in
// allowed: a command refused before it sends anything asks nothing else.
func (n *Node) RequireOnly(t testing.TB, allowed ...string) {
	t.Helper()
	ok := map[string]bool{}
	for _, m := range allowed {
		ok[m] = true
	}
	for _, m := range n.Calls() {
		if !ok[m] {
			t.Fatalf("the node was asked %s (all calls: %v), want only %v", m, n.Calls(), allowed)
		}
	}
}

// serve answers one JSON-RPC request.
func (n *Node) serve(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params []any           `json:"params"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	n.mu.Lock()
	n.calls = append(n.calls, req.Method)
	n.mu.Unlock()
	resp := map[string]any{"jsonrpc": "2.0", "id": req.ID}
	switch req.Method {
	case "eth_chainId":
		resp["result"] = fmt.Sprintf("0x%x", n.ChainID)
	case "eth_getCode":
		code := "0x"
		if len(req.Params) > 0 {
			if addr, ok := req.Params[0].(string); ok {
				if c, found := n.Code[strings.ToLower(addr)]; found {
					code = c
				}
			}
		}
		resp["result"] = code
	default:
		resp["error"] = map[string]any{"code": -32601, "message": "localchaintest does not serve " + req.Method}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

// PointConfig writes to dir/name a copy of the JSON config at src whose
// network names n's host and port and the chain id chainID, every other
// value as src has it (numbers digit for digit), and returns its path.
func (n *Node) PointConfig(t testing.TB, src, dir, name, chainID string) string {
	t.Helper()
	raw, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var cfg map[string]any
	if err := dec.Decode(&cfg); err != nil {
		t.Fatalf("%s: %v", src, err)
	}
	network, ok := cfg["network"].(map[string]any)
	if !ok {
		t.Fatalf("%s has no network object to point at the node", src)
	}
	network["host"], network["port"], network["chain-id"] = n.Host, n.Port, chainID
	out, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, out, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}
