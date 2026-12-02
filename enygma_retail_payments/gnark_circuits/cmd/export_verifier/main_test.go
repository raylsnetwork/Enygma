package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

// dvpVerifier is enygma_dvp's PrivateMintVerifier.sol, whose build both
// deployments deploy, from this package's directory.
var dvpVerifier = filepath.Join("..", "..", "..", "..", "enygma_dvp", "contracts", "core", "contracts", "PrivateMintVerifier.sol")

// TestDvpPrivateMintVerifierMatchesCommittedKey fails while enygma_dvp's
// PrivateMintVerifier.sol is not the verifier of the committed PrivateMint
// verifying key, which the gnark server's proofs are made for.
func TestDvpPrivateMintVerifierMatchesCommittedKey(t *testing.T) {
	var want bytes.Buffer
	if err := exportVerifier(filepath.Join("..", "..", vkPath), &want); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(dvpVerifier)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want.Bytes()) {
		t.Fatalf("%s is not the verifier of %s: from gnark_circuits/, run go run ./cmd/export_verifier/ ../../enygma_dvp/contracts/core/contracts/PrivateMintVerifier.sol, then npx hardhat compile in enygma_dvp and scripts/copy_dvp_abis.sh", dvpVerifier, vkPath)
	}
}
