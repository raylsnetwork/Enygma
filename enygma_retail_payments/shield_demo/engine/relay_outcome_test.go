package engine

// send settles a payment from the vault, not from the relayer's answer: a
// copy of the relayer's transaction can land first (EnygmaDvp.payment takes
// the receipt from anyone), the relayer can give up waiting (202) for a
// transaction mined later, or its answer can be lost. These tests play
// send's real code against a fake prover, a fake relayer and a fake node
// whose vault answers nullifiers() and receipts.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"enygma_retail_payments/layout"
	tags "github.com/raylsnetwork/enygma_retail_payments/private_tags/src"
	rpcore "github.com/raylsnetwork/enygma_retail_payments/src/core"

	"github.com/ethereum/go-ethereum/accounts/abi/bind"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	ethtypes "github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/ethclient"
)

// paymentProver answers POST /proof/payment as the gnark server does, with
// the request's public signals in the Payment statement's order and a
// placeholder proof: nothing on this path verifies the proof. onProof, if
// set, runs once per request the prover answers, after validating it.
func paymentProver(t *testing.T, onProof ...func()) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Message         string   `json:"stMessage"`
			TreeNumbers     []string `json:"stTreeNumbers"`
			MerkleRoots     []string `json:"stMerkleRoots"`
			Nullifiers      []string `json:"stNullifiers"`
			CommitmentsOut  []string `json:"stCommitmentsOut"`
			ContractAddress string   `json:"stContractAddress"`
			CiphertextHash  string   `json:"stCiphertextHash"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.Nullifiers) != 1 || len(req.CommitmentsOut) != 2 {
			http.Error(w, "this prover takes a 1-input, 2-output Payment request", http.StatusBadRequest)
			return
		}
		signal := make([]string, layout.PaymentLen)
		signal[layout.PaymentMessageOffset] = req.Message
		signal[layout.PaymentTreeNumbersOffset] = req.TreeNumbers[0]
		signal[layout.PaymentMerkleRootsOffset] = req.MerkleRoots[0]
		signal[layout.PaymentNullifiersOffset] = req.Nullifiers[0]
		signal[layout.PaymentCommitmentsOutOffset] = req.CommitmentsOut[0]
		signal[layout.PaymentCommitmentsOutOffset+1] = req.CommitmentsOut[1]
		signal[layout.PaymentContractAddressOffset] = req.ContractAddress
		signal[layout.PaymentCiphertextHashOffset] = req.CiphertextHash
		if len(onProof) > 0 {
			onProof[0]()
		}
		fmt.Fprintf(w, `{"proof":[1,2,3,4,5,6,7,8],"publicSignal":[%s]}`, strings.Join(signal, ","))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// vaultNode is a fakeNode whose vault also answers isValidRoot (true),
// nullifiers (from spent) and transaction receipts (from receipts; none
// while a transaction is unmined). onReceipt, if set, runs before each
// receipt query is answered.
type vaultNode struct {
	*fakeNode
	spent     map[string]bool
	receipts  map[common.Hash]*ethtypes.Receipt
	onReceipt func(common.Hash)
}

var (
	isValidRootSel = crypto.Keccak256([]byte("isValidRoot(uint256,uint256)"))[:4]
	nullifiersSel  = crypto.Keccak256([]byte("nullifiers(uint256,uint256)"))[:4]
)

func nfKey(tree, nf *big.Int) string { return tree.String() + ":" + nf.String() }

func (v *vaultNode) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	var req struct {
		ID     json.RawMessage   `json:"id"`
		Method string            `json:"method"`
		Params []json.RawMessage `json:"params"`
	}
	answer := func(result any) {
		json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result}) //nolint:errcheck
	}
	if json.Unmarshal(body, &req) == nil {
		switch req.Method {
		case "eth_call":
			var call struct {
				Input hexutil.Bytes `json:"input"`
				Data  hexutil.Bytes `json:"data"`
			}
			if json.Unmarshal(req.Params[0], &call) == nil {
				data := append(call.Input, call.Data...)
				switch {
				case bytes.HasPrefix(data, isValidRootSel):
					answer(hexutil.Bytes(common.LeftPadBytes([]byte{1}, 32)))
					return
				case bytes.HasPrefix(data, nullifiersSel) && len(data) == 68:
					tree, nf := new(big.Int).SetBytes(data[4:36]), new(big.Int).SetBytes(data[36:68])
					var out byte
					if v.spent[nfKey(tree, nf)] {
						out = 1
					}
					answer(hexutil.Bytes(common.LeftPadBytes([]byte{out}, 32)))
					return
				}
			}
		case "eth_getTransactionReceipt":
			var h common.Hash
			if json.Unmarshal(req.Params[0], &h) == nil {
				if v.onReceipt != nil {
					v.onReceipt(h)
				}
				if rc := v.receipts[h]; rc != nil {
					answer(rc)
				} else {
					answer(nil)
				}
				return
			}
		}
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	v.fakeNode.ServeHTTP(w, r)
}

// settle puts the Payment statement stmt on chain as transaction tx in the
// block after the tip: its nullifier spent, its two outputs inserted as the
// vault's next leaves, and a receipt logging their Commitment events.
func (v *vaultNode) settle(t *testing.T, stmt []string, tx common.Hash) {
	t.Helper()
	field := func(i int) *big.Int {
		n, ok := new(big.Int).SetString(stmt[i], 10)
		if !ok {
			t.Fatalf("statement signal %d is %q", i, stmt[i])
		}
		return n
	}
	v.spent[nfKey(field(layout.PaymentTreeNumbersOffset), field(layout.PaymentNullifiersOffset))] = true
	v.tip++
	var logs []*ethtypes.Log
	for i := range 2 {
		out := field(layout.PaymentCommitmentsOutOffset + i)
		v.leaves = append(v.leaves, leafInserted(0, len(v.leaves), out, v.tip, tx))
		logs = append(logs, &ethtypes.Log{Address: testVault, BlockNumber: v.tip, TxHash: tx,
			Topics: []common.Hash{commitmentTopic, common.BigToHash(erc20VaultId), common.BigToHash(out)}})
	}
	v.receipts[tx] = &ethtypes.Receipt{Status: ethtypes.ReceiptStatusSuccessful, CumulativeGasUsed: 1, Logs: logs,
		TxHash: tx, GasUsed: 250_000, BlockNumber: new(big.Int).SetUint64(v.tip), EffectiveGasPrice: big.NewInt(1)}
}

// relayAnswer is the fake relayer's handling of one payment request: given
// the request's statement it writes the relayer's answer.
type relayAnswer func(w http.ResponseWriter, stmt []string)

// answerError writes the relayer's error answer msg with status.
func answerError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]string{"error": msg}) //nolint:errcheck
}

// relayFixture is Alice, holding one note of 100 (leaf 0 of the vault's
// tree 0), and Bob, on a node whose vault holds that leaf, with an engine
// whose relayer answers each payment request with the next of answers.
type relayFixture struct {
	e          *Engine
	alice, bob *Actor
	node       *vaultNode
	held       *note
	requests   int
}

func newRelayFixture(t *testing.T, answers ...relayAnswer) *relayFixture {
	t.Helper()
	vaultABI, err := loadABI("../..", "Erc20CoinVault")
	if err != nil {
		t.Fatal(err)
	}
	newActor := func(id int, name string) *Actor {
		spend, err := rpcore.NewSpendKeyPair()
		if err != nil {
			t.Fatal(err)
		}
		view, err := rpcore.NewViewKeyPair()
		if err != nil {
			t.Fatal(err)
		}
		return &Actor{ID: id, Name: name, Spend: spend, View: view}
	}
	f := &relayFixture{alice: newActor(1, "Alice"), bob: newActor(2, "Bob")}
	salt := big.NewInt(777)
	commitment, err := rpcore.Erc20CommitmentV2(f.alice.Spend.PublicKey, salt, big.NewInt(100), tokenId)
	if err != nil {
		t.Fatal(err)
	}
	f.held = &note{commitment: commitment, salt: salt, amount: big.NewInt(100)}
	f.alice.notes = purse{f.held}
	f.node = &vaultNode{fakeNode: &fakeNode{tip: 3, leaves: []ethtypes.Log{leafInserted(0, 0, commitment, 2, txHash(0))}},
		spent: map[string]bool{}, receipts: map[common.Hash]*ethtypes.Receipt{}}
	nodeSrv := httptest.NewServer(f.node)
	t.Cleanup(nodeSrv.Close)
	client, err := ethclient.Dial(nodeSrv.URL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	relaySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			PublicSignal []string `json:"publicSignal"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.PublicSignal) != layout.PaymentLen || f.requests >= len(answers) {
			answerError(w, http.StatusBadRequest, "unexpected relay request")
			return
		}
		f.requests++
		answers[f.requests-1](w, req.PublicSignal)
	}))
	t.Cleanup(relaySrv.Close)
	f.e = &Engine{
		cfg: Config{GnarkURL: paymentProver(t).URL}, sink: discardSink{}, gate: newGate(),
		relayer: &relayer{baseURL: relaySrv.URL, apiKey: "k"},
		actors:  []*Actor{{Name: "Issuer"}, f.alice, f.bob},
		chain: &chain{client: client, deployBlock: 1, depth: merkleDepth, dvpAddr: testDvp, vaultAddr: testVault,
			vault: bind.NewBoundContract(testVault, vaultABI, client, client, client)},
	}
	return f
}

