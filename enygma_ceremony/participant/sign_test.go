package participant

import (
	"bytes"
	"cmp"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"enygma_ceremony/ceremony"
	"enygma_ceremony/coordinator"
	"enygma_ceremony/transcript"
)

// TestSignedAcceptance: with the key announced, the program takes the
// coordinator's acceptance only signed with it, for this contribution, and
// prints it to keep; a coordinator naming another key is refused before
// anything is sent (ADR 0009).
func TestSignedAcceptance(t *testing.T) {
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	_, otherKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	start, mine := strings.Repeat("00", 32), strings.Repeat("11", 32)
	var startHash, mineHash [32]byte
	copy(startHash[:], bytes.Repeat([]byte{0}, 32))
	copy(mineHash[:], bytes.Repeat([]byte{0x11}, 32))
	madeOn := func(in byte) []made { // this run's contribution, made on the state in, to a Phase 1 at 8
		return []made{{Receipt: ceremony.Receipt{Info: ceremony.Info{Kind: ceremony.KindPhase1, N: 8, Index: 1, Hash: mineHash}, In: [32]byte{in}},
			phase: transcript.Phase(ceremony.Info{Kind: ceremony.KindPhase1, N: 8})}}
	}
	phase, otherPhase := transcript.Phase(ceremony.Info{Kind: ceremony.KindPhase1, N: 8}), transcript.Phase(ceremony.Info{Kind: ceremony.KindPhase1, N: 16})
	entry := transcript.Entry{Index: 1, Participant: "alice", Identity: "open:a", SHA256: mine, Prev: start, At: time.Unix(1, 0).UTC(), Round: 7}
	for _, c := range []struct {
		what      string
		configKey string
		entry     *transcript.Entry
		want      string // in the error; "" for none
		made      []made // this run's contributions; none, and Mine, when nil
		phase     string // the phase the coordinator names; phase when empty
	}{
		{"signed with the key announced", hex.EncodeToString(pub), ptr(transcript.Sign(key, phase, entry)), "", nil, ""},
		{"signed with another key", hex.EncodeToString(pub), ptr(transcript.Sign(otherKey, phase, entry)), "is not signed with the key", nil, ""},
		{"sent with no entry", hex.EncodeToString(pub), nil, "it sent no entry", nil, ""},
		{"the entry of another contribution", hex.EncodeToString(pub), ptr(transcript.Sign(key, phase, transcript.Entry{
			Index: 1, Participant: "bob", Identity: "open:b", SHA256: strings.Repeat("22", 32), Prev: start, At: entry.At, Round: 7})), "acceptance does not stand", nil, ""},
		{"from a coordinator naming another key", strings.Repeat("ab", 32), nil, "not with " + hex.EncodeToString(pub) + ", the key announced", nil, ""},
		{"from a coordinator naming no key", "", nil, "signs nothing", nil, ""},
		{"this run's, on the state it built on", hex.EncodeToString(pub), ptr(transcript.Sign(key, phase, entry)), "", madeOn(0), ""},
		{"this run's, signed as built on another state", hex.EncodeToString(pub), ptr(transcript.Sign(key, phase, entry)), "acceptance does not stand", madeOn(0x55), ""},
		{"this run's, signed for another phase", hex.EncodeToString(pub), ptr(transcript.Sign(key, otherPhase, entry)), "names another phase", madeOn(0), otherPhase},
		{"an earlier run's, signed for the phase the coordinator names", hex.EncodeToString(pub), ptr(transcript.Sign(key, otherPhase, entry)), "", nil, otherPhase},
	} {
		var registered atomic.Bool
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/v1/config":
				_ = json.NewEncoder(w).Encode(coordinator.ClientConfig{Auth: coordinator.AuthOpen, SignKey: c.configKey})
			case "/v1/register":
				registered.Store(true)
				_, _ = w.Write([]byte(`{"token":"t"}`))
			case "/v1/turn":
				_ = json.NewEncoder(w).Encode(coordinator.Reply{Status: coordinator.Done, Index: 1, SHA256: mine, Phase: cmp.Or(c.phase, phase), Entry: c.entry})
			case "/v1/transcript":
				_ = json.NewEncoder(w).Encode(transcript.Transcript{Start: start, Contributions: []transcript.Entry{*c.entry}})
			default:
				http.NotFound(w, r)
			}
		}))
		var out bytes.Buffer
		cl := &Client{URL: srv.URL, Out: &out, HTTP: srv.Client(), Patience: 50 * time.Millisecond, Mine: mine, SignKey: pub,
			pause: func(ctx context.Context, d time.Duration) error { return ctx.Err() }}
		if c.made != nil {
			cl.Mine, cl.made = "", c.made
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		res, err := cl.Run(ctx)
		cancel()
		srv.Close()
		switch {
		case c.want == "" && (err != nil || !res.Confirmed || !strings.Contains(out.String(), lineOf(t, transcript.Acceptance{Phase: cmp.Or(c.phase, phase), Entry: *c.entry}))):
			t.Errorf("%s: %v, confirmed %v\n%s", c.what, err, res.Confirmed, out.String())
		case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)):
			t.Errorf("%s: %v, want an error saying %q\n%s", c.what, err, c.want, out.String())
		case c.want == "" && (c.made == nil) != strings.Contains(out.String(), "compare it with the announcement yourself"):
			t.Errorf("%s: said the phase was not checked %v, this run having made no contribution %v\n%s", c.what,
				strings.Contains(out.String(), "compare it with the announcement yourself"), c.made == nil, out.String())
		case c.want != "" && strings.Contains(out.String(), "Keep this line"):
			t.Errorf("%s: printed an acceptance to keep\n%s", c.what, out.String())
		case strings.Contains(c.want, "the key announced,") || strings.Contains(c.want, "signs nothing"):
			if registered.Load() {
				t.Errorf("%s: registered with it", c.what)
			}
		}
	}
}

