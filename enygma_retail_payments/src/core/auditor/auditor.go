package auditor

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdsa"
	"crypto/mlkem"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"math/big"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"
	"golang.org/x/crypto/hkdf"
)

// hkdfInfo domain-separates the audit key from the payment salt and channel key.
const hkdfInfo = "enygma-audit-view-key-v1"

// AuditorKeyPair holds the auditor's keys: an ML-KEM-768 keypair and a
// secp256k1 signing key.
// EncapsKey (1184 bytes) is published so users can encrypt for the auditor at
// registration time. DecapsKey is kept secret and used to recover user view keys.
// SignKey signs the auditor's attestations of registrations (AttestEscrow).
// The UserRegistry takes a registration only with an attestation by its
// auditorSigner, so that must be Signer, SignKey's address.
type AuditorKeyPair struct {
	DecapsKey *mlkem.DecapsulationKey768
	EncapsKey []byte // 1184-byte encapsulation key, safe to publish
	SignKey   *ecdsa.PrivateKey
	Signer    common.Address
}

// NewAuditorKeyPair generates a fresh ML-KEM-768 auditor keypair and a fresh
// signing key.
func NewAuditorKeyPair() (*AuditorKeyPair, error) {
	dk, err := mlkem.GenerateKey768()
	if err != nil {
		return nil, fmt.Errorf("auditor keygen: %w", err)
	}
	sk, err := crypto.GenerateKey()
	if err != nil {
		return nil, fmt.Errorf("auditor signing keygen: %w", err)
	}
	return &AuditorKeyPair{
		DecapsKey: dk,
		EncapsKey: dk.EncapsulationKey().Bytes(),
		SignKey:   sk,
		Signer:    crypto.PubkeyToAddress(sk.PublicKey),
	}, nil
}

// EncryptViewKeyForAuditor encrypts the user's ML-KEM decapsulation key (sk_view)
// for the auditor. Returns (mlKemCt, aesCt) to be published on-chain at registration.
//
// Protocol:
//
//	ss, mlKemCt = Encapsulate(auditorPK)
//	enc_key     = HKDF-SHA256(ss, info="enygma-audit-view-key-v1")
//	aesCt       = AES-256-GCM(enc_key, userDK.Bytes(), AAD=mlKemCt)
//
// Passing mlKemCt as AAD binds both ciphertexts: if mlKemCt is swapped on-chain,
// AES-GCM authentication fails and AuditorDecryptViewKey returns an error.
func EncryptViewKeyForAuditor(
	auditorPK []byte,
	userDK *mlkem.DecapsulationKey768,
) (mlKemCt, aesCt []byte, err error) {
	ek, err := mlkem.NewEncapsulationKey768(auditorPK)
	if err != nil {
		return nil, nil, fmt.Errorf("invalid auditor encapsulation key: %w", err)
	}
	ss, mlKemCt := ek.Encapsulate()

	encKey := deriveAuditKey(ss)
	aesCt, err = aesGCMEncryptWithAAD(encKey, userDK.Bytes(), mlKemCt)
	if err != nil {
		return nil, nil, fmt.Errorf("encrypt view key for auditor: %w", err)
	}
	return mlKemCt, aesCt, nil
}

// AuditorDecryptViewKey recovers a user's ML-KEM decapsulation key (sk_view) from
// the ciphertext pair published on-chain at registration.
//
// Protocol:
//
//	ss      = Decapsulate(auditorDK, mlKemCt)
//	enc_key = HKDF-SHA256(ss, info="enygma-audit-view-key-v1")
//	seed    = AES-256-GCM-decrypt(enc_key, aesCt, AAD=mlKemCt)
//	sk_view = NewDecapsulationKey768(seed)
//
// Returns an error if auditorDK is wrong or if either ciphertext was tampered with.
func AuditorDecryptViewKey(
	auditorDK *mlkem.DecapsulationKey768,
	mlKemCt []byte,
	aesCt []byte,
) (*mlkem.DecapsulationKey768, error) {
	ss, err := auditorDK.Decapsulate(mlKemCt)
	if err != nil {
		return nil, fmt.Errorf("decapsulate audit capsule: %w", err)
	}

	encKey := deriveAuditKey(ss)
	seed, err := aesGCMDecryptWithAAD(encKey, aesCt, mlKemCt)
	if err != nil {
		return nil, fmt.Errorf("decrypt view key: %w", err)
	}

	userDK, err := mlkem.NewDecapsulationKey768(seed)
	if err != nil {
		return nil, fmt.Errorf("parse recovered decapsulation key: %w", err)
	}
	return userDK, nil
}

// AuditCheck is what the auditor finds in one registration's audit
// ciphertexts. The UserRegistry cannot open them, so it checks only their
// lengths and the auditor's attestation: the auditor makes this check before
// it attests a registration (AttestEscrow), and again on every registration
// the registry holds (userregistry.AuditRegistrations). Ciphertexts that do
// not open, or that open to a view key other than the registered one, leave
// the auditor unable to read the user's notes.
type AuditCheck struct {
	// ViewKey is the view key the ciphertexts open to, nil if they do not
	// open: they are junk, or encrypted to another auditor.
	ViewKey *mlkem.DecapsulationKey768
	// Matches says ViewKey's encapsulation key is the registered pkView.
	Matches bool
}

// Opens says the ciphertexts opened to a view key.
func (c AuditCheck) Opens() bool { return c.ViewKey != nil }

