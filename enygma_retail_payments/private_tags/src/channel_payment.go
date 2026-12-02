package tags

import (
	"cmp"
	"context"
	"crypto/rand"
	"fmt"
	"math/big"
	"slices"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/ethclient"
	"github.com/iden3/go-iden3-crypto/poseidon"
)

// A channel payment (#451) is one authorised payload
// p = (t, C_dest, C_chg, ctxt, nf, π), settled by EnygmaDvp.channelPayment:
// the payment proof binds the tag t, the note ciphertext ctxt and the block
// block_n the tag is for, so nobody can settle the payment without them.
// It uses the tag channel's secret ss for everything a per-payment ML-KEM
// capsule did before: the payee finds the payment by its tag and opens the
// note from ctxt, under the channel's block key.

// ChannelPaymentWindow is how many blocks after block_n a channel payment may
// still land: EnygmaDvp.channelPayment settles it only in blocks
// block_n … block_n + ChannelPaymentWindow (its CHANNEL_PAYMENT_WINDOW).
const ChannelPaymentWindow = 100

// channelTagDomain is the domain constant of the channel payment tag: the
// ASCII bytes of "enygma-tag-v1" as a big-endian field element. It keeps the
// tag apart from every other Poseidon hash over the channel secret.
var channelTagDomain = new(big.Int).SetBytes([]byte("enygma-tag-v1"))

// ChannelTag is the tag of a channel payment to the payee whose spend key is
// recipientPkSpend, for block blockNumber:
//
//	t = Poseidon("enygma-tag-v1", ss mod p, blockNumber, recipientPkSpend)
//
// The recipient's key makes it differ by direction, so A→B and B→A on one
// channel in one block get different tags.
func ChannelTag(sharedSecret []byte, blockNumber uint64, recipientPkSpend *big.Int) ([32]byte, error) {
	ssField := new(big.Int).Mod(new(big.Int).SetBytes(sharedSecret), bn254ScalarField)
	h, err := poseidon.Hash([]*big.Int{channelTagDomain, ssField, new(big.Int).SetUint64(blockNumber), recipientPkSpend})
	if err != nil {
		return [32]byte{}, fmt.Errorf("poseidon channel tag: %w", err)
	}
	var t [32]byte
	h.FillBytes(t[:])
	return t, nil
}

// ChannelPayment is what the payer publishes for a channel payment besides
// its proof: the tag, the block it is for and the sealed note, plus the salt
// the payer puts in the payee's commitment.
type ChannelPayment struct {
	BlockNumber uint64   // block_n, the block the tag and the note's key are for
	Tag         [32]byte // ChannelTag(ss, block_n, payee)
	Ctxt        []byte   // AES-256-GCM(k_b, amount ‖ tokenId ‖ salt), nonce first
	Salt        *big.Int // the payee's note salt, random in the field; private
}

// PrepareChannelPayment draws the payee's salt at random in the field and
// seals the note's opening, amount ‖ tokenId ‖ salt as three 32-byte words,
// under the block key DeriveBlockKey(ss, blockNumber, payee) with a fresh
// random nonce. The payer then proves the payment with salt as the payee's
// note salt (BoundChannelPaymentProof), which binds BlockNumber, Tag and Ctxt.
// The payee opens Ctxt with DecryptPaymentNote.
func PrepareChannelPayment(sharedSecret []byte, blockNumber uint64, recipientPkSpend, amount, tokenId *big.Int) (*ChannelPayment, error) {
	tag, err := ChannelTag(sharedSecret, blockNumber, recipientPkSpend)
	if err != nil {
		return nil, err
	}
	salt, err := randomNonzeroField()
	if err != nil {
		return nil, fmt.Errorf("channel payment salt: %w", err)
	}
	payload := make([]byte, 96)
	amount.FillBytes(payload[0:32])
	tokenId.FillBytes(payload[32:64])
	salt.FillBytes(payload[64:96])
	ctxt, err := EncryptPayload(DeriveBlockKey(sharedSecret, blockNumber, recipientPkSpend), payload)
	if err != nil {
		return nil, fmt.Errorf("seal channel payment note: %w", err)
	}
	return &ChannelPayment{BlockNumber: blockNumber, Tag: tag, Ctxt: ctxt, Salt: salt}, nil
}

