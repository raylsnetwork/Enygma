package tags

import (
	"bytes"
	"context"
	"encoding/binary"
	"math/big"
	"slices"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/iden3/go-iden3-crypto/poseidon"
)

// The channel payment tag is H("tag", ss, block_n, pk_recipient) (#451):
// Poseidon over the domain constant (the ASCII bytes of "enygma-tag-v1" as a
// big-endian field element), the channel secret reduced mod p, the block and
// the recipient's spend key, in that order.
func TestChannelTagIsTheDomainSeparatedHash(t *testing.T) {
	ss := bytes.Repeat([]byte{0xFF}, 32) // above p, so the reduction matters
	pk, block := big.NewInt(0xB0B), uint64(42)

	ssField := new(big.Int).Mod(new(big.Int).SetBytes(ss), bn254ScalarField)
	want, err := poseidon.Hash([]*big.Int{new(big.Int).SetBytes([]byte("enygma-tag-v1")), ssField, big.NewInt(42), big.NewInt(0xB0B)})
	if err != nil {
		t.Fatal(err)
	}
	got, err := ChannelTag(ss, block, pk)
	if err != nil {
		t.Fatalf("ChannelTag: %v", err)
	}
	if new(big.Int).SetBytes(got[:]).Cmp(want) != 0 {
		t.Fatalf("ChannelTag = %x, want Poseidon(\"enygma-tag-v1\", ss mod p, 42, pk) = %x", got, want)
	}
}

// A→B and B→A on one channel in one block get different tags, and no input
// can be dropped: each one changes the tag. The domain constant keeps it
// apart from the messaging tag over the same inputs.
func TestChannelTagSeparatesDirectionsAndDomains(t *testing.T) {
	ss := bytes.Repeat([]byte{0xAB}, 32)
	alice, bob, block := big.NewInt(0xA11CE), big.NewInt(0xB0B), uint64(7)

	toBob, _ := ChannelTag(ss, block, bob)
	toAlice, _ := ChannelTag(ss, block, alice)
	if toBob == toAlice {
		t.Error("A→B and B→A in one block share a tag")
	}
	if next, _ := ChannelTag(ss, block+1, bob); next == toBob {
		t.Error("the next block gives the same tag")
	}
	if other, _ := ChannelTag(bytes.Repeat([]byte{0xCD}, 32), block, bob); other == toBob {
		t.Error("another channel secret gives the same tag")
	}
	if msg, _ := DeriveTag(block, bob, ss); msg == toBob {
		t.Error("the channel payment tag equals the messaging tag over the same inputs")
	}
}

// PrepareChannelPayment draws a fresh random salt in the field, tags the
// payment for its block and seals amount ‖ tokenId ‖ salt under that block's
// key in the payee's direction: the payee opens it with DecryptPaymentNote,
// the payer's own direction does not, and no two payments share a salt or a
// nonce, even for one payee in one block.
func TestPrepareChannelPayment(t *testing.T) {
	ss := bytes.Repeat([]byte{0x5A}, 32)
	alice, bob, block := big.NewInt(0xA11CE), big.NewInt(0xB0B), uint64(100)
	amount, token := big.NewInt(60), big.NewInt(0)

	p1, err := PrepareChannelPayment(ss, block, bob, amount, token)
	if err != nil {
		t.Fatalf("PrepareChannelPayment: %v", err)
	}
	p2, err := PrepareChannelPayment(ss, block, bob, amount, token)
	if err != nil {
		t.Fatalf("PrepareChannelPayment: %v", err)
	}

	if p1.BlockNumber != block {
		t.Errorf("BlockNumber = %d, want %d", p1.BlockNumber, block)
	}
	if want, _ := ChannelTag(ss, block, bob); p1.Tag != want || p2.Tag != want {
		t.Error("the payment's tag is not ChannelTag(ss, block, payee)")
	}
	if p1.Salt.Sign() <= 0 || p1.Salt.Cmp(bn254ScalarField) >= 0 {
		t.Errorf("salt %s is not a nonzero field element", p1.Salt)
	}
	if p1.Salt.Cmp(p2.Salt) == 0 {
		t.Error("two payments drew the same salt")
	}
	if bytes.Equal(p1.Ctxt[:12], p2.Ctxt[:12]) {
		t.Error("two payments under one block key reused a nonce")
	}

	note, err := DecryptPaymentNote(ss, bob, block, p1.Ctxt)
	if err != nil {
		t.Fatalf("the payee cannot open ctxt: %v", err)
	}
	if note.Amount.Cmp(amount) != 0 || note.TokenId.Cmp(token) != 0 || note.Salt.Cmp(p1.Salt) != 0 {
		t.Errorf("ctxt opens to (%s, %s, %s), want (%s, %s, %s)", note.Amount, note.TokenId, note.Salt, amount, token, p1.Salt)
	}
	if _, err := DecryptPaymentNote(ss, alice, block, p1.Ctxt); err == nil {
		t.Error("the reverse direction's block key opens ctxt")
	}
	if _, err := DecryptPaymentNote(ss, bob, block+1, p1.Ctxt); err == nil {
		t.Error("the next block's key opens ctxt")
	}
}

