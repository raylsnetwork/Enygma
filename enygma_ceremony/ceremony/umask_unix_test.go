//go:build unix

package ceremony

import (
	"path/filepath"
	"syscall"
	"testing"
)

// TestStartIsPublic (audit I19): a start, like an SRS, is written readable
// by anyone, whatever the umask: it is published as it is.
func TestStartIsPublic(t *testing.T) {
	old := syscall.Umask(0o077)
	t.Cleanup(func() { syscall.Umask(old) })
	out := filepath.Join(t.TempDir(), "state-0")
	if _, err := NewPhase1(out, 8); err != nil {
		t.Fatal(err)
	}
	wantReadableByAll(t, out)
}
