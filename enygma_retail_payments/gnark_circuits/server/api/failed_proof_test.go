package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"enygma_retail_payments/gnark_circuits/server/circuits/payment"
	"enygma_retail_payments/gnark_circuits/server/circuits/payment2in"
	"enygma_retail_payments/gnark_circuits/server/circuits/paymentFee"
	"enygma_retail_payments/gnark_circuits/server/circuits/paymentRelayerFeePublic"
	"enygma_retail_payments/gnark_circuits/server/circuits/privateMint"
	"enygma_retail_payments/gnark_circuits/server/circuits/usdrFee"
	"enygma_retail_payments/gnark_circuits/server/config"

	pt "enygma_gnark_shared/proverhttp/proverhttptest"
)

// TestFailedProofLeavesNoWitnessValue sends every /proof route a witness that
// does not satisfy its circuit: the answer names only the failing constraint,
// and gnark's log, which quotes the constraint's operand values, stays empty.
func TestFailedProofLeavesNoWitnessValue(t *testing.T) {
	cfg := config.Config{MaxConcurrentProofs: 1}
	pkPath, vkPath := pt.Keys(t)
	pt.SetKeys(t, &cfg, pkPath, vkPath)
	log := pt.CaptureGnarkLog(t)
	r := NewServer(&cfg)

	requests := map[string]any{
		"/proof/payment":                 &payment.PaymentRequest{},
		"/proof/payment2in":              &payment2in.PaymentRequest2in{},
		"/proof/paymentFee":              &paymentFee.PaymentFeeRequest{},
		"/proof/paymentRelayerFeePublic": &paymentRelayerFeePublic.PaymentRelayerFeePublicRequest{},
		"/proof/privateMint":             &privateMint.PrivateMintRequest{},
		"/proof/usdrFee":                 &usdrFee.UsdrFeeRequest{},
	}
	for _, route := range r.Routes() {
		if _, ok := requests[route.Path]; !ok && strings.HasPrefix(route.Path, "/proof/") {
			t.Errorf("no request for %s", route.Path)
		}
	}
	for path, request := range requests {
		t.Run(path, func(t *testing.T) {
			pt.ZeroRequest(t, request)
			body, err := json.Marshal(request)
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)
			if w.Code != http.StatusInternalServerError {
				t.Fatalf("got %d %s, want a proving error (500)", w.Code, w.Body)
			}
			pt.AssertUnsatisfied(t, w.Body.Bytes(), "prove: ")
		})
	}
	if log.Len() != 0 {
		t.Errorf("gnark logged %.300q", log.String())
	}
}