// Open trusts a note only when its opening hashes to the commitment the
// payment published, Poseidon(pk_spend, salt, amount, tokenId): a ctxt that
// decrypts but names another note is refused.
func TestFoundChannelPaymentOpenChecksTheCommitment(t *testing.T) {
	ss, bob, block := bytes.Repeat([]byte{0x11}, 32), big.NewInt(0xB0B), uint64(9)
	p, err := PrepareChannelPayment(ss, block, bob, big.NewInt(25), big.NewInt(3))
	if err != nil {
		t.Fatal(err)
	}
	c, err := poseidon.Hash([]*big.Int{bob, p.Salt, big.NewInt(25), big.NewInt(3)})
	if err != nil {
		t.Fatal(err)
	}
	f := FoundChannelPayment{BlockNumber: block, Commitment: c, Tag: p.Tag, Ctxt: p.Ctxt, SharedSecret: ss, PkSpend: bob}
	if note, err := f.Open(); err != nil || note.Amount.Cmp(big.NewInt(25)) != 0 {
		t.Fatalf("Open = %v, %v; want the note of 25", note, err)
	}
	f.Commitment = new(big.Int).Add(c, big.NewInt(1))
	if _, err := f.Open(); err == nil {
		t.Fatal("Open accepted a note whose opening does not hash to the published commitment")
	}
}

// testDvp is the EnygmaDvp address the scan tests' nodes log payments from.
var testDvp = common.HexToAddress("0xd1")

// paymentLog is the ChannelPayment event of a payment over ch tagged for
// blockN and settled in block mined, publishing commitment cm.
func paymentLog(t *testing.T, ch Channel, blockN, mined uint64, cm int64) types.Log {
	t.Helper()
	tag, err := ChannelTag(ch.SharedSecret, blockN, ch.PkSpend)
	if err != nil {
		t.Fatal(err)
	}
	data, err := channelPaymentData.Pack(big.NewInt(cm), []byte("sealed"))
	if err != nil {
		t.Fatal(err)
	}
	return types.Log{Address: testDvp, BlockNumber: mined, Data: data,
		Topics: []common.Hash{channelPaymentTopic, common.BigToHash(big.NewInt(1)), common.BigToHash(new(big.Int).SetUint64(blockN)), tag}}
}

// channelsTo is n tag channels to the payee whose spend key is pk, each with
// its own secret.
func channelsTo(pk *big.Int, n int) []Channel {
	out := make([]Channel, n)
	for i := range out {
		out[i] = Channel{SharedSecret: binary.BigEndian.AppendUint64(bytes.Repeat([]byte{0x77}, 24), uint64(i)), PkSpend: pk}
	}
	return out
}

