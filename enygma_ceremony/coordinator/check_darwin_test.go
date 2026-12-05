package coordinator

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
	"testing"
)

func TestCheckWorkerDarwinAddressSpaceLimit(t *testing.T) {
	const childEnv = "ENYGMA_CEREMONY_TEST_CHECK_MEMORY"
	if os.Getenv(childEnv) != "1" {
		cmd := exec.Command(os.Args[0], "-test.run=^TestCheckWorkerDarwinAddressSpaceLimit$")
		cmd.Env = append(os.Environ(), childEnv+"=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("worker test subprocess: %v\n%s", err, out)
		}
		return
	}

	// Limit only the test child. Reserve inaccessible pages to exercise the
	// VM limit with minimal physical memory.
	const budget = 128 << 20
	if err := setCheckMemoryLimit(budget); err != nil {
		t.Fatal(err)
	}
	const flags = syscall.MAP_ANON | syscall.MAP_PRIVATE
	small, err := syscall.Mmap(-1, 0, 16<<20, syscall.PROT_NONE, flags)
	if err != nil {
		t.Fatalf("reserving address space within the budget: %v", err)
	}
	defer syscall.Munmap(small)
	large, err := syscall.Mmap(-1, 0, 2*budget, syscall.PROT_NONE, flags)
	if err == nil {
		_ = syscall.Munmap(large)
	}
	if !errors.Is(err, syscall.ENOMEM) {
		t.Fatalf("reserving address space beyond the budget: %v, want ENOMEM", err)
	}
}