// randomNonzeroField draws a uniform element of the BN254 scalar field other
// than 0.
func randomNonzeroField() (*big.Int, error) {
	for {
		n, err := rand.Int(rand.Reader, bn254ScalarField)
		if err != nil {
			return nil, err
		}
		if n.Sign() != 0 {
			return n, nil
		}
	}
}

// channelPaymentTopic and channelPaymentData decode EnygmaDvp's
// ChannelPayment(uint256 indexed vaultId, uint256 indexed blockNumber,
// bytes32 indexed tag, uint256 commitment, bytes ctxt).
var (
	channelPaymentTopic = crypto.Keccak256Hash([]byte("ChannelPayment(uint256,uint256,bytes32,uint256,bytes)"))
	channelPaymentData  = func() abi.Arguments {
		u256, _ := abi.NewType("uint256", "", nil)
		bs, _ := abi.NewType("bytes", "", nil)
		return abi.Arguments{{Type: u256}, {Type: bs}}
	}()
)

// FoundChannelPayment is a channel payment a scan matched to one of the
// payee's channels.
type FoundChannelPayment struct {
	BlockNumber  uint64      // block_n, the block its tag is for
	MinedIn      uint64      // the block it settled in, block_n … block_n + ChannelPaymentWindow
	TxHash       common.Hash //
	VaultId      *big.Int    //
	Commitment   *big.Int    // C_dest, the payee's note commitment
	Tag          [32]byte    //
	Ctxt         []byte      // the sealed note
	SharedSecret []byte      // the channel secret whose tag matched
	PkSpend      *big.Int    // the payee's spend key
}

// Open decrypts the payment's note under its block key in the payee's
// direction and checks that its opening hashes to the published commitment:
//
//	Poseidon(pkSpend, salt, amount, tokenId) == C_dest
func (f FoundChannelPayment) Open() (*PaymentNote, error) {
	note, err := DecryptPaymentNote(f.SharedSecret, f.PkSpend, f.BlockNumber, f.Ctxt)
	if err != nil {
		return nil, err
	}
	c, err := poseidon.Hash([]*big.Int{f.PkSpend, note.Salt, note.Amount, note.TokenId})
	if err != nil {
		return nil, fmt.Errorf("poseidon commitment: %w", err)
	}
	if c.Cmp(f.Commitment) != 0 {
		return nil, fmt.Errorf("the note opens to commitment %s, the payment published %s", c, f.Commitment)
	}
	return note, nil
}

// ScanChannelPayments finds the channel payments tagged for blockNumber to the
// payee of any of channels: it reads the ChannelPayment events EnygmaDvp at
// dvpAddr emitted for blockNumber, in blocks blockNumber … blockNumber +
// ChannelPaymentWindow (up to the chain's head), and matches each against
// channels' tags for that block (MatchChannelPayments). The query names the
// block and no tag, so it does not tell the node which payments are the
// payee's, and its size does not grow with the payee's channels. No
// ciphertext is tried: only a matching tag is a payment to the payee.
// Payments come back in the order they settled; two payments one payer sends
// one payee for the same block share a tag, and both are returned. It sees
// only the blocks mined so far: a scan before blockNumber +
// ChannelPaymentWindow misses a payment that lands later. A wallet that
// follows the chain scans by settlement block instead
// (ScanSettledChannelPayments), which needs no second visit.
func ScanChannelPayments(ctx context.Context, client *ethclient.Client, dvpAddr common.Address, blockNumber uint64, channels []Channel) ([]FoundChannelPayment, error) {
	if len(channels) == 0 {
		return nil, nil
	}
	head, err := client.BlockNumber(ctx)
	if err != nil {
		return nil, fmt.Errorf("block number: %w", err)
	}
	if head < blockNumber {
		return nil, nil
	}
	to := min(head, blockNumber+ChannelPaymentWindow)
	logs, err := client.FilterLogs(ctx, ethereum.FilterQuery{
		FromBlock: new(big.Int).SetUint64(blockNumber),
		ToBlock:   new(big.Int).SetUint64(to),
		Addresses: []common.Address{dvpAddr},
		Topics:    [][]common.Hash{{channelPaymentTopic}, nil, {common.BigToHash(new(big.Int).SetUint64(blockNumber))}},
	})
	if err != nil {
		return nil, fmt.Errorf("ChannelPayment logs for block %d: %w", blockNumber, err)
	}
	found, _, err := MatchChannelPayments(logs, channels)
	return found, err
}

