package core

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/mlkem"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"os"

	"github.com/iden3/go-iden3-crypto/poseidon"
	"golang.org/x/crypto/hkdf"
	"golang.org/x/crypto/sha3"
)

// --- File utilities ---

// WriteToJSON writes data to a JSON file with indentation
func WriteToJSON(filePath string, data interface{}) error {
	jsonData, err := json.MarshalIndent(data, "", "    ")
	if err != nil {
		return fmt.Errorf("failed to marshal JSON: %w", err)
	}
	return os.WriteFile(filePath, jsonData, 0644)
}

// --- Conversion utilities ---

// Buffer2BigInt converts a byte slice to *big.Int
func Buffer2BigInt(buf []byte) *big.Int {
	if len(buf) == 0 {
		return big.NewInt(0)
	}
	return new(big.Int).SetBytes(buf)
}

// StringifyBigInts converts a map with *big.Int values to string representations
func StringifyBigInts(input map[string]interface{}) map[string]interface{} {
	result := make(map[string]interface{})
	for k, v := range input {
		switch val := v.(type) {
		case *big.Int:
			result[k] = val.String()
		case []*big.Int:
			strs := make([]string, len(val))
			for i, bi := range val {
				strs[i] = bi.String()
			}
			result[k] = strs
		case map[string]interface{}:
			result[k] = StringifyBigInts(val)
		default:
			result[k] = v
		}
	}
	return result
}

// --- Random generation ---

// RandomInField returns a random value in the SNARK scalar field
func RandomInField() (*big.Int, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return nil, fmt.Errorf("failed to generate random bytes: %w", err)
	}
	result := new(big.Int).SetBytes(b)
	result.Mod(result, SNARK_SCALAR_FIELD)
	return result, nil
}

// --- Poseidon-based key operations ---

// GetNullifier computes the nullifier from a private key and path indices.
// Deprecated: use GetNullifierWithTree for all new circuits to prevent cross-tree
// double-spend (HIGH-1). GetNullifier remains for backward-compatibility with legacy
// circuits (deprecated template files) that have not been regenerated yet.
func GetNullifier(privateKey, pathIndices *big.Int) (*big.Int, error) {
	return poseidon.Hash([]*big.Int{privateKey, pathIndices})
}

// GetNullifierWithTree computes a note's nullifier, the one every circuit
// that spends from a vault proves (primitives.NullifierTree):
//
//	globalIdx      = treeNumber * treeCapacity + pathIndex
//	treeCapacity   = 2^treeDepth
//	nullifier      = Poseidon(sk, globalIdx, vault)
//
// The tree number keeps the same slot of two trees apart, and vault (the
// address, as an integer, of the vault the note is spent in) the same
// position of two vaults: one key's notes there have unrelated nullifiers.
func GetNullifierWithTree(sk, treeNumber, pathIndex, vault *big.Int, treeDepth int) (*big.Int, error) {
	if vault == nil || vault.Sign() <= 0 {
		return nil, fmt.Errorf("nullifier: vault must be the address of the vault the note is spent in (non-zero)")
	}
	capacity := new(big.Int).Lsh(big.NewInt(1), uint(treeDepth)) // 2^treeDepth
	globalIdx := new(big.Int).Add(
		new(big.Int).Mul(treeNumber, capacity),
		pathIndex,
	)
	return poseidon.Hash([]*big.Int{sk, globalIdx, vault})
}

// legacyNullifierWithTree is Poseidon(sk, treeNumber*2^treeDepth + pathIndex),
// the nullifier of the legacy ERC20 join-split, ERC721 and ERC1155 circuits
// that prover_erc20.go, prover_erc721.go and prover_erc1155.go prove for.
// Those circuits have no source or keys in this repository and no deployed
// vault path verifies them; the vaults' circuits use GetNullifierWithTree.
func legacyNullifierWithTree(sk, treeNumber, pathIndex *big.Int, treeDepth int) (*big.Int, error) {
	capacity := new(big.Int).Lsh(big.NewInt(1), uint(treeDepth))
	return poseidon.Hash([]*big.Int{sk, new(big.Int).Add(new(big.Int).Mul(treeNumber, capacity), pathIndex)})
}

