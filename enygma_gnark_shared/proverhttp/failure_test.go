package proverhttp

import (
	"bytes"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"testing"

	"github.com/consensys/gnark-crypto/ecc"
	"github.com/consensys/gnark/backend/groth16"
	"github.com/consensys/gnark/frontend"
	"github.com/consensys/gnark/frontend/cs/r1cs"
	"github.com/consensys/gnark/logger"
	"github.com/rs/zerolog"
)

// equalCircuit holds when the private Secret equals the public Claim.
type equalCircuit struct {
	Secret frontend.Variable
	Claim  frontend.Variable `gnark:",public"`
}

func (c *equalCircuit) Define(api frontend.API) error {
	api.AssertIsEqual(c.Secret, c.Claim)
	return nil
}

// secret is the private input of failedProve's witness.
const secret = "424242"

// failedProve proves equalCircuit for a secret that is not the public
// claim, and returns groth16.Prove's error.
func failedProve(t *testing.T) error {
	t.Helper()
	ccs, err := frontend.Compile(ecc.BN254.ScalarField(), r1cs.NewBuilder, &equalCircuit{})
	if err != nil {
		t.Fatal(err)
	}
	pk, _, err := groth16.Setup(ccs)
	if err != nil {
		t.Fatal(err)
	}
	w, err := frontend.NewWitness(&equalCircuit{Secret: secret, Claim: 7}, ecc.BN254.ScalarField())
	if err != nil {
		t.Fatal(err)
	}
	_, err = groth16.Prove(ccs, pk, w)
	if err == nil {
		t.Fatal("groth16.Prove accepted a witness that does not satisfy the circuit")
	}
	return err
}

func TestProveFailureKeepsOnlyTheConstraintNumber(t *testing.T) {
	err := failedProve(t)
	if !strings.Contains(err.Error(), secret) {
		t.Fatalf("gnark's error %q no longer quotes the witness; the test cannot show it is dropped", err)
	}
	for _, e := range []error{err, fmt.Errorf("prove: %w", err)} {
		got := ProveFailure(e)
		if !regexp.MustCompile(`^constraint #\d+ is not satisfied$`).MatchString(got) {
			t.Errorf("ProveFailure(%q) = %q, want only the constraint's number", e, got)
		}
	}
	if got := ProveFailure(errors.New("hint failed on input " + secret)); got != "proving failed" {
		t.Errorf("another proving error: ProveFailure = %q, want %q", got, "proving failed")
	}
}

func TestSilenceGnarkLogKeepsTheWitnessOutOfTheLog(t *testing.T) {
	var log bytes.Buffer
	logger.Set(zerolog.New(&log))
	t.Cleanup(logger.Disable)

	_ = failedProve(t)
	if !strings.Contains(log.String(), secret) {
		t.Fatalf("gnark's log %q no longer quotes the witness; the test cannot show it is silenced", log.String())
	}

	log.Reset()
	SilenceGnarkLog()
	_ = failedProve(t)
	if log.Len() != 0 {
		t.Errorf("gnark logged %q after SilenceGnarkLog", log.String())
	}
}
