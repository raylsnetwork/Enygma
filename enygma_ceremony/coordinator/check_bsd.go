//go:build freebsd || dragonfly

package coordinator

import "syscall"

// FreeBSD and DragonFly expose signed rlimit fields. Config.CheckMemory is a
// positive int64, so it can be compared without converting an inherited
// service-manager limit or its infinity representation.
func setCheckMemoryLimit(memory int64) error {
	var inherited syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_AS, &inherited); err != nil {
		return err
	}
	memory = min(memory, inherited.Cur, inherited.Max)
	limit := &syscall.Rlimit{Cur: memory, Max: memory}
	if err := syscall.Setrlimit(syscall.RLIMIT_AS, limit); err != nil {
		return err
	}
	return syscall.Setrlimit(syscall.RLIMIT_CORE, &syscall.Rlimit{Cur: 0, Max: 0})
}
