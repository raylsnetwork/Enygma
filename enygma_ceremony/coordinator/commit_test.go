package coordinator

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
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
		if armed.Load() && len(snaps) < 2 { // snapshot state-only or public entry, ignoring journal housekeeping
			_, pending := os.Stat(pendingPath(dir))
			_, entry := os.Stat(transcript.Path(dir, 1) + ".json")
			if pending != nil || entry == nil {
				snaps = append(snaps, snapshot(t, h.dir))
			}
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
		t.Fatalf("captured %d snapshots; want the state and the published entry", len(snaps))
	}
	// The second, its entry beside it: the contribution is in.
	head := h.transcript().Latest()
	orphan := snapshot(t, snaps[1])
	if err := os.Remove(pendingPath(orphan)); err != nil { // an earlier coordinator, without a journal
		t.Fatal(err)
	}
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

// A participant, its next poll, the operator and an offline sealer must all
// see that a late publication disqualifies the phase. Rolling the clock back
// and restarting cannot rehabilitate it.
func TestEntrySyncedPastTheCutOff(t *testing.T) {
	cfg, out := scheduled(t)
	for _, when := range []time.Time{out.Add(-AnnounceMargin), out} {
		var h *harness
		var syncs atomic.Int32
		var armed atomic.Bool
		cfg.syncDir = func(dir string) error {
			if armed.Load() && syncs.Add(1) == 3 {
				h.clock.Store(when.UnixNano())
			}
			return durable.SyncDir(dir)
		}
		h = newHarness(t, cfg)
		h.addrs["alice"] = "192.0.2.1"
		h.register("alice", Registration{Name: "alice"})
		wantStatus(t, "alice", h.ask("alice"), Go, 0)
		armed.Store(true)
		code, body, _ := h.contribute("alice")
		var r Reply
		if code != http.StatusOK || json.Unmarshal(body, &r) != nil || r.Status != MissedCutoff || r.Index != 1 || r.SHA256 == "" || r.Entry != nil {
			t.Fatalf("late publication returned %d %s, want missed-cutoff without an acceptance", code, body)
		}
		h.clock.Store(time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC).UnixNano()) // the original registration is live
		if poll := h.ask("alice"); poll.Status != MissedCutoff || poll.Entry != nil {
			t.Fatalf("late publication poll returned %+v", poll)
		}
		for attempt := 0; attempt < 2; attempt++ {
			if h.srv.MissedPublication() != 1 || CheckPublication(h.dir) == nil {
				t.Fatal("late publication allowed an announcement or seal")
			}
			if st := h.status(); !st.Closed || !strings.Contains(st.Notice, "do not announce or seal") {
				t.Fatalf("late publication status: %+v", st)
			}
			armed.Store(false)
			h.clock.Store(out.Add(-24 * time.Hour).UnixNano())
			h.restart()
		}
	}
}

