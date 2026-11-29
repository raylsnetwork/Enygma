package coordinator

import "syscall"

// fragmentSize is the unit Linux counts free blocks in (f_frsize), which a
// file system may set apart from its block size (audit I21).
func fragmentSize(st *syscall.Statfs_t) uint64 { return uint64(max(st.Frsize, 0)) }
