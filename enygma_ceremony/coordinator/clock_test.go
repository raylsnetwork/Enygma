package coordinator

import (
	"testing"
	"time"
)

// TestNetworkDeadlinesRunOnTheWallClock: a turn's download and upload
// deadlines come from the coordinator's clock (Config.now), but the
// connection's deadlines are wall-clock times. A coordinator whose clock
// reads long before the wall clock, as the harness's fixed one does once
// that date has passed, still serves the state and takes the contribution:
// its deadlines are carried over as time left, not as instants already gone.
func TestNetworkDeadlinesRunOnTheWallClock(t *testing.T) {
	h := newHarness(t, Config{Auth: AuthOpen})
	h.clock.Store(time.Date(2001, 1, 1, 12, 0, 0, 0, time.UTC).UnixNano())
	h.restart()
	h.addrs["alice"] = "192.0.2.1"
	h.register("alice", Registration{Name: "alice"})
	wantStatus(t, "alice", h.ask("alice"), Go, 0)
	h.mustContribute("alice")
	if n := len(h.transcript().Contributions); n != 1 {
		t.Fatalf("%d contributions, want alice's", n)
	}
}
