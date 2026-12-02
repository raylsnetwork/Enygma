package participant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"enygma_ceremony/ceremony"
	"enygma_ceremony/coordinator"
)

// phase is a coordinator of a small Phase 1, serving over HTTP. Its
// handler can be swapped for a restarted coordinator's.
type phase struct {
	dir     string
	cfg     coordinator.Config
	srv     *coordinator.Server
	handler atomic.Pointer[http.Handler]
	url     string
}

// newPhase starts Phase 1 at domain 8 under cfg, filled in with the
// directory and short durations.
func newPhase(t *testing.T, cfg coordinator.Config) *phase {
	t.Helper()
	p := &phase{dir: t.TempDir()}
	if _, err := ceremony.NewPhase1(filepath.Join(p.dir, "state-0"), 8); err != nil {
		t.Fatal(err)
	}
	cfg.Dir, cfg.Turn, cfg.Presence, cfg.Poll = p.dir, time.Minute, 5*time.Second, 20*time.Millisecond
	p.cfg = cfg
	p.restart(t)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		(*p.handler.Load()).ServeHTTP(w, r)
	}))
	t.Cleanup(s.Close)
	p.url = s.URL
	return p
}

// restart serves the phase from a new coordinator on the same directory, as
// after a stop: it remembers the transcript, and forgets every registration.
func (p *phase) restart(t *testing.T) {
	t.Helper()
	if p.srv != nil {
		p.srv.Release() // as the stopped process would
	}
	if err := coordinator.Supported(); err != nil {
		t.Skip(err)
	}
	srv, err := coordinator.New(p.cfg)
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()
	p.srv = srv
	p.handler.Store(&h)
}

// client is name's client of the phase.
func (p *phase) client(t *testing.T, name string) *Client {
	return &Client{URL: p.url, Name: name}
}

// runAll runs clients at once and returns their results.
func runAll(t *testing.T, clients ...*Client) []Result {
	t.Helper()
	results := make([]Result, len(clients))
	errs := make([]error, len(clients))
	var wg sync.WaitGroup
	for i, c := range clients {
		wg.Go(func() { results[i], errs[i] = c.Run(context.Background()) })
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		t.Fatal(err)
	}
	return results
}

// TestAnyoneContributes: in an open phase, programs started together each
// join by themselves, wait their turn and contribute once; the result each
// reports is the transcript's entry for it, and the transcript seals.
func TestAnyoneContributes(t *testing.T) {
	p := newPhase(t, coordinator.Config{Auth: coordinator.AuthOpen})
	names := []string{"alice", "bob", "carol"}
	var clients []*Client
	for _, n := range names {
		clients = append(clients, p.client(t, n))
	}
	results := runAll(t, clients...)
	states := p.srv.States()
	if len(states) != len(names) {
		t.Fatalf("%d contributions, want %d", len(states), len(names))
	}
	for i, r := range results {
		info, err := ceremony.Inspect(states[r.Index-1])
		if err != nil {
			t.Fatal(err)
		}
		if info.Hash != r.SHA256 || r.Already {
			t.Errorf("%s: reported %+v; state %d has sha256 %x", names[i], r, r.Index, info.Hash)
		}
	}
	last, err := ceremony.Inspect(states[len(states)-1])
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ceremony.SealPhase1(filepath.Join(t.TempDir(), "srs"), ceremony.Beacon{Value: bytes.Repeat([]byte{1}, 32)}, ceremony.Chain{Paths: states, Head: last.Hash, NoEntries: true}); err != nil {
		t.Fatal(err)
	}
}