// GetCommitment computes a commitment from a unique ID and public key
func GetCommitment(uniqueId, publicKey *big.Int) (*big.Int, error) {
	return poseidon.Hash([]*big.Int{uniqueId, publicKey})
}

// GetPublicKey derives a public key from a private key using Poseidon
func GetPublicKey(privateKey *big.Int) (*big.Int, error) {
	return poseidon.Hash([]*big.Int{privateKey})
}

// GetAuctionId computes an auction ID from a commitment
func GetAuctionId(commitment *big.Int) (*big.Int, error) {
	return poseidon.Hash([]*big.Int{commitment})
}

// BlindedPublicKey computes a blinded public key
func BlindedPublicKey(publicKey *big.Int) (*big.Int, error) {
	return poseidon.Hash([]*big.Int{publicKey})
}

// --- Dual key pair types (non-interactive flow) ---

// SpendKeyPair is a Poseidon-based key pair used to prove note ownership in ZK.
// PrivateKey is the spending secret; PublicKey = Poseidon(PrivateKey) goes into commitments.
type SpendKeyPair struct {
	PrivateKey *big.Int
	PublicKey  *big.Int
}

// ViewKeyPair is an ML-KEM-768 key pair used for non-interactive note delivery.
// The sender uses EncapsKey (public) to derive a shared salt.
// The recipient uses DecapsKey (private) to recover that same salt.
type ViewKeyPair struct {
	DecapsKey *mlkem.DecapsulationKey768
	EncapsKey []byte // serialised encapsulation key — 1184 bytes, safe to publish
}

// NewSpendKeyPair generates a fresh Poseidon-based spend key pair.
func NewSpendKeyPair() (*SpendKeyPair, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return nil, fmt.Errorf("failed to read random bytes: %w", err)
	}
	seed := new(big.Int).SetBytes(b)
	seed.Mod(seed, SNARK_SCALAR_FIELD)
	sk, err := poseidon.Hash([]*big.Int{seed})
	if err != nil {
		return nil, fmt.Errorf("failed to hash private key: %w", err)
	}
	pk, err := poseidon.Hash([]*big.Int{sk})
	if err != nil {
		return nil, fmt.Errorf("failed to derive public key: %w", err)
	}
	return &SpendKeyPair{PrivateKey: sk, PublicKey: pk}, nil
}

// NewViewKeyPair generates a fresh ML-KEM-768 view key pair.
func NewViewKeyPair() (*ViewKeyPair, error) {
	dk, err := mlkem.GenerateKey768()
	if err != nil {
		return nil, fmt.Errorf("failed to generate ML-KEM key: %w", err)
	}
	return &ViewKeyPair{
		DecapsKey: dk,
		EncapsKey: dk.EncapsulationKey().Bytes(),
	}, nil
}

// --- KEM: Encapsulate / Decapsulate ---

// Encapsulate performs ML-KEM-768 key encapsulation against the recipient's
// encapsulation key (pk_view).  Returns the raw 32-byte shared secret ss and
// the 1088-byte capsule cipherText.
//
// The caller must NOT use ss directly; derive the commitment salt and the
// encryption key via DerivePaymentSalt and DerivePaymentKey respectively.
//
//	ss          — 32-byte ML-KEM shared secret (keep private; used as HKDF IKM)
//	cipherText — 1088-byte ML-KEM capsule published on-chain alongside the commitment
func Encapsulate(encapsKey []byte) (ss, cipherText []byte, err error) {
	ek, err := mlkem.NewEncapsulationKey768(encapsKey)
	if err != nil {
		return nil, nil, fmt.Errorf("invalid encapsulation key: %w", err)
	}
	sharedKey, ct := ek.Encapsulate()
	return sharedKey, ct, nil
}

// Decapsulate recovers the raw ML-KEM shared secret ss from a capsule using the
// recipient's decapsulation key (sk_view).  Per the ML-KEM spec, a wrong
// ciphertext yields a deterministic but unpredictable key (implicit rejection).
func Decapsulate(dk *mlkem.DecapsulationKey768, cipherText []byte) (ss []byte, err error) {
	sharedKey, err := dk.Decapsulate(cipherText)
	if err != nil {
		return nil, fmt.Errorf("decapsulation failed: %w", err)
	}
	return sharedKey, nil
}

