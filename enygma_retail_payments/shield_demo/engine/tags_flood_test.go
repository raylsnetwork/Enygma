package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"testing"

	tags "github.com/raylsnetwork/enygma_retail_payments/private_tags/src"
	rpcore "github.com/raylsnetwork/enygma_retail_payments/src/core"

	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	ethtypes "github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/ethclient"
)

// gethMaxSubTopics is the most topics go-ethereum takes in one position of an
// eth_getLogs (maxSubTopics in eth/filters/api.go, and the default of its
// --rpc.logquerylimit); it answers "exceed max topics" past it.
const gethMaxSubTopics = 1000

var testChannelRegistry = common.HexToAddress("0x7b3")

// registryRecord is one TagChannelRegistry record.
type registryRecord struct {
	sender         common.Address
	c1, c2, bitmap []byte
}

// channelsNode is a node with a UserRegistry of users users, a
// TagChannelRegistry holding records, each opened in block opened, and
// EnygmaDvp's ChannelPayment events in payments. Like a geth node, it
// refuses an eth_getLogs naming more than gethMaxSubTopics topics in one
// position; refused counts those queries.
type channelsNode struct {
	tip         uint64
	users       int64
	records     []registryRecord
	opened      uint64
	payments    []ethtypes.Log
	channelABI  abi.ABI
	registryABI abi.ABI
	refused     int
}

func (n *channelsNode) ServeHTTP(w http.ResponseWriter, r *http.Request) {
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
	fail := func(msg string) { resp["error"] = map[string]any{"code": -32000, "message": msg} }
	switch req.Method {
	case "eth_blockNumber":
		resp["result"] = hexutil.Uint64(n.tip)
	case "eth_call":
		var call struct {
			To    common.Address `json:"to"`
			Input hexutil.Bytes  `json:"input"`
			Data  hexutil.Bytes  `json:"data"`
		}
		if err := json.Unmarshal(req.Params[0], &call); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		data := append(call.Input, call.Data...)
		var out []byte
		var err error
		switch {
		case call.To == testRegistry && bytes.HasPrefix(data, n.registryABI.Methods["getUserCount"].ID):
			out, err = n.registryABI.Methods["getUserCount"].Outputs.Pack(big.NewInt(n.users))
		case call.To == testChannelRegistry && bytes.HasPrefix(data, n.channelABI.Methods["getChannelCount"].ID):
			out, err = n.channelABI.Methods["getChannelCount"].Outputs.Pack(big.NewInt(int64(len(n.records))))
		case call.To == testChannelRegistry && bytes.HasPrefix(data, n.channelABI.Methods["getChannel"].ID):
			rec := n.records[new(big.Int).SetBytes(data[4:36]).Int64()]
			out, err = n.channelABI.Methods["getChannel"].Outputs.Pack(rec.sender, rec.c1, rec.c2, rec.bitmap)
		default:
			fail("execution reverted")
		}
		if err != nil {
			fail(err.Error())
		} else if out != nil {
			resp["result"] = hexutil.Bytes(out)
		}
	case "eth_getLogs":
		var q struct {
			Address   []common.Address `json:"address"`
			Topics    [][]common.Hash  `json:"topics"`
			FromBlock string           `json:"fromBlock"`
			ToBlock   string           `json:"toBlock"`
		}
		if err := json.Unmarshal(req.Params[0], &q); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if slices.ContainsFunc(q.Topics, func(pos []common.Hash) bool { return len(pos) > gethMaxSubTopics }) {
			n.refused++
			resp["error"] = map[string]any{"code": -32602, "message": "invalid argument 0: exceed max topics"}
			break
		}
		from, _ := hexutil.DecodeUint64(q.FromBlock)
		to, _ := hexutil.DecodeUint64(q.ToBlock)
		logs := []ethtypes.Log{}
		switch {
		case len(q.Address) == 1 && q.Address[0] == testDvp:
			for _, l := range n.payments {
				if l.BlockNumber >= from && l.BlockNumber <= to && matches(l, q.Topics) {
					logs = append(logs, l)
				}
			}
		case len(q.Address) == 1 && q.Address[0] == testChannelRegistry && n.opened >= from && n.opened <= to:
			opened := crypto.Keccak256Hash([]byte("ChannelOpened(uint256,address)"))
			for i, rec := range n.records {
				logs = append(logs, ethtypes.Log{Address: testChannelRegistry, BlockNumber: n.opened,
					Topics: []common.Hash{opened, common.BigToHash(big.NewInt(int64(i))), common.BytesToHash(rec.sender.Bytes())}})
			}
		}
		resp["result"] = logs
	default:
		resp["error"] = map[string]any{"code": -32601, "message": req.Method}
	}
	json.NewEncoder(w).Encode(resp) //nolint:errcheck
}