// TestGitHubPhase: in a GitHub phase the program signs the participant in on
// GitHub's device flow, showing the code to enter, and contributes under the
// account's login.
func TestGitHubPhase(t *testing.T) {
	var polls atomic.Int32
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil || r.Form.Get("client_id") != "Iv1.test" {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/login/device/code":
			fmt.Fprint(w, `{"device_code":"dc-1","user_code":"WDJB-MJHT","verification_uri":"https://github.com/login/device","expires_in":900,"interval":0}`)
		case "/login/oauth/access_token":
			if r.Form.Get("device_code") != "dc-1" {
				fmt.Fprint(w, `{"error":"incorrect_device_code"}`)
			} else if polls.Add(1) == 1 {
				fmt.Fprint(w, `{"error":"authorization_pending"}`)
			} else {
				fmt.Fprint(w, `{"access_token":"gho_octocat","token_type":"bearer"}`)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer github.Close()
	var renamed atomic.Bool
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/applications/Iv1.test/token" { // GitHub's "check a token", for the app
			body, _ := io.ReadAll(r.Body)
			if id, secret, _ := r.BasicAuth(); id != "Iv1.test" || secret != "test-secret" || string(body) != `{"access_token":"gho_octocat"}` {
				http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
				return
			}
			fmt.Fprint(w, `{}`)
			return
		}
		if r.URL.Path != "/user" || r.Header.Get("Authorization") != "Bearer gho_octocat" {
			http.Error(w, `{"message":"Bad credentials"}`, http.StatusUnauthorized)
			return
		}
		login := "octocat"
		if renamed.Load() {
			login = "renamed"
		}
		fmt.Fprintf(w, `{"login":%q,"id":583231,"created_at":"2011-01-25T18:44:36Z"}`, login)
	}))
	defer api.Close()

	p := newPhase(t, coordinator.Config{Auth: coordinator.AuthGitHub, GitHubClientID: "Iv1.test", GitHubClientSecret: "test-secret", GitHubAPI: api.URL})
	var out bytes.Buffer
	c := p.client(t, "")
	c.GitHub, c.githubAPI, c.Out = github.URL, api.URL, &out
	first := runAll(t, c)[0]
	if !strings.Contains(out.String(), "WDJB-MJHT") {
		t.Fatalf("the program did not show the code to enter:\n%s", out.String())
	}
	var tr struct {
		Contributions []struct{ Participant, Identity string }
	}
	req, _ := http.NewRequest(http.MethodGet, p.url+"/v1/transcript", nil)
	if err := do(req, &tr); err != nil {
		t.Fatal(err)
	}
	if e := tr.Contributions[0]; e.Participant != "octocat" || e.Identity != "github:583231" {
		t.Fatalf("entry %+v", e)
	}

	t.Run("running again reports the contribution the account made, given its sha256", func(t *testing.T) {
		polls.Store(0)
		renamed.Store(true) // GitHub account IDs survive a login rename
		again := p.client(t, "")
		again.GitHub, again.githubAPI, again.Mine = github.URL, api.URL, fmt.Sprintf("%x", first.SHA256)
		r := runAll(t, again)[0]
		if !r.Already || r.Index != first.Index || r.SHA256 != first.SHA256 {
			t.Fatalf("%+v, want contribution %d %x, already made", r, first.Index, first.SHA256)
		}
	})

	// Audit R-002: a coordinator's "you contributed already" is not a receipt.
	t.Run("running again without its sha256 does not take the coordinator's word", func(t *testing.T) {
		polls.Store(0)
		again := p.client(t, "")
		again.GitHub, again.githubAPI = github.URL, api.URL
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if _, err := again.Run(ctx); err == nil || !strings.Contains(err.Error(), "this program made no such contribution") {
			t.Fatalf("got %v, want a refusal of a contribution this run did not make", err)
		}
	})
}

// TestGitHubSignInIsChecked: the program signs in with GitHub only on GitHub's
// own page, and sends the coordinator no token that carries access (audit
// R-026): the coordinator names the app, and could name one the participant
// once gave access to their repositories.
func TestGitHubSignInIsChecked(t *testing.T) {
	for _, c := range []struct {
		name, page, grant, want string
	}{
		{"a token with scopes", "https://github.com/login/device", `{"access_token":"gho_scoped","token_type":"bearer","scope":"repo,user"}`, "never asks for"},
		{"another sign-in page", "https://github.example/login/device", `{"access_token":"gho_x","token_type":"bearer","scope":""}`, "not GitHub's"},
	} {
		t.Run(c.name, func(t *testing.T) {
			github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/login/device/code":
					fmt.Fprintf(w, `{"device_code":"dc","user_code":"WDJB-MJHT","verification_uri":%q,"expires_in":900,"interval":0}`, c.page)
				case "/login/oauth/access_token":
					fmt.Fprint(w, c.grant)
				}
			}))
			defer github.Close()
			var registered atomic.Int32
			coord := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/v1/config":
					fmt.Fprint(w, `{"auth":"github","github_client_id":"Iv1.someone-elses"}`)
				case "/v1/register":
					registered.Add(1)
					http.Error(w, `{"error":"no"}`, http.StatusUnauthorized)
				default:
					http.NotFound(w, r)
				}
			}))
			defer coord.Close()
			cl := &Client{URL: coord.URL, GitHub: github.URL, Out: io.Discard, Patience: time.Second}
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			if _, err := cl.Run(ctx); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("got %v, want a refusal (%q)", err, c.want)
			}
			if n := registered.Load(); n != 0 {
				t.Fatalf("the program registered %d times, sending the token on", n)
			}
		})
	}
}

// TestRejoinsAfterARestart: a program waiting its turn when the coordinator
// restarts, forgetting every registration, joins again by itself and
// contributes, however many times that happens: more than the three times
// in a row it gives up after, as being queued again starts the count over.
func TestRejoinsAfterARestart(t *testing.T) {
	p := newPhase(t, coordinator.Config{Auth: coordinator.AuthOpen})
	p.blocker(t) // holds the turn, so alice's program waits

	var out syncBuffer
	c := p.client(t, "alice")
	c.Out = &out
	done := make(chan error, 1)
	go func() {
		_, err := c.Run(context.Background())
		done <- err
	}()
	const restarts = 4
	for i := 1; i <= restarts; i++ {
		waitForTimes(t, &out, "Waiting for your turn", i, done)
		p.restartBlocked(t)
	}
	waitForTimes(t, &out, "Waiting for your turn", restarts+1, done)
	p.restart(t)
	if err := <-done; err != nil {
		t.Fatalf("Run: %v\n%s", err, out.String())
	}
	if n := strings.Count(out.String(), "joining again"); n != restarts+1 {
		t.Fatalf("the program joined again %d times, want %d:\n%s", n, restarts+1, out.String())
	}
}