// SaltBToField reduces a 32-byte salt to a SNARK scalar field element so it
// can be used inside Poseidon commitments inside the ZK circuit.
func SaltBToField(saltB []byte) *big.Int {
	n := new(big.Int).SetBytes(saltB)
	return n.Mod(n, SNARK_SCALAR_FIELD)
}

// --- HKDF-based payment key derivation ---

// hkdfDerive is a helper that runs HKDF-SHA256 with the given IKM and info
// label, producing `length` bytes.  Salt is omitted (nil) — the ML-KEM shared
// secret already carries sufficient entropy.
func hkdfDerive(ikm []byte, info string, length int) ([]byte, error) {
	r := hkdf.New(sha256.New, ikm, nil, []byte(info))
	out := make([]byte, length)
	if _, err := io.ReadFull(r, out); err != nil {
		return nil, fmt.Errorf("hkdf derivation failed: %w", err)
	}
	return out, nil
}

// DerivePaymentSalt derives the recipient's commitment salt from the raw ML-KEM
// shared secret ss:
//
//	salt_B = HKDF-SHA256(ikm=ss, info="note salt")  →  32 bytes
//
// The ss is already unique per recipient (derived from their ML-KEM key), so the
// info label just provides domain separation from DerivePaymentKey.
// Reduce the result with SaltBToField before using it in a Poseidon commitment.
func DerivePaymentSalt(ss []byte) ([]byte, error) {
	return hkdfDerive(ss, "note salt", 32)
}

// DerivePaymentKey derives the AES-GCM encryption key from the raw ML-KEM
// shared secret ss:
//
//	k = HKDF-SHA256(ikm=ss, info="encryption key")  →  32 bytes
//
// Pass the result to EncryptPayload / DecryptPayload.
func DerivePaymentKey(ss []byte) ([]byte, error) {
	return hkdfDerive(ss, "encryption key", 32)
}

// DeriveDvpSaltInit derives the initiator's receiving commitment salt for the DvP protocol:
//
//	salt_A = HKDF-SHA256(ikm=ss, info="Init Salt")  →  32 bytes
//
// Alice computes this off-chain when building her initiator proof.
// Bob re-derives it after decapsulating CTXT to independently verify COMMIT_A.
func DeriveDvpSaltInit(ss []byte) ([]byte, error) {
	return hkdfDerive(ss, "Init Salt", 32)
}

// --- AEAD payload encryption ---

// GenerateRandomValue generates cryptographically random bytes of the given size.
// It is a thin wrapper around crypto/rand.Read.
func GenerateRandomValue(size int) ([]byte, error) {
	b := make([]byte, size)
	if _, err := rand.Read(b); err != nil {
		return nil, fmt.Errorf("failed to generate random bytes: %w", err)
	}
	return b, nil
}

