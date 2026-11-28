package drand

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	bls "github.com/consensys/gnark-crypto/ecc/bls12-381"
)

// Quicknet's round 1,000,000, as its relays serve it.
const (
	round      = 1000000
	signature  = "83ad29e4c409f9470fc2ef02f90214df49e02b441a1a241a82d622d9f608ef98fd8b11a029f1bee9d9e83b45088abe72"
	randomness = "b22aad4794f7451896f7a371aa46106fd84d919f3f569acd5b2fddf1d1440af3"
)

// TestVerify: a round's signature checks against quicknet's key and gives
// the round's published randomness; it is no signature of any other round,
// and a changed signature is no signature at all.
func TestVerify(t *testing.T) {
	sig, _ := hex.DecodeString(signature)

	t.Run("accepts quicknet's signature of the round", func(t *testing.T) {
		r, err := Verify(round, sig)
		if err != nil {
			t.Fatal(err)
		}
		if got := hex.EncodeToString(r[:]); got != randomness {
			t.Fatalf("randomness %s, want %s", got, randomness)
		}
	})
	t.Run("refuses it as another round's", func(t *testing.T) {
		if _, err := Verify(round+1, sig); !errors.Is(err, ErrSignature) {
			t.Fatalf("Verify: %v, want %v", err, ErrSignature)
		}
	})
	t.Run("refuses the signature uncompressed, whose sha256 is not the round's randomness", func(t *testing.T) {
		var p bls.G1Affine
		if _, err := p.SetBytes(sig); err != nil {
			t.Fatal(err)
		}
		raw := p.RawBytes()
		if _, err := Verify(round, raw[:]); !errors.Is(err, ErrSignature) {
			t.Fatalf("Verify: %v, want %v", err, ErrSignature)
		}
	})
	t.Run("refuses a signature with a bit changed", func(t *testing.T) {
		bad := append([]byte(nil), sig...)
		bad[len(bad)-1] ^= 1
		if _, err := Verify(round, bad); !errors.Is(err, ErrSignature) {
			t.Fatalf("Verify: %v, want %v", err, ErrSignature)
		}
	})
}

// TestRoundAt: the round announced for a time is the first one out at or
// after it, never one already out before it.
func TestRoundAt(t *testing.T) {
	must := func(at time.Time, err error) time.Time {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return at
	}
	round1 := func(r uint64, err error) uint64 {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	at := must(Time(round))
	if got := round1(RoundAt(at)); got != round {
		t.Errorf("RoundAt(round %d's time) = %d", round, got)
	}
	if got := round1(RoundAt(at.Add(time.Nanosecond))); got != round+1 {
		t.Errorf("RoundAt(just after round %d) = %d, want %d", round, got, round+1)
	}
	if got := round1(RoundAt(at.Add(-time.Nanosecond))); got != round {
		t.Errorf("RoundAt(just before round %d) = %d, want %d", round, got, round)
	}
	if got := round1(RoundAt(must(Time(1)).Add(-time.Hour))); got != 1 {
		t.Errorf("RoundAt(before quicknet began) = %d, want 1", got)
	}
}

// TestRoundRange (audit I12): rounds outside 1 to MaxRound have no time,
// and the times of those within run in order to the last.
func TestRoundRange(t *testing.T) {
	for _, r := range []uint64{0, MaxRound + 1, 3074457346 + 1e9, ^uint64(0)} {
		if at, err := Time(r); !errors.Is(err, ErrRound) {
			t.Errorf("Time(%d) = %s, %v; want ErrRound", r, at, err)
		}
	}
	last, err := Time(MaxRound)
	if err != nil {
		t.Fatal(err)
	}
	before, err := Time(MaxRound - 1)
	if err != nil || !before.Before(last) {
		t.Fatalf("Time(MaxRound-1) = %s, %v; want before Time(MaxRound) = %s", before, err, last)
	}
	if r, err := RoundAt(last.Add(time.Nanosecond)); !errors.Is(err, ErrRound) {
		t.Errorf("RoundAt(past the last round) = %d, %v; want ErrRound", r, err)
	}
	if _, err := Fetch(context.Background(), http.DefaultClient, []string{"http://127.0.0.1:1"}, 0); !errors.Is(err, ErrRound) {
		t.Errorf("Fetch(round 0): %v, want ErrRound", err)
	}
}

// TestFetchFromNoRelay (audit I11): with no relay, Fetch fails: it never
// hands back a beacon nothing checked.
func TestFetchFromNoRelay(t *testing.T) {
	if b, err := Fetch(context.Background(), http.DefaultClient, nil, round); err == nil {
		t.Fatalf("Fetch from no relay: %x, no error", b)
	}
	r := Relays()
	r[0] = "changed"
	if Relays()[0] == "changed" {
		t.Fatal("Relays hands out the list itself, not a copy")
	}
}

// TestFetch: Fetch takes the first relay's answer that verifies, passing over
// a relay that serves a wrong signature, and asks no relay for a round whose
// time has not come.
func TestFetch(t *testing.T) {
	var hits atomic.Int32
	relay := func(sig string) string {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			if r.URL.Path != fmt.Sprintf("/%s/public/%d", ChainHash, round) {
				http.NotFound(w, r)
				return
			}
			fmt.Fprintf(w, `{"round":%d,"signature":%q}`, round, sig)
		}))
		t.Cleanup(s.Close)
		return s.URL
	}
	other := "a" + signature[1:] // another valid-looking signature
	good, bad := relay(signature), relay(other)

	t.Run("passes over a relay with a wrong signature", func(t *testing.T) {
		r, err := Fetch(context.Background(), http.DefaultClient, []string{bad, good}, round)
		if err != nil {
			t.Fatal(err)
		}
		if got := hex.EncodeToString(r[:]); got != randomness {
			t.Fatalf("randomness %s, want %s", got, randomness)
		}
	})
	t.Run("fails when no relay's answer verifies", func(t *testing.T) {
		if _, err := Fetch(context.Background(), http.DefaultClient, []string{bad}, round); !errors.Is(err, ErrSignature) {
			t.Fatalf("Fetch: %v, want %v", err, ErrSignature)
		}
	})
	// Audit I1: a relay's failure is reported by its status code, not the
	// reason phrase it sent, which it chose and which a seal prints.
	t.Run("reports a failure by its status code", func(t *testing.T) {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			conn, buf, err := http.NewResponseController(w).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			defer conn.Close()
			fmt.Fprint(buf, "HTTP/1.1 500 \x1b[2J\x1b[HWrote the SRS\r\nContent-Length: 0\r\n\r\n")
			_ = buf.Flush() // the client reads what got through
		}))
		defer s.Close()
		_, err := Fetch(context.Background(), http.DefaultClient, []string{s.URL}, round)
		if err == nil || strings.Contains(err.Error(), "\x1b") || strings.Contains(err.Error(), "Wrote") || !strings.Contains(err.Error(), "500") {
			t.Fatalf("Fetch: %q, want the relay's status code alone", err)
		}
	})
	t.Run("asks no relay for a round not out yet", func(t *testing.T) {
		hits.Store(0)
		future, err := RoundAt(time.Now().Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := Fetch(context.Background(), http.DefaultClient, []string{good}, future); !errors.Is(err, ErrNotYet) {
			t.Fatalf("Fetch: %v, want %v", err, ErrNotYet)
		}
		if hits.Load() != 0 {
			t.Fatalf("asked a relay %d times", hits.Load())
		}
	})
}