// TestAsksTheNameOnce (audit L7): an anonymous participant, who gave no
// name, is asked once a run: joining again after a restart uses the
// answer, an empty one too, rather than stop at a prompt nobody watches.
func TestAsksTheNameOnce(t *testing.T) {
	p := newPhase(t, coordinator.Config{Auth: coordinator.AuthOpen})
	p.blocker(t) // holds the turn, so the program waits
	var out syncBuffer
	var asked atomic.Int32
	c := &Client{URL: p.url, Out: &out, AskName: func() string { asked.Add(1); return "" }}
	done := make(chan error, 1)
	go func() {
		_, err := c.Run(context.Background())
		done <- err
	}()
	waitForTimes(t, &out, "Waiting for your turn", 1, done)
	p.restartBlocked(t)
	waitForTimes(t, &out, "Waiting for your turn", 2, done)
	p.restart(t)
	if err := <-done; err != nil {
		t.Fatalf("Run: %v\n%s", err, out.String())
	}
	if n := asked.Load(); n != 1 {
		t.Fatalf("asked for a name %d times across a restart, want once", n)
	}
}

// TestStopsAfterSoManyTurns (audit L9): a coordinator that gives turn after
// turn and never takes a contribution is given up on after maxTurns, and a
// turn lost is waited after, not asked for again at once.
func TestStopsAfterSoManyTurns(t *testing.T) {
	p := newPhase(t, coordinator.Config{Auth: coordinator.AuthOpen})
	real := *p.handler.Load()
	endless := http.Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/turn":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"status":"go","index":0,"sha256":"`+strings.Repeat("ab", 32)+`","deadline":"2099-01-01T00:00:00Z"}`)
			return
		case "/v1/state":
			http.Error(w, `{"error":"it is not your turn"}`, http.StatusConflict)
			return
		}
		real.ServeHTTP(w, r)
	}))
	p.handler.Store(&endless)
	var waited []time.Duration
	var mu sync.Mutex
	var out syncBuffer
	c := p.client(t, "alice")
	c.Out = &out
	c.made = append(c.made, made{Receipt: ceremony.Receipt{Info: ceremony.Info{Hash: [32]byte{0xab}}}}) // uploaded in a turn whose answer was lost
	c.pause = func(_ context.Context, d time.Duration) error {
		mu.Lock()
		waited = append(waited, d)
		mu.Unlock()
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_, err := c.Run(ctx)
	if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("given this program more than %d turns without saying it took a contribution", maxTurns)) {
		t.Fatalf("Run against a coordinator giving turns for ever: %v, want it to stop after %d", err, maxTurns)
	}
	mu.Lock()
	defer mu.Unlock()
	lost := 0
	for _, d := range waited {
		if d == lostTurnWait {
			lost++
		}
	}
	if lost < maxTurns-1 {
		t.Fatalf("waited %v after the turns lost, want %s after each", waited, lostTurnWait)
	}
	if !strings.Contains(out.String(), "ab00000000") {
		t.Fatalf("stopping, the program did not show the contribution it uploaded:\n%s", out.String())
	}
}

