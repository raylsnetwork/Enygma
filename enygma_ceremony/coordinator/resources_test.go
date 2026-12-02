package coordinator

import (
	"bytes"
	"errors"
	"fmt"
	"log"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"enygma_ceremony/ceremony"
)

// blockedWriter is a response whose body waits to be written until released.
type blockedWriter struct {
	header           http.Header
	started, release chan struct{}
	once             sync.Once
}

func (b *blockedWriter) Header() http.Header { return b.header }
func (b *blockedWriter) WriteHeader(int)     {}
func (b *blockedWriter) Write(p []byte) (int, error) {
	b.once.Do(func() { close(b.started) })
	<-b.release
	return len(p), nil
}

// TestPublicDownloadsPerAddress (audit R-010): one network address has one
// public download of a state at a time, so a slow reader holds its own slot,
// not everyone's; other addresses download meanwhile.
func TestPublicDownloadsPerAddress(t *testing.T) {
	h := open(t)
	handler := h.srv.Handler()
	get := func(from string, w http.ResponseWriter) {
		req := httptest.NewRequest(http.MethodGet, "/v1/states/0", nil)
		req.RemoteAddr = from + ":1234"
		handler.ServeHTTP(w, req)
	}
	slow := &blockedWriter{header: http.Header{}, started: make(chan struct{}), release: make(chan struct{})}
	done := make(chan struct{})
	go func() {
		defer close(done)
		get("192.0.2.1", slow)
	}()
	<-slow.started
	rec := httptest.NewRecorder()
	if get("192.0.2.1", rec); rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") == "" {
		t.Fatalf("a second download from the address: %d %s, want 503 with Retry-After", rec.Code, rec.Body)
	}
	rec = httptest.NewRecorder()
	if get("192.0.2.2", rec); rec.Code != http.StatusOK {
		t.Fatalf("a download from another address meanwhile: %d %s", rec.Code, rec.Body)
	}
	close(slow.release)
	<-done
	rec = httptest.NewRecorder()
	if get("192.0.2.1", rec); rec.Code != http.StatusOK {
		t.Fatalf("a download from the address once its first is done: %d %s", rec.Code, rec.Body)
	}
}

// TestContributionLimits (audit R-012): a phase takes so many contributions
// from one network address, and in all, and gives no turn while the disk
// under it is short of space.
func TestContributionLimits(t *testing.T) {
	t.Run("from one address", func(t *testing.T) {
		h := newHarness(t, Config{Auth: AuthOpen, MaxContributionsPerAddress: 1})
		for name, addr := range map[string]string{"alice": "192.0.2.1", "bob": "192.0.2.1", "carol": "192.0.2.2"} {
			h.addrs[name] = addr
			h.register(name, Registration{Name: name})
		}
		wantStatus(t, "alice", h.ask("alice"), Go, 0)
		h.mustContribute("alice")
		if code, body := h.do("bob", http.MethodPost, "/v1/turn", nil); code != http.StatusForbidden {
			t.Fatalf("bob, from alice's address: %d %s, want 403", code, body)
		}
		wantStatus(t, "carol", h.ask("carol"), Go, 0)
	})
	t.Run("in all", func(t *testing.T) {
		h := newHarness(t, Config{Auth: AuthOpen, MaxContributions: 1})
		for i, name := range []string{"alice", "bob"} {
			h.addrs[name] = fmt.Sprintf("192.0.2.%d", i+1)
			h.register(name, Registration{Name: name})
		}
		wantStatus(t, "alice", h.ask("alice"), Go, 0)
		h.mustContribute("alice")
		if r := h.ask("bob"); r.Status != Closed || r.Notice == "" {
			t.Fatalf("bob, after the phase's one contribution: %+v, want closed, saying why", r)
		}
		if !h.status().Closed {
			t.Fatal("the status of a phase that takes no more says it is open")
		}
	})
	t.Run("short of disk space", func(t *testing.T) {
		h := newHarness(t, Config{Auth: AuthOpen, MinFree: 1 << 62})
		h.addrs["alice"] = "192.0.2.1"
		h.register("alice", Registration{Name: "alice"})
		wantStatus(t, "alice", h.ask("alice"), Queued, 1)
	})
}

// TestContributionsPerNetwork (audit CER-2): a phase takes so many
// contributions from one network (an IPv6 /48, an IPv4 /24), whichever of
// its addresses they come from, so one host with a routed IPv6 prefix, a
// /64 for every ten contributions, cannot spend every contribution the
// phase takes and close it to everyone else. The log warns of a network
// holding a large share of the phase, and of the phase nearing its limit.
func TestContributionsPerNetwork(t *testing.T) {
	t.Run("one network spends only its own", func(t *testing.T) {
		var logged bytes.Buffer
		h := newHarness(t, Config{Auth: AuthOpen, MaxContributions: 12, Log: log.New(&logged, "", 0)})
		logs := func() string { // written under the server's lock
			h.srv.mu.Lock()
			defer h.srv.mu.Unlock()
			return logged.String()
		}
		perNetwork := h.srv.cfg.MaxContributionsPerNetwork
		if perNetwork != 10 {
			t.Fatalf("MaxContributionsPerNetwork is %d by default, want 10", perNetwork)
		}
		// Each from a /64 of its own, in one /48: no address nears its limit.
		for n := range perNetwork {
			name := fmt.Sprint("mallory-", n)
			h.addrs[name] = fmt.Sprintf("2001:db8:aaaa:%x::1", n)
			h.register(name, Registration{Name: "mallory"})
			wantStatus(t, name, h.ask(name), Go, 0)
			h.mustContribute(name)
		}
		h.addrs["fresh /64"] = "2001:db8:aaaa:ff::1"
		h.register("fresh /64", Registration{Name: "mallory"})
		code, body := h.do("fresh /64", http.MethodPost, "/v1/turn", nil)
		if code != http.StatusForbidden || !strings.Contains(string(body), "10 contributions have come from your network: ") {
			t.Fatalf("one more from a fresh /64 of the /48: %d %s, want 403, its network has made its contributions", code, body)
		}
		if !strings.Contains(logs(), "WARNING: network 2001:db8:aaaa::/48 has made 10 of the phase's 10 contributions") {
			t.Errorf("no warning of one network's share in the log:\n%s", logs())
		}
		if strings.Contains(logs(), "contributions it takes (-max-contributions)") {
			t.Errorf("warned of the phase's limit at 10 of 12:\n%s", logs())
		}
		// Another network is served, and the phase, at 11 of 12, is warned of.
		h.addrs["honest"] = "198.51.100.7"
		h.register("honest", Registration{Name: "a lined-up contributor"})
		wantStatus(t, "honest", h.ask("honest"), Go, 0)
		h.mustContribute("honest")
		if !strings.Contains(logs(), "WARNING: the phase has taken 11 of the 12 contributions it takes (-max-contributions)") {
			t.Errorf("no warning of the phase nearing its limit in the log:\n%s", logs())
		}
	})
	const a, b = "192.0.2.1", "198.51.100.1"
	t.Run("charged to both networks", func(t *testing.T) {
		h := newHarness(t, Config{Auth: AuthOpen, MaxContributionsPerNetwork: 1})
		for n, addr := range map[string]string{"alice": a, "bob": "192.0.2.2", "carol": "198.51.100.2"} {
			h.addrs[n] = addr
			h.register(n, Registration{})
		}
		wantStatus(t, "alice", h.ask("alice"), Go, 0)
		h.addrs["alice"] = b // uploads over another network
		h.mustContribute("alice")
		for _, n := range []string{"bob", "carol"} {
			if code, body := h.do(n, http.MethodPost, "/v1/turn", nil); code != http.StatusForbidden {
				t.Errorf("%s, from a network alice's contribution counted against: %d %s, want 403", n, code, body)
			}
		}
	})
	t.Run("refused from a network that has made its contributions", func(t *testing.T) {
		h := newHarness(t, Config{Auth: AuthOpen, MaxContributionsPerNetwork: 1})
		for n, addr := range map[string]string{"carol": b, "alice": a} {
			h.addrs[n] = addr
			h.register(n, Registration{})
		}
		wantStatus(t, "carol", h.ask("carol"), Go, 0)
		h.mustContribute("carol")
		wantStatus(t, "alice", h.ask("alice"), Go, 0)
		h.addrs["next"] = "203.0.113.1"
		h.register("next", Registration{})
		h.ask("next")
		h.addrs["alice"] = "198.51.100.99" // carol's network, another address
		if code, body, _ := h.contribute("alice"); code != http.StatusForbidden || !strings.Contains(string(body), "from your network: ") {
			t.Fatalf("alice's upload from carol's network: %d %s, want 403", code, body)
		}
		wantStatus(t, "next", h.ask("next"), Go, 0) // the refusal ended alice's turn
	})
	t.Run("lifted with the address limits", func(t *testing.T) {
		h := newHarness(t, Config{Auth: AuthOpen, NoAddressLimit: true, MaxContributionsPerNetwork: 1})
		for i, n := range []string{"alice", "bob"} {
			h.addrs[n] = fmt.Sprintf("192.0.2.%d", i+1)
			h.register(n, Registration{})
			wantStatus(t, n, h.ask(n), Go, 0)
			h.mustContribute(n)
		}
	})
}

