package main

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"enygma_ceremony/ceremony"
)

func TestVerifyProductionKeys(t *testing.T) {
	for _, tc := range []struct {
		name   string
		args   []string // more flags for verify-keys
		change func(dir string, imported, phase2 *sealRecord) error
		want   string
		usage  bool // refused as the flags' misuse (exit 2)
	}{
		{name: "approved"},
		{
			name: "an SRS imported from another file",
			change: func(_ string, imported, phase2 *sealRecord) error {
				imported.Import.SHA256 = strings.Repeat("42", 32)
				phase2.Import.SHA256 = imported.Import.SHA256
				return nil
			},
			want: "not the record of an SRS imported from Hermez's powers of tau",
		},
		{
			name: "an SRS record naming another SRS than the one pinned",
			change: func(_ string, imported, phase2 *sealRecord) error {
				imported.SRS = strings.Repeat("42", 32)
				phase2.SRS = imported.SRS
				return nil
			},
			want: "not Hermez's import, of sha256",
		},
		{
			name: "an SRS sealed from a Phase 1",
			change: func(_ string, imported, _ *sealRecord) error {
				imported.Import, imported.Head, imported.Contributions, imported.Beacon = nil, strings.Repeat("ab", 32), 1, beaconRecord{DrandRound: 12}
				return nil
			},
			want: "not the record of an SRS imported from Hermez's powers of tau",
		},
		{
			name: "a keys record for the SRS's",
			change: func(_ string, imported, _ *sealRecord) error {
				imported.Kind = "keys"
				return nil
			},
			want: `of kind "keys", not "srs"`,
		},
		{
			name: "an import made with -rehearsal",
			change: func(_ string, imported, _ *sealRecord) error {
				imported.Rehearsal = true
				return nil
			},
			want: "a rehearsal's seal",
		},
		{
			name: "rehearsal phase 2",
			change: func(_ string, _, phase2 *sealRecord) error {
				phase2.Beacon.Unverified = true
				return nil
			},
			want: "verified drand round",
		},
		{
			name: "a seal made with -rehearsal",
			change: func(_ string, _, phase2 *sealRecord) error {
				phase2.Rehearsal = true
				return nil
			},
			want: "a rehearsal's seal",
		},
		{
			name: "a seal naming no contributor lined up",
			change: func(_ string, _, phase2 *sealRecord) error {
				phase2.Included = nil
				return nil
			},
			want: "names no contributor lined up",
		},
		{
			name: "wrong SRS",
			change: func(_ string, _, phase2 *sealRecord) error {
				phase2.SRS = strings.Repeat("42", 32)
				return nil
			},
			want: "different SRS",
		},
		{
			name: "SRS naming another import",
			change: func(_ string, _, phase2 *sealRecord) error {
				phase2.Import.BLAKE2b = strings.Repeat("42", 64)
				return nil
			},
			want: "names another import",
		},
		{
			name: "Phase 2 naming no import",
			change: func(_ string, _, phase2 *sealRecord) error {
				phase2.Import = nil
				return nil
			},
			want: "names another import",
		},
		{
			name: "wrong protocol",
			change: func(_ string, _, phase2 *sealRecord) error {
				phase2.Ceremony = "another protocol"
				return nil
			},
			want: "Phase 2 sealed",
		},
		{
			name: "missing circuit",
			change: func(_ string, _, phase2 *sealRecord) error {
				phase2.Circuits = nil
				return nil
			},
			want: "release exports 1 circuits",
		},
		{
			name: "wrong key path",
			change: func(_ string, _, phase2 *sealRecord) error {
				phase2.Circuits[0].VK = "different.vk"
				return nil
			},
			want: "installed key paths differ",
		},
		{
			name: "different proving key",
			change: func(dir string, _, _ *sealRecord) error {
				return os.WriteFile(filepath.Join(dir, "keys", "Cubic.pk"), []byte("development key"), 0o600)
			},
			want: "Cubic.pk differs",
		},
		{
			name: "different verifying key",
			change: func(dir string, _, _ *sealRecord) error {
				return os.WriteFile(filepath.Join(dir, "keys", "Cubic.vk"), []byte("development key"), 0o600)
			},
			want: "Cubic.vk differs",
		},
		{
			name: "different circuit",
			change: func(dir string, _, _ *sealRecord) error {
				return os.WriteFile(filepath.Join(dir, "r1cs", "Cubic.r1cs"), []byte("different circuit"), 0o600)
			},
			want: "Cubic.r1cs differs",
		},
		{
			name: "no export manifest",
			change: func(dir string, _, _ *sealRecord) error {
				return os.Remove(filepath.Join(dir, "r1cs", ceremony.ManifestFile))
			},
			want: "release circuits require",
		},
		{name: "unapproved seal digest", want: "differs from the approved seal digest"},
		{name: "a -protocol for one protocol's seal", args: []string{"-protocol", "alpha"}, want: "sealed one protocol's circuits, not alpha among several: give no -protocol", usage: true},
		{
			name: "a circuit not named as its protocol's",
			args: []string{"-protocol", "alpha"},
			change: func(_ string, _, phase2 *sealRecord) error {
				phase2.Circuits[0].Protocol = "alpha"
				return nil
			},
			want: "circuit Cubic, of alpha, is not named or placed as that protocol's",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			srs := filepath.Join(dir, "imported.srs")
			r1cs := filepath.Join(dir, "r1cs")
			keys := filepath.Join(dir, "keys")
			for _, path := range []string{r1cs, keys} {
				if err := os.Mkdir(path, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			write := func(path, content string) string {
				t.Helper()
				if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
				return fmt.Sprintf("%x", sha256.Sum256([]byte(content)))
			}
			srsHash := write(srs, "imported SRS")
			// This SRS stands in for Hermez's import, the one pinned.
			pinned := pinnedSRS
			t.Cleanup(func() { pinnedSRS = pinned })
			pinnedSRS = sha256.Sum256([]byte("imported SRS"))
			write(filepath.Join(r1cs, ceremony.ManifestFile), `{"Cubic":{"pk":"Cubic.pk","vk":"Cubic.vk"}}`)
			head := strings.Repeat("ab", 32)
			imported := sealRecord{Kind: "srs", SRS: srsHash, Import: importOf(ceremony.Hermez())}
			phase2 := sealRecord{
				Kind: "keys", Ceremony: "example", SRS: srsHash, Contributions: 1, Beacon: beaconRecord{DrandRound: 14}, Included: []string{head},
				Import: importOf(ceremony.Hermez()),
				Circuits: []circuitRecord{{
					Name: "Cubic", R1CS: write(filepath.Join(r1cs, "Cubic.r1cs"), "compiled circuit"),
					PK: "Cubic.pk", PKHash: write(filepath.Join(keys, "Cubic.pk"), "sealed proving key"),
					VK: "Cubic.vk", VKHash: write(filepath.Join(keys, "Cubic.vk"), "sealed verifying key"),
				}},
			}
			if tc.change != nil {
				if err := tc.change(dir, &imported, &phase2); err != nil {
					t.Fatal(err)
				}
			}
			seal := func(path string, record sealRecord) string {
				t.Helper()
				if err := writeRecord(path, record); err != nil {
					t.Fatal(err)
				}
				return fmt.Sprintf("%x", sha256.Sum256(readFile(t, path)))
			}
			srsPin := seal(srs+".json", imported)
			phase2Pin := seal(filepath.Join(keys, phase2SealFile), phase2)
			if tc.name == "unapproved seal digest" {
				phase2Pin = strings.Repeat("42", 32)
			}
			code, out, errOut := runCommand(append([]string{"verify-keys", "-ceremony", "example", "-srs", srs,
				"-r1cs", r1cs, "-keys", keys, "-srs-record-sha256", srsPin, "-phase2-seal-sha256", phase2Pin}, tc.args...)...)
			if tc.want == "" {
				if code != 0 || !strings.Contains(out, "against the approved SRS and Phase 2 records") {
					t.Fatalf("verify-keys returned %d: %s%s", code, out, errOut)
				}
			} else if want := map[bool]int{false: 1, true: 2}[tc.usage]; code != want || !strings.Contains(errOut, tc.want) {
				t.Fatalf("verify-keys returned %d, want %d and a refusal containing %q: %s%s", code, want, tc.want, out, errOut)
			}
		})
	}
}