// pay is Alice paying Bob amount through send.
func (f *relayFixture) pay(amount int64) (*sent, error) {
	return f.e.send(context.Background(), &step{e: f.e, id: "test"}, f.alice, f.bob, big.NewInt(amount), false)
}

// copyLandsFirst is a relayer whose transaction loses to a copy of it: the
// copy settles the payment as transaction tx on *f's node, and the relayer
// answers what it answers when its own transaction reverts.
func copyLandsFirst(t *testing.T, f **relayFixture, tx common.Hash) relayAnswer {
	return func(w http.ResponseWriter, stmt []string) {
		(*f).node.settle(t, stmt, tx)
		answerError(w, http.StatusBadRequest, "transaction reverted on-chain")
	}
}

// wantPurse checks Alice's purse: balance, notes, none in flight, and no
// payment of hers still pending.
func (f *relayFixture) wantPurse(t *testing.T, balance int64, notes int) {
	t.Helper()
	if got := f.alice.notes.balance(); got.Int64() != balance || len(f.alice.notes) != notes {
		t.Fatalf("Alice holds %d notes, balance %s; want %d notes, balance %d", len(f.alice.notes), got, notes, balance)
	}
	for _, n := range f.alice.notes {
		if n.pending {
			t.Fatalf("Alice's %s note is still in flight", n.amount)
		}
	}
	if len(f.alice.payments) != 0 {
		t.Fatalf("Alice has %d payments still pending, want none", len(f.alice.payments))
	}
}

