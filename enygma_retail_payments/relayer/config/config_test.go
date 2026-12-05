package config

import (
	"math/big"
	"strings"
	"testing"
)

func TestWarningsFlagAMinimumFeeOfZero(t *testing.T) {
	for _, tc := range []struct {
		name   string
		minFee int64
		warn   bool
	}{
		{"zero", 0, true},
		{"negative", -1, true},
		{"one", 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			warnings := (&Config{MinFee: big.NewInt(tc.minFee)}).Warnings()
			got := false
			for _, w := range warnings {
				if strings.Contains(w, "RELAYER_MIN_FEE") {
					got = true
				}
			}
			if got != tc.warn {
				t.Fatalf("RELAYER_MIN_FEE=%d: warning %v, want %v (warnings %q)", tc.minFee, got, tc.warn, warnings)
			}
		})
	}
}

func TestRegistrySponsorshipRequiresACompletePositiveBudget(t *testing.T) {
	for _, tc := range []struct {
		name, limit, gasPrice string
		wantErr               bool
	}{
		{name: "disabled", limit: "0", gasPrice: "0"},
		{name: "enabled", limit: "8000000", gasPrice: "1"},
		{name: "limit only", limit: "8000000", gasPrice: "0", wantErr: true},
		{name: "gas price only", limit: "0", gasPrice: "1", wantErr: true},
		{name: "negative limit", limit: "-1", gasPrice: "1", wantErr: true},
		{name: "invalid gas price", limit: "1", gasPrice: "one", wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("RELAYER_PRIVATE_KEY", "unused")
			t.Setenv("RELAYER_API_KEY", "test")
			t.Setenv("RELAYER_REGISTRY_SPEND_LIMIT_WEI", tc.limit)
			t.Setenv("RELAYER_REGISTRY_GAS_PRICE_WEI", tc.gasPrice)
			cfg, err := Load()
			if (err != nil) != tc.wantErr {
				t.Fatalf("Load() error = %v, want error %v", err, tc.wantErr)
			}
			if err == nil && (cfg.RegistrySpendLimitWei.String() != tc.limit || cfg.RegistryGasPriceWei.String() != tc.gasPrice) {
				t.Fatalf("loaded registry budget (%s, %s), want (%s, %s)", cfg.RegistrySpendLimitWei, cfg.RegistryGasPriceWei, tc.limit, tc.gasPrice)
			}
		})
	}
}
