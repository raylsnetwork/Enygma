package server

// After the relayer's own transaction reverts, its answer says whether the
// notes it spends are now spent: anyone can send a copy of the relayer's
// pending transaction, and a copy that lands first settles the payment.

import (
	"bytes"
	"encoding/json"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/ethclient"
	"github.com/gin-gonic/gin"
)

// nullifierNode answers the vault's nullifiers(tree, nullifier) with
// whether spent holds "<tree>:<nullifier>", and counts the calls.
func nullifierNode(t *testing.T, spent map[string]bool, calls *int) *ethclient.Client {
	t.Helper()
	sel := crypto.Keccak256([]byte("nullifiers(uint256,uint256)"))[:4]
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req struct {
			ID     json.RawMessage   `json:"id"`
			Method string            `json:"method"`
			Params []json.RawMessage `json:"params"`
		}
		_ = json.Unmarshal(body, &req)
		var call struct {
			Input hexutil.Bytes `json:"input"`
		}
		if req.Method != "eth_call" || json.Unmarshal(req.Params[0], &call) != nil || len(call.Input) != 68 || !bytes.HasPrefix(call.Input, sel) {
			http.Error(w, "unexpected request", http.StatusBadRequest)
			return
		}
		*calls++
		tree, nf := new(big.Int).SetBytes(call.Input[4:36]), new(big.Int).SetBytes(call.Input[36:68])
		var out byte
		if spent[tree.String()+":"+nf.String()] {
			out = 1
		}
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"jsonrpc": "2.0", "id": req.ID,
			"result": hexutil.Bytes(common.LeftPadBytes([]byte{out}, 32))})
	}))
	t.Cleanup(srv.Close)
	client, err := ethclient.Dial(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func TestNoteOfClaim_ReadsBackANullifierKey(t *testing.T) {
	vault := common.HexToAddress("0x00000000000000000000000000000000000000a1")
	tree, nf := big.NewInt(3), new(big.Int).Lsh(big.NewInt(1), 250)
	gotVault, gotTree, gotNf, ok := noteOfClaim(nullifierKey(vault, tree, nf))
	if !ok || gotVault != vault || gotTree.Cmp(tree) != 0 || gotNf.Cmp(nf) != 0 {
		t.Fatalf("noteOfClaim(nullifierKey(…)) = %s, %v, %v, %v", gotVault.Hex(), gotTree, gotNf, ok)
	}
	for _, other := range []string{tagKey([32]byte{1}), channelKey([]byte{1}), "nf:vault:0:42", "tag:" + vault.Hex() + ":0:42"} {
		if _, _, _, ok := noteOfClaim(other); ok {
			t.Fatalf("noteOfClaim read %q as a note", other)
		}
	}
}

func TestAnswerReverted_SaysWhenAnotherTransactionSpentTheNotes(t *testing.T) {
	vaultABI, err := loadABIFromFile("../../contracts/abis/Erc20CoinVault.json")
	if err != nil {
		t.Fatal(err)
	}
	erc20 := common.HexToAddress("0x00000000000000000000000000000000000000a1")
	usdr := common.HexToAddress("0x00000000000000000000000000000000000000b2")
	keys := []string{nullifierKey(erc20, big.NewInt(0), big.NewInt(55)), nullifierKey(usdr, big.NewInt(0), big.NewInt(66))}
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name  string
		spent map[string]bool
		want  string
	}{
		{"none spent", map[string]bool{}, `{"error":"transaction reverted on-chain"}`},
		{"main note spent", map[string]bool{"0:55": true}, "another transaction spent 1 of the 2 notes it spends first; if that was a copy of this one, the payment settled"},
		{"both spent", map[string]bool{"0:55": true, "0:66": true}, "another transaction spent 2 of the 2 notes"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			h := &Handler{client: nullifierNode(t, tc.spent, &calls), vaultABI: vaultABI}
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			h.answerReverted(c, keys)
			if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), tc.want) {
				t.Fatalf("answer %d %s; want 400 with %q", w.Code, w.Body.String(), tc.want)
			}
			if calls != len(keys) {
				t.Fatalf("read %d nullifiers, want %d", calls, len(keys))
			}
		})
	}
}

// On /relay/payment and /relay/partial_withdraw, a copy of the relayer's
// transaction lands first: the relayer's own transaction reverts, and its
// answer says the note is spent.
func TestRelay_RevertedAfterACopyLandedSaysTheNoteIsSpent(t *testing.T) {
	for path, body := range map[string]func(*feeFixture, *testing.T) interface{}{
		"/relay/payment": func(f *feeFixture, _ *testing.T) interface{} {
			return paymentRequest(paymentSignal(f.vaultAddr))
		},
		"/relay/partial_withdraw": func(f *feeFixture, t *testing.T) interface{} {
			return f.partialWithdrawRequest(t, big.NewInt(31))
		},
	} {
		t.Run(path, func(t *testing.T) {
			f := newFeeFixture(t, filepath.Join(t.TempDir(), "fee_notes.jsonl"))
			f.node.copyLandsFirst = true
			w := postJSON(f.r, path, body(f, t))
			if want := "another transaction spent 1 of the 1 notes it spends first"; w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), want) {
				t.Fatalf("got %d %s; want 400 with %q", w.Code, w.Body.String(), want)
			}
		})
	}
}
