package coordinator

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"enygma_ceremony/drand"
)

// TestDrandRound (audit L12): the round announced as the beacon is refused
// unless out after the close, a turn, and BeaconMargin to check the last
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
	early := round(closes.Add(turnTime + BeaconMargin - time.Minute))
	if _, err := New(Config{Dir: t.TempDir(), Turn: turnTime, CloseAt: closes, DrandRound: early}); err == nil || !strings.Contains(err.Error(), "announce a later round") {
		t.Fatalf("a round out before the close, a turn and the margin: %v, want it refused", err)
	}
	exact := round(closes.Add(turnTime + BeaconMargin)) // 14:15:00 is a round's time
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
	if _, err := c.Append(filepath.Join(h.dir, "state-0"), "late"); err == nil || !strings.Contains(err.Error(), "could not be sealed") {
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
