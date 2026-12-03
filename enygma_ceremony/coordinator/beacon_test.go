package coordinator

import (
	"bytes"
	"crypto/ed25519"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"enygma_ceremony/ceremony"
	"enygma_ceremony/drand"
)

func TestSubmissionDeadline(t *testing.T) {
	closes := time.Date(2026, 12, 1, 12, 0, 2, 0, time.UTC)
	key := ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize))
	h := newHarness(t, Config{CloseAt: closes, RequireSchedule: true, SignKey: key})
	status := h.status()
	out, err := drand.Time(status.DrandRound)
	earliest := closes.Add(BeaconMargin)
	if err != nil || !out.After(earliest) || out.After(earliest.Add(drand.Period)) {
		t.Fatalf("automatic round %d is out at %s (%v), want the first round after %s", status.DrandRound, out, err, earliest)
	}
	// Restart using only the saved schedule, then offer a turn longer than
	// the remaining contribution window.
	h.cfg.CloseAt = time.Time{}
	h.restart()
	if got := h.status(); got.DrandRound != status.DrandRound || !got.CloseAt.Equal(closes) {
		t.Fatalf("restart served round %d and deadline %s, want %d and %s", got.DrandRound, got.CloseAt, status.DrandRound, closes)
	}
	h.addrs["alice"] = "192.0.2.1"
	h.register("alice", Registration{Name: "alice"})
	if got := h.ask("alice"); got.Status != Go || !got.Deadline.Equal(closes) {
		t.Fatalf("uncapped turn: status %s, deadline %s, want a turn ending at %s", got.Status, got.Deadline, closes)
	}

	data := h.contribution(readState(t, h.dir, 0))
	// The uploader starts in time and reaches the deadline while its
	// request body is being read.
	body := uploadAtDeadline{Reader: bytes.NewReader(data), finish: func() { h.clock.Store(closes.UnixNano()) }}
	req := httptest.NewRequest(http.MethodPut, "/v1/contribution", body)
	req.RemoteAddr = "127.0.0.1:12345"
	req.Header.Set("X-Forwarded-For", h.addrs["alice"])
	req.Header.Set("Authorization", "Bearer "+h.tokens["alice"])
	res := httptest.NewRecorder()
	h.srv.Handler().ServeHTTP(res, req)
	if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), "did not arrive whole") {
		t.Fatalf("late upload: %d %s", res.Code, res.Body)
	}
	if len(h.transcript().Contributions) != 0 {
		t.Fatal("the late upload was committed")
	}

	h.srv.Release()
	stopped, err := New(h.cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer stopped.Release()
	path := filepath.Join(t.TempDir(), "contribution")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, at := range []time.Time{closes, closes.Add(-time.Second)} {
		h.clock.Store(at.UnixNano())
		if _, err := stopped.Append(path, "Alice"); err == nil || !strings.Contains(err.Error(), "submission deadline has passed") {
			t.Fatalf("manual submission to the closed phase at %s: %v", at, err)
		}
	}
}

type uploadAtDeadline struct {
	io.Reader
	finish func()
}

func (r uploadAtDeadline) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	if err == io.EOF {
		r.finish()
	}
	return n, err
}