// Anyone can open tag channels to a payee, so a payee can hold more channels
// than a geth node takes topics in one eth_getLogs position. The scan of a
// block_n names no tag in its query: with 1,001 channels it is answered and
// finds the payment over the last one, and not another payee's payment.
func TestScanChannelPaymentsNamesNoTag(t *testing.T) {
	bob := channelsTo(big.NewInt(0xB0B), gethMaxSubTopics+1)
	carol := channelsTo(big.NewInt(0xCA201), 1)
	node := &logNode{head: 500, logs: []types.Log{
		paymentLog(t, carol[0], 400, 400, 1),
		paymentLog(t, bob[gethMaxSubTopics], 400, 401, 2),
	}}
	client := node.dial(t)

	found, err := ScanChannelPayments(context.Background(), client, testDvp, 400, bob)
	if err != nil {
		t.Fatalf("scan of block 400 with %d channels: %v", len(bob), err)
	}
	if len(found) != 1 || found[0].Commitment.Int64() != 2 || found[0].MinedIn != 401 || !bytes.Equal(found[0].SharedSecret, bob[gethMaxSubTopics].SharedSecret) {
		t.Fatalf("found %+v, want the payment over Bob's last channel, settled in 401", found)
	}
	for _, q := range node.queries {
		if len(q.topics) > 3 {
			t.Errorf("the query names %d tags", len(q.topics[3]))
		}
	}
}

// A wallet that reads each mined block once finds a payment however late in
// its window it settled: a scan of blocks 10 to 12 finds the payment tagged
// for block 5 that settled in 12, and the one tagged for and settled in 12,
// and not the one that settled in 14, past the range.
func TestScanSettledChannelPaymentsFindsPaymentsBySettlementBlock(t *testing.T) {
	bob := channelsTo(big.NewInt(0xB0B), 2)
	node := &logNode{head: 20, logs: []types.Log{
		paymentLog(t, bob[0], 9, 9, 1),
		paymentLog(t, bob[0], 5, 12, 2),
		paymentLog(t, bob[1], 12, 12, 3),
		paymentLog(t, bob[1], 13, 14, 4),
	}}
	found, err := ScanSettledChannelPayments(context.Background(), node.dial(t), testDvp, 10, 12, bob)
	if err != nil {
		t.Fatal(err)
	}
	if len(found) != 2 || found[0].Commitment.Int64() != 2 || found[0].BlockNumber != 5 || found[0].MinedIn != 12 || found[1].Commitment.Int64() != 3 {
		t.Fatalf("found %+v, want the payments for blocks 5 and 12, both settled in 12", found)
	}
}

// Events for two block_n, in settlement order and interleaved, cost one tag
// per channel per block_n, not one per event; matches come back in the order
// of the events. An event of another kind carrying a matching tag in the same
// position, and a log with too few topics, match nothing.
func TestMatchChannelPaymentsComputesEachTagOncePerBlock(t *testing.T) {
	bob := channelsTo(big.NewInt(0xB0B), 3)
	other := paymentLog(t, bob[0], 7, 7, 9)
	other.Topics[0] = common.HexToHash("0x0e")
	short := paymentLog(t, bob[0], 7, 7, 8)
	short.Topics = short.Topics[:3]
	logs := []types.Log{
		paymentLog(t, bob[0], 7, 8, 1),
		paymentLog(t, bob[1], 5, 8, 2),
		other,
		short,
		paymentLog(t, channelsTo(big.NewInt(0xCA201), 1)[0], 5, 9, 3),
		paymentLog(t, bob[2], 7, 9, 4),
	}
	found, computed, err := MatchChannelPayments(logs, bob)
	if err != nil {
		t.Fatal(err)
	}
	if computed != 2*len(bob) {
		t.Errorf("computed %d tags for events naming 2 block_n, want %d", computed, 2*len(bob))
	}
	var got []int64
	for _, f := range found {
		got = append(got, f.Commitment.Int64())
	}
	if !slices.Equal(got, []int64{1, 2, 4}) {
		t.Fatalf("matched commitments %v, want [1 2 4], in the events' order", got)
	}
}
