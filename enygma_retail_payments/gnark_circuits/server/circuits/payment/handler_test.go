package payment

import (
	"bytes"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/consensys/gnark/backend/groth16"
	"github.com/gin-gonic/gin"

	pt "enygma_gnark_shared/proverhttp/proverhttptest"

	ht "enygma_retail_payments/gnark_circuits/server/circuits/internal/handlertest"
	"enygma_retail_payments/gnark_circuits/templates"
)

// TestHandler_ReturnsTheProofsPublicWitness drives the payment prove handler
// with throwaway keys: the public signals it returns must be the proof's own
// public witness, as many as its statement length, and the proof must verify
// against them.
func TestHandler_ReturnsTheProofsPublicWitness(t *testing.T) {
	pkPath, vkPath, vk := keys(t)
	c := paymentCase(t, 555)
	proof, signals := ht.Post(t, NewHandler(pkPath, vkPath), c.Request)
	ht.AssertStatementLen(t, signals, templates.PaymentStatementLayout())
	ht.AssertProvedWitness(t, c.Assignment, vk, proof, signals)
}

// TestHandler_ProvesConcurrentRequests sends distinct payments to one
// handler at once: each must come back proving its own payment.
func TestHandler_ProvesConcurrentRequests(t *testing.T) {
	pkPath, vkPath, vk := keys(t)
	var cases []ht.Case
	for salt := int64(1); salt <= 6; salt++ {
		cases = append(cases, paymentCase(t, salt))
	}
	ht.AssertConcurrentProofs(t, NewHandler(pkPath, vkPath), vk, cases)
}

// TestHandler_ReportsItsStats checks the response's stats: the Payment
// circuit, its constraint count, and its compile, prove and verify times.
func TestHandler_ReportsItsStats(t *testing.T) {
	pkPath, vkPath, _ := keys(t)
	empty := templates.NewPaymentCircuit(templates.PaymentConfig)
	ht.AssertStats(t, NewHandler(pkPath, vkPath), paymentCase(t, 555).Request, "Payment", &empty)
}

// TestHandler_FailedProofQuotesNoWitness sends an honest payment whose change
// note carries a made-up salt (a wallet bug), with the statement kept
// consistent with it, so that only the change-salt rule fails. The answer
// names the failing constraint and quotes neither salt: gnark's own error
// quotes the derived one, Poseidon(sk, nullifier0), which blinds the change
// note.
func TestHandler_FailedProofQuotesNoWitness(t *testing.T) {
	pkPath, vkPath, _ := keys(t)
	c := paymentCase(t, 555)
	request := c.Request.(PaymentRequest)
	in := ht.NewNote(t, 12345, 100, 7, templates.PaymentConfig.TmMerkleTreeDepth, ht.Vault)
	madeUp := big.NewInt(424242)
	request.WtSaltsOut[1] = madeUp.String()
	request.StCommitmentsOut[1] = ht.Commitment(t, in.Pk, madeUp, big.NewInt(40), in.TokenId).String()
	body, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}

	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.POST("/proof", NewHandler(pkPath, vkPath))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/proof", bytes.NewReader(body)))
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("got %d %s, want a proving error (500)", w.Code, w.Body)
	}
	pt.AssertUnsatisfied(t, w.Body.Bytes(), "prove: ")
	for _, v := range []*big.Int{in.ChangeSalt, madeUp} {
		if strings.Contains(w.Body.String(), v.String()) {
			t.Errorf("answer %s quotes the witness value %s", w.Body, v)
		}
	}
}

func keys(t *testing.T) (pkPath, vkPath string, vk groth16.VerifyingKey) {
	t.Helper()
	empty := templates.NewPaymentCircuit(templates.PaymentConfig)
	return ht.Keys(t, &empty)
}

// paymentCase pays 60 of a 100 note to Bob and 40 back as change,
// Bob's note salted with salt0. The change note has the salt the circuit
// requires, so salt0 is what tells cases apart.
func paymentCase(t *testing.T, salt0 int64) ht.Case {
	t.Helper()
	cfg := templates.PaymentConfig
	in := ht.NewNote(t, 12345, 100, 7, cfg.TmMerkleTreeDepth, ht.Vault)
	bobPk := ht.Hash(t, big.NewInt(999))
	values := []*big.Int{big.NewInt(60), big.NewInt(40)}
	pks := []*big.Int{bobPk, in.Pk}
	salts := []*big.Int{big.NewInt(salt0), in.ChangeSalt}
	cmts := []*big.Int{
		ht.Commitment(t, pks[0], salts[0], values[0], in.TokenId),
		ht.Commitment(t, pks[1], salts[1], values[1], in.TokenId),
	}

	var path [templates.MerkleTreeDepth]string
	copy(path[:], ht.Strings(in.Siblings...))
	request := PaymentRequest{
		StMessage:            "0",
		StTreeNumbers:        [1]string{"0"},
		StMerkleRoots:        [1]string{in.Root.String()},
		StNullifiers:         [1]string{in.Nullifier.String()},
		StCommitmentsOut:     [2]string(ht.Strings(cmts...)),
		StContractAddress:    ht.VaultHex,
		StCiphertextHash:     ht.CiphertextHashHex,
		WtPrivateKeysIn:      [1]string{in.Sk.String()},
		WtValuesIn:           [1]string{in.Value.String()},
		WtSaltsIn:            [1]string{in.Salt.String()},
		WtPathElements:       [1][templates.MerkleTreeDepth]string{path},
		WtPathIndices:        [1]string{"0"},
		WtTokenId:            in.TokenId.String(),
		WtSpendPublicKeysOut: [2]string(ht.Strings(pks...)),
		WtValuesOut:          [2]string(ht.Strings(values...)),
		WtSaltsOut:           [2]string(ht.Strings(salts...)),
	}

	w := templates.NewPaymentCircuit(cfg)
	w.StMessage = 0
	w.StTreeNumbers[0], w.StMerkleRoots[0], w.StNullifiers[0] = 0, in.Root, in.Nullifier
	for i := range cmts {
		w.StCommitmentsOut[i] = cmts[i]
	}
	w.StContractAddress = ht.Vault
	w.StCiphertextHash = ht.CiphertextHash
	return ht.Case{Request: request, Assignment: &w}
}
