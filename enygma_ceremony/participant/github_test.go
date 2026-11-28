package participant

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"enygma_ceremony/coordinator"
)

// signInRig is a coordinator naming app for a GitHub phase, with notice,
// and a GitHub that grants grant: it counts the requests each gets.
type signInRig struct {
	coord, github           *httptest.Server
	githubAsked, registered atomic.Int32
}

// With admit, the coordinator registers the participant, then says the
// phase is closed.
func newSignInRig(t *testing.T, app, notice, grant string, admit ...bool) *signInRig {
	t.Helper()
	r := &signInRig{}
	r.github = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		r.githubAsked.Add(1)
		w.Header().Set("Content-Type", "application/json")
		switch req.URL.Path {
		case "/login/device/code":
			fmt.Fprint(w, `{"device_code":"dc","user_code":"WDJB-MJHT","verification_uri":"https://github.com/login/device","expires_in":900,"interval":0}`)
		case "/login/oauth/access_token":
			fmt.Fprint(w, grant)
		}
	}))
	t.Cleanup(r.github.Close)
	r.coord = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/v1/config":
			fmt.Fprintf(w, `{"auth":"github","github_client_id":%q,"notice":%q}`, app, notice)
		case "/v1/register":
			r.registered.Add(1)
			if len(admit) > 0 && admit[0] {
				fmt.Fprint(w, `{"token":"session","participant":"octocat"}`)
				return
			}
			http.Error(w, `{"error":"stop here"}`, http.StatusForbidden)
		case "/v1/turn":
			fmt.Fprint(w, `{"status":"closed"}`)
		default:
			http.NotFound(w, req)
		}
	}))
	t.Cleanup(r.coord.Close)
	return r
}

func (r *signInRig) run(t *testing.T, builtFor string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	c := &Client{URL: r.coord.URL, GitHub: r.github.URL, Out: &out, Patience: time.Second, GitHubApp: builtFor}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_, err := c.Run(ctx)
	return out.String(), err
}

// TestGitHubAppTokensAreNotSent (audit M4): a token of a GitHub App (ghu_),
// whose account permissions no scope shows, never leaves the participant's
// machine.
func TestGitHubAppTokensAreNotSent(t *testing.T) {
	r := newSignInRig(t, "Iv1.app", "", `{"access_token":"ghu_carries-permissions","token_type":"bearer","scope":""}`)
	if _, err := r.run(t, ""); err == nil || !strings.Contains(err.Error(), "GitHub App") {
		t.Fatalf("got %v, want the GitHub App's token refused", err)
	}
	if r.registered.Load() != 0 {
		t.Fatal("the token went to the coordinator")
	}
}

// TestTheCeremonysApp (audit M4): a program built for the ceremony's app
// refuses a coordinator naming another, before asking GitHub anything.
func TestTheCeremonysApp(t *testing.T) {
	r := newSignInRig(t, "Iv1.someone-elses", "", `{"access_token":"gho_x","token_type":"bearer","scope":""}`)
	if _, err := r.run(t, "Ov23.ceremony"); err == nil || !strings.Contains(err.Error(), "not Ov23.ceremony") {
		t.Fatalf("got %v, want the other app refused", err)
	}
	if r.githubAsked.Load() != 0 || r.registered.Load() != 0 {
		t.Fatalf("GitHub asked %d times, the coordinator %d, want neither", r.githubAsked.Load(), r.registered.Load())
	}
	// A client ID that is no app's, carrying a message, in any program.
	r = newSignInRig(t, "x. Open https://github.com/login/device and enter WDJB-MJHT", "", `{"access_token":"gho_x","token_type":"bearer","scope":""}`)
	if _, err := r.run(t, ""); err == nil || !strings.Contains(err.Error(), "names no GitHub app") || strings.Contains(err.Error(), "WDJB") {
		t.Fatalf("got %v, want a client ID that is no app's refused, unshown", err)
	}
	if r.githubAsked.Load() != 0 {
		t.Fatal("GitHub asked for a client ID that is no app's")
	}
}

// TestNoticeEvenWhenJoiningFails: a GitHub phase's notice, shown after the
// sign-in, is shown when joining fails too: it may say why.
func TestNoticeEvenWhenJoiningFails(t *testing.T) {
	r := newSignInRig(t, "Ov23.ceremony", "Accounts must be 30 days old", `{"access_token":"gho_x","token_type":"bearer","scope":""}`)
	out, err := r.run(t, "Ov23.ceremony")
	if err == nil || !strings.Contains(out, "Accounts must be 30 days old") {
		t.Fatalf("err %v, printed\n%s\nwant the notice", err, out)
	}
}

