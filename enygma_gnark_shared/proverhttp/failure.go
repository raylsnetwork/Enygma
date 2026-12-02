package proverhttp

import (
	"errors"
	"fmt"

	cs "github.com/consensys/gnark/constraint/bn254"
	"github.com/consensys/gnark/logger"
)

// WitnessFailure is what a proving server says when the request's numbers do
// not build the circuit's witness. gnark's error can quote the number it
// could not read, so it is not passed on.
const WitnessFailure = "the request's values do not form this circuit's witness"

// ProveFailure says why groth16.Prove failed without quoting the witness.
// When a witness does not satisfy the circuit, gnark's error carries the
// values of the failing constraint's operands, which are witness values (an
// amount, a note's salt); only the constraint's number is kept. Any other
// proving error is reported without its text, which can come from a hint
// and quote its inputs.
func ProveFailure(err error) string {
	var unsatisfied *cs.UnsatisfiedConstraintError
	if errors.As(err, &unsatisfied) {
		return fmt.Sprintf("constraint #%d is not satisfied", unsatisfied.CID)
	}
	return "proving failed"
}

// SilenceGnarkLog turns gnark's global logger off. On a witness that does
// not satisfy the circuit, gnark's solver logs the failing constraint with
// its operands' values; a proving server writes none of them.
func SilenceGnarkLog() {
	logger.Disable()
}
