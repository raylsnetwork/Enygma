package coordinator

import (
	"fmt"
	"os"
	"runtime"
	"testing"
)

// TestMain skips the package's tests where a coordinator does not run
// (New refuses: sys_other.go), as on Windows, rather than fail each.
func TestMain(m *testing.M) {
	if !safeguarded {
		fmt.Printf("coordinator: a coordinator does not run on %s; its tests are skipped\n", runtime.GOOS)
		os.Exit(0)
	}
	os.Exit(m.Run())
}
