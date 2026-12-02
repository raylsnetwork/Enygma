package main

import (
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum/common"
)

// The UserRegistry is deployed with the config's auditor.signer as the key
// it takes attestations from, or the deployer's own when the config names
// none. A value that would leave nobody able to register is refused before
// anything is deployed.
func TestAuditorSignerComesFromTheConfig(t *testing.T) {
	deployer := common.HexToAddress("0x0F1013e0e46B97144b25b3131668EF99858BD8D0")
	signer := common.HexToAddress("0xD2C3b34Abae5664986C8cf0F14d1D434Ac894768")
	for _, tc := range []struct {
		name, configured string
		want             common.Address
	}{
		{"empty, the deployer", "", deployer},
		{"a checksummed address", signer.Hex(), signer},
		{"a lower-case address", strings.ToLower(signer.Hex()), signer},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := auditorSigner(tc.configured, deployer)
			if err != nil || got != tc.want {
				t.Fatalf("auditorSigner(%q) = %s, %v; want %s", tc.configured, got.Hex(), err, tc.want.Hex())
			}
		})
	}
	for _, tc := range []struct {
		name, configured, want string
	}{
		{"not an address", "auditor", "is not an address"},
		{"a mistyped address", strings.Replace(signer.Hex(), "D2C3b", "d2C3b", 1), "fails its EIP-55 checksum"},
		{"the zero address", common.Address{}.Hex(), "is the zero address"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := auditorSigner(tc.configured, deployer)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("auditorSigner(%q) = %s, %v; want an error saying it %s", tc.configured, got.Hex(), err, tc.want)
			}
		})
	}
}
