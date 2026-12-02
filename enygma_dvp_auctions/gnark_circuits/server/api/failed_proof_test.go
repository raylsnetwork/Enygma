package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"enygma_dvp_auctions/gnark_circuits/server/circuits/auctionBatch"
	"enygma_dvp_auctions/gnark_circuits/server/circuits/auctionBid"
	"enygma_dvp_auctions/gnark_circuits/server/circuits/auctionFinal"
	"enygma_dvp_auctions/gnark_circuits/server/circuits/auctionLock"
	"enygma_dvp_auctions/gnark_circuits/server/circuits/auctionRevert"
	"enygma_dvp_auctions/gnark_circuits/server/circuits/auctionWithdraw"
	"enygma_dvp_auctions/gnark_circuits/server/config"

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
		"/proof/auctionBatch":    &auctionBatch.AuctionBatchRequest{},
		"/proof/auctionBid":      &auctionBid.AuctionBidRequest{},
		"/proof/auctionFinal":    &auctionFinal.AuctionFinalRequest{},
		"/proof/auctionLock":     &auctionLock.AuctionLockRequest{},
		"/proof/auctionRevert":   &auctionRevert.AuctionRevertRequest{},
		"/proof/auctionWithdraw": &auctionWithdraw.AuctionWithdrawRequest{},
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
