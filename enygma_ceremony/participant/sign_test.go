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
			phase: transcript.Phase(ceremony.Info{Kind: ceremony.KindPhase1, N: 8}), registered: attribution{name: "alice", id: "open:a"}}}
	}
	phase, otherPhase := transcript.Phase(ceremony.Info{Kind: ceremony.KindPhase1, N: 8}), transcript.Phase(ceremony.Info{Kind: ceremony.KindPhase1, N: 16})
	entry := transcript.Entry{Index: 1, Participant: "alice", Identity: "open:a", SHA256: mine, Prev: start, At: time.Unix(1, 0).UTC(), Round: 7}
	otherAccount := entry
	otherAccount.Identity = "github:583231"
	otherName := entry
	otherName.Participant = "another name"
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
		{"this run's name must match", hex.EncodeToString(pub), ptr(transcript.Sign(key, phase, otherName)), "different participant or identity", madeOn(0), ""},
		{"this run's original open ID must match", hex.EncodeToString(pub), ptr(transcript.Sign(key, phase, otherAccount)), "different participant or identity", madeOn(0), ""},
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
				_, _ = w.Write([]byte(`{"token":"t","participant":"alice","identity":"open:rejoined"}`))
			case "/v1/turn":
				_ = json.NewEncoder(w).Encode(coordinator.Reply{Status: coordinator.Done, Index: 1, SHA256: mine, Phase: cmp.Or(c.phase, phase), Entry: c.entry})
			case "/v1/transcript":
				_ = json.NewEncoder(w).Encode(transcript.Transcript{Start: start, Contributions: []transcript.Entry{*c.entry}})
			default:
				http.NotFound(w, r)
			}
		}))
		var out bytes.Buffer
		cl := &Client{Name: "alice", URL: srv.URL, Out: &out, HTTP: srv.Client(), Patience: 50 * time.Millisecond, Mine: mine, SignKey: pub,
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
		case c.want == "" && (c.made == nil) != strings.Contains(out.String(), "compare the phase in the signed receipt with the announcement"):
			t.Errorf("%s: said the phase was not checked %v, this run having made no contribution %v\n%s", c.what,
				strings.Contains(out.String(), "compare the phase in the signed receipt with the announcement"), c.made == nil, out.String())
		case c.want == "" && c.made == nil && !strings.Contains(out.String(), "cannot check the earlier participant name or identity"):
			t.Errorf("%s: no limitation on the earlier open attribution\n%s", c.what, out.String())
		case c.want == "different participant or identity" && !strings.Contains(out.String(), lineOf(t, transcript.Acceptance{Phase: phase, Entry: *c.entry})):
			t.Errorf("%s: missing the conflicting signed record\n%s", c.what, out.String())
		case c.want != "" && strings.Contains(out.String(), "Save this signed acceptance"):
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
				_, _ = w.Write([]byte(`{"token":"t","participant":"alice","identity":"open:rejoined"}`))
			case "/v1/turn":
				_ = json.NewEncoder(w).Encode(coordinator.Reply{Status: coordinator.Done, Index: 1, SHA256: mine, Phase: phase, Entry: c.entry})
			case "/v1/transcript":
				_ = json.NewEncoder(w).Encode(transcript.Transcript{Start: start, Contributions: []transcript.Entry{*c.entry}})
			default:
				http.NotFound(w, r)
			}
		}))
		var out bytes.Buffer
		cl := &Client{Name: "alice", URL: srv.URL, Out: &out, HTTP: srv.Client(), Patience: 50 * time.Millisecond, Mine: mine, SignKey: pub, Round: 7,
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

func TestDiscoverSigningIdentity(t *testing.T) {
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	_, otherKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	publicKey := hex.EncodeToString(pub)
	start, mine := strings.Repeat("00", 32), strings.Repeat("11", 32)
	phase := transcript.Phase(ceremony.Info{Kind: ceremony.KindPhase1, N: 8})
	signed := func(key ed25519.PrivateKey, round uint64) transcript.Entry {
		return transcript.Sign(key, phase, transcript.Entry{
			Index: 1, Participant: "alice", Identity: "open:a", Prev: start, SHA256: mine,
			At: time.Unix(1, 0).UTC(), Round: round,
		})
	}
	entry := signed(key, 7)
	for _, tc := range []struct {
		name           string
		publishedKey   string
		publishedRound uint64
		pinnedRound    uint64
		entry          transcript.Entry
		wantError      string
		wantRegister   bool
	}{
		{"uses the advertised identity", publicKey, 7, 0, entry, "", true},
		{"rejects a missing key", "", 7, 0, entry, "valid Ed25519 public signing key", false},
		{"rejects a malformed key", "invalid", 7, 0, entry, "valid Ed25519 public signing key", false},
		{"rejects a missing round", publicKey, 0, 0, entry, "did not publish a drand round", false},
		{"checks the receipt's signing key", publicKey, 7, 0, signed(otherKey, 7), "is not signed with the key", true},
		{"checks the receipt's round", publicKey, 7, 0, signed(key, 8), "signed for drand round 8, not 7", true},
		{"honors an explicit round pin", publicKey, 7, 8, entry, "signs for drand round 7, not 8", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var registered atomic.Bool
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/v1/config":
					_ = json.NewEncoder(w).Encode(coordinator.ClientConfig{
						Auth: coordinator.AuthOpen, SignKey: tc.publishedKey, DrandRound: tc.publishedRound,
					})
				case "/v1/register":
					registered.Store(true)
					_, _ = w.Write([]byte(`{"token":"t","participant":"alice","identity":"open:a"}`))
				case "/v1/turn":
					_ = json.NewEncoder(w).Encode(coordinator.Reply{Status: coordinator.Done, Index: 1, SHA256: mine, Phase: phase, Entry: &tc.entry})
				case "/v1/transcript":
					_ = json.NewEncoder(w).Encode(transcript.Transcript{Start: start, Contributions: []transcript.Entry{tc.entry}})
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			var out bytes.Buffer
			c := &Client{
				URL: srv.URL, HTTP: srv.Client(), Name: "alice", Mine: mine, Out: &out,
				DiscoverSigningKey: true, Round: tc.pinnedRound,
			}
			res, err := c.Run(context.Background())
			if tc.wantError == "" {
				if err != nil || !res.Confirmed || !strings.Contains(out.String(), "Signature verified for drand round 7") {
					t.Fatalf("verified receipt: %v, confirmed %v\n%s", err, res.Confirmed, &out)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.wantError) {
				t.Fatalf("error = %v, want %q\n%s", err, tc.wantError, &out)
			}
			if got := registered.Load(); got != tc.wantRegister {
				t.Fatalf("registered = %v, want %v", got, tc.wantRegister)
			}
		})
	}
}

// The public copy must contain the same signed statement even when an entry
// with the same state hash occupies the expected slot.
func TestPublicAcceptanceMatches(t *testing.T) {
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	start, hash := [32]byte{}, [32]byte{1}
	info := ceremony.Info{Kind: ceremony.KindPhase1, N: 8, Index: 1, Hash: hash}
	phase := transcript.Phase(info)
	e := transcript.Sign(key, phase, transcript.Entry{
		Index: 1, Participant: "alice", Identity: "open:a", Prev: hex.EncodeToString(start[:]),
		SHA256: hex.EncodeToString(hash[:]), At: time.Unix(1, 0).UTC(), Round: 7,
	})
	changed := e
	changed.At = changed.At.Add(time.Second)
	changed = transcript.Sign(key, phase, changed)
	unsigned := e
	unsigned.Sig = ""
	receipt := lineOf(t, transcript.Acceptance{Phase: phase, Entry: e})
	for _, tc := range []struct {
		name    string
		public  *transcript.Entry
		wantErr string
	}{
		{"same record", &e, ""},
		{"different signed timestamp", &changed, "differs from its acceptance"},
		{"missing public signature", &unsigned, "invalid signature"},
		{"transcript unavailable", nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out syncBuffer
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if !strings.Contains(out.String(), "\n"+receipt+"\n") {
					t.Error("signed receipt was not printed before reading the transcript")
				}
				if tc.public == nil {
					closeConnection(t, w)
					return
				}
				_ = json.NewEncoder(w).Encode(transcript.Transcript{Start: e.Prev, Contributions: []transcript.Entry{*tc.public}})
			}))
			defer srv.Close()
			c := &Client{URL: srv.URL, HTTP: srv.Client(), SignKey: pub, Out: &out}
			r, err := c.accepted(t.Context(), coordinator.Reply{Phase: phase, Entry: &e},
				e.Index, hash, &start, info, phase, attribution{name: e.Participant, id: e.Identity}, false)
			if tc.wantErr == "" && err != nil || tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
				t.Fatalf("confirm: %v, want %q", err, tc.wantErr)
			}
			if r.Confirmed != (tc.public != nil && tc.wantErr == "") {
				t.Errorf("unexpected confirmation status %v", r.Confirmed)
			}
			if strings.Count(out.String(), "The coordinator accepted your contribution") != 1 {
				t.Errorf("want one acceptance message, got\n%s", out.String())
			}
		})
	}
}