// A copy of the relayer's transaction lands first and the relayer answers
// 400: the payment settled all the same, and send reports it settled, with
// the spent note spent and the change note in Alice's purse, so her next
// payment spends the change, not the spent note.
func TestSendSettlesAPaymentACopyOfTheRelayersTransactionSettled(t *testing.T) {
	var f *relayFixture
	f = newRelayFixture(t, copyLandsFirst(t, &f, txHash(1)), copyLandsFirst(t, &f, txHash(2)))

	out, err := f.pay(30)
	if err != nil {
		t.Fatalf("send: %v; want the payment the copy settled", err)
	}
	if out.TxHash != txHash(1) || out.tx.BlockNumber != 4 {
		t.Fatalf("send reports tx %s in block %d, want the copy's %s in block 4", out.TxHash.Hex(), out.tx.BlockNumber, txHash(1).Hex())
	}
	if !f.held.spent {
		t.Fatal("the spent note of 100 is not marked spent")
	}
	f.wantPurse(t, 70, 2)
	_, change, err := rpcore.ChangeNote(f.alice.Spend.PrivateKey, out.stmt[layout.PaymentNullifiersOffset], big.NewInt(70), tokenId)
	if err != nil {
		t.Fatal(err)
	}
	if !f.alice.notes.has(change) {
		t.Fatal("the change note in Alice's purse is not ChangeNote(sk, nf0, 70)")
	}

	if _, err := f.pay(10); err != nil {
		t.Fatalf("next send: %v; want it to spend the change note", err)
	}
	f.wantPurse(t, 60, 3)
}

