package coordinator

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"enygma_ceremony/internal/durable"
)

// TestUnsyncedStateHalts (the remediation review, §6): a contribution whose
// entry is put beside its state, but whose directory then fails to sync,
// may not survive a crash: no
// acceptance is sent for it, its contributor is answered unconfirmed,
// and no turn is handed out after it; a coordinator started again syncs the
// directory first, holds it, and hands out turns again. Append prints no
// acceptance either, and adds nothing on top of it.
func TestUnsyncedStateHalts(t *testing.T) {
	var armed atomic.Bool
	var syncs atomic.Int32 // since armed: add's second, after the entry is beside its state, fails
	cfg := Config{Auth: AuthOpen}
	cfg.syncDir = func(dir string) error {
		if armed.Load() && syncs.Add(1) == 2 {
			return errors.New("injected: the disk would not sync")
		}
		return durable.SyncDir(dir)
	}
	h := newHarness(t, cfg)
	for i, n := range []string{"alice", "bob"} {
		h.addrs[n] = fmt.Sprintf("192.0.2.%d", i+1)
		h.register(n, Registration{Name: n})
	}
	if r := h.ask("alice"); r.Status != Go {
		t.Fatalf("alice: %+v, want the turn", r)
	}
	if r := h.ask("bob"); r.Status != Queued {
		t.Fatalf("bob: %+v, want queued", r)
	}
	armed.Store(true)
	code, body, _ := h.contribute("alice")
	var answer Reply
	if err := json.Unmarshal(body, &answer); code != http.StatusOK || err != nil || answer.Status != Unconfirmed || answer.Index != 1 || answer.Entry != nil {
		t.Fatalf("an upload whose state could not be synced: %d %s, want it unconfirmed, with no acceptance", code, body)
	}
	// Its contributor, asking again as its program does, is not answered
	// with the signed entry; nor is anyone, in the transcript.
	if r := h.ask("alice"); r.Status != Queued || r.Entry != nil {
		t.Fatalf("alice, asking after the unsynced state: %+v, want queued, with no acceptance, and not the turn again", r)
	}
	if n := len(h.transcript().Contributions); n != 0 {
		t.Fatalf("after an unsynced state: %d contributions served, want none: its signed entry is served by no run but one that synced it", n)
	}
	if _, err := os.Stat(filepath.Join(h.dir, "state-1")); err != nil {
		t.Fatalf("the unsynced state is not in place: %v", err)
	}
	h.tick(time.Minute)
	if r := h.ask("bob"); r.Status != Queued {
		t.Fatalf("bob, after an unsynced state: %+v, want still queued", r)
	}
	if st := h.status(); !st.Paused {
		t.Fatalf("status after an unsynced state: %+v, want paused", st)
	}

	armed.Store(false)
	// Started again, it syncs the directory before anything else: a disk
	// that will not sync is refused.
	h.http.Close()
	h.srv.Release()
	stuck := h.cfg
	stuck.syncDir = func(string) error { return errors.New("injected: the disk would not sync") }
	if c, err := New(stuck); err == nil || !strings.Contains(err.Error(), "syncing") {
		if c != nil {
			c.Release()
		}
		t.Fatalf("started again on a disk that will not sync: %v, want it refused", err)
	}
	h.srv = nil
	h.restart()
	if st := h.status(); st.Paused || st.Contributions != 1 {
		t.Fatalf("started again: %+v, want state 1 held, not paused", st)
	}
	h.register("bob", Registration{Name: "bob"}) // its program joins again by itself, as after any restart
	if r := h.ask("bob"); r.Status != Go {
		t.Fatalf("bob, after the restart: %+v, want the turn", r)
	}

	// Append: no acceptance for a state it could not sync.
	h.http.Close()
	h.srv.Release()
	armed.Store(true)
	syncs.Store(-1) // New's own sync first
	c, err := New(h.cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Release()
	in := filepath.Join(t.TempDir(), "in")
	if err := os.WriteFile(in, h.contribution(readState(t, h.dir, 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	if e, err := c.Append(in, "carol"); err == nil || !strings.Contains(err.Error(), "no acceptance is printed") {
		t.Fatalf("Append whose state could not be synced: %+v, %v, want it said", e, err)
	}
	// Nothing more on top of it, which would be put in its place.
	if e, err := c.Append(in, "dave"); err == nil || !strings.Contains(err.Error(), "add nothing on top of it") {
		t.Fatalf("Append on top of a state not synced: %+v, %v, want it refused", e, err)
	}
}

// TestFailedStateSyncLeavesNoEntry: a contribution whose state is put in
// place but whose directory then fails to sync is no contribution: refused,
// its state kept aside, and no signed entry put in the directory for it
// (add puts it beside its state last; the second review, 1).
func TestFailedStateSyncLeavesNoEntry(t *testing.T) {
	var armed atomic.Bool
	cfg := Config{Auth: AuthOpen}
	cfg.syncDir = func(dir string) error {
		if armed.Load() {
			return errors.New("injected: the disk would not sync")
		}
		return durable.SyncDir(dir)
	}
	h := newHarness(t, cfg)
	h.addrs["alice"] = "192.0.2.1"
	h.register("alice", Registration{Name: "alice"})
	if r := h.ask("alice"); r.Status != Go {
		t.Fatalf("alice: %+v, want the turn", r)
	}
	armed.Store(true)
	if code, body, _ := h.contribute("alice"); code != http.StatusInternalServerError {
		t.Fatalf("an upload whose entry could not be synced: %d %s, want it refused", code, body)
	}
	for _, f := range []string{"state-1", "state-1.json"} {
		if _, err := os.Stat(filepath.Join(h.dir, f)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("after a refused upload, %s is there: %v", f, err)
		}
	}
	if aside, _ := filepath.Glob(filepath.Join(h.dir, UncommittedDir, "state-1.*")); len(aside) != 1 {
		t.Errorf("after a refused upload: kept aside %v, want its state", aside)
	}
}

// TestEntriesStampedInOrder (audit L12): an entry is never stamped before
// the one before it, though the clock go back, so the seal, which holds
// the times in order, can take the chain.
func TestEntriesStampedInOrder(t *testing.T) {
	h := open(t, "alice", "bob")
	wantStatus(t, "alice", h.ask("alice"), Go, 0)
	h.mustContribute("alice")
	first := h.transcript().Contributions[0].At
	h.tick(-time.Hour) // the clock corrected back
	wantStatus(t, "bob", h.ask("bob"), Go, 0)
	h.mustContribute("bob")
	if second := h.transcript().Contributions[1].At; second.Before(first) {
		t.Fatalf("contribution 2 stamped %s, before contribution 1's %s", second, first)
	}
}
