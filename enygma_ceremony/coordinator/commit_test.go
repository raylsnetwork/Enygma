package coordinator

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"enygma_ceremony/ceremony"
	"enygma_ceremony/drand"
	"enygma_ceremony/internal/durable"
	"enygma_ceremony/transcript"
)

// scheduled is a harness's config for a signed phase closing at 14:00, its
// beacon round the first a turn and BeaconMargin after, and that round's
// time; the harness's clock starts at 12:00.
func scheduled(t *testing.T) (Config, time.Time) {
	t.Helper()
	closes := time.Date(2026, 12, 1, 14, 0, 0, 0, time.UTC)
	round, err := drand.RoundAt(closes.Add(turnTime + BeaconMargin + time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	out, err := drand.Time(round)
	if err != nil {
		t.Fatal(err)
	}
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return Config{Auth: AuthOpen, CloseAt: closes, DrandRound: round, SignKey: key}, out
}

// snapshot copies dir as it stands, as a crash would leave it, to a new
// directory, and returns it.
func snapshot(t *testing.T, dir string) string {
	t.Helper()
	to := t.TempDir()
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		if d.IsDir() {
			fi, err := d.Info()
			if err != nil {
				return err
			}
			return os.MkdirAll(filepath.Join(to, rel), fi.Mode().Perm())
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(to, rel), data, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
	return to
}

// readers returns the heads the local reader (transcript.Load) and a
// static copy's reader (transcript.Fetch, Static) read in dir.
func readers(t *testing.T, dir string) (local, static string) {
	t.Helper()
	l, err := transcript.Load(dir)
	if err != nil {
		t.Fatalf("Load of %s: %v", dir, err)
	}
	srv := httptest.NewServer(http.FileServer(http.Dir(dir)))
	defer srv.Close()
	s, err := transcript.Fetch(context.Background(), srv.Client(), srv.URL, t.TempDir(), io.Discard, transcript.FetchOptions{Static: true})
	if err != nil {
		t.Fatalf("a static copy of %s: %v", dir, err)
	}
	return l.Latest(), s.Latest()
}

// TestInterruptedCommit (the second review, 1): a coordinator stopped at
// any point of a commit leaves a directory the local reader and a static
// copy's reader read alike, and a coordinator started on it serves that
// head. A signed entry is in it only beside its state: stopped before the
// entry is put in place, the contribution is in no transcript, and the
// coordinator started again sets its state aside; stopped after, it is in.
// A signed entry with no state, which a coordinator from before could
// leave, is set aside likewise.
func TestInterruptedCommit(t *testing.T) {
	cfg, _ := scheduled(t)
	var armed atomic.Bool
	var snaps []string
	var h *harness
	cfg.syncDir = func(dir string) error {
		if armed.Load() { // a crash before this sync, or as it runs
			snaps = append(snaps, snapshot(t, h.dir))
		}
		return durable.SyncDir(dir)
	}
	h = newHarness(t, cfg)
	h.addrs["alice"] = "192.0.2.1"
	h.register("alice", Registration{Name: "alice"})
	wantStatus(t, "alice", h.ask("alice"), Go, 0)
	start := h.transcript().Start
	armed.Store(true)
	h.mustContribute("alice")
	armed.Store(false)
	if len(snaps) != 2 {
		t.Fatalf("a commit synced its directory %d times, want twice: its state, then its entry", len(snaps))
	}
	// The second, its entry beside it: the contribution is in.
	head := h.transcript().Latest()
	orphan := snapshot(t, snaps[1])
	if err := os.Remove(filepath.Join(orphan, "state-1")); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		what, dir, want string
		aside           string // the file set aside, if any
	}{
		{"its state in place, its entry staged", snaps[0], start, "state-1"},
		{"its entry beside its state", snaps[1], head, ""},
		{"a signed entry with no state", orphan, start, "state-1.json"},
	} {
		if c.what == "its state in place, its entry staged" {
			// The signed entry is where only the coordinator reads.
			if staged, _ := filepath.Glob(filepath.Join(c.dir, "incoming", "entry-*")); len(staged) != 1 {
				t.Errorf("%s: %d entries staged, want one", c.what, len(staged))
			}
			if _, err := os.Stat(filepath.Join(c.dir, "state-1.json")); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("%s: state-1.json is in place: %v", c.what, err)
			}
		}
		// Read as it stands, as a copy published before a restart would be.
		// (A static copy of an entry with no state, which no coordinator
		// now leaves, is refused: it names a state the copy lacks.)
		if c.aside != "state-1.json" {
			if local, static := readers(t, c.dir); local != c.want || static != c.want {
				t.Errorf("%s, as it stands: local head %s, static %s; want %s", c.what, local, static, c.want)
			}
		}
		again := h.cfg
		again.Dir, again.syncDir = c.dir, nil
		srv, err := New(again)
		if err != nil {
			t.Fatalf("%s: started again: %v", c.what, err)
		}
		if served, _ := srv.Freeze(); served != c.want {
			t.Errorf("%s: started again, the head is %s, want %s", c.what, served, c.want)
		}
		srv.Release()
		if local, static := readers(t, c.dir); local != c.want || static != c.want {
			t.Errorf("%s, started again: local head %s, static %s; want %s", c.what, local, static, c.want)
		}
		aside, _ := filepath.Glob(filepath.Join(c.dir, UncommittedDir, "state-1*"))
		switch {
		case c.aside == "" && len(aside) != 0:
			t.Errorf("%s: set aside %v, want nothing", c.what, aside)
		case c.aside != "" && (len(aside) != 1 || !strings.HasPrefix(filepath.Base(aside[0]), c.aside+".")):
			t.Errorf("%s: set aside %v, want %s", c.what, aside, c.aside)
		case c.aside != "":
			for _, f := range []string{"state-1", "state-1.json"} {
				if _, err := os.Stat(filepath.Join(c.dir, f)); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("%s: started again, %s is in place: %v", c.what, f, err)
				}
			}
		}
		if staged, _ := filepath.Glob(filepath.Join(c.dir, "incoming", "*")); len(staged) != 0 {
			t.Errorf("%s: started again, incoming holds %v", c.what, staged)
		}
	}
	for _, d := range []string{filepath.Join(h.dir, "incoming"), filepath.Join(orphan, UncommittedDir)} {
		fi, err := os.Stat(d)
		if err != nil || fi.Mode().Perm() != 0o700 {
			t.Fatalf("%s: %v, %v; want it the coordinator's alone (0700)", d, fi, err)
		}
	}
}

