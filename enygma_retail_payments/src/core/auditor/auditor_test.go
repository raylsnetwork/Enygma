package auditor

import (
	"bytes"
	"crypto/mlkem"
	"errors"
	"math/big"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/common/math"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/signer/core/apitypes"
)

// The contract cannot open a registration's audit ciphertexts (#434), so the
// auditor checks what they open to: the view key the user encrypted to it,
// which must be the one they registered.
func TestCheckAuditCiphertexts(t *testing.T) {
	auditor, err := NewAuditorKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	view := newViewKey(t)
	pkView := view.EncapsulationKey().Bytes()
	mlKemCt, aesCt, err := EncryptViewKeyForAuditor(auditor.EncapsKey, view)
	if err != nil {
		t.Fatal(err)
	}

	t.Run("an honest registration opens to the registered view key", func(t *testing.T) {
		c := CheckAuditCiphertexts(auditor.DecapsKey, mlKemCt, aesCt, pkView)
		if !c.Opens() || !c.Matches {
			t.Fatalf("opens %v, matches %v; want both", c.Opens(), c.Matches)
		}
		if !bytes.Equal(c.ViewKey.Bytes(), view.Bytes()) {
			t.Error("recovered a view key other than the one encrypted")
		}
	})

	t.Run("well-sized junk does not open", func(t *testing.T) {
		// The lengths UserRegistry.register accepts: a capsule and a
		// nonce, the 64-byte seed and the GCM tag.
		junkKem, junkAes := bytes.Repeat([]byte{0xab}, 1088), bytes.Repeat([]byte{0xcd}, 92)
		c := CheckAuditCiphertexts(auditor.DecapsKey, junkKem, junkAes, pkView)
		if c.Opens() || c.Matches {
			t.Fatalf("opens %v, matches %v; want neither", c.Opens(), c.Matches)
		}
	})

	t.Run("ciphertexts encrypted to another auditor do not open", func(t *testing.T) {
		other, err := NewAuditorKeyPair()
		if err != nil {
			t.Fatal(err)
		}
		c := CheckAuditCiphertexts(other.DecapsKey, mlKemCt, aesCt, pkView)
		if c.Opens() || c.Matches {
			t.Fatalf("opens %v, matches %v; want neither", c.Opens(), c.Matches)
		}
	})

	t.Run("ciphertexts of another view key open but do not match", func(t *testing.T) {
		registered := newViewKey(t).EncapsulationKey().Bytes()
		c := CheckAuditCiphertexts(auditor.DecapsKey, mlKemCt, aesCt, registered)
		if !c.Opens() || c.Matches {
			t.Fatalf("opens %v, matches %v; want opens and no match", c.Opens(), c.Matches)
		}
	})
}

