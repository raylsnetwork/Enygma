//go:build !unix

package durable

// SyncDir does nothing here: a directory cannot be opened to sync on
// Windows, whose file system journals the names in it. The coordinator,
// which promises its acknowledgements survive a power loss, does not run
// here (coordinator.New).
func SyncDir(string) error { return nil }
