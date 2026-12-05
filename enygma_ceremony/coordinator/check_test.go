//go:build darwin || linux || freebsd || dragonfly

package coordinator

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"enygma_ceremony/ceremony"
)

// TestCheckInWorker checks both ordinary outcomes cross the worker boundary:
// a valid successor remains accepted, and malformed attacker input remains
// refused with ceremony's diagnostic.
func TestCheckInWorker(t *testing.T) {
	dir := t.TempDir()
	prev, next := filepath.Join(dir, "state-0"), filepath.Join(dir, "state-1")
	if _, err := ceremony.NewPhase1(prev, 8); err != nil {
		t.Fatal(err)
	}
	if _, err := ceremony.Contribute(prev, next); err != nil {
		t.Fatal(err)
	}
	check := checkInWorker(time.Minute, DefaultCheckMemory)
	if err := check(prev, next); err != nil {
		t.Fatalf("a valid contribution checked in the worker: %v", err)
	}
	if err := os.WriteFile(next, []byte("not a ceremony state"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := check(prev, next); err == nil || !strings.Contains(err.Error(), ceremony.ErrFormat.Error()) {
		t.Fatalf("malformed input checked in the worker: %v, want a format refusal", err)
	}
}

// TestCheckWorkerDeadline uses a FIFO with no writer to keep decoding blocked.
// The parent must kill and reap that worker at the configured wall deadline.
func TestCheckWorkerDeadline(t *testing.T) {
	dir := t.TempDir()
	prev, blocked := filepath.Join(dir, "state-0"), filepath.Join(dir, "blocked")
	if _, err := ceremony.NewPhase1(prev, 8); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(blocked, 0o600); err != nil {
		t.Fatal(err)
	}
	err := checkInWorker(100*time.Millisecond, DefaultCheckMemory)(prev, blocked)
	if !errors.Is(err, errCheckDeadline) {
		t.Fatalf("a blocked contribution check: %v, want its deadline", err)
	}
}

func TestCheckWorkerEnvironment(t *testing.T) {
	env := checkWorkerEnviron([]string{
		"PATH=/bin",
		checkWorkerEnv + "=old",
		checkWorkerMemoryEnv + "=1",
	}, 1234)
	joined := strings.Join(env, "\n")
	for _, want := range []string{"PATH=/bin", checkWorkerEnv + "=1", checkWorkerMemoryEnv + "=1234"} {
		if strings.Count(joined, want) != 1 {
			t.Fatalf("worker environment %q has %q %d times, want once", env, want, strings.Count(joined, want))
		}
	}
}