// ScanSettledChannelPayments finds the channel payments to the payee of any
// of channels that settled in blocks from … to: it reads every ChannelPayment
// event EnygmaDvp at dvpAddr emitted in those blocks, in one eth_getLogs that
// names no tag, and matches each against channels' tags for the block_n it
// names (MatchChannelPayments). A payment settles in block_n … block_n +
// ChannelPaymentWindow, so a wallet that reads each mined block once this
// way finds every payment over its channels, however late in its window it
// settled, without visiting a block twice. The caller keeps to − from within
// the block range its node takes in one query.
func ScanSettledChannelPayments(ctx context.Context, client *ethclient.Client, dvpAddr common.Address, from, to uint64, channels []Channel) ([]FoundChannelPayment, error) {
	if len(channels) == 0 || to < from {
		return nil, nil
	}
	logs, err := client.FilterLogs(ctx, ethereum.FilterQuery{
		FromBlock: new(big.Int).SetUint64(from),
		ToBlock:   new(big.Int).SetUint64(to),
		Addresses: []common.Address{dvpAddr},
		Topics:    [][]common.Hash{{channelPaymentTopic}},
	})
	if err != nil {
		return nil, fmt.Errorf("ChannelPayment logs of blocks %d to %d: %w", from, to, err)
	}
	found, _, err := MatchChannelPayments(logs, channels)
	return found, err
}

// MatchChannelPayments returns the payments among logs, EnygmaDvp's
// ChannelPayment events as eth_getLogs returned them, whose tag is one of
// channels' tags for the block_n the event names, in the order of logs, and
// how many tags it computed. It computes each channel's tag once per block_n
// the events name, however many events name it, and compares in memory, so
// the query that fetched logs need not name a tag. A log that is not a
// ChannelPayment event is skipped.
func MatchChannelPayments(logs []types.Log, channels []Channel) (found []FoundChannelPayment, computed int, err error) {
	if len(channels) == 0 {
		return nil, 0, nil
	}
	// The positions in logs of the events naming each block_n, block_n in
	// the order logs first name them.
	at := map[uint64][]int{}
	var blocks []uint64
	for i, l := range logs {
		if len(l.Topics) != 4 || l.Topics[0] != channelPaymentTopic {
			continue
		}
		b := l.Topics[2].Big().Uint64()
		if _, ok := at[b]; !ok {
			blocks = append(blocks, b)
		}
		at[b] = append(at[b], i)
	}

	type hit struct {
		pos int
		f   FoundChannelPayment
	}
	var hits []hit
	// One block_n's tags at a time, so memory stays one tag per channel.
	byTag := make(map[common.Hash]Channel, len(channels))
	for _, b := range blocks {
		clear(byTag)
		for _, ch := range channels {
			t, err := ChannelTag(ch.SharedSecret, b, ch.PkSpend)
			if err != nil {
				return nil, computed, err
			}
			byTag[common.Hash(t)] = ch
			computed++
		}
		for _, i := range at[b] {
			l := logs[i]
			ch, ok := byTag[l.Topics[3]]
			if !ok {
				continue
			}
			vals, err := channelPaymentData.Unpack(l.Data)
			if err != nil {
				return nil, computed, fmt.Errorf("decode ChannelPayment in tx %s: %w", l.TxHash.Hex(), err)
			}
			hits = append(hits, hit{pos: i, f: FoundChannelPayment{
				BlockNumber:  b,
				MinedIn:      l.BlockNumber,
				TxHash:       l.TxHash,
				VaultId:      l.Topics[1].Big(),
				Commitment:   vals[0].(*big.Int),
				Tag:          l.Topics[3],
				Ctxt:         vals[1].([]byte),
				SharedSecret: ch.SharedSecret,
				PkSpend:      ch.PkSpend,
			}})
		}
	}
	slices.SortFunc(hits, func(x, y hit) int { return cmp.Compare(x.pos, y.pos) })
	for _, h := range hits {
		found = append(found, h.f)
	}
	return found, computed, nil
}
