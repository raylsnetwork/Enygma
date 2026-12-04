//go:build darwin || linux

package coordinator

import "syscall"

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
	memory := min(uint64(configured), inherited.Cur, inherited.Max)
	limit := &syscall.Rlimit{Cur: memory, Max: memory}
	if err := syscall.Setrlimit(syscall.RLIMIT_AS, limit); err != nil {
		return err
	}
	// A worker forced out by malformed input must not turn its address space
	// into a core file and exchange memory pressure for disk pressure.
	return syscall.Setrlimit(syscall.RLIMIT_CORE, &syscall.Rlimit{Cur: 0, Max: 0})
}