// TestRetriesOneTurnSoOften (audit L9): a turn asked again after a network
// failure is the same turn, not counted against maxTurns; but a coordinator
// failing it for ever is given up on after maxGoes.
func TestRetriesOneTurnSoOften(t *testing.T) {
	p := newPhase(t, coordinator.Config{Auth: coordinator.AuthOpen})
	real := *p.handler.Load()
	var gos atomic.Int32
	failing := http.Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/turn":
			gos.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"status":"go","index":0,"sha256":"`+strings.Repeat("ab", 32)+`","deadline":"2099-01-01T00:00:00Z"}`)
			return
		case "/v1/state":
			http.Error(w, `{"error":"bad gateway"}`, http.StatusBadGateway)
			return
		}
		real.ServeHTTP(w, r)
	}))
	p.handler.Store(&failing)
	var out syncBuffer
	c := p.client(t, "alice")
	c.Out = &out
	c.made = append(c.made, made{Receipt: ceremony.Receipt{Info: ceremony.Info{Hash: [32]byte{0xcd}}}}) // uploaded in a turn whose answer was lost
	c.made = append(c.made, made{Receipt: ceremony.Receipt{Info: ceremony.Info{Hash: [32]byte{0xef}}}}) // refused outright
	c.refused = append(c.refused, [32]byte{0xef})
	c.pause = func(context.Context, time.Duration) error { return nil }
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_, err := c.Run(ctx)
	if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("said it was this program's turn more than %d times", maxGoes)) {
		t.Fatalf("Run against a coordinator failing one turn for ever: %v, want it to stop after %d goes", err, maxGoes)
	}
	if n := gos.Load(); n <= maxTurns+1 {
		t.Fatalf("asked for the turn %d times, want more than %d: one turn asked again is not a new one", n, maxTurns+1)
	}
	if !strings.Contains(out.String(), "cd00000000") {
		t.Fatalf("stopping, the program did not show the contribution whose answer was lost:\n%s", out.String())
	}
	if strings.Contains(out.String(), "ef00000000000000000000000000000000000000000000000000000000000000 was uploaded, but") {
		t.Fatalf("stopping, the program showed one the coordinator refused as one whose answer was lost:\n%s", out.String())
	}
}

// TestRefusedUploadsAreNotShownAsLost (audit L9): an upload the coordinator
// refuses (409, the turn over) is not in the transcript, and stopping, the
// program does not show it as one that may be.
func TestRefusedUploadsAreNotShownAsLost(t *testing.T) {
	// A 409 is a turn lost, asked for again until the cap; a 413 ends the run at once.
	for _, code := range []int{http.StatusConflict, http.StatusRequestEntityTooLarge} {
		t.Run(http.StatusText(code), func(t *testing.T) { refusedUploads(t, code) })
	}
}

// refusedUploads runs a participant against a coordinator that answers
// every upload with code, and checks the uploads are counted refused, and,
// where the run goes on to its cap, shown so and not as lost.
func refusedUploads(t *testing.T, code int) {
	p := newPhase(t, coordinator.Config{Auth: coordinator.AuthOpen})
	real := *p.handler.Load()
	refusing := http.Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/contribution" {
			_, _ = io.Copy(io.Discard, r.Body)
			http.Error(w, `{"error":"refused"}`, code)
			return
		}
		real.ServeHTTP(w, r)
	}))
	p.handler.Store(&refusing)
	var out syncBuffer
	c := p.client(t, "alice")
	c.Out = &out
	c.pause = func(context.Context, time.Duration) error { return nil }
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	_, err := c.Run(ctx)
	if err == nil {
		t.Fatal("Run with every upload refused: no error")
	}
	if len(c.refused) == 0 || len(c.refused) != len(c.made) {
		t.Fatalf("%d of %d uploads counted refused, want all", len(c.refused), len(c.made))
	}
	if code != http.StatusConflict {
		return
	}
	if !strings.Contains(err.Error(), "without saying it took a contribution") {
		t.Fatalf("Run with every upload refused (409): %v, want it to stop after so many turns", err)
	}
	if strings.Contains(out.String(), "answer was lost") || !strings.Contains(out.String(), "was refused when uploaded") {
		t.Fatalf("stopping, the program showed uploads the coordinator refused as ones whose answer was lost, or not at all:\n%s", out.String())
	}
}

// TestUnconfirmedUploadShowsItsReceipt (the remediation review, §6): an
// upload the coordinator answers unconfirmed (in place, but not synced)
// ends the run with its receipt shown, to publish.
func TestUnconfirmedUploadShowsItsReceipt(t *testing.T) {
	p := newPhase(t, coordinator.Config{Auth: coordinator.AuthOpen})
	real := *p.handler.Load()
	unconfirmed := http.Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/contribution" {
			_, _ = io.Copy(io.Discard, r.Body)
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"status":"unconfirmed","index":1,"sha256":"`+strings.Repeat("ab", 32)+`"}`)
			return
		}
		real.ServeHTTP(w, r)
	}))
	p.handler.Store(&unconfirmed)
	var out syncBuffer
	c := p.client(t, "alice")
	c.Out = &out
	c.pause = func(context.Context, time.Duration) error { return nil }
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if _, err := c.Run(ctx); !errors.Is(err, ErrUnconfirmed) {
		t.Fatalf("Run with its upload unconfirmed: %v, want ErrUnconfirmed", err)
	}
	if len(c.made) == 0 || !strings.Contains(out.String(), fmt.Sprintf("Your contribution sha256 %x is in place as number 1", c.made[0].Hash)) ||
		!strings.Contains(out.String(), "Publish this sha256 now") {
		t.Fatalf("the receipt shown is not the contribution's, or none is:\n%s", out.String())
	}
}

// A disqualified phase never produces a success or an acceptance, even if
// the coordinator supplies a different digest in its failure response.
func TestMissedCutoffEndsParticipation(t *testing.T) {
	p := newPhase(t, coordinator.Config{Auth: coordinator.AuthOpen})
	real := *p.handler.Load()
	missed := http.Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/contribution" {
			_, _ = io.Copy(io.Discard, r.Body)
			_, _ = io.WriteString(w, `{"status":"missed-cutoff","index":1,"sha256":"`+strings.Repeat("ab", 32)+`"}`)
			return
		}
		real.ServeHTTP(w, r)
	}))
	p.handler.Store(&missed)
	c := p.client(t, "alice")
	var out syncBuffer
	c.Out = &out
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if _, err := c.Run(ctx); !errors.Is(err, ErrMissedCutoff) {
		t.Fatalf("late publication: %v, want ErrMissedCutoff", err)
	}
	if len(c.made) == 0 || !strings.Contains(out.String(), fmt.Sprintf("Keep your contribution sha256 %x", c.made[0].Hash)) {
		t.Fatalf("missing local receipt after a missed publication: %s", out.String())
	}
}

