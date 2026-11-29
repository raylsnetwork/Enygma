//go:build darwin || freebsd || dragonfly

package coordinator

import "syscall"

// fragmentSize is zero here: these count free blocks in the block size
// Statfs gives (freeBytes).
func fragmentSize(*syscall.Statfs_t) uint64 { return 0 }
