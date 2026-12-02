//go:build !unix

package main

// disableCoreDumps does nothing on systems without RLIMIT_CORE, Windows
// among them, whose crash dumps the system's own settings decide.
func disableCoreDumps() {}
