package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"enygma_payments/gnark-server/config"
	"enygma_payments/gnark-server/pkg/circuits/burn"
	"enygma_payments/gnark-server/pkg/circuits/deposit"
	"enygma_payments/gnark-server/pkg/circuits/enygma"
	"enygma_payments/gnark-server/pkg/circuits/enygma_fee"
	"enygma_payments/gnark-server/pkg/circuits/usdr"
	"enygma_payments/gnark-server/pkg/circuits/withdraw"

	pt "enygma_gnark_shared/proverhttp/proverhttptest"
)

// TestFailedProofLeavesNoWitnessValue sends every /proof route a witness that
// does not satisfy its circuit: the answer names only the failing constraint,
// and gnark's log, which quotes the constraint's operand values, stays empty.
func TestFailedProofLeavesNoWitnessValue(t *testing.T) {
	var cfg config.Config
	pkPath, vkPath := pt.Keys(t)
	pt.SetKeys(t, &cfg, pkPath, vkPath)
	log := pt.CaptureGnarkLog(t)
	r := NewServer(&cfg)

	requests := map[string]any{
		"/proof/burn":       &burn.BurnRequest{},
		"/proof/deposit":    &deposit.DepositRequest{},
		"/proof/enygma":     &enygma.EnygmaRequest{},
		"/proof/enygma_fee": &enygma_fee.EnygmaFeeRequest{},
		"/proof/usdr":       &usdr.USDrRequest{},
		"/proof/withdraw/6": &withdraw.WithdrawRequest{},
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
			if w.Code != http.StatusBadRequest {
				t.Fatalf("got %d %s, want a proving error (400)", w.Code, w.Body)
			}
			pt.AssertUnsatisfied(t, w.Body.Bytes(), "proof generation failed: ")
		})
	}
	if log.Len() != 0 {
		t.Errorf("gnark logged %.300q", log.String())
	}
}
