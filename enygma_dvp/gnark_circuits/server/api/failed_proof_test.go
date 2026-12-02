package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"enygma_dvp/gnark_circuits/server/circuits/dvpDestination"
	"enygma_dvp/gnark_circuits/server/circuits/dvpInit"
	"enygma_dvp/gnark_circuits/server/circuits/payment"
	"enygma_dvp/gnark_circuits/server/circuits/payment2in"
	"enygma_dvp/gnark_circuits/server/circuits/paymentFee"
	"enygma_dvp/gnark_circuits/server/circuits/paymentRelayerFeePublic"
	"enygma_dvp/gnark_circuits/server/circuits/privateMint"
	"enygma_dvp/gnark_circuits/server/circuits/usdrFee"
	"enygma_dvp/gnark_circuits/server/config"

	pt "enygma_gnark_shared/proverhttp/proverhttptest"
)

// proofRequests holds a request of each /proof route's shape.
func proofRequests() map[string]any {
	return map[string]any{
		"/proof/dvpDestination":          &dvpDestination.DvPDestinationRequest{},
		"/proof/dvpInitiator":            &dvpInit.DvPInitiatorRequest{},
		"/proof/payment":                 &payment.PaymentRequest{},
		"/proof/payment2in":              &payment2in.PaymentRequest2in{},
		"/proof/paymentFee":              &paymentFee.PaymentFeeRequest{},
		"/proof/paymentRelayerFeePublic": &paymentRelayerFeePublic.PaymentRelayerFeePublicRequest{},
		"/proof/privateMint":             &privateMint.PrivateMintRequest{},
		"/proof/usdrFee":                 &usdrFee.UsdrFeeRequest{},
	}
}

// TestFailedProofLeavesNoWitnessValue sends every /proof route a witness that
// does not satisfy its circuit: the answer names only the failing constraint,
// and gnark's log, which quotes the constraint's operand values, stays empty.
func TestFailedProofLeavesNoWitnessValue(t *testing.T) {
	var cfg config.Config
	pkPath, vkPath := pt.Keys(t)
	pt.SetKeys(t, &cfg, pkPath, vkPath)
	log := pt.CaptureGnarkLog(t)
	r := NewServer(&cfg)

	requests := proofRequests()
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
			w := httptest.NewRecorder()
			r.ServeHTTP(w, jsonRequest(path, bytes.NewReader(body)))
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