// TestWaitsThroughAStop: a program waiting its turn while the coordinator
// stops (Ctrl-C, or a systemd stop or restart) keeps waiting, and joins the
// coordinator started next, rather than take the stop for a closed phase.
func TestWaitsThroughAStop(t *testing.T) {
	p := newPhase(t, coordinator.Config{Auth: coordinator.AuthOpen})
	p.blocker(t) // holds the turn, so alice's program waits

	var out syncBuffer
	c := p.client(t, "alice")
	c.Out = &out
	done := make(chan error, 1)
	go func() {
		_, err := c.Run(context.Background())
		done <- err
	}()
	waitFor(t, &out, "Waiting for your turn", done)

	var asked atomic.Int32
	stopping := *p.handler.Load()
	var counting http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		stopping.ServeHTTP(w, r)
		if r.URL.Path == "/v1/turn" {
			asked.Add(1)
		}
	})
	p.srv.Stop()
	p.handler.Store(&counting)
	for deadline := time.Now().Add(30 * time.Second); asked.Load() < 3; { // answered while stopping
		select {
		case err := <-done:
			t.Fatalf("Run ended while the coordinator was stopping (%v):\n%s", err, out.String())
		case <-time.After(10 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			t.Fatalf("the program stopped asking for its turn:\n%s", out.String())
		}
	}
	p.restart(t)
	if err := <-done; err != nil {
		t.Fatalf("Run: %v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "joining again") {
		t.Fatalf("the program did not join the coordinator started next:\n%s", out.String())
	}
}

// restartBlocked restarts the phase, as restart does, with a participant
// already holding the turn in the new coordinator, so that a program waiting
// before the restart waits again after it.
func (p *phase) restartBlocked(t *testing.T) {
	t.Helper()
	if p.srv != nil {
		p.srv.Release()
	}
	if err := coordinator.Supported(); err != nil {
		t.Skip(err)
	}
	srv, err := coordinator.New(p.cfg)
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()
	call := func(path, token, body string, v any) {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if err := json.Unmarshal(rec.Body.Bytes(), v); rec.Code != http.StatusOK || err != nil {
			t.Fatalf("POST %s: %d %s", path, rec.Code, rec.Body)
		}
	}
	var s coordinator.Session
	call("/v1/register", "", `{"name":"blocker"}`, &s)
	var r coordinator.Reply
	if call("/v1/turn", s.Token, "", &r); r.Status != coordinator.Go {
		t.Fatalf("blocker: %+v", r)
	}
	p.srv = srv
	p.handler.Store(&h)
}

// TestWaitsForAPlaceFromItsAddress: when its network address has as many
// participants queued as the coordinator takes, a program waits for a place
// rather than giving up, and contributes once there is one.
func TestWaitsForAPlaceFromItsAddress(t *testing.T) {
	p := newPhase(t, coordinator.Config{Auth: coordinator.AuthOpen, MaxPerAddress: 1})
	blocker := p.blocker(t) // the one place this address has

	var out syncBuffer
	c := p.client(t, "alice")
	c.Out = &out
	done := make(chan error, 1)
	go func() {
		_, err := c.Run(context.Background())
		done <- err
	}()
	waitFor(t, &out, "Waiting for a place in the queue", done)
	blocker.contribute(t)
	if err := <-done; err != nil {
		t.Fatalf("Run: %v\n%s", err, out.String())
	}
	if n := len(p.srv.States()); n != 2 {
		t.Fatalf("%d contributions, want 2", n)
	}
}

// rawParticipant takes a turn by hand, request by request.
type rawParticipant struct {
	url, token string
}

// blocker registers a participant by hand and takes the turn with it.
func (p *phase) blocker(t *testing.T) rawParticipant {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, p.url+"/v1/register", strings.NewReader(`{"name":"blocker"}`))
	req.Header.Set("Content-Type", "application/json")
	var s coordinator.Session
	if err := do(req, &s); err != nil {
		t.Fatal(err)
	}
	req, _ = http.NewRequest(http.MethodPost, p.url+"/v1/turn", nil)
	req.Header.Set("Authorization", "Bearer "+s.Token)
	var r coordinator.Reply
	if err := do(req, &r); err != nil || r.Status != coordinator.Go {
		t.Fatalf("blocker: %+v %v", r, err)
	}
	return rawParticipant{url: p.url, token: s.Token}
}

// contribute downloads the state, contributes and uploads, by hand.
func (b rawParticipant) contribute(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	in, out := filepath.Join(dir, "in"), filepath.Join(dir, "out")
	req, _ := http.NewRequest(http.MethodGet, b.url+"/v1/state", nil)
	req.Header.Set("Authorization", "Bearer "+b.token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(in, data, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ceremony.Contribute(in, out); err != nil {
		t.Fatal(err)
	}
	next, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	req, _ = http.NewRequest(http.MethodPut, b.url+"/v1/contribution", bytes.NewReader(next))
	req.Header.Set("Authorization", "Bearer "+b.token)
	var r coordinator.Reply
	if err := do(req, &r); err != nil {
		t.Fatal(err)
	}
}

// TestAsksForAName: in an open phase, a program given no name asks its
// participant for one, and the transcript shows it.
func TestAsksForAName(t *testing.T) {
	p := newPhase(t, coordinator.Config{Auth: coordinator.AuthOpen})
	c := p.client(t, "")
	c.AskName = func() string { return "asked" }
	runAll(t, c)
	if got := p.participants(t); len(got) != 1 || got[0] != "asked" {
		t.Fatalf("transcript shows %v, want [asked]", got)
	}
}

// participants lists the transcript's participants, in order.
func (p *phase) participants(t *testing.T) []string {
	t.Helper()
	var tr struct {
		Contributions []struct{ Participant string }
	}
	req, _ := http.NewRequest(http.MethodGet, p.url+"/v1/transcript", nil)
	if err := do(req, &tr); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range tr.Contributions {
		names = append(names, e.Participant)
	}
	return names
}

// TestWaitsWhenRegistrationsAreFull: a program the coordinator turns away
// for too many registrations from its network address waits as told, then
// joins.
func TestWaitsWhenRegistrationsAreFull(t *testing.T) {
	p := newPhase(t, coordinator.Config{Auth: coordinator.AuthOpen})
	real := *p.handler.Load()
	var refused atomic.Bool
	full := http.Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/register" && refused.CompareAndSwap(false, true) {
			w.Header().Set("Retry-After", "1")
			http.Error(w, `{"error":"at most 100 registrations an hour from one network address"}`, http.StatusTooManyRequests)
			return
		}
		real.ServeHTTP(w, r)
	}))
	p.handler.Store(&full)
	var out syncBuffer
	c := p.client(t, "alice")
	c.Out = &out
	runAll(t, c)
	if !strings.Contains(out.String(), "takes no more registrations") {
		t.Fatalf("the program did not say it was waiting:\n%s", out.String())
	}
}

