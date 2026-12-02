package main

import "syscall"

// prSetDumpable is prctl's PR_SET_DUMPABLE.
const prSetDumpable = 4

// hideMemory marks this process not dumpable: no core dump, and its memory
// (/proc/<pid>/mem, ptrace) closed to other processes of the same user that
// are not root and open or attach after it, which could otherwise read the
// randomness as it is drawn (audit I17). One already attached keeps its
// access: it narrows, not closes. Best effort.
func hideMemory() {
	_, _, _ = syscall.RawSyscall(syscall.SYS_PRCTL, prSetDumpable, 0, 0)
}
