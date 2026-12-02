// Package keygatetest gives the deploy and init tests a node to point at and
// the production key check's settings.
package keygatetest

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// Node is a JSON-RPC endpoint on 127.0.0.1 that answers eth_chainId with its
// chain id and every other method with an error, and records the methods it
// was asked.
type Node struct {
	Host, Port string
	mu         sync.Mutex
	methods    []string
}

// Methods returns the methods the node was asked, in order.
func (n *Node) Methods() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([]string(nil), n.methods...)
}

// Sent reports whether the node was asked to take a transaction.
func (n *Node) Sent() bool {
	for _, m := range n.Methods() {
		if strings.HasPrefix(m, "eth_send") {
			return true
		}
	}
	return false
}

// NewNode starts a Node for chainID, stopped when the test ends.
func NewNode(t *testing.T, chainID int64) *Node {
	t.Helper()
	n := &Node{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		if err := json.Unmarshal(body, &req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		n.mu.Lock()
		n.methods = append(n.methods, req.Method)
		n.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if req.Method == "eth_chainId" {
			fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":"0x%x"}`, req.ID, chainID)
			return
		}
		fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"error":{"code":-32601,"message":"keygatetest: no %s"}}`, req.ID, req.Method)
	}))
	t.Cleanup(srv.Close)
	host, port, err := net.SplitHostPort(strings.TrimPrefix(srv.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	n.Host, n.Port = host, port
	return n
}

// settings are the production key check's environment variables.
var settings = []string{"CEREMONY_SRS", "CEREMONY_PHASE1_SEAL_SHA256", "CEREMONY_PHASE2_SEAL_SHA256", "CEREMONY_RETAIL_PHASE2_SEAL_SHA256"}

// NoSettings clears the production key check's settings for the test.
func NoSettings(t *testing.T) {
	t.Helper()
	for _, s := range settings {
		t.Setenv(s, "")
	}
}

// Settings sets the production key check's settings for the test: an SRS
// beside a Phase 1 seal record that ceremony verify-keys accepts, pinned by
// its digest, and Phase 2 digests. verify-keys then refuses the installed
// keys at the key root's Phase 2 seal record: the repository's development
// keys have none.
func Settings(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	srs := filepath.Join(dir, "phase1.srs")
	if err := os.WriteFile(srs, []byte("not an SRS"), 0o644); err != nil {
		t.Fatal(err)
	}
	srsSum := sha256.Sum256([]byte("not an SRS"))
	record, err := json.Marshal(map[string]any{
		"kind": "srs", "head": strings.Repeat("ab", 32), "contributions": 1,
		"beacon":     map[string]any{"drand_round": 1, "beacon": strings.Repeat("cd", 32)},
		"srs_sha256": hex.EncodeToString(srsSum[:]), "included": []string{"a receipt"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(srs+".json", record, 0o644); err != nil {
		t.Fatal(err)
	}
	recordSum := sha256.Sum256(record)
	t.Setenv("CEREMONY_SRS", srs)
	t.Setenv("CEREMONY_PHASE1_SEAL_SHA256", hex.EncodeToString(recordSum[:]))
	t.Setenv("CEREMONY_PHASE2_SEAL_SHA256", strings.Repeat("11", 32))
	t.Setenv("CEREMONY_RETAIL_PHASE2_SEAL_SHA256", strings.Repeat("22", 32))
}

// KeyRootRefusal is what the production key check's failure ends with when
// verify-keys refuses a key root with no Phase 2 seal record, as Settings
// leads it to.
const KeyRootRefusal = "ceremony-seal.json: no such file or directory"
