//go:build !linux

package main

// hideMemory does nothing here: no system call this program makes closes
// its memory to other processes of the same user (the README says what
// that leaves).
func hideMemory() {}
