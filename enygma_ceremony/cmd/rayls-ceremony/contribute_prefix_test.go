package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"enygma_ceremony/ceremony"
	"enygma_ceremony/transcript"
)

func TestManualPhase2ChecksPrefixBeforeContribution(t *testing.T) {
	dir := t.TempDir()
	srs := filepath.Join(t.TempDir(), "toy.srs")
	if _, err := ceremony.ImportPTAU(srs, toyPTAU(t, 7), true); err != nil {
		t.Fatal(err)
	}
	circuits, err := ceremony.CircuitsIn(cubic(t))
	if err != nil {
		t.Fatal(err)
	}
	srsHash := mustInspect(t, srs).Hash
	first, err := ceremony.NewPhase2(transcript.Path(dir, 0), "enygma",
		ceremony.SRS{Path: srs, SHA256: srsHash, Rehearsal: true}, circuits)
	if err != nil {
		t.Fatal(err)
	}
	for i := uint32(1); i <= 2; i++ {
		if _, err := ceremony.Contribute(transcript.Path(dir, i-1), transcript.Path(dir, i)); err != nil {
			t.Fatal(err)
		}
	}
	oldSRS, oldStart, byHand := pinnedSRS, pinnedPhase2Start, contributeByHand
	t.Cleanup(func() { pinnedSRS, pinnedPhase2Start, contributeByHand = oldSRS, oldStart, byHand })
	pinnedSRS = srsHash
	wrongStart := first.Hash
	wrongStart[0] ^= 1
	other := filepath.Join(t.TempDir(), "different-state-2")
	if _, err := ceremony.Contribute(transcript.Path(dir, 1), other); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name, input, prefix string
		pin                 [32]byte
		explicitSRS, valid  bool
	}{
		{"first turn", transcript.Path(dir, 0), "", first.Hash, false, true},
		{"later turn", transcript.Path(dir, 2), dir, first.Hash, true, true},
		{"opening pin mismatch with matching SRS", transcript.Path(dir, 0), "", wrongStart, false, false},
		{"explicit production SRS still checks the opening", transcript.Path(dir, 0), "", wrongStart, true, false},
		{"later turn without prefix", transcript.Path(dir, 2), "", first.Hash, false, false},
		{"missing intermediate states", transcript.Path(dir, 2), t.TempDir(), first.Hash, false, false},
		{"prefix ends at a different input", other, dir, first.Hash, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pinnedPhase2Start = tc.pin
			calls := 0
			contributeByHand = func(in, out string) (ceremony.Receipt, error) {
				calls++
				return byHand(in, out)
			}
			out := filepath.Join(t.TempDir(), "out")
			args := []string{"contribute", "-in", tc.input, "-out", out, "-prev", sha256Hex(t, tc.input)}
			if tc.prefix != "" {
				args = append(args, "-transcript", tc.prefix)
			}
			if tc.explicitSRS {
				args = append(args, "-srs-sha256", fmt.Sprintf("%x", srsHash))
			}
			code, stdout, stderr := runCommand(args...)
			if tc.valid {
				if code != 0 || calls != 1 {
					t.Fatalf("exit %d with %d contributions: %s%s", code, calls, stdout, stderr)
				}
				if err := ceremony.Check(tc.input, out); err != nil {
					t.Fatal(err)
				}
				return
			}
			if strings.Contains(stdout, "on the SRS of sha256") {
				t.Fatalf("printed unverified production provenance: %s", stdout)
			}
			if code == 0 || calls != 0 {
				t.Fatalf("exit %d with %d contributions: %s%s", code, calls, stdout, stderr)
			}
			if _, err := os.Stat(out); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("a refused input must leave no output: stat returned %v", err)
			}
		})
	}
}