// TestDrandRound (audit L12): the round announced as the beacon is refused
// unless out after the submission deadline and BeaconMargin to check the last
// upload; and the phase's closed marker records it, for the seal.
func TestDrandRound(t *testing.T) {
	closes := time.Date(2026, 12, 1, 14, 0, 0, 0, time.UTC)
	round := func(at time.Time) uint64 {
		r, err := drand.RoundAt(at)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	early := round(closes.Add(BeaconMargin - time.Minute))
	if _, err := New(Config{Dir: t.TempDir(), Turn: turnTime, CloseAt: closes, DrandRound: early}); err == nil || !strings.Contains(err.Error(), "announce a later round") {
		t.Fatalf("a round out before the deadline and the margin: %v, want it refused", err)
	}
	exact := round(closes.Add(BeaconMargin)) // 14:10:00 is a round's time
	if _, err := New(Config{Dir: t.TempDir(), Turn: turnTime, CloseAt: closes, DrandRound: exact}); err == nil || !strings.Contains(err.Error(), "announce a later round") {
		t.Fatalf("a round out just as the margin ends: %v, want it refused, as beacon names the next", err)
	}
	if _, err := New(Config{Dir: t.TempDir(), Turn: MaxTurn + time.Second}); err == nil || !strings.Contains(err.Error(), "coordinator: Turn") {
		t.Fatalf("a turn longer than MaxTurn: %v, want it refused", err)
	}
	if _, err := New(Config{Dir: t.TempDir(), DrandRound: early}); err == nil || !strings.Contains(err.Error(), "takes CloseAt") {
		t.Fatalf("a round with no close: %v, want it refused", err)
	}
	if _, err := New(Config{Dir: t.TempDir(), Turn: turnTime, CloseAt: closes, DrandRound: drand.MaxRound + 1}); !errors.Is(err, drand.ErrRound) {
		t.Fatalf("a round quicknet never has: %v, want drand.ErrRound", err)
	}

	good := round(closes.Add(turnTime + BeaconMargin + time.Minute))
	h := newHarness(t, Config{Auth: AuthOpen, CloseAt: closes, DrandRound: good})
	h.tick(closes.Sub(time.Unix(0, h.clock.Load())) + time.Second)
	h.status() // advance closes the phase
	if at, got, err := ClosedWith(h.dir); err != nil || got != good || !at.Equal(closes) {
		t.Fatalf("ClosedWith = %s, %d, %v; want %s, %d, from the closed marker", at, got, err, closes, good)
	}
	// Started again, it holds to the round it closed with.
	h.srv.Release()
	cfg := h.cfg
	cfg.DrandRound = good + 1
	if _, err := New(cfg); err == nil || !strings.Contains(err.Error(), "closed with drand round") {
		t.Fatalf("restarted with another round: %v, want it refused", err)
	}
	// A contribution added by hand once the round is near could never be
	// sealed with it.
	cfg.DrandRound = good
	c, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Release()
	h.tick(turnTime + BeaconMargin) // the round is out by now
	late := filepath.Join(t.TempDir(), "late")
	if err := os.WriteFile(late, h.contribution(readState(t, h.dir, 0)), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Append(late, "late"); err == nil || !strings.Contains(err.Error(), "could not be sealed") {
		t.Fatalf("Append after the beacon round: %v, want it refused", err)
	}

	dir := t.TempDir()
	if _, got, err := ClosedWith(dir); err != nil || got != 0 {
		t.Fatalf("no marker: %d, %v; want none", got, err)
	}
	if err := os.WriteFile(filepath.Join(dir, ClosedFile), []byte("2026-12-01T14:00:00Z\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, got, err := ClosedWith(dir); err != nil || got != 0 {
		t.Fatalf("a marker naming no round: %d, %v; want none", got, err)
	}
	if err := os.WriteFile(filepath.Join(dir, ClosedFile), []byte("2026-12-01T14:00:00Z\ndrand 12x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ClosedWith(dir); err == nil {
		t.Fatal("a marker naming no round it can read: taken")
	}
	if err := os.WriteFile(filepath.Join(dir, ClosedFile), []byte("yesterday\ndrand 12\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ClosedWith(dir); err == nil {
		t.Fatal("a marker naming no close it can read: taken")
	}

}

// TestLateCheckIsRefused (the remediation review, §3): a contribution whose
// check starts in time but ends less than AnnounceMargin before the phase's
// beacon round is refused, not committed, so the phase stays sealable and
// its head is announced before the round; Append likewise. A coordinator
// started again keeps the phase's schedule (ScheduleFile), and refuses
// another once the phase has closed.
func TestLateCheckIsRefused(t *testing.T) {
	closes := time.Date(2026, 12, 1, 14, 0, 0, 0, time.UTC)
	round, err := drand.RoundAt(closes.Add(turnTime + BeaconMargin + time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	out, err := drand.Time(round)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	var h *harness
	var late, upload, cutOff atomic.Bool
	cfg := Config{Auth: AuthOpen, CloseAt: closes, DrandRound: round}
	cfg.check = func(prev, next string) error {
		err := ceremony.Check(prev, next)
		if late.Load() { // the check ends at the cut-off
			h.clock.Store(out.Add(-AnnounceMargin).UnixNano())
			if upload.Load() { // its turn under way: past the cut-off
				cutOff.Store(h.srv.CutOff())
			}
		}
		return err
	}
	h = newHarness(t, cfg)
	h.addrs["alice"] = "192.0.2.1"
	h.register("alice", Registration{Name: "alice"})
	if r := h.ask("alice"); r.Status != Go {
		t.Fatalf("alice: %+v, want the turn", r)
	}
	late.Store(true)
	upload.Store(true)
	code, body, _ := h.contribute("alice")
	upload.Store(false)
	if code != http.StatusUnprocessableEntity || !strings.Contains(string(body), "too near the phase's beacon round") {
		t.Fatalf("an upload checked past the cut-off: %d %s, want it refused", code, body)
	}
	if n := len(h.transcript().Contributions); n != 0 || h.srv.Late() != 1 {
		t.Fatalf("after an upload checked past the cut-off: %d contributions, %d late; want none in, one late", n, h.srv.Late())
	}
	if !cutOff.Load() || h.srv.CutOff() {
		t.Fatalf("CutOff: %v while the turn was under way past the cut-off, %v once it ended; want true, then false", cutOff.Load(), h.srv.CutOff())
	}

	// Append on a fresh phase, its check ending past the cut-off.
	uploaded := h
	uploaded.http.Close()
	uploaded.srv.Release()
	h = newHarness(t, cfg)
	h.http.Close()
	h.srv.Release()
	c, err := New(h.cfg)
	if err != nil {
		t.Fatal(err)
	}
	in := filepath.Join(t.TempDir(), "in")
	if err := os.WriteFile(in, h.contribution(readState(t, h.dir, 0)), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Append(in, "carol"); err == nil || !strings.Contains(err.Error(), "could not be sealed") {
		t.Fatalf("Append checked past the cut-off: %v, want it refused", err)
	}
	c.Release()
	if _, err := os.Stat(filepath.Join(h.dir, "state-1")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Append checked past the cut-off left state-1: %v", err)
	}
	h = uploaded

	// Started again with no close, round or turn given, it keeps the
	// schedule. (The clock moved past the close above, which marked the
	// phase closed, binding the schedule.)
	late.Store(false)
	h.clock.Store(start.UnixNano())
	again := h.cfg
	again.CloseAt, again.DrandRound, again.Turn = time.Time{}, 0, 0
	c, err = New(again)
	if err != nil {
		t.Fatal(err)
	}
	if c.Round() != round || !c.cfg.CloseAt.Equal(closes) || c.cfg.Turn != turnTime {
		t.Fatalf("started again with no schedule given: round %d, close %s, turn %s; want %d, %s, %s", c.Round(), c.cfg.CloseAt, c.cfg.Turn, round, closes, turnTime)
	}
	c.Release()
	for _, change := range []func(*Config){
		func(c *Config) { c.DrandRound = round + 1 },
		func(c *Config) { c.CloseAt = c.CloseAt.Add(-time.Minute) },
		func(c *Config) { c.Turn = turnTime / 2 },
	} {
		other := h.cfg
		change(&other)
		// The closed marker, which names the round too, may refuse it first.
		if c, err := New(other); err == nil || !strings.Contains(err.Error(), "was started to close at") && !strings.Contains(err.Error(), "closed with drand round") {
			if err == nil {
				c.Release()
			}
			t.Fatalf("started again, closed, with another schedule: %v, want it refused", err)
		}
	}
}

// TestCutOff: past the cut-off, AnnounceMargin before the phase's beacon
// round, with no turn under way, nothing is cut off; nor, ever, for a phase
// with no round (TestLateCheckIsRefused: a turn under way is).
func TestCutOff(t *testing.T) {
	closes := time.Date(2026, 12, 1, 14, 0, 0, 0, time.UTC)
	round, err := drand.RoundAt(closes.Add(turnTime + BeaconMargin + time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	out, err := drand.Time(round)
	if err != nil {
		t.Fatal(err)
	}
	h := newHarness(t, Config{Auth: AuthOpen, CloseAt: closes, DrandRound: round})
	h.clock.Store(out.Add(-AnnounceMargin).UnixNano())
	if h.srv.CutOff() {
		t.Error("at the cut-off, no turn under way: cut off")
	}
	free := newHarness(t, Config{Auth: AuthOpen})
	free.addrs["alice"] = "192.0.2.1"
	free.register("alice", Registration{Name: "alice"})
	if r := free.ask("alice"); r.Status != Go {
		t.Fatalf("alice: %+v, want the turn", r)
	}
	if free.srv.CutOff() {
		t.Error("a phase with no round, its turn under way: cut off")
	}
}

// TestStartedAgainAfterTheRound: a phase stopped before its close and
// started again after its round, with nothing given, takes its schedule,
// closes, and marks itself closed with that round, as a seal holds to; no
// contribution can be added (the remediation review, §3).
func TestStartedAgainAfterTheRound(t *testing.T) {
	closes := time.Date(2026, 12, 1, 14, 0, 0, 0, time.UTC)
	round, err := drand.RoundAt(closes.Add(turnTime + BeaconMargin + time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	out, err := drand.Time(round)
	if err != nil {
		t.Fatal(err)
	}
	h := newHarness(t, Config{Auth: AuthOpen, CloseAt: closes, DrandRound: round})
	h.http.Close()
	h.srv.Release()
	h.clock.Store(out.Add(time.Hour).UnixNano())
	again := h.cfg
	again.CloseAt, again.DrandRound, again.Turn = time.Time{}, 0, 0
	c, err := New(again)
	if err != nil {
		t.Fatalf("started again after the round: %v", err)
	}
	defer c.Release()
	if !c.Closed() || c.Round() != round {
		t.Fatalf("started again after the round: closed %v, round %d; want closed, with %d", c.Closed(), c.Round(), round)
	}
	if at, got, err := ClosedWith(h.dir); err != nil || got != round || !at.Equal(closes) {
		t.Fatalf("its closed marker: %s, %d, %v; want %s, %d", at, got, err, closes, round)
	}
}

// TestScheduleBinds: before a phase has a contribution, a schedule given
// otherwise replaces the one kept, as corrected before anyone took part;
// once it has one, the schedule kept binds (the remediation review, §3).
func TestScheduleBinds(t *testing.T) {
	closes := time.Date(2026, 12, 1, 14, 0, 0, 0, time.UTC)
	round, err := drand.RoundAt(closes.Add(turnTime + BeaconMargin + time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	h := newHarness(t, Config{Auth: AuthOpen, CloseAt: closes, DrandRound: round})
	h.http.Close()
	h.srv.Release()
	// Corrected before it binds: the schedule given replaces the one kept.
	corrected := h.cfg
	corrected.CloseAt, corrected.DrandRound = closes.Add(time.Minute), round+20
	c, err := New(corrected)
	if err != nil {
		t.Fatalf("a schedule corrected before any contribution: %v", err)
	}
	c.Release()
	if sc, err := readSchedule(h.dir); err != nil || sc.round != round+20 || !sc.closes.Equal(closes.Add(time.Minute)) {
		t.Fatalf("the schedule kept after a correction: %+v, %v", sc, err)
	}
	// Replaced before it binds by a schedule with no round: none is kept,
	// nor its turn taken.
	noRound := h.cfg
	noRound.DrandRound, noRound.Turn = 0, 0
	if c, err := New(noRound); err != nil {
		t.Fatalf("a schedule with no round, before any contribution: %v", err)
	} else {
		if c.cfg.Turn != 60*time.Minute {
			t.Errorf("a run replacing the schedule took its turn, %s, not the default", c.cfg.Turn)
		}
		c.Release()
	}
	if _, err := os.Stat(filepath.Join(h.dir, ScheduleFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a schedule replaced by one with no round is still kept: %v", err)
	}
	h.cfg = corrected
	h.restart()
	h.addrs["alice"] = "192.0.2.1"
	h.register("alice", Registration{Name: "alice"})
	if r := h.ask("alice"); r.Status != Go {
		t.Fatalf("alice: %+v, want the turn", r)
	}
	h.mustContribute("alice")
	h.http.Close()
	h.srv.Release()
	if c, err := New(h.cfg); err != nil {
		t.Fatalf("started again with the schedule it was run to: %v", err)
	} else {
		c.Release()
	}
	other := h.cfg
	other.DrandRound = round + 21
	if c, err := New(other); err == nil || !strings.Contains(err.Error(), "was started to close at") {
		if err == nil {
			c.Release()
		}
		t.Fatalf("started again, with a contribution, with another round: %v, want it refused", err)
	}
}

// TestScheduleFile: a schedule that names no round, or no turn, or a close
// that is no time, is refused, not taken as none.
func TestScheduleFile(t *testing.T) {
	for _, data := range []string{"2026-12-01T14:00:00Z\nturn 1h0m0s\n", "2026-12-01T14:00:00Z\ndrand 5\n", "today\ndrand 5\nturn 1h0m0s\n", "2026-12-01T14:00:00Z\ndrand 5x\nturn 1h0m0s\n"} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, ScheduleFile), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := readSchedule(dir); err == nil {
			t.Errorf("a schedule of %q: taken", data)
		}
	}
	if sc, err := readSchedule(t.TempDir()); err != nil || sc.round != 0 {
		t.Errorf("no schedule: %+v, %v; want none", sc, err)
	}
	// The file keeps a close as written, to the fraction of a second, though
	// New takes none finer than one (TestCloseInWholeSeconds).
	dir := t.TempDir()
	closes := time.Date(2026, 12, 1, 14, 0, 0, 500_000_000, time.UTC)
	if err := writeSchedule(dir, closes, 5, time.Hour); err != nil {
		t.Fatal(err)
	}
	if sc, err := readSchedule(dir); err != nil || !sc.closes.Equal(closes) || sc.round != 5 || sc.turn != time.Hour {
		t.Errorf("a schedule written and read back: %+v, %v", sc, err)
	}
}

// readState is state i of the phase in dir.
func readState(t *testing.T, dir string, i uint32) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, fmt.Sprintf("state-%d", i)))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// TestCloseInWholeSeconds (the second review, 6): a close finer than a
// second, which the closed marker and an SRS would not record, is refused.
func TestCloseInWholeSeconds(t *testing.T) {
	dir := t.TempDir()
	if _, err := ceremony.NewPhase1(filepath.Join(dir, "state-0"), 8); err != nil {
		t.Fatal(err)
	}
	closes := time.Date(2030, 12, 1, 14, 0, 0, 500_000_000, time.UTC)
	round, err := drand.RoundAt(closes.Add(time.Hour + BeaconMargin + time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if c, err := New(Config{Dir: dir, CloseAt: closes, DrandRound: round}); err == nil || !strings.Contains(err.Error(), "in whole seconds") {
		if err == nil {
			c.Release()
		}
		t.Fatalf("a close at %s: %v, want it refused", closes, err)
	}
	// One an earlier build kept in a schedule is refused, saying what to do.
	if err := writeSchedule(dir, closes, round, time.Hour); err != nil {
		t.Fatal(err)
	}
	if c, err := New(Config{Dir: dir}); err == nil || !strings.Contains(err.Error(), "run the phase again") {
		if err == nil {
			c.Release()
		}
		t.Fatalf("a schedule closing at %s: %v, want it refused", closes, err)
	}
}