// EncryptPayload encrypts tokenId||amount using AES-256-GCM keyed by encKey.
// encKey must be the 32-byte value from DerivePaymentKey(ss). Each value takes
// one 32-byte big-endian word, so a nil or negative value, or one of 2^256 or
// more, is an error.
// Wire layout: [ 12-byte nonce | AES-GCM ciphertext | 16-byte GCM tag ]
func EncryptPayload(encKey []byte, tokenId, amount *big.Int) ([]byte, error) {
	names := [2]string{"token id", "amount"}
	for i, v := range [2]*big.Int{tokenId, amount} {
		if v == nil || v.Sign() < 0 || v.BitLen() > 256 {
			// The error names the field, not its value, which is private.
			return nil, fmt.Errorf("payload %s is nil, negative or 2^256 or more", names[i])
		}
	}
	block, err := aes.NewCipher(encKey)
	if err != nil {
		return nil, fmt.Errorf("failed to create AES cipher: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("failed to create GCM: %w", err)
	}

	// plaintext = tokenId (32 bytes big-endian) || amount (32 bytes big-endian)
	plaintext := make([]byte, 64)
	tokenId.FillBytes(plaintext[:32])
	amount.FillBytes(plaintext[32:])

	nonce := make([]byte, gcm.NonceSize()) // 12 bytes
	if _, err := rand.Read(nonce); err != nil {
		return nil, fmt.Errorf("failed to generate nonce: %w", err)
	}

	// Seal prepends nonce so the receiver can split it off
	return gcm.Seal(nonce, nonce, plaintext, nil), nil
}

// DecryptPayload decrypts encTxData produced by EncryptPayload.
// encKey must be the 32-byte value from DerivePaymentKey(ss).
// Returns a non-nil error if encKey is wrong or the ciphertext was tampered —
// this is the implicit "not for me" signal Bob uses when scanning the chain.
func DecryptPayload(encKey, encTxData []byte) (tokenId, amount *big.Int, err error) {
	block, err := aes.NewCipher(encKey)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to create AES cipher: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to create GCM: %w", err)
	}

	nonceSize := gcm.NonceSize()
	if len(encTxData) < nonceSize {
		return nil, nil, fmt.Errorf("ciphertext too short")
	}

	nonce, ct := encTxData[:nonceSize], encTxData[nonceSize:]
	plaintext, err := gcm.Open(nil, nonce, ct, nil)
	if err != nil {
		// Deliberately vague: wrong key and tampered ciphertext are indistinguishable
		return nil, nil, fmt.Errorf("decryption failed: payload not addressed to this key")
	}

	if len(plaintext) != 64 {
		return nil, nil, fmt.Errorf("unexpected plaintext length: %d", len(plaintext))
	}

	tokenId = new(big.Int).SetBytes(plaintext[:32])
	amount = new(big.Int).SetBytes(plaintext[32:])
	return tokenId, amount, nil
}

// --- Token unique IDs ---

// Erc20UniqueId computes the unique ID for an ERC-20 token commitment
func Erc20UniqueId(contractAddress, amount *big.Int) (*big.Int, error) {
	return poseidon.Hash([]*big.Int{contractAddress, amount})
}

// Erc20Commitment computes a single-hash ERC20 commitment (legacy, interactive flow).
// Deprecated: use Erc20CommitmentV2 for the non-interactive flow.
func Erc20Commitment(contractAddress, amount, publicKey, salt *big.Int) (*big.Int, error) {
	return poseidon.Hash([]*big.Int{contractAddress, amount, publicKey, salt})
}

// Erc20CommitmentV2 computes the ERC20 commitment for the non-interactive flow.
//
//	C = Poseidon(pk_spend, saltB_field, amount, tokenId)
//
// saltB_field must be the output of SaltBToField — the KEM shared secret
// reduced mod SNARK_SCALAR_FIELD so it fits inside the ZK circuit.
func Erc20CommitmentV2(pkSpend, saltBField, amount, tokenId *big.Int) (*big.Int, error) {
	return poseidon.Hash([]*big.Int{pkSpend, saltBField, amount, tokenId})
}

// WithdrawChangeSalt is the salt the change note of every Payment-family
// proof, a payment or a withdrawal, must use: Poseidon(sk, nullifier0), where
// sk is the owner's spend key and nullifier0 the nullifier of the proof's
// first input, which must be a real note. The Payment-family circuits
// (enygma_retail_payments' templates, which enygma_dvp's gnark server proves
// too) enforce both, and BoundPaymentProof uses it for a payment's change, so
// the change note never depends on its EncryptedNote, which the proof does not
// bind (whoever settles a receipt first can drop or replace those ciphertexts).
func WithdrawChangeSalt(sk, nullifier0 *big.Int) (*big.Int, error) {
	return poseidon.Hash([]*big.Int{sk, nullifier0})
}