// TestSavedPastTheCutOff (the second review, 4): a contribution checked in
// time whose state is saved only past the cut-off, storage slow to sync, is
// not added: refused, its state kept aside, no entry written, and the phase
// past its cut-off for good. A check ending at the cut-off, or after the
// round, is refused; one ending just before is added. Append likewise.
func TestSavedPastTheCutOff(t *testing.T) {
	cfg, out := scheduled(t)
	cut := out.Add(-AnnounceMargin)
	var h *harness
	var during atomic.Int64 // where the first sync after arming moves the clock to; zero, nowhere
	cfg.syncDir = func(dir string) error {
		if at := during.Swap(0); at != 0 {
			h.clock.Store(at)
		}
		return durable.SyncDir(dir)
	}
	var checked atomic.Int64 // where a check moves the clock to; zero, nowhere
	cfg.check = func(prev, next string) error {
		if at := checked.Load(); at != 0 {
			h.clock.Store(at)
		}
		return ceremony.Check(prev, next)
	}
	for _, c := range []struct {
		what           string
		checked, saved time.Time
		added          bool
	}{
		{"checked just before the cut-off", cut.Add(-time.Nanosecond), time.Time{}, true},
		{"checked at the cut-off", cut, time.Time{}, false},
		{"checked after the round", out.Add(time.Second), time.Time{}, false},
		{"checked before, saved past the cut-off", cut.Add(-time.Minute), cut, false},
		{"checked before, saved after the round", cut.Add(-time.Minute), out.Add(time.Second), false},
	} {
		// A phase of its own each: one past its close is closed.
		h = newHarness(t, cfg)
		h.addrs["alice"] = "192.0.2.1"
		h.register("alice", Registration{Name: "alice"})
		wantStatus(t, "alice", h.ask("alice"), Go, 0)
		checked.Store(c.checked.UnixNano())
		if !c.saved.IsZero() {
			during.Store(c.saved.UnixNano())
		}
		code, data, _ := h.contribute("alice")
		body := string(data)
		checked.Store(0)
		during.Store(0)
		after := len(h.transcript().Contributions)
		if c.added {
			if code != http.StatusOK || after != 1 {
				t.Fatalf("%s: %d %s, %d contributions; want it added", c.what, code, body, after)
			}
			continue
		}
		if code != http.StatusUnprocessableEntity || !strings.Contains(body, "too near the phase's beacon round") || after != 0 {
			t.Fatalf("%s: %d %s, %d contributions; want it refused, none added", c.what, code, body, after)
		}
		if _, err := os.Stat(transcript.Path(h.dir, 1) + ".json"); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s: an entry for it is in place: %v", c.what, err)
		}
		aside, _ := filepath.Glob(filepath.Join(h.dir, UncommittedDir, "state-*"))
		if saved := !c.saved.IsZero(); saved != (len(aside) == 1) {
			t.Fatalf("%s: kept aside %v", c.what, aside)
		}
		// Past it once, past it still, though the clock go back.
		if !c.saved.IsZero() {
			h.clock.Store(cut.Add(-time.Hour).UnixNano())
			if err := h.srv.sealableNow(); err == nil {
				t.Fatalf("%s, the clock set back: sealable, want past the cut-off still", c.what)
			}
		}
	}

	// Append, its state saved past the cut-off.
	h.http.Close()
	h.srv.Release()
	h.clock.Store(cut.Add(-time.Hour).UnixNano())
	c, err := New(h.cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Release()
	in := filepath.Join(t.TempDir(), "in")
	if err := os.WriteFile(in, h.contribution(readState(t, h.dir, 0)), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, f := range must(filepath.Glob(filepath.Join(h.dir, UncommittedDir, "*"))) {
		if err := os.Remove(f); err != nil {
			t.Fatal(err)
		}
	}
	during.Store(cut.UnixNano())
	if e, err := c.Append(in, "carol"); err == nil || !strings.Contains(err.Error(), "saved only then") {
		t.Fatalf("Append saved past the cut-off: %+v, %v; want it refused", e, err)
	}
	if _, err := os.Stat(transcript.Path(h.dir, 1)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Append saved past the cut-off left its state in place: %v", err)
	}
	if aside, _ := filepath.Glob(filepath.Join(h.dir, UncommittedDir, "state-*")); len(aside) != 1 {
		t.Fatalf("Append saved past the cut-off: kept aside %v, want its state", aside)
	}
	h.clock.Store(cut.Add(-time.Hour).UnixNano())
	if e, err := c.Append(in, "carol"); err == nil || !strings.Contains(err.Error(), "past its cut-off") {
		t.Fatalf("Append past the cut-off, the clock set back: %+v, %v; want it refused", e, err)
	}
}

// must is v, or a failed test when err is not nil.
func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// sealableNow is sealable at the coordinator's clock, under its lock.
func (s *Server) sealableNow() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sealable(s.cfg.now())
}