// The relayer answers 202 (its transaction not mined within its wait), and
// the transaction is mined a moment later: send waits for it and reports
// the payment settled.
func TestSendWaitsForTheTransactionARelayerAnswered202For(t *testing.T) {
	saved := pendingTxPoll
	pendingTxPoll = 10 * time.Millisecond
	t.Cleanup(func() { pendingTxPoll = saved })

	var f *relayFixture
	var unmined []string
	f = newRelayFixture(t, func(w http.ResponseWriter, stmt []string) {
		unmined = stmt
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusAccepted)
		fmt.Fprintf(w, `{"txHash":%q,"status":"pending"}`, txHash(1).Hex())
	})
	// The transaction is mined after the third time its receipt is asked
	// for.
	polls := 0
	f.node.onReceipt = func(h common.Hash) {
		if polls++; h == txHash(1) && polls == 3 {
			f.node.settle(t, unmined, txHash(1))
		}
	}

	out, err := f.pay(30)
	if err != nil {
		t.Fatalf("send: %v; want the payment mined after the relayer's 202", err)
	}
	if out.TxHash != txHash(1) {
		t.Fatalf("send reports tx %s, want %s", out.TxHash.Hex(), txHash(1).Hex())
	}
	f.wantPurse(t, 70, 2)
}

// The relay's answer is lost (the relayer fails with a 5xx after sending):
// nothing has settled yet, so send fails with errPending and the note stays
// out of Alice's next payment. Once the transaction lands, her next send
// first records that payment with its change, then pays from the change.
func TestSendKeepsAPendingPaymentsNotesOutUntilTheVaultShowsItSettled(t *testing.T) {
	var f *relayFixture
	var sent []string
	f = newRelayFixture(t,
		func(w http.ResponseWriter, stmt []string) {
			sent = stmt
			answerError(w, http.StatusInternalServerError, "wait mined: connection reset")
		},
		func(w http.ResponseWriter, stmt []string) {
			f.node.settle(t, stmt, txHash(2))
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(relayTxResponse{TxHash: txHash(2).Hex(), BlockNumber: f.node.tip, GasUsed: 250_000}) //nolint:errcheck
		})

	if _, err := f.pay(30); !errors.Is(err, errPending) {
		t.Fatalf("send: %v; want errPending", err)
	}
	if !f.held.pending || f.held.spent || len(f.alice.payments) != 1 {
		t.Fatalf("after the lost answer the note is pending=%v spent=%v, %d payments pending; want it in flight, unspent, 1 pending",
			f.held.pending, f.held.spent, len(f.alice.payments))
	}
	if _, err := f.pay(10); !errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), "in a payment still pending") {
		t.Fatalf("a payment while the note is in flight: %v; want it refused for the pending payment", err)
	}

	// The transaction lands.
	f.node.settle(t, sent, txHash(1))
	if _, err := f.pay(10); err != nil {
		t.Fatalf("send after the pending payment settled: %v", err)
	}
	f.wantPurse(t, 60, 3)
	if f.requests != 2 {
		t.Fatalf("the relayer got %d requests, want 2", f.requests)
	}
}

// The relayer refuses the request (a 4xx other than 409) and the vault shows
// the note unspent: nothing is in flight, so the note is free for a retry.
func TestSendFreesTheNotesOfARequestTheRelayerRefused(t *testing.T) {
	var f *relayFixture
	f = newRelayFixture(t,
		func(w http.ResponseWriter, _ []string) {
			answerError(w, http.StatusBadRequest, "merkle root is not a known vault root")
		},
		func(w http.ResponseWriter, stmt []string) {
			f.node.settle(t, stmt, txHash(1))
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(relayTxResponse{TxHash: txHash(1).Hex(), BlockNumber: f.node.tip, GasUsed: 250_000}) //nolint:errcheck
		})
	_, err := f.pay(30)
	var he *httpError
	if !errors.As(err, &he) || he.status != http.StatusBadRequest || errors.Is(err, errPending) {
		t.Fatalf("send: %v; want the relayer's 400", err)
	}
	if f.held.pending || f.held.spent {
		t.Fatalf("the refused payment's note is pending=%v spent=%v; want it free", f.held.pending, f.held.spent)
	}
	if _, err := f.pay(30); err != nil {
		t.Fatalf("retry: %v", err)
	}
	f.wantPurse(t, 70, 2)
}