type discardSink struct{}

func (discardSink) Emit(Event) {}

// Anyone can open tag channels to Bob, and copy a record that is his. Alice
// opens one, a stranger 1,000 more and one copy of Alice's record, all in
// block 2. Bob's wallet had read the chain up to block 3 before it found
// them. His channel scan keeps each shared secret once, 1,001 channels, more
// than a geth node takes topics in one eth_getLogs position, each with block
// 2, where it opened. His tag scan names no tag in its queries, so the node
// answers it, and reads the channels from block 2: it finds the payment Alice
// made him over hers in block 3.
func TestTagScanOutlastsAChannelFlood(t *testing.T) {
	const strangerChannels = 1000
	channelABI, err := loadABIFile(filepath.Join("..", "..", "private_tags", "contracts", "TagChannelRegistry.json"))
	if err != nil {
		t.Fatal(err)
	}
	registryABI, err := loadABIFile(filepath.Join("..", "..", "contracts", "user_registry", "UserRegistry.json"))
	if err != nil {
		t.Fatal(err)
	}
	spend, err := rpcore.NewSpendKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	view, err := rpcore.NewViewKeyPair()
	if err != nil {
		t.Fatal(err)
	}

	node := &channelsNode{tip: 5, users: 3, opened: 2, channelABI: channelABI, registryABI: registryABI}
	var aliceSecret []byte
	for i := 0; i <= strangerChannels; i++ {
		ss, c1, c2, bitmap, err := tags.PrepareChannelSetup(view.EncapsKey, []byte("hi"), nil, tags.PrivacyFull, int(node.users), 2, nil)
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			aliceSecret = ss
		}
		node.records = append(node.records, registryRecord{sender: common.HexToAddress("0xa77ac4e5"), c1: c1, c2: c2, bitmap: bitmap})
	}
	node.records = append(node.records, node.records[0])
	alice := tags.Channel{SharedSecret: aliceSecret, PkSpend: spend.PublicKey}
	paid, payment := pay(t, 3, alice, big.NewInt(25), big.NewInt(424242))
	node.payments = []ethtypes.Log{payment}

	srv := httptest.NewServer(node)
	t.Cleanup(srv.Close)
	client, err := ethclient.Dial(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	bob := &Actor{ID: 2, Name: "Bob", Spend: spend, View: view, tags: tagState{lastBlock: 3}}
	e := &Engine{sink: discardSink{}, actors: []*Actor{{Name: "Issuer"}, {ID: 1, Name: "Sender"}, bob},
		chain: &chain{client: client, dvpAddr: testDvp, vaultAddr: testVault, registryAddr: testRegistry, channelRegistryAddr: testChannelRegistry}}
	ctx := context.Background()

	kept, err := e.scanChannels(ctx, &step{e: e, id: "channels"}, bob)
	if err != nil {
		t.Fatal(err)
	}
	if kept != strangerChannels+1 || len(bob.tags.fresh) != strangerChannels+1 {
		t.Fatalf("Bob kept %d channels of %d records, want %d: each shared secret once", len(bob.tags.fresh), len(node.records), strangerChannels+1)
	}
	for _, ch := range bob.tags.fresh {
		if ch.from != node.opened {
			t.Fatalf("a channel's tag scan starts at block %d, want %d, where it opened", ch.from, node.opened)
		}
	}

	found, _, _, err := e.scanTags(ctx, bob)
	if err != nil {
		t.Fatalf("tag scan with %d channels: %v", len(bob.tags.fresh), err)
	}
	if len(found) != 1 || bob.notes[0].commitment.Cmp(paid) != 0 || node.refused != 0 {
		t.Fatalf("found %d notes, %d queries refused; want Alice's payment and none", len(found), node.refused)
	}
}