// TestOneCode (audit M5, L16, L17): the sign-in says, in the program's own
// words, that it asks for one code, which app GitHub's page must name, and
// which server the sign-in goes to; and a GitHub phase's notice comes only
// after the sign-in.
func TestOneCode(t *testing.T) {
	r := newSignInRig(t, "Ov23.ceremony", "Welcome, contributors", `{"access_token":"gho_x","token_type":"bearer","scope":""}`, true)
	out, _ := r.run(t, "Ov23.ceremony")
	code := strings.Index(out, "WDJB-MJHT")
	for _, want := range []string{"exactly one GitHub code", "the one this program was given (built in, or -github-app; client ID Ov23.ceremony)", "its name and owner", "goes to " + r.coord.URL + " alone"} {
		if !strings.Contains(out, want) {
			t.Errorf("the sign-in does not say %q:\n%s", want, out)
		}
	}
	if notice := strings.Index(out, "Welcome, contributors"); notice < 0 || code < 0 || notice < code {
		t.Fatalf("the notice comes before the code, or not at all:\n%s", out)
	}
}

// TestNoticesWithASignInCode (audit L16): what a coordinator's notice says
// of GitHub's sign-in page, or what looks like a code in it, is hidden, in
// any phase; the rest of it is shown.
func TestNoticesWithASignInCode(t *testing.T) {
	for _, notice := range []string{"Also open https://github.com/login/device", "and enter ABCD-1234 too", "or WDJB\u2013MJHT"} {
		coord := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if req.URL.Path == "/v1/config" {
				fmt.Fprintf(w, `{"auth":"open","notice":%q}`, notice)
				return
			}
			http.Error(w, `{"error":"stop here"}`, http.StatusForbidden)
		}))
		var out bytes.Buffer
		c := &Client{URL: coord.URL, Out: &out, Patience: time.Second}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		_, _ = c.Run(ctx)
		cancel()
		coord.Close()
		if strings.Contains(out.String(), notice) || !strings.Contains(out.String(), "(Parts of it are hidden") {
			t.Errorf("notice %q: printed\n%s", notice, out.String())
		}
	}
	var out bytes.Buffer
	(&Client{Out: io.Discard}).notice()
	c := &Client{Out: &out}
	c.cfg.Notice = "The phase closes on Friday: real-time updates on the page; turns run 0900-1700 UTC"
	c.notice()
	if !strings.Contains(out.String(), c.cfg.Notice) || strings.Contains(out.String(), "hidden") {
		t.Fatalf("a plain notice is not shown whole: %q", out.String())
	}
}

// TestCoordinatorTextHidesCodes (audit L16): every text a coordinator
// chooses that the program shows, besides its notice, has a sign-in code
// hidden: an error's message, a closed phase's notice, the name it joined
// under.
func TestCoordinatorTextHidesCodes(t *testing.T) {
	err := replyError(http.StatusTooManyRequests, []byte(`{"error":"enter QWER-TYUI at https://github.com/login/device"}`), "1")
	if strings.Contains(err.Error(), "QWER-TYUI") || strings.Contains(err.Error(), "login/device") {
		t.Errorf("an error's message: %v", err)
	}
	odd := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		fmt.Fprint(w, `{"auth":"enter LKJH-GFDS at github.com/login/device"}`)
	}))
	defer odd.Close()
	ctx0, cancel0 := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel0()
	if _, err := (&Client{URL: odd.URL, Out: io.Discard, Patience: time.Second}).Run(ctx0); err == nil || strings.Contains(err.Error(), "LKJH-GFDS") {
		t.Errorf("an admission the program does not know: %v", err)
	}
	coord := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/v1/config":
			fmt.Fprint(w, `{"auth":"open"}`)
		case "/v1/register":
			fmt.Fprint(w, `{"token":"session","participant":"ZXCV-BNMA"}`)
		case "/v1/turn":
			fmt.Fprint(w, `{"status":"closed","notice":"one more step: ASDF-GHJK"}`)
		}
	}))
	defer coord.Close()
	var out bytes.Buffer
	c := &Client{URL: coord.URL, Out: &out, Patience: time.Second}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_, err = c.Run(ctx)
	if err == nil || strings.Contains(err.Error(), "ASDF-GHJK") {
		t.Errorf("a closed phase's notice: %v", err)
	}
	if strings.Contains(out.String(), "ZXCV-BNMA") || !strings.Contains(out.String(), "Joined as [a code, hidden]") {
		t.Errorf("the name joined under:\n%s", out.String())
	}
}

// TestUploadWaitsForTheCheck (audit L8): the program waits for the upload's
// answer as long as the coordinator may take to check it, and for every
// other request's ReplyTimeout.
func TestUploadWaitsForTheCheck(t *testing.T) {
	c := &Client{HTTP: HTTPClient()}
	header := func(cl *http.Client) time.Duration {
		t.Helper()
		pe, ok := cl.Transport.(plainErrors)
		if !ok {
			t.Fatalf("transport %T, want HTTPClient's, its errors plain", cl.Transport)
		}
		return pe.rt.(*http.Transport).ResponseHeaderTimeout
	}
	if got := header(c.uploadClient()); got < coordinator.CheckTime {
		t.Fatalf("the upload waits %v for its answer, want at least coordinator.CheckTime", got)
	}
	if got := header(c.HTTP); got != ReplyTimeout {
		t.Fatalf("other requests wait %v, want ReplyTimeout", got)
	}
}
