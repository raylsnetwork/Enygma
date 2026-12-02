// export_verifier writes the Solidity verifier of the committed PrivateMint
// verifying key as enygma_dvp's PrivateMintVerifier.sol: gnark's BN254
// Groth16 verifier, with the contract named PrivateMintVerifier. Both
// deployments deploy enygma_dvp's build of that file (the retail one through
// scripts/copy_dvp_abis.sh), and main_test.go fails while the committed file
// is not this key's verifier.
//
// Usage (run from gnark_circuits/ directory), after a PrivateMint keygen:
//
//	go run ./cmd/export_verifier/ ../../enygma_dvp/contracts/core/contracts/PrivateMintVerifier.sol
package main

import (
	"bytes"
	"fmt"
	"io"
	"log"
	"os"

	"github.com/consensys/gnark-crypto/ecc"
	"github.com/consensys/gnark/backend/groth16"
)

// vkPath is the committed PrivateMint verifying key, from gnark_circuits/.
const vkPath = "scripts/keys/PrivateMintVK.key"

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "Usage: go run ./cmd/export_verifier/ <output.sol>")
		os.Exit(1)
	}
	outPath := os.Args[1]

	var sol bytes.Buffer
	if err := exportVerifier(vkPath, &sol); err != nil {
		log.Fatal(err)
	}
	if err := os.WriteFile(outPath, sol.Bytes(), 0o644); err != nil {
		log.Fatalf("write output: %v", err)
	}
	fmt.Printf("exported %s → %s\n", vkPath, outPath)
}

// exportVerifier writes the Solidity verifier of the verifying key at path to
// w, as gnark exports it but with the contract named PrivateMintVerifier.
func exportVerifier(path string, w io.Writer) error {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open VK: %w", err)
	}
	defer f.Close()

	vk := groth16.NewVerifyingKey(ecc.BN254)
	if _, err := vk.ReadFrom(f); err != nil {
		return fmt.Errorf("read VK: %w", err)
	}
	var sol bytes.Buffer
	if err := vk.ExportSolidity(&sol); err != nil {
		return fmt.Errorf("ExportSolidity: %w", err)
	}
	named := bytes.Replace(sol.Bytes(), []byte("\ncontract Verifier {"), []byte("\ncontract PrivateMintVerifier {"), 1)
	_, err = w.Write(named)
	return err
}