// Another transaction spends Alice's note (one not carrying her change):
// send reports her payment did not settle and marks the note spent.
func TestSendMarksANoteAnotherTransactionSpentAsSpent(t *testing.T) {
	var f *relayFixture
	f = newRelayFixture(t, func(w http.ResponseWriter, stmt []string) {
		other := append([]string(nil), stmt...)
		other[layout.PaymentCommitmentsOutOffset+1] = "12345"
		f.node.settle(t, other, txHash(1))
		answerError(w, http.StatusBadRequest, "transaction reverted on-chain")
	})
	if _, err := f.pay(30); !errors.Is(err, errSpentElsewhere) {
		t.Fatalf("send: %v; want the note spent by another transaction", err)
	}
	if !f.held.spent {
		t.Fatal("the note the vault shows spent is not marked spent")
	}
	f.wantPurse(t, 0, 1)
}

// The relay client turns the relayer's 202 into a *relayPending naming the
// transaction, with the request's http hop detail.
func TestRelayClientNamesTheTransactionOfA202(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusAccepted)
		fmt.Fprintf(w, `{"txHash":%q,"status":"pending"}`, txHash(7).Hex())
	}))
	t.Cleanup(srv.Close)
	r := &relayer{baseURL: srv.URL, apiKey: "k"}
	tx, ex, err := r.relay(context.Background(), relayRequest{"/relay/payment", relayPaymentRequest{}})
	var pending *relayPending
	if !errors.As(err, &pending) || pending.hash != txHash(7) || tx != nil {
		t.Fatalf("relay returned tx %v, err %v for a 202; want a *relayPending for %s", tx, err, txHash(7).Hex())
	}
	if ex.Kind == "" {
		t.Fatal("relay dropped the 202's http hop detail")
	}
}