// CheckAuditCiphertexts opens a registration's audit ciphertexts with
// auditorDK and checks the view key they open to against pkView, the view key
// the user registered.
func CheckAuditCiphertexts(auditorDK *mlkem.DecapsulationKey768, mlKemCt, aesCt, pkView []byte) AuditCheck {
	view, err := AuditorDecryptViewKey(auditorDK, mlKemCt, aesCt)
	if err != nil {
		return AuditCheck{}
	}
	return AuditCheck{ViewKey: view, Matches: bytes.Equal(view.EncapsulationKey().Bytes(), pkView)}
}

// Why AttestEscrow refuses a registration.
var (
	// ErrEscrowUnreadable: the audit ciphertexts do not open with the
	// auditor's key. They are junk, or encrypted to another auditor.
	ErrEscrowUnreadable = errors.New("audit ciphertexts do not open with the auditor's key")
	// ErrEscrowMismatch: the audit ciphertexts open, but to a view key other
	// than the one being registered.
	ErrEscrowMismatch = errors.New("audit ciphertexts open to a view key other than pkView")
)

// AttestEscrow is the auditor's side of a registration. It checks the
// registration's audit ciphertexts with CheckAuditCiphertexts and, only if
// they open to the view key pkView, signs the registration's attestation
// (AttestationDigest) for the UserRegistry at registryAddr on chainID. It
// refuses any other with an error wrapping ErrEscrowUnreadable or
// ErrEscrowMismatch. pkSpend is signed as given: the auditor never sees
// sk_spend, so it cannot check it; signing it keeps the attestation from
// being used with another pkSpend.
// The signature is 65 bytes, r || s || v with v 27 or 28, as
// UserRegistry.register takes it.
func AttestEscrow(
	kp *AuditorKeyPair,
	chainID *big.Int,
	registryAddr common.Address,
	user common.Address,
	pkSpend *big.Int,
	pkView, mlKemCt, aesCt []byte,
) ([]byte, error) {
	if kp.SignKey == nil {
		return nil, errors.New("the auditor has no signing key")
	}
	check := CheckAuditCiphertexts(kp.DecapsKey, mlKemCt, aesCt, pkView)
	if !check.Opens() {
		return nil, fmt.Errorf("refuse to attest %s: %w", user.Hex(), ErrEscrowUnreadable)
	}
	if !check.Matches {
		return nil, fmt.Errorf("refuse to attest %s: %w", user.Hex(), ErrEscrowMismatch)
	}
	digest := AttestationDigest(chainID, registryAddr, user, pkSpend, pkView, mlKemCt, aesCt)
	sig, err := crypto.Sign(digest.Bytes(), kp.SignKey)
	if err != nil {
		return nil, fmt.Errorf("sign attestation: %w", err)
	}
	sig[64] += 27
	return sig, nil
}

// AttestationDigest is the EIP-712 digest the auditor signs for one
// registration, the one UserRegistry.attestationDigest computes: an
// EscrowAttestation of the user's address, pkSpend and the keccak256 of pkView
// and of each audit ciphertext, in the domain ("Enygma UserRegistry", "1",
// chainID, registryAddr). The address and the domain keep an attestation from
// being used for another user, on another chain or on another registry.
func AttestationDigest(
	chainID *big.Int,
	registryAddr common.Address,
	user common.Address,
	pkSpend *big.Int,
	pkView, mlKemAuditCt, aesAuditCt []byte,
) common.Hash {
	word := func(b []byte) []byte { return common.LeftPadBytes(b, 32) }
	domain := crypto.Keccak256(
		crypto.Keccak256([]byte("EIP712Domain(string name,string version,uint256 chainId,address verifyingContract)")),
		crypto.Keccak256([]byte("Enygma UserRegistry")),
		crypto.Keccak256([]byte("1")),
		word(chainID.Bytes()),
		word(registryAddr.Bytes()),
	)
	structHash := crypto.Keccak256(
		crypto.Keccak256([]byte("EscrowAttestation(address user,uint256 pkSpend,bytes pkView,bytes mlKemAuditCt,bytes aesAuditCt)")),
		word(user.Bytes()),
		word(pkSpend.Bytes()),
		crypto.Keccak256(pkView),
		crypto.Keccak256(mlKemAuditCt),
		crypto.Keccak256(aesAuditCt),
	)
	return common.BytesToHash(crypto.Keccak256([]byte("\x19\x01"), domain, structHash))
}

// deriveAuditKey runs HKDF-SHA256 over the ML-KEM shared secret to produce a
// 32-byte AES key. The fixed info string domain-separates this from the note
// salt (info="note salt"), the note encryption key (info="encryption key") and
// the channel key (info="enygma-channel-key-v1").
func deriveAuditKey(ss []byte) [32]byte {
	r := hkdf.New(sha256.New, ss, nil, []byte(hkdfInfo))
	var key [32]byte
	io.ReadFull(r, key[:]) //nolint:errcheck — hkdf.Reader never errors
	return key
}

// aesGCMEncryptWithAAD encrypts plaintext with AES-256-GCM, authenticating aad
// as associated data without encrypting it. Output: nonce(12) || ciphertext+tag.
func aesGCMEncryptWithAAD(key [32]byte, plaintext, aad []byte) ([]byte, error) {
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, err
	}
	return gcm.Seal(nonce, nonce, plaintext, aad), nil
}

// aesGCMDecryptWithAAD decrypts a ciphertext produced by aesGCMEncryptWithAAD.
// Returns an error if the key, AAD, or ciphertext has been tampered with.
func aesGCMDecryptWithAAD(key [32]byte, ct, aad []byte) ([]byte, error) {
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	if len(ct) < gcm.NonceSize() {
		return nil, fmt.Errorf("ciphertext too short")
	}
	nonce, ciphertext := ct[:gcm.NonceSize()], ct[gcm.NonceSize():]
	return gcm.Open(nil, nonce, ciphertext, aad)
}
