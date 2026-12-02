package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"enygma_dvp/gnark_circuits/server/config"

	"enygma_gnark_shared/proverhttp"
)

// crossSitePost is what fetch(url, {method: "POST", mode: "no-cors", body})
// sends from a page on another site: a CORS-safelisted content type, so no
// preflight, and that site's Origin.
func crossSitePost(path, body string) *http.Request {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "text/plain;charset=UTF-8")
	req.Header.Set("Origin", "https://attacker.example")
	return req
}

// TestEveryRouteRefusesCrossSitePosts sends every route a cross-site
// text/plain POST: each answers 415 before its handler reads the body.
func TestEveryRouteRefusesCrossSitePosts(t *testing.T) {
	r := NewServer(&config.Config{})
	routes := r.Routes()
	if len(routes) == 0 {
		t.Fatal("the server has no routes")
	}
	for _, route := range routes {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, crossSitePost(route.Path, "{}"))
		if w.Code != http.StatusUnsupportedMediaType || !strings.Contains(w.Body.String(), proverhttp.NotJSON) {
			t.Errorf("%s: got %d %s, want 415", route.Path, w.Code, w.Body)
		}
	}
}

// TestMerkleStatusIgnoresCrossSitePosts: a cross-site page naming an RPC URL
// and a receipts file gets 415, and the server makes no call to that URL.
func TestMerkleStatusIgnoresCrossSitePosts(t *testing.T) {
	var hits atomic.Int32
	rpc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":"0x"}`))
	}))
	defer rpc.Close()

	// The receipts file must sit under the server's working directory.
	dir, err := os.MkdirTemp(".", "receipts-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	receipts := filepath.Join(dir, "receipts.json")
	if err := os.WriteFile(receipts, []byte(`{"EnygmaDvp":{"contractAddress":"0x00000000000000000000000000000000000000d1"},"Erc20CoinVault":{"contractAddress":"0x00000000000000000000000000000000000000a1"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(map[string]string{"rpcUrl": rpc.URL, "receiptsPath": receipts})
	if err != nil {
		t.Fatal(err)
	}

	r := NewServer(&config.Config{})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, crossSitePost("/util/merkleStatus", string(body)))
	if w.Code != http.StatusUnsupportedMediaType || hits.Load() != 0 {
		t.Errorf("cross-site POST: got %d and %d RPC call(s), want 415 and none", w.Code, hits.Load())
	}

	// The same request as JSON is served, so the refusal above is the gate's.
	w = httptest.NewRecorder()
	r.ServeHTTP(w, jsonRequest("/util/merkleStatus", strings.NewReader(string(body))))
	if w.Code != http.StatusOK || hits.Load() == 0 {
		t.Errorf("JSON POST: got %d %s and %d RPC call(s), want 200 and some", w.Code, w.Body, hits.Load())
	}
}