func ptr[T any](v T) *T { return &v }

// lineOf is v's Line, or a failed test.
func lineOf(t testing.TB, v interface{ Line() (string, error) }) string {
	t.Helper()
	line, err := v.Line()
	if err != nil {
		t.Fatal(err)
	}
	return line
}

// TestSignedAcceptanceRound (the second review, H2 and C12): given the round
// announced, the program refuses a coordinator signing for another before
// anything is sent, and an acceptance of another run of the phase.
func TestSignedAcceptanceRound(t *testing.T) {
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	start, mine := strings.Repeat("00", 32), strings.Repeat("11", 32)
	phase := transcript.Phase(ceremony.Info{Kind: ceremony.KindPhase1, N: 8})
	signed := func(round uint64) *transcript.Entry {
		e := transcript.Sign(key, phase, transcript.Entry{Index: 1, Participant: "alice", Identity: "open:a", SHA256: mine, Prev: start,
			At: time.Unix(1, 0).UTC(), Round: round})
		return &e
	}
	for _, c := range []struct {
		what        string
		configRound uint64
		entry       *transcript.Entry
		want        string // in the error; "" for none
	}{
		{"of the round announced", 7, signed(7), ""},
		{"from a coordinator signing for another round", 8, signed(8), "signs for drand round 8, not 7, the round announced"},
		{"an acceptance of another round", 7, signed(8), "signed for drand round 8, not 7, the round announced"},
		{"from a coordinator not saying its round", 0, signed(7), "does not say which drand round it signs for"},
	} {
		var registered atomic.Bool
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/v1/config":
				_ = json.NewEncoder(w).Encode(coordinator.ClientConfig{Auth: coordinator.AuthOpen, SignKey: hex.EncodeToString(pub), DrandRound: c.configRound})
			case "/v1/register":
				registered.Store(true)
				_, _ = w.Write([]byte(`{"token":"t"}`))
			case "/v1/turn":
				_ = json.NewEncoder(w).Encode(coordinator.Reply{Status: coordinator.Done, Index: 1, SHA256: mine, Phase: phase, Entry: c.entry})
			case "/v1/transcript":
				_ = json.NewEncoder(w).Encode(transcript.Transcript{Start: start, Contributions: []transcript.Entry{*c.entry}})
			default:
				http.NotFound(w, r)
			}
		}))
		var out bytes.Buffer
		cl := &Client{URL: srv.URL, Out: &out, HTTP: srv.Client(), Patience: 50 * time.Millisecond, Mine: mine, SignKey: pub, Round: 7,
			pause: func(ctx context.Context, d time.Duration) error { return ctx.Err() }}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		res, err := cl.Run(ctx)
		cancel()
		srv.Close()
		switch {
		case c.want == "" && (err != nil || !res.Confirmed):
			t.Errorf("%s: %v, confirmed %v\n%s", c.what, err, res.Confirmed, out.String())
		case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)):
			t.Errorf("%s: %v, want an error saying %q\n%s", c.what, err, c.want, out.String())
		case c.configRound != 7 && registered.Load():
			t.Errorf("%s: registered with it", c.what)
		}
	}
}
