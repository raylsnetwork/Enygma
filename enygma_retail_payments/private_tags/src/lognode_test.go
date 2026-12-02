package tags

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/ethclient"
)

// gethMaxSubTopics is the most topics go-ethereum takes in one position of an
// eth_getLogs (maxSubTopics in eth/filters/api.go, and the default of its
// --rpc.logquerylimit); it answers "exceed max topics" past it.
const gethMaxSubTopics = 1000

// logNode answers eth_blockNumber with head, eth_getLogs with the logs in
// logs whose address, topics and block fall in the query, and eth_call with
// call (an error if call is nil). Like a geth node it refuses an eth_getLogs
// naming more than gethMaxSubTopics topics in one position, and with maxSpan
// set it refuses one spanning more than maxSpan blocks, as hosted providers
// do. queries records every eth_getLogs it was asked, refused or not.
type logNode struct {
	head    uint64
	logs    []types.Log
	maxSpan uint64
	call    func(data []byte) ([]byte, error)
	queries []nodeQuery
}

// nodeQuery is one eth_getLogs a logNode was asked.
type nodeQuery struct {
	from, to uint64
	topics   [][]common.Hash
	refused  bool
}

func (n *logNode) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID     json.RawMessage   `json:"id"`
		Method string            `json:"method"`
		Params []json.RawMessage `json:"params"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	resp := map[string]any{"jsonrpc": "2.0", "id": req.ID}
	fail := func(code int, msg string) { resp["error"] = map[string]any{"code": code, "message": msg} }
	switch req.Method {
	case "eth_blockNumber":
		resp["result"] = hexutil.Uint64(n.head)
	case "eth_call":
		var call struct {
			Input hexutil.Bytes `json:"input"`
			Data  hexutil.Bytes `json:"data"`
		}
		if err := json.Unmarshal(req.Params[0], &call); err != nil || n.call == nil {
			fail(-32000, "execution reverted")
			break
		}
		out, err := n.call(append(call.Input, call.Data...))
		if err != nil {
			fail(-32000, err.Error())
			break
		}
		resp["result"] = hexutil.Bytes(out)
	case "eth_getLogs":
		var q struct {
			Address   []common.Address `json:"address"`
			Topics    [][]common.Hash  `json:"topics"`
			FromBlock hexutil.Uint64   `json:"fromBlock"`
			ToBlock   hexutil.Uint64   `json:"toBlock"`
		}
		if err := json.Unmarshal(req.Params[0], &q); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		from, to := uint64(q.FromBlock), uint64(q.ToBlock)
		query := nodeQuery{from: from, to: to, topics: q.Topics}
		for _, pos := range q.Topics {
			if len(pos) > gethMaxSubTopics {
				query.refused = true
				fail(-32602, "invalid argument 0: exceed max topics")
			}
		}
		if !query.refused && n.maxSpan > 0 && to-from+1 > n.maxSpan {
			query.refused = true
			fail(-32005, fmt.Sprintf("query spans blocks %d to %d, over the %d-block limit", from, to, n.maxSpan))
		}
		n.queries = append(n.queries, query)
		if query.refused {
			break
		}
		logs := []types.Log{}
		for _, l := range n.logs {
			if l.BlockNumber < from || l.BlockNumber > to || !slices.Contains(q.Address, l.Address) {
				continue
			}
			match := true
			for i, want := range q.Topics {
				if len(want) > 0 && (i >= len(l.Topics) || !slices.Contains(want, l.Topics[i])) {
					match = false
				}
			}
			if match {
				logs = append(logs, l)
			}
		}
		resp["result"] = logs
	default:
		fail(-32601, req.Method)
	}
	json.NewEncoder(w).Encode(resp) //nolint:errcheck
}

// dial serves n and returns a client of it.
func (n *logNode) dial(t *testing.T) *ethclient.Client {
	t.Helper()
	srv := httptest.NewServer(n)
	t.Cleanup(srv.Close)
	client, err := ethclient.Dial(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	return client
}