// An unchanged login and two matching coordinator records must still agree
// with the stable account ID the participant obtained directly from GitHub.
func TestGitHubSignedReceiptMatchesAuthenticatedAccount(t *testing.T) {
	const app = "Ov23.ceremony"
	rig := newSignInRig(t, app, "", `{"access_token":"gho_x","scope":""}`, true)
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	local := ceremony.Receipt{Info: ceremony.Info{Kind: ceremony.KindPhase1, N: 8, Index: 1, Hash: [32]byte{0xc1}}, In: [32]byte{0xb1}}
	phase := transcript.Phase(local.Info)
	digest := hex.EncodeToString(local.Hash[:])
	prev := hex.EncodeToString(local.In[:])
	var out bytes.Buffer
	c := &Client{URL: rig.coord.URL, HTTP: rig.coord.Client(), Out: &out, GitHub: rig.github.URL,
		githubAPI: rig.github.URL, GitHubApp: app, SignKey: pub,
		cfg: coordinator.ClientConfig{Auth: coordinator.AuthGitHub, GitHubClientID: app}}
	if err := c.join(t.Context()); err != nil {
		t.Fatal(err)
	}
	c.made = []made{{Receipt: local, registered: c.registered, phase: phase}}
	for _, account := range []string{"github:583231", "github:123"} {
		t.Run(account, func(t *testing.T) {
			out.Reset()
			entry := transcript.Sign(key, phase, transcript.Entry{Index: local.Index, Participant: "octocat",
				Identity: account, SHA256: digest, Prev: prev, At: time.Unix(1, 0).UTC(), Round: 7})
			public := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_ = json.NewEncoder(w).Encode(transcript.Transcript{Start: prev, Contributions: []transcript.Entry{entry}})
			}))
			defer public.Close()
			c.URL = public.URL
			r, err := c.done(t.Context(), coordinator.Reply{Status: coordinator.Done, Index: local.Index, SHA256: digest, Phase: phase, Entry: &entry})
			if !strings.Contains(out.String(), lineOf(t, transcript.Acceptance{Phase: phase, Entry: entry})) {
				t.Fatal("output omitted the signed record")
			}
			if account == "github:583231" {
				if err != nil || !r.Confirmed || r.SHA256 != local.Hash {
					t.Fatalf("matching account: got %+v, %v", r, err)
				}
			} else if r.Confirmed || err == nil || !strings.Contains(err.Error(), "different participant or identity") ||
				!strings.Contains(err.Error(), digest) || !strings.Contains(out.String(), "Keep this signed record as evidence") {
				t.Fatalf("different account: got %+v, %v; output:\n%s", r, err, out.String())
			}
		})
	}
}