// WithdrawChangeNote rebuilds a withdrawal's change note from public data and
// the owner's spend key: nullifier0 is in the withdrawal's Nullifier event,
// and changeValue is the spent notes' total minus the PartialWithdrawal
// amount (and minus the relayer fee, the statement's Fee, for a relayed one). The
// commitment equals the PartialWithdrawal event's changeCommitment.
func WithdrawChangeNote(sk, nullifier0, changeValue, tokenId *big.Int) (salt, commitment *big.Int, err error) {
	salt, err = WithdrawChangeSalt(sk, nullifier0)
	if err != nil {
		return nil, nil, err
	}
	pk, err := GetPublicKey(sk)
	if err != nil {
		return nil, nil, err
	}
	commitment, err = Erc20CommitmentV2(pk, salt, changeValue, tokenId)
	return salt, commitment, err
}

// swapRevertDomain separates SwapRevertSalt from WithdrawChangeSalt, which
// hashes the same (sk, nullifier) pair.
var swapRevertDomain = new(big.Int).SetBytes([]byte("enygma.dvp.swapRevert"))

// SwapRevertSalt is the salt of a DvP initiator's revert note (revertCommitA):
// Poseidon(sk, nullifier, swapRevertDomain), where sk is the initiator's spend
// key and nullifier the swap input's. claimSwapTimeout spends the input and
// inserts revertCommitA in its place, so the refund is only reachable through
// this salt; deriving it means a wallet never has to store it.
func SwapRevertSalt(sk, nullifier *big.Int) (*big.Int, error) {
	return poseidon.Hash([]*big.Int{sk, nullifier, swapRevertDomain})
}

// SwapRevertNote rebuilds a timed-out swap's refund note from the initiator's
// spend key and public data: nullifier is statement[3] of the initiator's
// receipt (the Nullifier event of its submission), value and tokenId those of
// the swapped input. The commitment equals the receipt's revertCommitA.
func SwapRevertNote(sk, nullifier, value, tokenId *big.Int) (salt, commitment *big.Int, err error) {
	salt, err = SwapRevertSalt(sk, nullifier)
	if err != nil {
		return nil, nil, err
	}
	pk, err := GetPublicKey(sk)
	if err != nil {
		return nil, nil, err
	}
	commitment, err = Erc20CommitmentV2(pk, salt, value, tokenId)
	return salt, commitment, err
}

// Erc721UniqueId computes the unique ID for an ERC-721 token commitment
func Erc721UniqueId(contractAddress, tokenId *big.Int) (*big.Int, error) {
	return poseidon.Hash([]*big.Int{contractAddress, tokenId})
}

// Erc721Commitment computes the ERC721 commitment using the unified V2 formula:
//
//	C = Poseidon(pk_spend, salt, 1, tokenId)
//
// The amount is always 1 for non-fungible tokens.
func Erc721Commitment(tokenId, publicKey, salt *big.Int) (*big.Int, error) {
	return Erc20CommitmentV2(publicKey, salt, big.NewInt(1), tokenId)
}

// Erc1155UniqueId computes the unique ID for an ERC-1155 token commitment
func Erc1155UniqueId(contractAddress, tokenId, amount *big.Int) (*big.Int, error) {
	uid1, err := poseidon.Hash([]*big.Int{contractAddress, tokenId})
	if err != nil {
		return nil, err
	}
	return poseidon.Hash([]*big.Int{uid1, amount})
}

// Erc1155Commitment computes the ERC1155 commitment using the unified V2 formula:
//
//	C = Poseidon(pk_spend, salt, amount, tokenId)
//
// contractAddress is no longer part of the commitment; it is handled separately
// via the asset-group Merkle proof.
func Erc1155Commitment(tokenId, amount, publicKey, salt *big.Int) (*big.Int, error) {
	return Erc20CommitmentV2(publicKey, salt, amount, tokenId)
}

// --- Hash functions ---

// Pedersen computes a Pedersen-like commitment using Poseidon: H(amount, random)
func Pedersen(amount, random *big.Int) (*big.Int, error) {
	return poseidon.Hash([]*big.Int{amount, random})
}

// Keccak256 computes keccak256(preimage) mod SNARK_SCALAR_FIELD
func Keccak256(preimage []byte) *big.Int {
	hasher := sha3.NewLegacyKeccak256()
	hasher.Write(preimage)
	hash := hasher.Sum(nil)

	result := new(big.Int).SetBytes(hash)
	result.Mod(result, SNARK_SCALAR_FIELD)
	return result
}