// By-hand append uses the same deadline and journal as an online upload.
func TestLateAppendReturnsNoAcceptance(t *testing.T) {
	cfg, out := scheduled(t)
	var h *harness
	var syncs atomic.Int32
	var armed atomic.Bool
	cfg.syncDir = func(dir string) error {
		if armed.Load() && syncs.Add(1) == 3 {
			h.clock.Store(out.UnixNano())
		}
		return durable.SyncDir(dir)
	}
	h = newHarness(t, cfg)
	h.http.Close()
	h.srv.Release()
	c, err := New(h.cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Release()
	in := filepath.Join(t.TempDir(), "contribution")
	if err := os.WriteFile(in, h.contribution(readState(t, h.dir, 0)), 0o600); err != nil {
		t.Fatal(err)
	}
	armed.Store(true)
	if e, err := c.Append(in, "alice"); !errors.Is(err, errMissedCutoff) || e.Sig != "" || !strings.Contains(err.Error(), "sha256") {
		t.Fatalf("late append returned %+v, %v", e, err)
	}
	armed.Store(false)
	c.Release()
	h.clock.Store(out.Add(-24 * time.Hour).UnixNano())
	again, err := New(h.cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Release()
	if e, err := again.Append(in, "bob"); !errors.Is(err, errMissedCutoff) || e.Sig != "" {
		t.Fatalf("append to a disqualified recovered phase returned %+v, %v", e, err)
	}
}

// A directory reader can retain the public JSON even if power loss rolls
// back its rename. Model that rollback explicitly after several good
// contributions; the durable decision must recover the reader's exact bytes.
func TestReaderRetainsAcceptance(t *testing.T) {
	cfg, _ := scheduled(t)
	var h *harness
	var armed atomic.Bool
	var crash string
	var observed []byte
	var decisionDurable bool
	cfg.syncDir = func(dir string) error {
		path := transcript.Path(dir, 3) + ".json"
		if b, err := os.ReadFile(path); armed.Load() && err == nil {
			observed = b
			crash = snapshot(t, dir)
			if err := os.Remove(transcript.Path(crash, 3) + ".json"); err != nil {
				t.Fatal(err)
			}
			if !decisionDurable {
				if err := os.Remove(pendingPath(crash)); err != nil && !errors.Is(err, os.ErrNotExist) {
					t.Fatal(err)
				}
			}
			return errors.New("injected: final directory sync failed")
		}
		err := durable.SyncDir(dir)
		if data, readErr := os.ReadFile(pendingPath(dir)); armed.Load() && err == nil && readErr == nil {
			var p publication
			if json.Unmarshal(data, &p) != nil || p.Entry.Sig != "" {
				t.Error("a recoverable decision must contain no usable signature before its name is synced")
			}
			decisionDurable = true
		}
		return err
	}
	h = newHarness(t, cfg)
	for i, name := range []string{"alice", "bob", "carol"} {
		h.addrs[name] = fmt.Sprintf("192.0.2.%d", i+1)
		h.register(name, Registration{Name: name})
		wantStatus(t, name, h.ask(name), Go, 0)
		if i == 2 {
			armed.Store(true)
			code, body, _ := h.contribute(name)
			var r Reply
			if code != http.StatusOK || json.Unmarshal(body, &r) != nil || r.Status != Unconfirmed || r.Entry != nil {
				t.Fatalf("failed publication returned %d %s", code, body)
			}
		} else {
			h.mustContribute(name)
			if err := CheckPublication(h.dir); err != nil {
				t.Fatalf("healthy completed publication: %v", err)
			}
		}
	}
	if len(observed) == 0 || crash == "" {
		t.Fatal("reader did not observe a signed record before the failed sync")
	}
	if !decisionDurable {
		t.Fatal("public acceptance appeared before its recovery decision was durable")
	}
	var signed transcript.Entry
	if err := json.Unmarshal(observed, &signed); err != nil || signed.CheckSig(cfg.SignKey.Public().(ed25519.PublicKey), h.srv.phase) != nil {
		t.Fatal("the retained record was not a valid acceptance")
	}
	again := h.cfg
	again.Dir, again.syncDir = crash, nil
	for _, fault := range []string{"wrong key", "missing key", "invalid key", "different state", "conflicting record", "missing predecessor"} {
		bad := again
		bad.Dir = snapshot(t, crash)
		var want string
		switch fault {
		case "wrong key":
			_, other, err := ed25519.GenerateKey(rand.Reader)
			if err != nil {
				t.Fatal(err)
			}
			bad.SignKey = other
			want = "saved digest"
		case "missing key":
			bad.SignKey = nil
			want = "saved digest"
		case "invalid key":
			bad.SignKey = ed25519.PrivateKey{1}
			want = "signing key length"
		case "different state":
			if err := os.WriteFile(transcript.Path(bad.Dir, 3), []byte("changed"), 0o644); err != nil {
				t.Fatal(err)
			}
			want = "does not match the saved state"
		case "conflicting record":
			other := signed
			other.Participant = "different signer statement"
			record, err := entryBytes(transcript.Sign(cfg.SignKey, h.srv.phase, other))
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(transcript.Path(bad.Dir, 3)+".json", record, 0o644); err != nil {
				t.Fatal(err)
			}
			want = "conflicts with the pending decision"
		case "missing predecessor":
			if err := os.Remove(transcript.Path(bad.Dir, 2)); err != nil {
				t.Fatal(err)
			}
			want = "does not extend the saved chain"
		}
		if c, err := New(bad); err == nil || !strings.Contains(err.Error(), want) {
			if c != nil {
				c.Release()
			}
			t.Fatalf("recovery with %s: %v, want %q", fault, err, want)
		}
		if fault != "conflicting record" {
			if _, err := os.Stat(transcript.Path(bad.Dir, 3) + ".json"); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("recovery with %s exposed a replacement record: %v", fault, err)
			}
		}
		if err := CheckPublication(bad.Dir); err == nil {
			t.Fatalf("recovery with %s lost the pending decision", fault)
		}
	}
	c, err := New(again)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Release()
	got, err := os.ReadFile(transcript.Path(crash, 3) + ".json")
	if err != nil || !bytes.Equal(got, observed) {
		t.Fatalf("recovered public entry differs from reader's signed acceptance: %v", err)
	}
	if _, n := c.Freeze(); n != 3 {
		t.Fatalf("recovered %d contributions, want 3", n)
	}
}

// Once the head is durable and known to be in time, readers can announce
// it even if removing the journal stalls. No poll or upload can obtain
// Done, or another process open the directory, until cleanup is durable.
func TestHeadAvailableDuringJournalCleanup(t *testing.T) {
	cfg, out := scheduled(t)
	var armed atomic.Bool
	var syncs atomic.Int32
	var once sync.Once
	blocked, resume := make(chan struct{}), make(chan struct{})
	unblock := func() { once.Do(func() { close(resume) }) }
	cfg.syncDir = func(dir string) error {
		if armed.Load() && syncs.Add(1) == 4 {
			close(blocked)
			<-resume
		}
		return durable.SyncDir(dir)
	}
	h := newHarness(t, cfg)
	defer unblock()
	h.addrs["alice"] = "192.0.2.1"
	h.register("alice", Registration{Name: "alice"})
	wantStatus(t, "alice", h.ask("alice"), Go, 0)
	armed.Store(true)
	answer := make(chan Reply, 1)
	go func() {
		code, body, _ := h.contribute("alice")
		var r Reply
		if code != http.StatusOK || json.Unmarshal(body, &r) != nil {
			t.Errorf("contribute: %d %s", code, body)
		}
		answer <- r
	}()
	select {
	case <-blocked:
	case <-time.After(5 * time.Second):
		t.Fatal("upload finished without making journal removal durable")
	}
	observed := make(chan string, 1)
	go func() {
		head, n := h.srv.Freeze()
		if n == 1 && head == h.transcript().Latest() && h.ask("alice").Status == Queued {
			observed <- head
		} else {
			observed <- ""
		}
	}()
	var announced string
	select {
	case announced = <-observed:
		if announced == "" {
			t.Fatal("while cleanup is blocked, the head must be readable and the acceptance withheld")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("journal cleanup held up the head announcement")
	}
	released := make(chan struct{})
	go func() { h.srv.Release(); close(released) }()
	select {
	case r := <-answer:
		t.Fatalf("before durable cleanup, upload answered %+v", r)
	case <-released:
		t.Fatal("phase lock released during journal cleanup")
	case <-time.After(50 * time.Millisecond):
	}
	h.clock.Store(out.UnixNano()) // the head was already read and available to announce
	unblock()
	if r := <-answer; r.Status != Done || r.SHA256 != announced || r.Entry == nil {
		t.Fatalf("ordinary successful upload after confirmed cleanup: %+v", r)
	}
	<-released
	h.restart()
	if h.srv.MissedPublication() != 0 || CheckPublication(h.dir) != nil || h.transcript().Latest() != announced {
		t.Fatal("restart after Done lost the timely, independently announced head")
	}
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