// TestRegistrationsAreBounded (audit R-013, M12): the coordinator keeps so
// many registrations at once; full, it forgets the one used longest ago
// whose participant is neither queued nor at their turn, and asks for more
// to wait only when every one is.
func TestRegistrationsAreBounded(t *testing.T) {
	h := newHarness(t, Config{Auth: AuthOpen, MaxSessions: 2})
	for i, name := range []string{"a", "b", "c", "d"} {
		h.addrs[name] = fmt.Sprintf("192.0.2.%d", i+1)
	}
	h.register("a", Registration{Name: "a"})
	h.register("b", Registration{Name: "b"})
	h.tick(time.Second)
	wantStatus(t, "b", h.ask("b"), Go, 0)    // b holds the turn: never forgotten
	h.register("c", Registration{Name: "c"}) // a, idle, is forgotten for c
	if code, _ := h.do("a", http.MethodPost, "/v1/turn", nil); code != http.StatusUnauthorized {
		t.Fatalf("a, forgotten for c: %d, want 401", code)
	}
	h.ask("c") // c is queued
	// Told so as it is: no claim of who holds the table (the second review,
	// other table: R8).
	if code, body := h.tryRegister("d", Registration{Name: "d"}); code != http.StatusServiceUnavailable || !bytes.Contains(body, []byte("none it can forget for yours")) {
		t.Fatalf("a registration with every one held by a participant queued or at their turn: %d %s, want 503, saying so", code, body)
	}
	h.srv.mu.Lock()
	addresses := len(h.srv.registered)
	h.srv.mu.Unlock()
	if addresses > 2 {
		t.Fatalf("%d addresses counted for registrations, want at most MaxSessions, 2: full, it forgets the oldest", addresses)
	}
}

// TestRegistrationsPerAddress (audit M12): one network address keeps so
// many registrations; past them, its own used longest ago goes, not anyone
// else's.
func TestRegistrationsPerAddress(t *testing.T) {
	h := newHarness(t, Config{Auth: AuthOpen})
	h.addrs["other"] = "198.51.100.1"
	h.register("other", Registration{})
	var first string
	for i := range maxSessionsPerAddress + 1 {
		name := fmt.Sprint("h", i)
		h.addrs[name] = "192.0.2.1"
		if i == maxSessionsPerAddress {
			h.tick(h.srv.cfg.Presence + time.Second) // none asking just now
		}
		h.register(name, Registration{})
		if i == 0 {
			first = name
			h.tick(time.Second) // the first used longest ago
		}
	}
	if code, _ := h.do(first, http.MethodPost, "/v1/turn", nil); code != http.StatusUnauthorized {
		t.Fatalf("the address's oldest, past its bound: %d, want 401, forgotten", code)
	}
	if r := h.ask("other"); r.Status != Go && r.Status != Queued {
		t.Fatalf("another address's registration: %+v, want it kept", r)
	}
}

// TestRefusedHeartbeatsKeepNoRegistration (audit M12): a request refused
// does not keep a registration alive; asking for one's turn does.
func TestRefusedHeartbeatsKeepNoRegistration(t *testing.T) {
	h := newHarness(t, Config{Auth: AuthOpen})
	h.addrs["idle"] = "192.0.2.1"
	h.register("idle", Registration{})
	h.tick(away / 2)
	if code, _ := h.do("idle", http.MethodPost, "/v1/heartbeat", nil); code != http.StatusConflict {
		t.Fatalf("a heartbeat from no holder: %d, want 409", code)
	}
	h.tick(away/2 + time.Second) // past Away from the registration, not from the heartbeat
	if code, _ := h.do("idle", http.MethodPost, "/v1/turn", nil); code != http.StatusUnauthorized {
		t.Fatalf("a registration kept only by a refused heartbeat: %d, want 401, forgotten", code)
	}
	h.register("idle", Registration{})
	h.tick(away / 2)
	h.ask("idle")
	h.tick(away/2 + time.Second)
	if code, _ := h.do("idle", http.MethodPost, "/v1/turn", nil); code != http.StatusOK {
		t.Fatalf("a registration kept by asking for its turn: %d, want 200", code)
	}
}

// TestRefusalsKeepPathsOut (audit R-040): an uploader is told why their
// contribution was refused, without the coordinator's file names.
func TestRefusalsKeepPathsOut(t *testing.T) {
	h := open(t, "alice")
	wantStatus(t, "alice", h.ask("alice"), Go, 0)
	code, body := h.do("alice", http.MethodPut, "/v1/contribution", []byte("not a state"))
	if code != http.StatusUnprocessableEntity || bytes.Contains(body, []byte(h.dir)) || bytes.Contains(body, []byte("incoming")) {
		t.Fatalf("a refused upload: %d %s, want 422 naming no file of the coordinator's", code, body)
	}
}

// failingWriter is a response whose body cannot be written.
type failingWriter struct{ header http.Header }

func (f *failingWriter) Header() http.Header       { return f.header }
func (f *failingWriter) WriteHeader(int)           {}
func (f *failingWriter) Write([]byte) (int, error) { return 0, errors.New("connection gone") }