// TestEntrySyncedPastTheCutOff (the second review, 4): a contribution
// decided in time whose entry is synced only past the cut-off is in the
// chain, and the operator is told to announce its head at once; synced
// only after the round, that a head announced binds nothing.
func TestEntrySyncedPastTheCutOff(t *testing.T) {
	cfg, out := scheduled(t)
	for _, c := range []struct {
		synced time.Time
		want   string
	}{
		{out.Add(-AnnounceMargin), "its entry was synced only past it"},
		{out, "a head announced now binds nothing"},
	} {
		var logged bytes.Buffer
		var mu sync.Mutex
		cfg.Log = log.New(lockedWriter{&mu, &logged}, "", 0)
		var h *harness
		var syncs atomic.Int32
		var armed atomic.Bool
		cfg.syncDir = func(dir string) error {
			if armed.Load() && syncs.Add(1) == 2 { // its entry's
				h.clock.Store(c.synced.UnixNano())
			}
			return durable.SyncDir(dir)
		}
		h = newHarness(t, cfg)
		h.addrs["alice"] = "192.0.2.1"
		h.register("alice", Registration{Name: "alice"})
		wantStatus(t, "alice", h.ask("alice"), Go, 0)
		armed.Store(true)
		h.mustContribute("alice")
		if n := len(h.transcript().Contributions); n != 1 {
			t.Fatalf("decided in time, its entry synced at %s: %d contributions, want it in", c.synced, n)
		}
		mu.Lock()
		said := logged.String()
		mu.Unlock()
		if !strings.Contains(said, c.want) {
			t.Fatalf("decided in time, its entry synced at %s: the log says\n%s\nwant %q", c.synced, said, c.want)
		}
	}
}