// TestQueuedAgainAfterAFullQueue: a program refused a place (429) while
// queued says where it is again once it is queued, in its message and its
// event, though nothing changed in between.
func TestQueuedAgainAfterAFullQueue(t *testing.T) {
	p := newPhase(t, coordinator.Config{Auth: coordinator.AuthOpen})
	real := *p.handler.Load()
	var asked atomic.Int32
	flaky := http.Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/turn" {
			switch asked.Add(1) {
			case 1, 3:
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(coordinator.Reply{Status: coordinator.Queued, Position: 2, Draw: 1, Poll: 0.01})
				return
			case 2:
				w.Header().Set("Retry-After", "1")
				http.Error(w, `{"error":"the queue is full"}`, http.StatusTooManyRequests)
				return
			}
		}
		real.ServeHTTP(w, r)
	}))
	p.handler.Store(&flaky)
	var (
		mu     sync.Mutex
		stages []string
	)
	var out syncBuffer
	c := p.client(t, "alice")
	c.Out = &out
	c.Events = func(e Event) {
		mu.Lock()
		defer mu.Unlock()
		if e.Stage == StageQueued || e.Stage == StageFull {
			stages = append(stages, e.Stage)
		}
	}
	runAll(t, c)
	mu.Lock()
	defer mu.Unlock()
	if want := []string{StageQueued, StageFull, StageQueued}; !slices.Equal(stages, want) {
		t.Fatalf("events %v, want %v", stages, want)
	}
	if n := strings.Count(out.String(), "1 ahead of you"); n != 2 {
		t.Fatalf("said where it is %d times, want 2:\n%s", n, out.String())
	}
}

// TestGivesUpOnACoordinatorThatForgetsItAtOnce: a program joins again when
// the coordinator forgets it, but not without end when the coordinator
// forgets it every time.
func TestGivesUpOnACoordinatorThatForgetsItAtOnce(t *testing.T) {
	p := newPhase(t, coordinator.Config{Auth: coordinator.AuthOpen})
	real := *p.handler.Load()
	forgetful := http.Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/turn" {
			http.Error(w, `{"error":"no registration with this token"}`, http.StatusUnauthorized)
			return
		}
		real.ServeHTTP(w, r)
	}))
	p.handler.Store(&forgetful)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := p.client(t, "alice").Run(ctx); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("Run: %v, want %v", err, ErrUnauthorized)
	}
}