func newViewKey(t *testing.T) *mlkem.DecapsulationKey768 {
	t.Helper()
	k, err := mlkem.GenerateKey768()
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// The registration every attestation test attests: on which registry, for
// which user and spend key.
var (
	testChain    = big.NewInt(1337)
	testRegistry = common.HexToAddress("0x00000000000000000000000000000000000000aa")
	testUser     = common.HexToAddress("0x00000000000000000000000000000000000000bb")
	testPkSpend  = big.NewInt(0xA11CE)
)

// auditCiphertextsOf returns a fresh view key and its audit ciphertexts to kp.
func auditCiphertextsOf(t *testing.T, kp *AuditorKeyPair) (view *mlkem.DecapsulationKey768, mlKemCt, aesCt []byte) {
	t.Helper()
	view = newViewKey(t)
	mlKemCt, aesCt, err := EncryptViewKeyForAuditor(kp.EncapsKey, view)
	if err != nil {
		t.Fatal(err)
	}
	return view, mlKemCt, aesCt
}

func newAuditor(t *testing.T) *AuditorKeyPair {
	t.Helper()
	kp, err := NewAuditorKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	return kp
}

// The auditor attests a registration whose audit ciphertexts open to the view
// key being registered: a 65-byte signature with a low s, as the UserRegistry
// takes it, by the auditor's signer over the registration's digest.
func TestAttestEscrowSignsARegistrationItCanRead(t *testing.T) {
	kp := newAuditor(t)
	view, mlKemCt, aesCt := auditCiphertextsOf(t, kp)
	pkView := view.EncapsulationKey().Bytes()
	sig, err := AttestEscrow(kp, testChain, testRegistry, testUser, testPkSpend, pkView, mlKemCt, aesCt)
	if err != nil {
		t.Fatalf("AttestEscrow: %v", err)
	}
	if len(sig) != 65 || (sig[64] != 27 && sig[64] != 28) {
		t.Fatalf("signature %x is not r || s || v with v 27 or 28", sig)
	}
	halfN := new(big.Int).Rsh(crypto.S256().Params().N, 1)
	if s := new(big.Int).SetBytes(sig[32:64]); s.Cmp(halfN) > 0 {
		t.Errorf("signature has a high s, which the UserRegistry refuses")
	}
	digest := AttestationDigest(testChain, testRegistry, testUser, testPkSpend, pkView, mlKemCt, aesCt)
	raw := append([]byte(nil), sig...)
	raw[64] -= 27
	pub, err := crypto.SigToPub(digest.Bytes(), raw)
	if err != nil || crypto.PubkeyToAddress(*pub) != kp.Signer {
		t.Fatalf("the signature does not recover to the auditor's signer (err %v)", err)
	}
}

// A user escrows one view key and registers another: the audit ciphertexts
// open, but the auditor would hold a decoy. It signs nothing.
func TestAttestEscrowRefusesAuditCiphertextsOfAnotherViewKey(t *testing.T) {
	kp := newAuditor(t)
	_, mlKemCt, aesCt := auditCiphertextsOf(t, kp) // the decoy's
	registered := newViewKey(t).EncapsulationKey().Bytes()
	sig, err := AttestEscrow(kp, testChain, testRegistry, testUser, testPkSpend, registered, mlKemCt, aesCt)
	if !errors.Is(err, ErrEscrowMismatch) || sig != nil {
		t.Fatalf("AttestEscrow = %x, %v; want no signature and ErrEscrowMismatch", sig, err)
	}
}

// Well-sized junk, and ciphertexts encrypted to another auditor, do not open:
// the auditor signs neither.
func TestAttestEscrowRefusesAuditCiphertextsItCannotOpen(t *testing.T) {
	kp := newAuditor(t)
	view, mlKemCt, aesCt := auditCiphertextsOf(t, newAuditor(t))
	pkView := view.EncapsulationKey().Bytes()
	for name, cts := range map[string][2][]byte{
		"junk":            {bytes.Repeat([]byte{0xab}, 1088), bytes.Repeat([]byte{0xcd}, 92)},
		"another auditor": {mlKemCt, aesCt},
	} {
		t.Run(name, func(t *testing.T) {
			sig, err := AttestEscrow(kp, testChain, testRegistry, testUser, testPkSpend, pkView, cts[0], cts[1])
			if !errors.Is(err, ErrEscrowUnreadable) || sig != nil {
				t.Fatalf("AttestEscrow = %x, %v; want no signature and ErrEscrowUnreadable", sig, err)
			}
		})
	}
}

// An auditor key pair made without a signing key (ML-KEM keys alone) attests
// nothing, with an error.
func TestAttestEscrowNeedsASigningKey(t *testing.T) {
	kp := newAuditor(t)
	view, mlKemCt, aesCt := auditCiphertextsOf(t, kp)
	reader := &AuditorKeyPair{DecapsKey: kp.DecapsKey, EncapsKey: kp.EncapsKey}
	sig, err := AttestEscrow(reader, testChain, testRegistry, testUser, testPkSpend, view.EncapsulationKey().Bytes(), mlKemCt, aesCt)
	if err == nil || sig != nil {
		t.Fatalf("AttestEscrow without a signing key = %x, %v; want an error", sig, err)
	}
}

// The digest is the EIP-712 hash of the EscrowAttestation typed data, as
// go-ethereum's typed-data signer computes it, so a standard signer (a
// wallet's eth_signTypedData_v4, a key service) signs the same bytes.
func TestAttestationDigestIsTheEIP712HashOfItsTypedData(t *testing.T) {
	kp := newAuditor(t)
	view, mlKemCt, aesCt := auditCiphertextsOf(t, kp)
	pkView := view.EncapsulationKey().Bytes()
	typed := apitypes.TypedData{
		Types: apitypes.Types{
			"EIP712Domain": {
				{Name: "name", Type: "string"}, {Name: "version", Type: "string"},
				{Name: "chainId", Type: "uint256"}, {Name: "verifyingContract", Type: "address"},
			},
			"EscrowAttestation": {
				{Name: "user", Type: "address"}, {Name: "pkSpend", Type: "uint256"}, {Name: "pkView", Type: "bytes"},
				{Name: "mlKemAuditCt", Type: "bytes"}, {Name: "aesAuditCt", Type: "bytes"},
			},
		},
		PrimaryType: "EscrowAttestation",
		Domain: apitypes.TypedDataDomain{Name: "Enygma UserRegistry", Version: "1",
			ChainId: (*math.HexOrDecimal256)(testChain), VerifyingContract: testRegistry.Hex()},
		Message: apitypes.TypedDataMessage{
			"user": testUser.Hex(), "pkSpend": testPkSpend.String(), "pkView": hexutil.Encode(pkView),
			"mlKemAuditCt": hexutil.Encode(mlKemCt), "aesAuditCt": hexutil.Encode(aesCt),
		},
	}
	want, _, err := apitypes.TypedDataAndHash(typed)
	if err != nil {
		t.Fatalf("TypedDataAndHash: %v", err)
	}
	got := AttestationDigest(testChain, testRegistry, testUser, testPkSpend, pkView, mlKemCt, aesCt)
	if !bytes.Equal(got.Bytes(), want) {
		t.Fatalf("AttestationDigest = %x, the typed data hashes to %x", got, want)
	}
}