// lockedWriter writes to w under mu.
type lockedWriter struct {
	mu *sync.Mutex
	w  io.Writer
}

func (l lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

// TestFrozenHeadIsFinal (the second review, 2): the head coordinate prints
// is final. A check under way as the coordinator stops (Freeze), its
// server's shutdown timed out, ends refused, the head unchanged; and a
// check ending once the phase was past its cut-off is refused though the
// clock was set back meanwhile. Append adds nothing to a frozen phase.
func TestFrozenHeadIsFinal(t *testing.T) {
	cfg, out := scheduled(t)
	var h *harness
	var during func()
	cfg.check = func(prev, next string) error {
		if during != nil {
			during()
		}
		return ceremony.Check(prev, next)
	}
	h = newHarness(t, cfg)
	h.addrs["alice"] = "192.0.2.1"
	h.register("alice", Registration{Name: "alice"})
	wantStatus(t, "alice", h.ask("alice"), Go, 0)

	// The clock past the cut-off as the check runs, the turn under way
	// (coordinate prints the head then), and set back before it ends.
	var cutOff bool
	during = func() {
		h.clock.Store(out.Add(-AnnounceMargin).UnixNano())
		cutOff = h.srv.CutOff()
		h.clock.Store(out.Add(-time.Hour).UnixNano())
	}
	code, body, _ := h.contribute("alice")
	if !cutOff || code != http.StatusUnprocessableEntity || len(h.transcript().Contributions) != 0 {
		t.Fatalf("a check ending past the cut-off, the clock set back: cut off %v, %d %s; want it refused", cutOff, code, body)
	}

	// Stopping as a check runs: a phase of its own, the one above closed.
	h = newHarness(t, cfg)
	h.addrs["bob"], h.addrs["carol"] = "192.0.2.2", "192.0.2.3"
	h.register("bob", Registration{Name: "bob"})
	h.register("carol", Registration{Name: "carol"})
	wantStatus(t, "bob", h.ask("bob"), Go, 0)
	wantStatus(t, "carol", h.ask("carol"), Queued, 1)
	var frozen string
	during = func() { frozen, _ = h.srv.Freeze() }
	code, body, next := h.contribute("bob")
	during = nil
	if code != http.StatusServiceUnavailable || frozen != h.transcript().Latest() || len(h.transcript().Contributions) != 0 {
		t.Fatalf("a check ending after Freeze: %d %s, head %s, frozen at %s; want it refused, the head unchanged", code, body, h.transcript().Latest(), frozen)
	}
	// Nor is a turn handed out after.
	if r := h.ask("carol"); r.Status == Go {
		t.Fatalf("carol, queued, after Freeze: %+v, want no turn", r)
	}
	in := filepath.Join(t.TempDir(), "in")
	if err := os.WriteFile(in, next, 0o644); err != nil {
		t.Fatal(err)
	}
	h.http.Close()
	h.srv.Release()
	c, err := New(h.cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Release()
	c.Freeze()
	if e, err := c.Append(in, "carol"); !errors.Is(err, errFinal) {
		t.Fatalf("Append after Freeze: %+v, %v; want it refused", e, err)
	}
}

// TestConfigNamesTheRound (the second review, H2 and C12): a coordinator
// that signs names its round to the participant's program before it joins,
// which refuses another round than the one announced.
func TestConfigNamesTheRound(t *testing.T) {
	cfg, _ := scheduled(t)
	h := newHarness(t, cfg)
	code, data := h.do("", http.MethodGet, "/v1/config", nil)
	var c ClientConfig
	if err := json.Unmarshal(data, &c); code != http.StatusOK || err != nil || c.DrandRound != cfg.DrandRound {
		t.Fatalf("/v1/config: %d %s, want drand round %d", code, data, cfg.DrandRound)
	}
}
