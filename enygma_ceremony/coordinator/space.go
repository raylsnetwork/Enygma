package coordinator

import "math"

// freeBytes is the space avail free blocks hold: counted in frsize units
// when the file system gives one (Linux's f_frsize), else in bsize ones;
// as much as a uint64 holds, past that (audit I21).
func freeBytes(avail, bsize, frsize uint64) uint64 {
	unit := bsize
	if frsize > 0 {
		unit = frsize
	}
	if unit != 0 && avail > math.MaxUint64/unit {
		return math.MaxUint64
	}
	return avail * unit
}
