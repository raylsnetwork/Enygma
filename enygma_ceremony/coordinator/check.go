package coordinator

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"time"

	"enygma_ceremony/ceremony"
)

// DefaultCheckMemory is the address-space budget for a contribution check
// worker. On macOS the budget is measured after the startup mappings. It
// leaves room to decode and verify two states at ceremony.DefaultMaxState,
// including the decoder's measured worst-case amplification. A larger
// announced state needs an explicitly larger Config.CheckMemory.
const DefaultCheckMemory int64 = 4 << 30

const (
	checkWorkerEnv       = "ENYGMA_CEREMONY_CHECK_WORKER"
	checkWorkerMemoryEnv = "ENYGMA_CEREMONY_CHECK_MEMORY"
	checkOutputLimit     = 32 << 10
)

var errCheckDeadline = errors.New("contribution check exceeded its deadline")

// A check worker is this executable started again. Dispatch from init so any
// program embedding the coordinator package, including a test executable,
// gets the same isolated default checker without a second helper binary.
func init() {
	if os.Getenv(checkWorkerEnv) != "1" {
		return
	}
	failed := func(err error) {
		_, _ = fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if len(os.Args) != 3 {
		failed(errors.New("a contribution check worker takes the previous and next states"))
	}
	memory, err := strconv.ParseInt(os.Getenv(checkWorkerMemoryEnv), 10, 64)
	if err != nil || memory < 1 {
		failed(fmt.Errorf("a contribution check worker has no valid memory limit: %q", os.Getenv(checkWorkerMemoryEnv)))
	}
	if err := setCheckMemoryLimit(memory); err != nil {
		failed(fmt.Errorf("limiting contribution check memory: %w", err))
	}
	if err := ceremony.Check(os.Args[1], os.Args[2]); err != nil {
		failed(err)
	}
	os.Exit(0)
}

// checkInWorker returns a checker that runs ceremony.Check outside the
// coordinator process. CommandContext kills the worker at timeout; Run waits
// for that kill before returning, after which handleContribution's deferred
// cleanup ends the turn and advances the queue.
func checkInWorker(timeout time.Duration, memory int64) func(prev, next string) error {
	return func(prev, next string) error {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		exe, err := checkExecutable()
		if err != nil {
			return fmt.Errorf("finding the contribution check worker: %w", err)
		}
		cmd := exec.CommandContext(ctx, exe, prev, next)
		cmd.Env = checkWorkerEnviron(os.Environ(), memory)
		var output cappedCheckOutput
		cmd.Stdout, cmd.Stderr = &output, &output
		err = cmd.Run()
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return fmt.Errorf("%w after %s", errCheckDeadline, timeout)
		}
		if err == nil {
			return nil
		}
		if msg := strings.TrimSpace(output.String()); msg != "" {
			return errors.New(msg)
		}
		return fmt.Errorf("contribution check worker stopped: %w", err)
	}
}

// checkExecutable is the file this process is running. Linux's proc file
// keeps naming those exact bytes if the path used to start it is replaced.
func checkExecutable() (string, error) {
	if runtime.GOOS == "linux" {
		if _, err := os.Stat("/proc/self/exe"); err == nil {
			return "/proc/self/exe", nil
		}
	}
	return os.Executable()
}

// checkWorkerEnviron gives a worker one unambiguous marker and memory limit,
// replacing any values inherited from the coordinator's own environment.
func checkWorkerEnviron(env []string, memory int64) []string {
	out := make([]string, 0, len(env)+2)
	for _, kv := range env {
		if !strings.HasPrefix(kv, checkWorkerEnv+"=") && !strings.HasPrefix(kv, checkWorkerMemoryEnv+"=") {
			out = append(out, kv)
		}
	}
	return append(out, checkWorkerEnv+"=1", checkWorkerMemoryEnv+"="+strconv.FormatInt(memory, 10))
}

// cappedCheckOutput keeps a crashed worker from making its parent allocate an
// unbounded diagnostic. Write reports every byte consumed so the child never
// blocks on diagnostics after the retained prefix is full.
type cappedCheckOutput struct{ b []byte }

func (w *cappedCheckOutput) Write(p []byte) (int, error) {
	n := len(p)
	if room := checkOutputLimit - len(w.b); room > 0 {
		w.b = append(w.b, p[:min(room, len(p))]...)
	}
	return n, nil
}

func (w *cappedCheckOutput) String() string { return string(w.b) }