// TestRejoinsAfterARestartDuringItsTurn: a coordinator restarted during a
// participant's turn forgets the turn, and the contribution under way with
// it; the program joins again and contributes in a new turn.
func TestRejoinsAfterARestartDuringItsTurn(t *testing.T) {
	p := newPhase(t, coordinator.Config{Auth: coordinator.AuthOpen})
	c := p.client(t, "alice")
	var out syncBuffer
	c.Out = &out
	restarted := false
	c.Contribute = func(in io.Reader, size int64, w io.Writer, report func(ceremony.Progress)) (ceremony.Receipt, error) {
		if !restarted {
			restarted = true
			p.restart(t) // mid-contribution
		}
		return ceremony.ContributeWithProgress(in, size, w, report)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if _, err := c.Run(ctx); err != nil {
		t.Fatalf("Run: %v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "restarted during your turn, or forgot this program's registration for room; joining again") {
		t.Fatalf("the program did not join again:\n%s", out.String())
	}
	if got := p.participants(t); !slices.Equal(got, []string{"alice"}) {
		t.Fatalf("transcript: %q, want alice's contribution only", got)
	}
}

// TestGivesUpOnACoordinatorThatForgetsItsTurnAtOnce: a program whose every
// turn the coordinator forgets at once, refusing its download as from no
// one it knows, joins again a few times, then gives up, rather than for ever.
func TestGivesUpOnACoordinatorThatForgetsItsTurnAtOnce(t *testing.T) {
	answer := func(v any) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if err := json.NewEncoder(w).Encode(v); err != nil {
				t.Error(err)
			}
		}
	}
	var joins atomic.Int32
	mux := http.NewServeMux()
	mux.Handle("GET /v1/config", answer(coordinator.ClientConfig{Auth: coordinator.AuthOpen}))
	mux.HandleFunc("POST /v1/register", func(w http.ResponseWriter, r *http.Request) {
		joins.Add(1)
		answer(coordinator.Session{Token: "forgotten at once", Participant: "alice", Identity: "open:forgotten"})(w, r)
	})
	mux.Handle("POST /v1/turn", answer(coordinator.Reply{
		Status: coordinator.Go, SHA256: strings.Repeat("0", 64), Deadline: time.Now().Add(time.Hour),
	}))
	mux.HandleFunc("GET /v1/state", func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"error":"no registration with this token"}`, http.StatusUnauthorized)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c := &Client{URL: srv.URL, Name: "alice", Heartbeat: -1}
	if _, err := c.Run(ctx); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("Run: %v, want %v", err, ErrUnauthorized)
	}
	if n := joins.Load(); n != 4 {
		t.Fatalf("joined %d times, want 4: once, then again 3 times", n)
	}
}

// TestRefusesAnAddressThatIsNotOne: a program given no coordinator, or
// something that is no web address, says so at once instead of retrying.
func TestRefusesAnAddressThatIsNotOne(t *testing.T) {
	for _, u := range []string{"", "ftp://ceremony.example.org", "https://"} {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second) // retrying would outlast it
		c := &Client{URL: u, Patience: time.Hour}
		if _, err := c.Run(ctx); err == nil || !strings.Contains(err.Error(), "is not a coordinator's address") {
			t.Errorf("Run with URL %q: %v", u, err)
		}
		cancel()
	}
	t.Run("takes an address typed without https://", func(t *testing.T) {
		c := &Client{URL: "ceremony.example.org"}
		if err := c.checkURL(); err != nil || c.URL != "https://ceremony.example.org" {
			t.Fatalf("checkURL: %v, URL %q", err, c.URL)
		}
	})
}

// TestHeartbeatKeepsASlowTurn: while it contributes, a program tells the
// coordinator it is still at it, so a slow machine keeps its turn however
// soon the coordinator passes on the turn of a silent one.
func TestHeartbeatKeepsASlowTurn(t *testing.T) {
	p := newPhase(t, coordinator.Config{Auth: coordinator.AuthOpen, TurnPresence: 200 * time.Millisecond})
	c := p.client(t, "slow")
	c.Heartbeat = 50 * time.Millisecond
	c.Contribute = func(in io.Reader, size int64, out io.Writer, report func(ceremony.Progress)) (ceremony.Receipt, error) {
		time.Sleep(time.Second) // five times the coordinator's patience with a silent turn
		return ceremony.ContributeWithProgress(in, size, out, report)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var out syncBuffer
	c.Out = &out
	if _, err := c.Run(ctx); err != nil {
		t.Fatalf("Run: %v\n%s", err, out.String())
	}
	if strings.Contains(out.String(), "turn ended") {
		t.Fatalf("the slow turn was lost on the way:\n%s", out.String())
	}
}

// TestOutlastsItsTurn: a contribution that outlasts its turn, while another
// participant takes the next, is refused as late, and the program queues
// for a new turn and contributes on top of the other's. Its heartbeats,
// sent on through the late contribution, must not queue it meanwhile: a
// turn handed to it then would take the late upload, built on a state no
// longer the latest, and refuse it as no contribution.
func TestOutlastsItsTurn(t *testing.T) {
	p := newPhase(t, coordinator.Config{Auth: coordinator.AuthOpen})
	p.cfg.Turn = 300 * time.Millisecond
	p.restart(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	quickDone := make(chan struct{})
	slow := p.client(t, "slow")
	slow.Heartbeat = 20 * time.Millisecond
	var out syncBuffer
	slow.Out = &out
	var contributions atomic.Int32
	slow.Contribute = func(in io.Reader, size int64, w io.Writer, report func(ceremony.Progress)) (ceremony.Receipt, error) {
		if contributions.Add(1) == 1 {
			select { // outlasts the turn, while quick takes the next
			case <-quickDone:
			case <-ctx.Done():
			}
		}
		return ceremony.ContributeWithProgress(in, size, w, report)
	}
	slowDone := make(chan error, 1)
	go func() {
		_, err := slow.Run(ctx)
		slowDone <- err
	}()
	waitFor(t, &out, "Your turn", slowDone)
	if _, err := p.client(t, "quick").Run(ctx); err != nil {
		t.Fatalf("quick: %v", err)
	}
	close(quickDone)
	if err := <-slowDone; err != nil {
		t.Fatalf("slow: %v\n%s", err, out.String())
	}
	if got := p.participants(t); !slices.Equal(got, []string{"quick", "slow"}) {
		t.Fatalf("transcript: %q, want quick's contribution, then slow's", got)
	}
}

// TestReportsProgress: a run reports how far its download, contribution and
// upload have got, each only ever moving forward and each reaching the end,
// so a page can show progress bars for all three.
func TestReportsProgress(t *testing.T) {
	p := newPhase(t, coordinator.Config{Auth: coordinator.AuthOpen})
	c := p.client(t, "alice")
	var events []Event
	c.Events = func(e Event) { events = append(events, e) }
	runAll(t, c)
	for _, stage := range []string{StageDownloading, StageContributing, StageUploading} {
		var last Event
		seen := false
		for _, e := range events {
			if e.Stage != stage || (e.Total == 0 && e.Fraction == 0) {
				continue
			}
			if seen && (e.Done < last.Done && e.Part == last.Part || e.Fraction < last.Fraction) {
				t.Fatalf("%s goes back: %+v after %+v", stage, e, last)
			}
			last, seen = e, true
		}
		switch {
		case !seen:
			t.Errorf("%s reported no progress", stage)
		case stage == StageContributing && last.Fraction != 1:
			t.Errorf("the contribution's progress ends at %v, want 1", last.Fraction)
		case stage != StageContributing && (last.Total == 0 || last.Done != last.Total):
			t.Errorf("%s's progress ends at %d of %d bytes", stage, last.Done, last.Total)
		}
	}
}

// TestStopsOnAClosedPhase: a client stops at once, with the reason, and the
// coordinator's notice when it gives one, when the phase is closed.
func TestStopsOnAClosedPhase(t *testing.T) {
	t.Run("with the coordinator's notice", func(t *testing.T) {
		p := newPhase(t, coordinator.Config{Auth: coordinator.AuthOpen, Notice: "Phase 2 opens on Monday"})
		p.srv.Close()
		_, err := p.client(t, "alice").Run(context.Background())
		if !errors.Is(err, ErrClosed) || !strings.Contains(err.Error(), "Phase 2 opens on Monday") {
			t.Fatalf("Run: %v, want %v with the notice", err, ErrClosed)
		}
	})
	t.Run("without one", func(t *testing.T) {
		p := newPhase(t, coordinator.Config{Auth: coordinator.AuthOpen})
		p.srv.Close()
		if _, err := p.client(t, "alice").Run(context.Background()); !errors.Is(err, ErrClosed) {
			t.Fatalf("Run: %v, want %v", err, ErrClosed)
		}
	})
}

// TestRefusesARecordOfAnotherContribution: a program whose upload the
// coordinator answers with another contribution than the one it made says
// so, rather than handing its participant a receipt for something else.
func TestRefusesARecordOfAnotherContribution(t *testing.T) {
	p := newPhase(t, coordinator.Config{Auth: coordinator.AuthOpen})
	real := *p.handler.Load()
	misrecording := http.Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/contribution" {
			real.ServeHTTP(w, r)
			return
		}
		rec := httptest.NewRecorder()
		real.ServeHTTP(rec, r)
		var reply coordinator.Reply
		if err := json.Unmarshal(rec.Body.Bytes(), &reply); err != nil {
			t.Error(err)
		}
		reply.SHA256 = strings.Repeat("0", 64)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(rec.Code)
		if err := json.NewEncoder(w).Encode(reply); err != nil {
			t.Error(err)
		}
	}))
	p.handler.Store(&misrecording)
	_, err := p.client(t, "alice").Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "the coordinator recorded contribution 1 sha256 "+strings.Repeat("0", 64)) {
		t.Fatalf("Run: %v, want the record refused", err)
	}
}

// TestRunRefusesAStateOtherThanAnnounced: the state a client contributes to
// is the one the coordinator announced, the latest of its public transcript.
func TestRunRefusesAStateOtherThanAnnounced(t *testing.T) {
	p := newPhase(t, coordinator.Config{Auth: coordinator.AuthOpen})
	real := *p.handler.Load()
	announced := strings.Repeat("ab", 32)
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/turn" {
			real.ServeHTTP(w, r)
			return
		}
		rec := httptest.NewRecorder()
		real.ServeHTTP(rec, r)
		var turn coordinator.Reply
		if err := json.Unmarshal(rec.Body.Bytes(), &turn); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		turn.SHA256 = announced
		if err := json.NewEncoder(w).Encode(turn); err != nil {
			t.Error(err)
		}
	}))
	defer fake.Close()
	c := p.client(t, "alice")
	c.URL = fake.URL
	_, err := c.Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "having announced "+announced) {
		t.Fatalf("Run: %v, want the announced sha256 refused", err)
	}
}

// waitFor waits until out shows text, failing if the client's Run ends first.
func waitFor(t *testing.T, out *syncBuffer, text string, done <-chan error) {
	t.Helper()
	waitForTimes(t, out, text, 1, done)
}

// waitForTimes waits until out shows text n times, failing if the client's
// Run ends first.
func waitForTimes(t *testing.T, out *syncBuffer, text string, n int, done <-chan error) {
	t.Helper()
	deadline := time.After(30 * time.Second)
	for strings.Count(out.String(), text) < n {
		select {
		case err := <-done:
			t.Fatalf("Run ended (%v) before showing %q %d times:\n%s", err, text, n, out.String())
		case <-deadline:
			t.Fatalf("Run never showed %q %d times:\n%s", text, n, out.String())
		case <-time.After(10 * time.Millisecond):
		}
	}
}

// do sends req and decodes its JSON reply into v.
func do(req *http.Request, v any) error {
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s", resp.Status)
	}
	return json.NewDecoder(resp.Body).Decode(v)
}

// syncBuffer is a bytes.Buffer safe to write from one goroutine and read from another.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// TestContributionIsOnTheStateHandedOver: a contribution the child made on
// other bytes than those the program read, and showed its participant, is
// not uploaded (the remediation review, §1).
func TestContributionIsOnTheStateHandedOver(t *testing.T) {
	p := newPhase(t, coordinator.Config{Auth: coordinator.AuthOpen})
	c := p.client(t, "alice")
	var out syncBuffer
	c.Out = &out
	c.Contribute = func(in io.Reader, size int64, w io.Writer, report func(ceremony.Progress)) (ceremony.Receipt, error) {
		r, err := ceremony.ContributeWithProgress(in, size, w, report)
		r.In[0] ^= 1 // as if it had contributed to another state
		return r, err
	}
	if _, err := c.Run(context.Background()); err == nil || !strings.Contains(err.Error(), "not the state of sha256") {
		t.Fatalf("a contribution on other bytes than those handed over: %v\n%s", err, out.String())
	}
	if strings.Contains(out.String(), "Uploading") {
		t.Fatalf("uploaded a contribution on other bytes than those handed over:\n%s", out.String())
	}
}