// TestRepliesLogThroughConfig (audit R-044): an answer that cannot be written
// is told to the coordinator's own log, as everything else is.
func TestRepliesLogThroughConfig(t *testing.T) {
	var logged bytes.Buffer
	h := newHarness(t, Config{Auth: AuthOpen, Log: log.New(&logged, "", 0)})
	h.srv.reply(&failingWriter{header: http.Header{}}, Reply{Status: Queued})
	h.srv.fail(&failingWriter{header: http.Header{}}, http.StatusBadRequest, "no")
	if got := logged.String(); !strings.Contains(got, "writing a reply") || !strings.Contains(got, "writing an error") {
		t.Fatalf("the coordinator's log: %q, want both failed answers", got)
	}
}

// TestGitHubLookupsAreShared (audit M6): a network whose tokens GitHub
// refuses is asked about no more that minute, though one whose tokens
// GitHub accepts may register as often as it likes; and GitHub limiting the
// coordinator is a registration to try again, when GitHub says, and the
// coordinator asks GitHub nothing until then.
func TestGitHubLookupsAreShared(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	aged := now.AddDate(-5, 0, 0)
	var logged bytes.Buffer
	api := fakeGitHub(t, map[string]githubAccount{
		"gho_good-token":         {Login: "octocat", ID: 583231, Created: aged},
		"gho_ratelimited-token":  {Login: "octocat", ID: 583231, Created: aged},
		"gho_forbidden-token":    {Login: "octocat", ID: 583231, Created: aged},
		"gho_spammed-token":      {Login: "octocat", ID: 583231, Created: aged},
		"gho_userlimited-token":  {Login: "octocat", ID: 583231, Created: aged},
		"gho_longlimit-token":    {Login: "octocat", ID: 583231, Created: aged},
		"gho_appforbidden-token": {Login: "octocat", ID: 583231, Created: aged},
		"gho_exhausted-token":    {Login: "octocat", ID: 583231, Created: aged},
	})
	github := func() *harness {
		return newHarness(t, Config{Auth: AuthGitHub, GitHubClientID: testClientID, GitHubClientSecret: testClientSecret,
			GitHubAPI: api, Log: log.New(&logged, "", 0)})
	}
	h := github()
	h.addrs["x"], h.addrs["good"] = "192.0.2.1", "192.0.2.2" // one network
	for range githubRefusedPerNetwork + 1 {
		if code, body := h.tryRegister("good", Registration{GitHubToken: "gho_good-token"}); code != http.StatusOK {
			t.Fatalf("a token GitHub accepts: %d %s, want 200, however often", code, body)
		}
	}
	for range githubRefusedPerNetwork {
		if code, body := h.tryRegister("x", Registration{GitHubToken: "gho_forged"}); code != http.StatusUnauthorized {
			t.Fatalf("a forged token: %d %s, want 401", code, body)
		}
	}
	counted := func(addr string) int {
		h.srv.mu.Lock()
		defer h.srv.mu.Unlock()
		return len(h.srv.registered[addr].times)
	}
	before := counted("192.0.2.2")
	if code, body := h.tryRegister("good", Registration{GitHubToken: "gho_good-token"}); code != http.StatusServiceUnavailable {
		t.Fatalf("past the network's refused tokens: %d %s, want 503", code, body)
	}
	if n := counted("192.0.2.2"); n != before {
		t.Fatalf("a registration refused, GitHub sign-ins held back: %d in the hour, want %d, not counted", n, before)
	}
	h.addrs["y"] = "198.51.100.1" // another network has its own
	if code, body := h.tryRegister("y", Registration{GitHubToken: "gho_forged"}); code != http.StatusUnauthorized {
		t.Fatalf("another network: %d %s, want 401, GitHub asked", code, body)
	}
	if code, body := h.tryRegister("y", Registration{GitHubToken: "gho_spammed-token"}); code != http.StatusUnauthorized {
		t.Fatalf("a 422 from GitHub's check: %d %s, want 401, a token refused", code, body)
	}
	// A token at its own rate limit is refused; nobody else is held back.
	h.addrs["z"], h.addrs["w"] = "203.0.113.9", "198.18.5.5"
	if code, body := h.tryRegister("z", Registration{GitHubToken: "gho_userlimited-token"}); code != http.StatusUnauthorized {
		t.Fatalf("a token GitHub limits by its own use: %d %s, want 401", code, body)
	}
	if code, body := h.tryRegister("w", Registration{GitHubToken: "gho_good-token"}); code != http.StatusOK {
		t.Fatalf("after another's token at its limit: %d %s, want 200, GitHub still asked", code, body)
	}
	// A 403 to the app's check that is no rate limit is an error, logged,
	// and holds nobody back.
	if code, body := h.tryRegister("z", Registration{GitHubToken: "gho_appforbidden-token"}); code != http.StatusBadGateway {
		t.Fatalf("a 403 from GitHub's check, no rate limit: %d %s, want 502", code, body)
	}
	if code, body := h.tryRegister("w", Registration{GitHubToken: "gho_good-token"}); code != http.StatusOK {
		t.Fatalf("after a 403 that is no rate limit: %d %s, want 200, GitHub still asked", code, body)
	}
	h.tick(59*time.Second + 500*time.Millisecond) // half a second left of the minute
	req, err := http.NewRequest(http.MethodPost, h.http.URL+"/v1/register", strings.NewReader(`{"github_token":"gho_good-token"}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Forwarded-For", h.addrs["x"])
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if after := resp.Header.Get("Retry-After"); resp.StatusCode != http.StatusServiceUnavailable || after != "1" {
		t.Fatalf("half a second before the minute is out: %d, Retry-After %q; want 503, 1 (rounded up)", resp.StatusCode, after)
	}
	h.tick(sweepEvery)
	h.status() // the sweep logs the minute's refusals
	if !strings.Contains(logged.String(), "refused 2 registrations since 12:00:00: GitHub sign-ins held back") {
		t.Fatalf("the refusal is not logged:\n%s", logged.String())
	}
	if code, body := h.tryRegister("x", Registration{GitHubToken: "gho_forged"}); code != http.StatusUnauthorized {
		t.Fatalf("the network refused last minute, this minute: %d %s, want 401, GitHub asked again", code, body)
	}

	for token, wait := range map[string]string{"gho_ratelimited-token": "120", "gho_forbidden-token": "30", "gho_longlimit-token": "3600", "gho_exhausted-token": "1800"} {
		h := github()
		register := func(token, from string) (int, string) {
			req, err := http.NewRequest(http.MethodPost, h.http.URL+"/v1/register", strings.NewReader(`{"github_token":"`+token+`"}`))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-Forwarded-For", from)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			return resp.StatusCode, resp.Header.Get("Retry-After")
		}
		if code, after := register(token, "203.0.113.1"); code != http.StatusServiceUnavailable || after != wait {
			t.Errorf("%s: %d, Retry-After %q; want 503, Retry-After %s", token, code, after, wait)
		}
		if code, _ := register("gho_good-token", "198.18.0.1"); code != http.StatusServiceUnavailable {
			t.Errorf("after GitHub's limit, before its Retry-After: %d, want 503, GitHub not asked", code)
		}
		if !strings.Contains(logged.String(), "asking GitHub nothing for") {
			t.Errorf("GitHub holding the coordinator back is not logged:\n%s", logged.String())
		}
	}
}

// TestCrowdingForgetsItsOwn (audit M12): full, the coordinator forgets the
// registrations, and the addresses counted for them, of the network holding
// the most: whoever fills the tables forgets their own first.
func TestCrowdingForgetsItsOwn(t *testing.T) {
	h := newHarness(t, Config{Auth: AuthOpen, MaxSessions: 3})
	h.addrs["honest"] = "198.51.100.1"
	h.register("honest", Registration{})
	for i := range 6 {
		name := fmt.Sprint("crowd", i)
		h.addrs[name] = fmt.Sprintf("192.0.2.%d", i+1)
		h.tick(h.srv.cfg.Presence + time.Second) // every one quiet by the next, honest the quietest
		h.register(name, Registration{})
	}
	if code, _ := h.do("honest", http.MethodPost, "/v1/turn", nil); code != http.StatusOK {
		t.Fatalf("honest, crowded out: %d, want its registration kept", code)
	}
	h.srv.mu.Lock()
	_, kept := h.srv.registered["198.51.100.1"]
	h.srv.mu.Unlock()
	if !kept {
		t.Fatal("honest's address, counted for registrations, forgotten for the crowd's")
	}
}

// TestHoldersKeepTheirRegistration (audit M12): a turn's holder keeps their
// registration alive by what they do as the holder, past Away, so it is
// theirs when their turn is over.
func TestHoldersKeepTheirRegistration(t *testing.T) {
	h := open(t, "alice")
	wantStatus(t, "alice", h.ask("alice"), Go, 0)
	if code, _ := h.do("alice", http.MethodGet, "/v1/state", nil); code != http.StatusOK {
		t.Fatalf("alice downloading: %d", code)
	}
	for range 6 { // a minute at a time, past Away, by heartbeats alone
		h.tick(time.Minute)
		if code, _ := h.do("alice", http.MethodPost, "/v1/heartbeat", nil); code != http.StatusNoContent {
			t.Fatalf("alice's heartbeat: %d", code)
		}
	}
	h.mustContribute("alice")
	if r := h.ask("alice"); r.Status != Done {
		t.Fatalf("alice after a turn past Away: %+v, want done", r)
	}
}

// TestGitHubLookupsUnderWay (audit M6): a network's lookups still under way
// count against it, so many at once stop at its bound, not at the 300.
func TestGitHubLookupsUnderWay(t *testing.T) {
	var asked, inFlight, mostInFlight atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		n := inFlight.Add(1)
		for m := mostInFlight.Load(); n > m && !mostInFlight.CompareAndSwap(m, n); m = mostInFlight.Load() {
		}
		time.Sleep(300 * time.Millisecond) // all under way at once
		inFlight.Add(-1)
		http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
	}))
	t.Cleanup(api.Close)
	h := newHarness(t, Config{Auth: AuthGitHub, GitHubClientID: testClientID, GitHubClientSecret: testClientSecret, GitHubAPI: api.URL})
	var wg sync.WaitGroup
	for i := range 3 * githubRefusedPerNetwork {
		name := fmt.Sprint("x", i)
		h.addrs[name] = fmt.Sprintf("192.0.2.%d", i+1)
		h.tokens[name] = "not-a-token"
	}
	for i := range 3 * githubRefusedPerNetwork {
		wg.Go(func() { h.tryRegister(fmt.Sprint("x", i), Registration{GitHubToken: "gho_forged"}) })
	}
	wg.Wait()
	if n := asked.Load(); n > githubRefusedPerNetwork {
		t.Fatalf("GitHub asked %d times from one network at once, want at most %d", n, githubRefusedPerNetwork)
	}
	if m := mostInFlight.Load(); m < 2 {
		t.Fatalf("at most %d lookup under way at once: the registrations did not overlap", m)
	}
}

// TestOneAccountHoldsOneRegistration (audit M12): only the registration
// that queued a participant, or holds the turn, is kept from being
// forgotten, not every one its account opened.
func TestOneAccountHoldsOneRegistration(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	api := fakeGitHub(t, map[string]githubAccount{
		"gho_old-token":    {Login: "octocat", ID: 583231, Created: now.AddDate(-5, 0, 0)},
		"gho_second-token": {Login: "hubot", ID: 2, Created: now.AddDate(-5, 0, 0)},
	})
	h := newHarness(t, Config{Auth: AuthGitHub, GitHubClientID: testClientID, GitHubClientSecret: testClientSecret,
		GitHubAPI: api, MaxSessions: 3})
	for i, name := range []string{"a", "b", "c", "d"} {
		h.addrs[name] = fmt.Sprintf("198.51.100.%d", i+1)
	}
	for _, name := range []string{"a", "b", "c"} {
		h.register(name, Registration{GitHubToken: "gho_old-token"}) // one account, three registrations
	}
	wantStatus(t, "a", h.ask("a"), Go, 0)
	if code, body := h.tryRegister("d", Registration{GitHubToken: "gho_second-token"}); code != http.StatusOK {
		t.Fatalf("another account, the table full of one's: %d %s, want room made", code, body)
	}
}

// TestRefusedForRoomCounts (audit M12): a registration refused for want of
// room counts against its address's hour, as every registration does, and
// is told to try again in roomRetry.
func TestRefusedForRoomCounts(t *testing.T) {
	h := newHarness(t, Config{Auth: AuthOpen, MaxSessions: 1})
	h.addrs["holder"], h.addrs["late"] = "192.0.2.1", "198.51.100.1"
	h.register("holder", Registration{})
	wantStatus(t, "holder", h.ask("holder"), Go, 0)
	req, err := http.NewRequest(http.MethodPost, h.http.URL+"/v1/register", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Forwarded-For", h.addrs["late"])
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get("Retry-After") != "120" {
		t.Fatalf("no room: %d, Retry-After %q; want 503, 120", resp.StatusCode, resp.Header.Get("Retry-After"))
	}
	h.srv.mu.Lock()
	n := len(h.srv.registered["198.51.100.1"].times)
	h.srv.mu.Unlock()
	if n != 1 {
		t.Fatalf("%d registrations counted for an address refused for want of room, want 1", n)
	}
}

// TestTurnLostKeepsItsRegistration (audit M12): one whose turn passed on
// while they computed keeps their registration by their heartbeats, refused
// as they are, so their upload is told the turn ended, not that they are
// unknown.
func TestTurnLostKeepsItsRegistration(t *testing.T) {
	h := newHarness(t, Config{Auth: AuthOpen, UploadWithin: time.Minute})
	h.addrs["alice"] = "192.0.2.1"
	h.register("alice", Registration{})
	wantStatus(t, "alice", h.ask("alice"), Go, 0)
	if code, _ := h.do("alice", http.MethodGet, "/v1/state", nil); code != http.StatusOK {
		t.Fatalf("alice downloading: %d", code)
	}
	for range 8 { // the turn passes on at a minute; she computes on, past Away
		h.tick(time.Minute)
		h.status()
		_, _ = h.do("alice", http.MethodPost, "/v1/heartbeat", nil)
	}
	if code, body := h.do("alice", http.MethodPut, "/v1/contribution", []byte("late")); code != http.StatusConflict {
		t.Fatalf("alice's upload after her turn passed on: %d %s, want 409, not unknown", code, body)
	}
	h.tick(h.srv.cfg.Turn + sweepEvery)
	h.status()
	h.srv.mu.Lock()
	left := len(h.srv.turnEnded)
	h.srv.mu.Unlock()
	if left != 0 {
		t.Fatalf("%d ended turns remembered a turn's length after, want none", left)
	}
}

// TestHeldFollowsTheRegistrationUsed (audit M12): of an account's
// registrations, the one kept from being forgotten is the one its
// participant last used, queued or holding the turn.
func TestHeldFollowsTheRegistrationUsed(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	aged := now.AddDate(-5, 0, 0)
	api := fakeGitHub(t, map[string]githubAccount{
		"gho_hubot-token":    {Login: "hubot", ID: 1, Created: aged},
		"gho_octocat-token":  {Login: "octocat", ID: 2, Created: aged},
		"gho_newcomer-token": {Login: "newcomer", ID: 3, Created: aged},
	})
	h := newHarness(t, Config{Auth: AuthGitHub, GitHubClientID: testClientID, GitHubClientSecret: testClientSecret,
		GitHubAPI: api, MaxSessions: 4})
	for i, name := range []string{"h1", "a", "b", "h2", "d", "e"} {
		h.addrs[name] = fmt.Sprintf("198.51.100.%d", i+1) // one network
	}
	h.register("h1", Registration{GitHubToken: "gho_hubot-token"})
	wantStatus(t, "h1", h.ask("h1"), Go, 0)
	h.tick(time.Second)
	h.register("a", Registration{GitHubToken: "gho_octocat-token"})
	wantStatus(t, "a", h.ask("a"), Queued, 1)
	h.tick(time.Second)
	h.register("b", Registration{GitHubToken: "gho_octocat-token"}) // octocat's program, again
	wantStatus(t, "b", h.ask("b"), Queued, 1)
	h.tick(time.Second)
	h.register("h2", Registration{GitHubToken: "gho_hubot-token"}) // hubot's, again
	wantStatus(t, "h2", h.ask("h2"), Go, 0)
	for _, name := range []string{"d", "e"} { // each forgets one of h1, a
		h.tick(time.Second)
		h.register(name, Registration{GitHubToken: "gho_newcomer-token"})
	}
	if code, _ := h.do("b", http.MethodPost, "/v1/turn", nil); code != http.StatusOK {
		t.Fatalf("octocat's queued registration, last used: %d, want kept", code)
	}
	if code, _ := h.do("h2", http.MethodPost, "/v1/heartbeat", nil); code != http.StatusNoContent {
		t.Fatalf("hubot's turn's registration, last used: %d, want kept", code)
	}
}

// TestWaitingForAPlaceKeepsItsRegistration (audit M12): one told to wait
// for a place in the queue keeps their registration by asking, past Away.
func TestWaitingForAPlaceKeepsItsRegistration(t *testing.T) {
	h := newHarness(t, Config{Auth: AuthOpen, MaxPerAddress: 1})
	h.addrs["bob"], h.addrs["alice"], h.addrs["carol"] = "198.51.100.1", "192.0.2.1", "192.0.2.1"
	for _, n := range []string{"bob", "alice", "carol"} {
		h.register(n, Registration{Name: n})
	}
	wantStatus(t, "bob", h.ask("bob"), Go, 0)
	if code, _ := h.do("bob", http.MethodGet, "/v1/state", nil); code != http.StatusOK {
		t.Fatalf("bob downloading: %d", code)
	}
	wantStatus(t, "alice", h.ask("alice"), Queued, 1)
	for i := range 18 { // 6 minutes, past Away (5), 20 s at a time
		h.tick(20 * time.Second)
		if code, _ := h.do("bob", http.MethodPost, "/v1/heartbeat", nil); code != http.StatusNoContent {
			t.Fatalf("bob's heartbeat: %d", code)
		}
		wantStatus(t, "alice", h.ask("alice"), Queued, 1)
		if code, body := h.do("carol", http.MethodPost, "/v1/turn", nil); code != http.StatusTooManyRequests {
			t.Fatalf("carol, waiting for a place, after %d s: %d %s, want 429, her registration kept", (i+1)*20, code, body)
		}
	}
}

// TestQueuedKeepsItsRegistration (audit M12): a queued participant's asking
// keeps their registration, so one whose place is given to another (a full
// queue) is still known when they ask again, past Away.
func TestQueuedKeepsItsRegistration(t *testing.T) {
	h := newHarness(t, Config{Auth: AuthOpen, MaxQueue: 2, MaxPerNetwork: 2})
	h.addrs["bob"], h.addrs["a1"], h.addrs["a2"], h.addrs["carol"] = "198.51.100.1", "192.0.2.1", "192.0.2.2", "203.0.113.1"
	for _, n := range []string{"bob", "a1", "a2", "carol"} {
		h.register(n, Registration{Name: n})
	}
	wantStatus(t, "bob", h.ask("bob"), Go, 0)
	if code, _ := h.do("bob", http.MethodGet, "/v1/state", nil); code != http.StatusOK {
		t.Fatalf("bob downloading: %d", code)
	}
	wantStatus(t, "a1", h.ask("a1"), Queued, 1)
	wantStatus(t, "a2", h.ask("a2"), Queued, 2)
	for range 18 { // 6 minutes, past Away (5), 20 s at a time
		h.tick(20 * time.Second)
		if code, _ := h.do("bob", http.MethodPost, "/v1/heartbeat", nil); code != http.StatusNoContent {
			t.Fatalf("bob's heartbeat: %d", code)
		}
		h.ask("a1")
		h.ask("a2")
	}
	h.register("carol", Registration{Name: "carol"})  // her own registration, fresh
	wantStatus(t, "carol", h.ask("carol"), Queued, 2) // a2's place, for a network with fewer
	if code, body := h.do("a2", http.MethodPost, "/v1/turn", nil); code != http.StatusTooManyRequests {
		t.Fatalf("a2, her place given to carol: %d %s, want 429, her registration kept", code, body)
	}
}

// TestBusyAddressKeepsItsAskers (audit M12): the programs behind one shared
// address do not forget each other's registrations while they ask: a
// registration past the address's bound waits, and forgets only one not
// asked with within Presence.
func TestBusyAddressKeepsItsAskers(t *testing.T) {
	h := newHarness(t, Config{Auth: AuthOpen})
	var names []string
	for i := range maxSessionsPerAddress + 1 {
		name := fmt.Sprint("p", i)
		h.addrs[name] = "192.0.2.1"
		names = append(names, name)
	}
	for _, n := range names[:maxSessionsPerAddress] {
		h.register(n, Registration{Name: n})
	}
	last := names[maxSessionsPerAddress]
	if code, body := h.tryRegister(last, Registration{Name: last}); code != http.StatusServiceUnavailable {
		t.Fatalf("past the address's bound, all asking: %d %s, want 503", code, body)
	}
	for _, n := range names[:maxSessionsPerAddress] {
		if code, body := h.do(n, http.MethodPost, "/v1/turn", nil); code == http.StatusUnauthorized {
			t.Fatalf("%s, after a registration past the address's bound: %d %s, want still known", n, code, body)
		}
	}
	h.tick(h.srv.cfg.Presence + time.Second) // none has asked since
	if code, body := h.tryRegister(last, Registration{Name: last}); code != http.StatusOK {
		t.Fatalf("past the address's bound, one idle: %d %s, want room made", code, body)
	}
}

// TestQuietHolderKeepsItsRegistration (audit M12): the turn's holder may be
// quiet for as long as TurnPresence allows, longer than Away, and is still
// known when they speak.
func TestQuietHolderKeepsItsRegistration(t *testing.T) {
	h := newHarness(t, Config{Auth: AuthOpen, TurnPresence: 8 * time.Minute})
	h.addrs["alice"] = "192.0.2.1"
	h.register("alice", Registration{})
	wantStatus(t, "alice", h.ask("alice"), Go, 0)
	if code, _ := h.do("alice", http.MethodGet, "/v1/state", nil); code != http.StatusOK {
		t.Fatalf("alice downloading: %d", code)
	}
	h.tick(h.srv.cfg.Away + time.Minute) // quiet, past Away, within TurnPresence
	if code, body := h.do("alice", http.MethodPost, "/v1/heartbeat", nil); code != http.StatusNoContent {
		t.Fatalf("alice's heartbeat after a quiet spell TurnPresence allows: %d %s, want 204", code, body)
	}
}

// TestNoRoomAsksGitHubNothing (audit M6, M12): a registration with no room
// for it is refused before GitHub is asked, so an address that keeps its
// registrations in use cannot spend GitHub's lookups on more.
func TestNoRoomAsksGitHubNothing(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	api := fakeGitHub(t, map[string]githubAccount{"gho_good-token": {Login: "octocat", ID: 583231, Created: now.AddDate(-5, 0, 0)}})
	h := newHarness(t, Config{Auth: AuthGitHub, GitHubClientID: testClientID, GitHubClientSecret: testClientSecret, GitHubAPI: api})
	for i := range maxSessionsPerAddress + 1 {
		h.addrs[fmt.Sprint("p", i)] = "192.0.2.1"
	}
	for i := range maxSessionsPerAddress {
		h.register(fmt.Sprint("p", i), Registration{GitHubToken: "gho_good-token"})
	}
	h.srv.mu.Lock()
	asked := h.srv.githubAsked
	h.srv.mu.Unlock()
	if code, body := h.tryRegister(fmt.Sprint("p", maxSessionsPerAddress), Registration{GitHubToken: "gho_good-token"}); code != http.StatusServiceUnavailable {
		t.Fatalf("past the address's bound, all in use: %d %s, want 503", code, body)
	}
	h.srv.mu.Lock()
	defer h.srv.mu.Unlock()
	if h.srv.githubAsked != asked {
		t.Fatalf("GitHub asked about a registration with no room for it")
	}
}

// TestForgottenMeanwhileIsNotQueued (audit M12): a registration forgotten
// after it was found, before its request is served, is refused, not
// queued for a turn nobody can take.
func TestForgottenMeanwhileIsNotQueued(t *testing.T) {
	h := open(t, "alice")
	h.srv.cfg.found = func() {
		h.srv.mu.Lock()
		for k := range h.srv.sessions { // as another request, making room, might
			h.srv.forgetSession(k)
		}
		h.srv.mu.Unlock()
	}
	if code, body := h.do("alice", http.MethodPost, "/v1/turn", nil); code != http.StatusUnauthorized {
		t.Fatalf("alice, forgotten meanwhile: %d %s, want 401", code, body)
	}
	if st := h.status(); st.Queue != 0 {
		t.Fatalf("%d queued, want none: the forgotten registration queued", st.Queue)
	}

	// Forgotten by the sweep, in the time the request waited.
	h = open(t, "bob")
	h.tick(h.srv.cfg.Away) // bob's registration on the edge of Away
	h.srv.cfg.found = func() { h.tick(time.Second) }
	if code, body := h.do("bob", http.MethodPost, "/v1/turn", nil); code != http.StatusUnauthorized {
		t.Fatalf("bob, forgotten by the sweep meanwhile: %d %s, want 401", code, body)
	}
	h.srv.cfg.found = nil
	if st := h.status(); st.Queue != 0 {
		t.Fatalf("%d queued, want none: the swept registration queued", st.Queue)
	}

	// The turn's holder, forgotten meanwhile, is refused as its holder too.
	h = open(t, "carol")
	wantStatus(t, "carol", h.ask("carol"), Go, 0)
	h.srv.cfg.found = func() {
		h.srv.mu.Lock()
		for k := range h.srv.sessions {
			h.srv.forgetSession(k)
		}
		h.srv.mu.Unlock()
	}
	if code, body := h.do("carol", http.MethodPost, "/v1/heartbeat", nil); code != http.StatusUnauthorized {
		t.Fatalf("carol's heartbeat, forgotten meanwhile: %d %s, want 401", code, body)
	}
}

// TestGitHubWaitsKeepTheLonger (audit M6): GitHub saying to wait less, after
// it said to wait longer (two lookups under way at once), does not cut the
// longer wait short.
func TestGitHubWaitsKeepTheLonger(t *testing.T) {
	h := newHarness(t, Config{Auth: AuthOpen})
	now := h.srv.cfg.now()
	h.srv.githubWait(now, time.Hour, http.StatusTooManyRequests)
	h.srv.githubWait(now, time.Minute, http.StatusTooManyRequests)
	if wait := h.srv.githubLookup(now.Add(2*time.Minute), "192.0.2.0/24"); wait != 58*time.Minute {
		t.Fatalf("two minutes in, the wait left is %s, want 58m0s", wait)
	}
}

// TestGitHubLookupsUnderWayWaitMoments (audit M6): a network held back only
// by its lookups under way is told to try again in moments, not at the
// minute's end; one GitHub refused is told the minute's end.
func TestGitHubLookupsUnderWayWaitMoments(t *testing.T) {
	h := newHarness(t, Config{Auth: AuthOpen})
	now := h.srv.cfg.now().Truncate(time.Minute).Add(10 * time.Second)
	if wait := h.srv.githubLookup(now, "other"); wait != 0 {
		t.Fatalf("a first lookup: wait %s", wait)
	}
	h.srv.mu.Lock()
	h.srv.githubAsking["busy"] = githubRefusedPerNetwork
	h.srv.githubRefusedFrom["refused"] = githubRefusedPerNetwork
	h.srv.mu.Unlock()
	if wait := h.srv.githubLookup(now, "busy"); wait != githubAskingWait {
		t.Fatalf("held back by lookups under way: wait %s, want %s", wait, githubAskingWait)
	}
	if wait := h.srv.githubLookup(now, "refused"); wait != 50*time.Second {
		t.Fatalf("held back by tokens refused: wait %s, want the minute's end, 50s", wait)
	}
}

// TestQuietHolderLosesTurnNotRegistration (audit M12): a holder whose turn
// ends because they were quiet, for longer than Away, keeps their
// registration a turn's length, so their upload is told the turn passed on.
func TestQuietHolderLosesTurnNotRegistration(t *testing.T) {
	h := newHarness(t, Config{Auth: AuthOpen, TurnPresence: 8 * time.Minute})
	h.addrs["alice"] = "192.0.2.1"
	h.register("alice", Registration{})
	wantStatus(t, "alice", h.ask("alice"), Go, 0)
	if code, _ := h.do("alice", http.MethodGet, "/v1/state", nil); code != http.StatusOK {
		t.Fatalf("alice downloading: %d", code)
	}
	h.tick(9 * time.Minute) // past TurnPresence, and Away
	if code, body := h.do("alice", http.MethodPost, "/v1/heartbeat", nil); code != http.StatusConflict {
		t.Fatalf("alice's heartbeat after her turn passed on: %d %s, want 409", code, body)
	}
	if code, body := h.do("alice", http.MethodPut, "/v1/contribution", []byte("late")); code != http.StatusConflict {
		t.Fatalf("alice's upload after her turn passed on: %d %s, want 409, not unknown", code, body)
	}
	h.tick(h.srv.cfg.Turn + time.Second) // past a turn's length since, nothing asked meanwhile
	if code, body := h.do("alice", http.MethodPut, "/v1/contribution", []byte("late")); code != http.StatusUnauthorized {
		t.Fatalf("alice's upload a turn's length after her turn ended: %d %s, want 401, kept no longer", code, body)
	}
}

// TestTurnEndedKeepsOneRegistration (audit M12): an ended turn keeps the
// one registration that held it, not every one of its account.
func TestTurnEndedKeepsOneRegistration(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	api := fakeGitHub(t, map[string]githubAccount{
		"gho_old-token":    {Login: "octocat", ID: 583231, Created: now.AddDate(-5, 0, 0)},
		"gho_second-token": {Login: "hubot", ID: 2, Created: now.AddDate(-5, 0, 0)},
	})
	h := newHarness(t, Config{Auth: AuthGitHub, GitHubClientID: testClientID, GitHubClientSecret: testClientSecret,
		GitHubAPI: api, MaxSessions: 2})
	h.addrs["a"], h.addrs["b"], h.addrs["d"] = "198.51.100.1", "198.51.100.2", "198.51.100.3"
	h.register("a", Registration{GitHubToken: "gho_old-token"})
	h.register("b", Registration{GitHubToken: "gho_old-token"}) // octocat's, twice
	wantStatus(t, "a", h.ask("a"), Go, 0)
	h.tick(h.srv.cfg.TurnPresence + time.Second) // no download: the turn ends
	h.status()
	if code, body := h.tryRegister("d", Registration{GitHubToken: "gho_second-token"}); code != http.StatusOK {
		t.Fatalf("another account, the table full of octocat's: %d %s, want octocat's other registration forgotten for it", code, body)
	}
}

// TestTurnLostNotForgottenForRoom (audit M12): a registration kept for a
// turn that ended under its participant is not forgotten to make room
// either.
func TestTurnLostNotForgottenForRoom(t *testing.T) {
	h := newHarness(t, Config{Auth: AuthOpen, MaxSessions: 2, TurnPresence: 8 * time.Minute})
	h.addrs["alice"], h.addrs["bob"], h.addrs["carol"] = "192.0.2.1", "192.0.2.2", "192.0.2.3"
	h.register("alice", Registration{})
	wantStatus(t, "alice", h.ask("alice"), Go, 0)
	if code, _ := h.do("alice", http.MethodGet, "/v1/state", nil); code != http.StatusOK {
		t.Fatalf("alice downloading: %d", code)
	}
	h.tick(9 * time.Minute) // her turn passes on; she is quiet
	h.status()
	h.register("bob", Registration{})
	h.tick(time.Second)
	h.register("carol", Registration{}) // the table full: bob, not alice, makes room
	if code, body := h.do("alice", http.MethodPut, "/v1/contribution", []byte("late")); code != http.StatusConflict {
		t.Fatalf("alice's upload after her turn passed on: %d %s, want 409, not forgotten for room", code, body)
	}
}

// TestFullTableForgetsAnEndedTurnForAnotherNetwork (the remediation review,
// other table: H3, M12): a table full of registrations kept only by turns
// that ended without a contribution forgets the idlest for a newcomer from
// another network, not for one from the same.
func TestFullTableForgetsAnEndedTurnForAnotherNetwork(t *testing.T) {
	h := newHarness(t, Config{Auth: AuthOpen, MaxSessions: 1, TurnPresence: 8 * time.Minute})
	h.addrs["alice"], h.addrs["dave"], h.addrs["carol"] = "192.0.2.1", "192.0.2.4", "198.51.100.3"
	h.register("alice", Registration{})
	wantStatus(t, "alice", h.ask("alice"), Go, 0)
	if code, _ := h.do("alice", http.MethodGet, "/v1/state", nil); code != http.StatusOK {
		t.Fatalf("alice downloading: %d", code)
	}
	h.tick(9 * time.Minute) // her turn passes on: her registration is kept by it alone
	h.status()
	if code, body := h.tryRegister("dave", Registration{}); code == http.StatusOK {
		t.Fatalf("a newcomer from alice's network, the table full of her ended turn: %d %s, want refused", code, body)
	}
	if code, body := h.tryRegister("carol", Registration{}); code != http.StatusOK {
		t.Fatalf("a newcomer from another network, the table full of an ended turn: %d %s, want room made", code, body)
	}
	// Carol queued now: her registration is not one an ended turn keeps.
	wantStatus(t, "carol", h.ask("carol"), Go, 0)
	h.addrs["erin"] = "203.0.113.5"
	if code, body := h.tryRegister("erin", Registration{}); code == http.StatusOK {
		t.Fatalf("a newcomer from a third network, the table full of the turn's holder: %d %s, want refused", code, body)
	}
}

// TestFullTableKeepsTheQueued (the remediation review, other table): a
// table full of registrations that queued keeps them all for a newcomer
// from another network, ended turns or none.
func TestFullTableKeepsTheQueued(t *testing.T) {
	h := newHarness(t, Config{Auth: AuthOpen, MaxSessions: 2})
	h.addrs["alice"], h.addrs["bob"], h.addrs["carol"] = "192.0.2.1", "192.0.2.2", "198.51.100.3"
	h.register("alice", Registration{})
	h.register("bob", Registration{})
	wantStatus(t, "alice", h.ask("alice"), Go, 0)
	wantStatus(t, "bob", h.ask("bob"), Queued, 1)
	if code, body := h.tryRegister("carol", Registration{}); code == http.StatusOK {
		t.Fatalf("a newcomer from another network, the table full of the turn's holder and one queued: %d %s, want refused", code, body)
	}
}

// TestGitHubLookupsThatFailCount (the remediation review, other table: M6):
// lookups that confirm no valid token, though GitHub refused none (a 403
// that is no rate limit), count against their network's allowance as
// refusals do; another network's are not held back.
func TestGitHubLookupsThatFailCount(t *testing.T) {
	aged := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC).AddDate(-5, 0, 0)
	api := fakeGitHub(t, map[string]githubAccount{
		"gho_good-token":         {Login: "octocat", ID: 583231, Created: aged},
		"gho_appforbidden-token": {Login: "octocat", ID: 583231, Created: aged},
	})
	h := newHarness(t, Config{Auth: AuthGitHub, GitHubClientID: testClientID, GitHubClientSecret: testClientSecret, GitHubAPI: api})
	h.addrs["x"], h.addrs["good"], h.addrs["other"] = "192.0.2.1", "192.0.2.2", "198.51.100.1"
	for range githubRefusedPerNetwork {
		if code, body := h.tryRegister("x", Registration{GitHubToken: "gho_appforbidden-token"}); code == http.StatusOK {
			t.Fatalf("a token GitHub's check failed for: %d %s, want it refused", code, body)
		}
	}
	if code, body := h.tryRegister("good", Registration{GitHubToken: "gho_good-token"}); code == http.StatusOK {
		t.Fatalf("a token from a network whose lookups failed %d times this minute: %d %s, want it held back", githubRefusedPerNetwork, code, body)
	}
	if code, body := h.tryRegister("other", Registration{GitHubToken: "gho_good-token"}); code != http.StatusOK {
		t.Fatalf("a token from another network: %d %s, want 200", code, body)
	}
}

// TestRegisteredKeepsTheNewest (audit M12): the hour's counts, full, make
// room by forgetting another address, never the one just counted.
func TestRegisteredKeepsTheNewest(t *testing.T) {
	h := newHarness(t, Config{Auth: AuthOpen, MaxSessions: 1})
	h.addrs["old"], h.addrs["new"] = "198.51.100.1", "192.0.2.1" // the new one's network sorts first
	h.register("old", Registration{})
	h.tick(time.Minute)
	h.register("new", Registration{})
	h.srv.mu.Lock()
	defer h.srv.mu.Unlock()
	if _, ok := h.srv.registered["192.0.2.1"]; !ok {
		t.Fatalf("the address just counted forgotten: %v", h.srv.registered)
	}
	if len(h.srv.registered) != 1 {
		t.Fatalf("%d addresses counted, want 1", len(h.srv.registered))
	}

}

// TestFullTableForgetsTheQuietFirst (audit M12): full, the coordinator
// forgets a registration nobody has asked with lately, wherever it is,
// before one of the crowded network's that is in use.
func TestFullTableForgetsTheQuietFirst(t *testing.T) {
	h := newHarness(t, Config{Auth: AuthOpen, MaxSessions: 4})
	h.addrs["b"], h.addrs["c"] = "198.51.100.1", "203.0.113.1"
	h.register("b", Registration{})
	h.tick(time.Minute) // b quiet
	for i := range 3 {
		name := fmt.Sprint("a", i)
		h.addrs[name] = fmt.Sprintf("192.0.2.%d", i+1)
		h.register(name, Registration{}) // the crowded network's, in use
	}
	h.register("c", Registration{})
	for i := range 3 {
		if code, body := h.do(fmt.Sprint("a", i), http.MethodPost, "/v1/turn", nil); code == http.StatusUnauthorized {
			t.Fatalf("a%d, in use, forgotten for c while b was quiet: %d %s", i, code, body)
		}
	}
}

// TestMovedQueuedKeepsItsRegistration (audit M12): a queued participant
// asking from an address with no room for them keeps their registration by
// asking, past Away, though their place lapses.
func TestMovedQueuedKeepsItsRegistration(t *testing.T) {
	h := newHarness(t, Config{Auth: AuthOpen, MaxPerAddress: 1})
	h.addrs["bob"], h.addrs["alice"], h.addrs["carol"] = "198.51.100.1", "192.0.2.1", "203.0.113.5"
	for _, n := range []string{"bob", "alice", "carol"} {
		h.register(n, Registration{Name: n})
	}
	wantStatus(t, "bob", h.ask("bob"), Go, 0)
	if code, _ := h.do("bob", http.MethodGet, "/v1/state", nil); code != http.StatusOK {
		t.Fatalf("bob downloading: %d", code)
	}
	wantStatus(t, "alice", h.ask("alice"), Queued, 1)
	wantStatus(t, "carol", h.ask("carol"), Queued, 2)
	h.addrs["alice"] = "203.0.113.5" // alice moves to carol's address, which has no room
	for i := range 18 {              // 6 minutes, past Away (5), 20 s at a time
		h.tick(20 * time.Second)
		if code, _ := h.do("bob", http.MethodPost, "/v1/heartbeat", nil); code != http.StatusNoContent {
			t.Fatalf("bob's heartbeat: %d", code)
		}
		h.ask("carol")
		if code, body := h.do("alice", http.MethodPost, "/v1/turn", nil); code != http.StatusTooManyRequests {
			t.Fatalf("alice, asking from an address with no room, after %d s: %d %s, want 429, her registration kept", (i+1)*20, code, body)
		}
	}
}

// TestRegistrationFollowsItsAddress (audit M12): a registration used from
// another address counts there, not where it was made.
func TestRegistrationFollowsItsAddress(t *testing.T) {
	h := newHarness(t, Config{Auth: AuthOpen})
	h.addrs["x"] = "192.0.2.1"
	h.register("x", Registration{})
	h.addrs["x"] = "198.51.100.1" // x's program moves
	h.ask("x")
	for i := range maxSessionsPerAddress {
		name := fmt.Sprint("p", i)
		h.addrs[name] = "192.0.2.1"
		if code, body := h.tryRegister(name, Registration{}); code != http.StatusOK {
			t.Fatalf("registration %d from 192.0.2.1, x gone from it: %d %s, want room", i+1, code, body)
		}
	}
}

// TestRegistrationKnowsItsKey: a registration is made knowing its own key,
// which heldSessions and turnKeeps compare, before it is first used.
func TestRegistrationKnowsItsKey(t *testing.T) {
	h := open(t, "alice", "bob")
	h.srv.mu.Lock()
	defer h.srv.mu.Unlock()
	for k, sess := range h.srv.sessions {
		if sess.p.key != k {
			t.Fatalf("a registration with key %x knows itself as %x", k[:4], sess.p.key[:4])
		}
	}
}

// TestRefusesAnUnsafePlatform (audit L20): where a coordinator could neither
// lock its directory, sync it, nor tell its free disk space, it does not run.
func TestRefusesAnUnsafePlatform(t *testing.T) {
	platformSafeguarded = false
	t.Cleanup(func() { platformSafeguarded = safeguarded })
	dir := t.TempDir()
	if _, err := ceremony.NewPhase1(filepath.Join(dir, "state-0"), 8); err != nil {
		t.Fatal(err)
	}
	if _, err := New(Config{Dir: dir, Auth: AuthOpen}); err == nil || !strings.Contains(err.Error(), "run on Linux, macOS") {
		t.Fatalf("New on a platform without the safeguards: %v, want it refused", err)
	}
}

// TestFreeBytes (audit I21): free space is counted in the unit the file
// system counts free blocks in, its fragment size where it has one, and
// stops at what a uint64 holds.
func TestFreeBytes(t *testing.T) {
	for _, c := range []struct {
		avail, bsize, frsize, want uint64
	}{
		{10, 4096, 1024, 10 * 1024}, // Linux: f_bavail in f_frsize units
		{10, 4096, 0, 10 * 4096},
		{math.MaxUint64 / 2, 4, 0, math.MaxUint64},
		{5, 0, 0, 0},
	} {
		if got := freeBytes(c.avail, c.bsize, c.frsize); got != c.want {
			t.Errorf("freeBytes(%d, %d, %d) = %d, want %d", c.avail, c.bsize, c.frsize, got, c.want)
		}
	}
}

// TestPublishedFilesAreReadable (audit I19): the states and entries the
// coordinator writes are published as they are: anyone may read them.
func TestPublishedFilesAreReadable(t *testing.T) {
	h := open(t, "alice")
	wantStatus(t, "alice", h.ask("alice"), Go, 0)
	h.mustContribute("alice")
	for _, name := range []string{"state-1", "state-1.json"} {
		wantReadableByAll(t, filepath.Join(h.dir, name))
	}
}

// wantReadableByAll fails t unless the file at path is there and readable
// by everyone (-rw-r--r--), as what a ceremony publishes is written. Windows
// keeps no such mode bits: there only that it is there.
func wantReadableByAll(t *testing.T, path string) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o644 {
		t.Fatalf("%s is %v, want -rw-r--r--", path, info.Mode())
	}
}