// A channel payment whose settlement window runs out between preparing its
// block_n and relaying it, as on a chain that mines while a walkthrough
// waits at its relay gate: the relayer's pending-block simulation refuses it
// with ChannelPaymentOutsideWindow. send names the window as the reason,
// says the step can be retried, frees the note and drops the expired
// payment; the retry prepares a new block_n and settles.
func TestSendNamesAnExpiredChannelPaymentWindowAndRetries(t *testing.T) {
	var f *relayFixture
	f = newRelayFixture(t)
	f.e.opts.Tags = true
	f.alice.tags.out = map[*Actor][]byte{f.bob: newChannel(t, f.bob.Spend.PublicKey).SharedSecret}

	// A chain that mines on a timer gets 101 blocks closer to the window's
	// end while the first proof is being made, after prepare read the head.
	moved := false
	f.e.cfg.GnarkURL = paymentProver(t, func() {
		if !moved {
			moved = true
			f.node.tip += tags.ChannelPaymentWindow + 1
		}
	}).URL

	var blockNumbers []uint64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			PublicSignal []string `json:"publicSignal"`
			BlockNumber  uint64   `json:"blockNumber"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.PublicSignal) != layout.PaymentLen {
			answerError(w, http.StatusBadRequest, "unexpected relay request")
			return
		}
		blockNumbers = append(blockNumbers, req.BlockNumber)
		if f.node.tip+1 > req.BlockNumber+tags.ChannelPaymentWindow {
			answerError(w, http.StatusUnprocessableEntity,
				fmt.Sprintf("channelPayment() would revert: execution reverted: ChannelPaymentOutsideWindow(%d, %d)", req.BlockNumber, f.node.tip+1))
			return
		}
		f.node.settle(t, req.PublicSignal, txHash(1))
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(relayTxResponse{TxHash: txHash(1).Hex(), BlockNumber: f.node.tip, GasUsed: 250_000}) //nolint:errcheck
	}))
	t.Cleanup(srv.Close)
	f.e.relayer.baseURL = srv.URL

	_, err := f.pay(30)
	if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("%d-block settlement window", tags.ChannelPaymentWindow)) || !strings.Contains(err.Error(), "retry the step") {
		t.Fatalf("send: %v; want an error saying the settlement window ran out and the step can be retried", err)
	}
	if len(blockNumbers) != 1 || blockNumbers[0] != 4 {
		t.Fatalf("relayer got block numbers %v, want [4] (the block_n prepared before the head moved)", blockNumbers)
	}
	if f.held.spent || f.held.pending || len(f.alice.payments) != 0 {
		t.Fatalf("after the expired window: note spent=%v pending=%v, %d payments recorded; want it free and the expired payment dropped",
			f.held.spent, f.held.pending, len(f.alice.payments))
	}

	if _, err := f.pay(30); err != nil {
		t.Fatalf("retry send: %v; want a fresh block_n to settle", err)
	}
	if len(blockNumbers) != 2 || blockNumbers[1] != 105 {
		t.Fatalf("relayer got block numbers %v, want [4 105] (the retry prepared at the new head + 1)", blockNumbers)
	}
	f.wantPurse(t, 70, 2)
}

// recordSettled records the fee leg only if the receipt inserted its notes:
// a copy of the main leg alone settles the payment, and the payer keeps
// their USDr note.
func TestRecordSettledKeepsTheUsdrNoteOfAFeeLegThatDidNotSettle(t *testing.T) {
	f := newRelayFixture(t)
	f.e.chain.usdrVaultAddr = testVault
	f.e.chain.usdrVault = f.e.chain.vault
	nf0 := big.NewInt(55)
	_, change, err := rpcore.ChangeNote(f.alice.Spend.PrivateKey, nf0, big.NewInt(70), tokenId)
	if err != nil {
		t.Fatal(err)
	}
	usdrIn := &note{commitment: big.NewInt(9), amount: big.NewInt(5)}
	f.alice.usdr = purse{usdrIn}
	statement := make([]*big.Int, layout.UsdrFeeLen)
	for i := range statement {
		statement[i] = big.NewInt(0)
	}
	statement[layout.UsdrFeeNullifiersOffset] = big.NewInt(66)
	newPayment := func() *payment {
		return &payment{ins: []*note{f.held}, trees: []*big.Int{big.NewInt(0)}, nullifiers: []*big.Int{nf0}, change: big.NewInt(70),
			fee: &usdrFeeLeg{in: usdrIn, feeNote: big.NewInt(11), change: &note{commitment: big.NewInt(12), amount: big.NewInt(4)}, statement: statement}}
	}
	commitmentLog := func(cm *big.Int) *ethtypes.Log {
		return &ethtypes.Log{Address: testVault, Topics: []common.Hash{commitmentTopic, {}, common.BigToHash(cm)}}
	}

	p := newPayment()
	f.alice.sendPayment(p)
	mainOnly := &ethtypes.Receipt{TxHash: txHash(1), Logs: []*ethtypes.Log{commitmentLog(change)}}
	if _, feeSettled, err := f.e.recordSettled(context.Background(), f.alice, p, mainOnly); err != nil || feeSettled {
		t.Fatalf("main leg alone: feeSettled %v, err %v; want the fee leg unsettled", feeSettled, err)
	}
	if usdrIn.spent || usdrIn.pending || len(f.alice.usdr) != 1 {
		t.Fatalf("main leg alone: USDr note spent=%v pending=%v, %d USDr notes; want it kept, free", usdrIn.spent, usdrIn.pending, len(f.alice.usdr))
	}

	f.held.spent = false
	p = newPayment()
	f.alice.sendPayment(p)
	both := &ethtypes.Receipt{TxHash: txHash(2), Logs: []*ethtypes.Log{commitmentLog(change), commitmentLog(big.NewInt(11)), commitmentLog(big.NewInt(12))}}
	if _, feeSettled, err := f.e.recordSettled(context.Background(), f.alice, p, both); err != nil || !feeSettled {
		t.Fatalf("both legs: feeSettled %v, err %v; want the fee leg settled", feeSettled, err)
	}
	if !usdrIn.spent || f.alice.usdr.balance().Int64() != 4 {
		t.Fatalf("both legs: USDr note spent=%v, USDr balance %s; want it spent, 4 back", usdrIn.spent, f.alice.usdr.balance())
	}
}
