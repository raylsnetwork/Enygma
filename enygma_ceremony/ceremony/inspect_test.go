package ceremony

import (
	"os"
	"path/filepath"
	"testing"
)

// TestInspectOfAFileCutShort (the second review, 11): a state copied part
// way is described as nothing, with the error: what was read of it is no
// state to describe.
func TestInspectOfAFileCutShort(t *testing.T) {
	dir := t.TempDir()
	whole := filepath.Join(dir, "state-0")
	if _, err := NewPhase1(whole, 8); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(whole)
	if err != nil {
		t.Fatal(err)
	}
	short := filepath.Join(dir, "short")
	if err := os.WriteFile(short, data[:len(data)/2], 0o644); err != nil {
		t.Fatal(err)
	}
	if info, err := Inspect(short); err == nil || info.Kind != 0 || info.N != 0 {
		t.Fatalf("a Phase 1 state cut short: %+v, %v; want nothing, and an error", info, err)
	}
	// A Phase 2 state, and an SRS, likewise.
	f := newFixture(t)
	for _, c := range []struct{ what, path string }{{"a Phase 2 state", f.p2[1]}, {"an SRS", f.srs}} {
		data, err := os.ReadFile(c.path)
		if err != nil {
			t.Fatal(err)
		}
		short := filepath.Join(dir, "short-"+filepath.Base(c.path))
		if err := os.WriteFile(short, data[:len(data)/2], 0o644); err != nil {
			t.Fatal(err)
		}
		if info, err := Inspect(short); err == nil || info.Kind != 0 || info.Ceremony != "" || info.Origin.Phase1 != nil {
			t.Fatalf("%s cut short: %+v, %v; want nothing, and an error", c.what, info, err)
		}
	}
}
