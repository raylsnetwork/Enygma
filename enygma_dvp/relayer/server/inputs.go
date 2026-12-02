package server

import (
	"fmt"
	"log"
	"math/big"
)

// The limits a request's decimal numbers are checked against. go-ethereum's
// ABI encoder keeps only the low 256 bits of a uint256 argument, so a number
// past its limit would be sent as another number than the one the relayer
// checked, recorded and claimed: n and n + 2^256 are the same calldata but
// two in-flight claims (claimNullifiers).
var (
	// snarkScalarField is BN254's scalar field order r: every public signal,
	// salt, token id and amount is an element of it.
	snarkScalarField, _ = new(big.Int).SetString("21888242871839275222246405745257275088548364400416034343698204186575808495617", 10)
	// snarkBaseField is BN254's base field order q: a proof's coordinates are
	// elements of it.
	snarkBaseField, _ = new(big.Int).SetString("21888242871839275222246405745257275088696311157297823662689037894645226208583", 10)
	// uint256Limit is 2^256: a vault id is a uint256.
	uint256Limit = new(big.Int).Lsh(big.NewInt(1), 256)
)

// parseUint parses s as a decimal number in [0, limit), so each value has
// one spelling as the relayer keys and records it and one encoding on chain.
// field names it in the error.
func parseUint(field, s string, limit *big.Int) (*big.Int, error) {
	n, ok := new(big.Int).SetString(s, 10)
	if !ok {
		return nil, fmt.Errorf("invalid %s: %q", field, s)
	}
	if n.Sign() < 0 || n.Cmp(limit) >= 0 {
		return nil, fmt.Errorf("invalid %s: %q is outside [0, %s)", field, s, limit)
	}
	return n, nil
}

// parseProof parses a Groth16 proof's eight coordinates, each below q.
func parseProof(field string, raw [8]string) ([8]*big.Int, error) {
	var proof [8]*big.Int
	for i, s := range raw {
		n, err := parseUint(fmt.Sprintf("%s[%d]", field, i), s, snarkBaseField)
		if err != nil {
			return proof, err
		}
		proof[i] = n
	}
	return proof, nil
}

// parseSignals parses a statement's public signals, each below r.
func parseSignals(field string, raw []string) ([]*big.Int, error) {
	sig := make([]*big.Int, len(raw))
	for i, s := range raw {
		n, err := parseUint(fmt.Sprintf("%s[%d]", field, i), s, snarkScalarField)
		if err != nil {
			return nil, err
		}
		sig[i] = n
	}
	return sig, nil
}

// The sizes of a note's discovery data on the capsule routes, which the
// relayer pays to publish (calldata, and the Payment event's data again).
const (
	// capsuleLen is an ML-KEM-768 ciphertext's length.
	capsuleLen = 1088
	// maxSealedNote caps the AES-GCM note under the capsule's key: 12-byte
	// nonce, token id and amount (64), 16-byte tag, 92 bytes, with room for
	// a change of format.
	maxSealedNote = 256
)

// checkNoteCiphertexts checks a capsule route's capsule and sealed note,
// named capsuleField and sealedField in the request: a capsule of capsuleLen
// bytes and a note of 1 to maxSealedNote bytes, or, when emptyAllowed, both
// empty (the USDr fee leg publishes no note for anyone to find).
func checkNoteCiphertexts(capsuleField, sealedField string, capsule, sealed []byte, emptyAllowed bool) error {
	if emptyAllowed && len(capsule) == 0 && len(sealed) == 0 {
		return nil
	}
	if len(capsule) != capsuleLen {
		return fmt.Errorf("%s must be %d bytes (an ML-KEM-768 capsule), got %d", capsuleField, capsuleLen, len(capsule))
	}
	if len(sealed) == 0 || len(sealed) > maxSealedNote {
		return fmt.Errorf("%s must be 1 to %d bytes, got %d", sealedField, maxSealedNote, len(sealed))
	}
	return nil
}

// chainUnavailable is what a client is told about a call to the relayer's
// chain node that failed for a reason other than a revert.
const chainUnavailable = "the relayer's call to its chain node failed (the cause is in the relayer's log)"

// chainCallError is a call to the chain node that failed for a reason other
// than a revert (a refused or reset connection, a timeout, a node error).
// Its text names only the step: go-ethereum's transport errors quote the RPC
// URL, and with it a hosted provider's key, so the cause is logged where the
// error is made and never reaches a response.
type chainCallError struct {
	step  string
	cause error
}

func (e *chainCallError) Error() string { return e.step + ": " + chainUnavailable }
func (e *chainCallError) Unwrap() error { return e.cause }

// chainError logs cause and returns it as a chainCallError for step.
func chainError(step string, cause error) error {
	log.Printf("[relay] %s: %v", step, cause)
	return &chainCallError{step: step, cause: cause}
}
