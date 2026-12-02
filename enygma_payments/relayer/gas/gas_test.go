package gas

import (
	"math"
	"testing"
)

// TestLimit: the limit is the estimate plus the epoch-roll headroom for the
// registry's size, at most TxCap, and never below the estimate.
func TestLimit(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		estimate, registered uint64
		want                 uint64
	}{
		// The cheap-path estimates measured on Hardhat, against what the same
		// transfer needs on the next epoch's first block: 1,073,280 at 7
		// accounts and 8,665,333 at 80.
		{"covers an epoch roll at 7 accounts", 451_112, 7, 451_112 + 7*90_000 + 50_000},
		{"covers an epoch roll at 80 accounts", 1_557_699, 80, 1_557_699 + 80*90_000 + 50_000},
		{"stops at the per-transaction cap", 10_000_000, 80, TxCap},
		{"keeps an estimate above the cap", TxCap + 1, 80, TxCap + 1},
		{"stops at the cap for a registry too large to multiply", 451_112, math.MaxUint64, TxCap},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Limit(tc.estimate, tc.registered); got != tc.want {
				t.Fatalf("Limit(%d, %d) = %d, want %d", tc.estimate, tc.registered, got, tc.want)
			}
		})
	}

	// The measured epoch-roll costs fit under the limit for each size.
	for _, m := range []struct{ estimate, registered, needed uint64 }{
		{451_112, 7, 1_073_280},
		{1_557_699, 80, 8_665_333},
	} {
		if got := Limit(m.estimate, m.registered); got < m.needed {
			t.Errorf("Limit(%d, %d) = %d, below the %d the epoch's first block needs", m.estimate, m.registered, got, m.needed)
		}
	}
}
