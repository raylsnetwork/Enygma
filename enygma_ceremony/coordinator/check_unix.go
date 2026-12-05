//go:build darwin || linux

package coordinator

import (
	"fmt"
	"math"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"syscall"
)

// setCheckMemoryLimit puts both the soft and hard address-space limits on the
// worker before it opens attacker-controlled state. A fatal allocation then
// ends only this worker, which the coordinator waits for and handles as a
// refused check.
func setCheckMemoryLimit(configured int64) error {
	var inherited syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_AS, &inherited); err != nil {
		return err
	}
	// Keep a service manager's tighter limit; in particular, do not try to
	// raise its hard limit, which would fail and refuse every legitimate
	// contribution instead of running under the already safer ceiling.
	ceiling := min(inherited.Cur, inherited.Max)
	memory := min(uint64(configured), ceiling)
	if runtime.GOOS == "darwin" {
		var err error
		memory, err = darwinCheckMemoryLimit(memory, ceiling)
		if err != nil {
			return err
		}
	}
	limit := &syscall.Rlimit{Cur: memory, Max: memory}
	if err := syscall.Setrlimit(syscall.RLIMIT_AS, limit); err != nil {
		return err
	}
	// A worker forced out by malformed input must not turn its address space
	// into a core file and exchange memory pressure for disk pressure.
	return syscall.Setrlimit(syscall.RLIMIT_CORE, &syscall.Rlimit{Cur: 0, Max: 0})
}

// darwinCheckMemoryLimit adds the budget to mappings already present before
// decoding. macOS counts large startup reservations against RLIMIT_AS and
// rejects any ceiling below the current virtual size. The absolute limit
// passed back to the kernel still respects any tighter inherited limit.
func darwinCheckMemoryLimit(budget, ceiling uint64) (uint64, error) {
	// Darwin reserves MaxInt64 for RLIM_INFINITY.
	ceiling = min(ceiling, math.MaxInt64-1)
	cmd := exec.Command("/bin/ps", "-o", "vsz=", "-p", strconv.Itoa(os.Getpid()))
	cmd.Env = []string{"LC_ALL=C"}
	out, err := cmd.Output()
	if err != nil {
		return 0, fmt.Errorf("reading the macOS worker's startup address space: %w", err)
	}
	size := strings.TrimSpace(string(out))
	kib, err := strconv.ParseUint(size, 10, 64)
	if err != nil || kib == 0 {
		return 0, fmt.Errorf("invalid macOS worker virtual size %q", size)
	}
	if kib >= ceiling/1024 {
		return 0, fmt.Errorf("macOS worker startup mappings of %d KiB leave no room within the %d-byte address-space ceiling", kib, ceiling)
	}
	startup := kib * 1024
	return startup + min(budget, ceiling-startup), nil
}
