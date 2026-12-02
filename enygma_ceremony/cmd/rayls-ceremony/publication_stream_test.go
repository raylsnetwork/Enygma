//go:build darwin || linux

package main

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// TestPublicationWhileCopying holds a transfer open after some verified
// bytes reach disk, looking up the final path as another process could.
func TestPublicationWhileCopying(t *testing.T) {
	dir := t.TempDir()
	source, final := filepath.Join(dir, "source"), filepath.Join(dir, "final")
	if err := unix.Mkfifo(source, 0o600); err != nil {
		t.Fatal(err)
	}
	data := []byte("part of a contribution")
	done := make(chan error, 1)
	go func() { done <- publishCopy(source, final, sha256.Sum256(data)) }()

	// A nonblocking open fails with ENXIO until the copier opens its
	// reader. A changed copier that exits early cannot hang the test.
	deadline := time.Now().Add(10 * time.Second)
	var writer *os.File
	for {
		var err error
		writer, err = os.OpenFile(source, os.O_WRONLY|unix.O_NONBLOCK, 0)
		if err == nil {
			break
		}
		if !errors.Is(err, unix.ENXIO) || time.Now().After(deadline) {
			t.Fatalf("opening transfer: %v", err)
		}
		time.Sleep(time.Millisecond)
	}
	defer writer.Close()
	if _, err := writer.Write(data); err != nil {
		t.Fatal(err)
	}
	for {
		// Wait for actual bytes, not a delay during which the copy might
		// never have started. Its reader is still blocked awaiting EOF.
		paths, err := filepath.Glob(filepath.Join(dir, ".contribute-publish-*"))
		if err != nil {
			t.Fatal(err)
		}
		if st, err := os.Stat(final); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("final name visible before copy finished: %v, %v", st, err)
		}
		if len(paths) == 1 {
			if st, err := os.Stat(paths[0]); err == nil && st.Size() > 0 {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("did not observe an in-progress copy on disk")
		}
		time.Sleep(time.Millisecond)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("publication did not finish")
	}
	if !bytes.Equal(readFile(t, final), data) {
		t.Fatal("the published file differs from the checked transfer")
	}
}
