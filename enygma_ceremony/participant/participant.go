// Package participant takes a participant through a coordinated phase from
// their own machine, with nothing for them to do but start it:
//
//  1. it asks the coordinator how to join, and joins: registers itself, or
//     in a GitHub phase signs in on GitHub's device flow first;
//  2. it queues, and waits for its turn;
//  3. on its turn it downloads the latest state, contributes the machine's
//     randomness (ceremony.Contribute, which draws it from the operating
//     system and keeps no copy), and uploads the result.
//
// It rides out what a long wait brings: a coordinator restarted (it joins
// again), unreachable for a while (it retries), or full for its network
// address (it waits for a place). The randomness never leaves the process;
// what leaves is the contribution, which is public.
package participant

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"enygma_ceremony/ceremony"
	"enygma_ceremony/coordinator"
	"enygma_ceremony/internal/termsafe"
	"enygma_ceremony/transcript"
)

var (
	// ErrClosed is a phase that closed before the participant's turn.
	ErrClosed = errors.New("the phase is closed: it takes no more contributions")
	// ErrUnauthorized is a token the coordinator does not know.
	ErrUnauthorized = errors.New("the coordinator does not know this participant")
	// errTurnLost is a turn that ended before the upload was in.
	errTurnLost = errors.New("turn lost")
)

// minPoll is the least time between asks for a turn, whatever the
// coordinator says, so a misconfigured one is not asked in a tight loop.
const minPoll = 10 * time.Millisecond

// The steps of a run (Event.Stage).
const (
	StageSignIn       = "signin"       // sign in with GitHub: open Event.CodeURL, enter Event.Code
	StageJoined       = "joined"       // admitted, as Event.Name
	StageFull         = "full"         // waiting for a place: Event.Message says why
	StageQueued       = "queued"       // queued at Event.Position, about Event.Wait seconds from the turn
	StageTurn         = "turn"         // the turn, on top of state Event.Index, its upload to start by Event.Deadline
	StageDownloading  = "downloading"  // downloading the latest state: Event.Done of Event.Total bytes
	StageContributing = "contributing" // adding this machine's randomness: Event.Fraction done (see Event.Part)
	StageUploading    = "uploading"    // uploading: Event.Done of Event.Total bytes sent; once all are, the coordinator checks them
	StageDone         = "done"         // contribution Event.Index, sha256 Event.SHA256, is in the transcript
)

// Event is one step of a run.
type Event struct {
	Stage    string    `json:"stage"`
	Name     string    `json:"name,omitzero"`
	Message  string    `json:"message,omitzero"`
	Position int       `json:"position,omitzero"`
	Draw     int       `json:"draw,omitzero"` // StageQueued: how many networks, yours among them, the next turn is drawn among (zero: networks served fewer come first)
	Wait     float64   `json:"wait,omitzero"`
	Code     string    `json:"code,omitzero"`
	CodeURL  string    `json:"code_url,omitzero"`
	Index    uint32    `json:"index,omitzero"`
	Deadline time.Time `json:"deadline,omitzero"`
	SHA256   string    `json:"sha256,omitzero"`
	Already  bool      `json:"already,omitzero"` // StageDone: contributed before this run
	// Done and Total are bytes: downloaded (StageDownloading), read or
	// written (StageContributing), or sent (StageUploading).
	Done  int64 `json:"done,omitzero"`
	Total int64 `json:"total,omitzero"`
	// Part is the part of the contribution under way (ceremony.PartReading,
	// PartRandomizing or PartWriting), and Fraction how much of the whole
	// contribution is done. While randomizing, which reports no progress of
	// its own, the contribution should reach Until in about Estimate seconds.
	Part     string  `json:"part,omitzero"`
	Fraction float64 `json:"fraction,omitzero"`
	Until    float64 `json:"until,omitzero"`
	Estimate float64 `json:"estimate,omitzero"`
	// Session is the token the coordinator knows this participant by
	// (StageTurn), for a program sending heartbeats itself.
	Session string `json:"session,omitzero"`
}

// event reports e, when someone listens.
func (c *Client) event(e Event) {
	if c.Events != nil {
		c.Events(e)
	}
}

// Client is one participant's side of a phase.
type Client struct {
	URL  string // the coordinator, e.g. https://ceremony.example.org
	Name string // the name the transcript shows; anonymous when empty (a GitHub phase shows the login)
	HTTP *http.Client
	// Out receives progress for the participant to read.
	Out io.Writer
	// Patience is how long to keep retrying while the coordinator cannot
	// be reached; 10 minutes when zero.
	Patience time.Duration
	// GitHub is GitHub's site, for signing in (https://github.com when empty).
	GitHub string
	// AskName, when set, asks the participant for Name if an open phase
	// would otherwise show them as anonymous.
	AskName func() string
	// Events, when set, receives each step of the run, for a program that
	// shows progress its own way.
	Events func(Event)
	// Heartbeat is how often to tell the coordinator, during the turn, that
	// this participant is still at it; 10 seconds when zero. Negative sends
	// none, for a program that sends them itself.
	Heartbeat time.Duration
	// Contribute adds this machine's randomness to a state, as
	// ceremony.ContributeWithProgress does, which it is when nil. The
	// ceremony program runs it in a short-lived child process instead, so
	// that the randomness never lives in the process that keeps running.
	Contribute func(in io.Reader, size int64, out io.Writer, report func(ceremony.Progress)) (ceremony.Receipt, error)
	// Mine is the sha256, in hex, of a contribution this participant made in
	// an earlier run. The coordinator's word that this participant has
	// contributed already is taken only for a contribution this run made, or
	// for Mine: a coordinator could otherwise hand them someone else's.
	Mine string
	// MaxState is the most to download as one state; ceremony.DefaultMaxState
	// when zero. A coordinator sending more is refused before it is decoded.
	MaxState int64
	// MaxBytes bounds the total history downloaded to authenticate a Phase 2
	// turn. Zero uses transcript.DefaultMaxBytes.
	MaxBytes int64
	// GitHubApp is the client ID of the ceremony's GitHub OAuth app, as the
	// release was built with it: a coordinator naming another for a GitHub
	// phase is refused before anything is asked of GitHub (audit M4). Empty
	// checks nothing, and the sign-in says to check the app's name.
	GitHubApp string
	// SignKey is the public half of the key the coordinator signs its
	// acceptances with, as announced and as the release was built with it
	// (ADR 0009): a coordinator naming another is refused before anything is
	// uploaded, and an acceptance not signed with it is not taken. Nil checks
	// nothing.
	SignKey ed25519.PublicKey
	// SRS, when not nil, is the sha256 of the SRS announced for the Phase 2
	// this participant joins: a state handed over that is not a Phase 2 on
	// it is refused before any randomness is drawn (audit H1). Nil checks
	// nothing, and the program prints what it contributes to, to compare.
	SRS *[32]byte
	// Phase2SRS, when not nil, is the SRS any Phase 2 handed over must be on:
	// the one the program pins, Hermez's import (ADR 0010), when no SRS was
	// announced to it. A Phase 1, a rehearsal's alone, passes it.
	Phase2SRS *[32]byte
	// Phase2Start authenticates a production Phase 2 by its state-0 digest
	// and the cryptographic updates through the exact bytes offered.
	Phase2Start *[32]byte
	// Round, when not zero, is the drand round announced for the phase: a
	// coordinator signing for another round is refused before anything is
	// uploaded, and an acceptance of another is not taken, as it is of
	// another run of the phase (ADR 0009; the second review, H2 and C12).
	// Zero checks nothing, and the program prints the round to compare.
	Round uint64

	githubAPI   string      // test override for GitHub's /user endpoint
	account     attribution // independently read from GitHub for githubToken
	registered  attribution // public attribution for the current registration
	cfg         coordinator.ClientConfig
	prefix      *ceremony.Phase2Prefix
	prefixBytes int64
	made        []made                                     // every contribution this run made, uploaded or not
	refused     [][32]byte                                 // those of made the coordinator refused outright (unheard)
	session     string                                     // the token the coordinator knows this participant by
	githubToken string                                     // a GitHub phase: kept in memory, to join again after a coordinator restart
	lastWaiting string                                     // the line last printed while queued (waiting)
	lastPlace   [2]int                                     // the Position and Draw last sent as a StageQueued event (waiting)
	pause       func(context.Context, time.Duration) error // the waits between tries: sleep, unless a test sets it
	nameAsked   bool                                       // AskName has been asked, its answer in Name (join)
}

// made is a contribution this run made, with the phase of the state it was
// made on (transcript.Phase), as this program read it from the bytes it
// handed over: the child that contributes says nothing of a Phase 2's names
// (audit I15).
type made struct {
	ceremony.Receipt
	phase      string
	registered attribution // registration under which this contribution was made
}

type attribution struct {
	name string
	id   string
}

// matches checks the fields this run can establish. A previous run's
// display name and open registration ID cannot be recovered from its hash.
func (a attribution) matches(name, id string) bool {
	return (a.name == "" || a.name == name) && (a.id == "" || a.id == id)
}

// Result is the participant's contribution, as the coordinator recorded it.
type Result struct {
	Index   uint32   // its place in the transcript
	SHA256  [32]byte // the sha256 the participant publishes
	Prev    [32]byte // the state it built on; zero when Already
	Already bool     // contributed before: in an earlier run, or before a restart
	// Confirmed is the coordinator's transcript read back holding it. A
	// contribution the coordinator accepted is not always confirmed: it may
	// stop, at the close, before the program reads its transcript back.
	Confirmed bool
	// Of is the contribution as its child described it: its kind, its
	// domain for a Phase 1, the SRS it builds on for a Phase 2 (no names);
	// zero when Already.
	Of ceremony.Info
}

// Run joins, waits, contributes and uploads, and returns the contribution.
// It returns early with ErrClosed if the phase closes first.
func (c *Client) Run(ctx context.Context) (Result, error) {
	if c.HTTP == nil {
		c.HTTP = HTTPClient()
	}
	if c.Out == nil {
		c.Out = io.Discard
	}
	if c.Patience == 0 {
		c.Patience = 10 * time.Minute
	}
	if c.GitHub == "" {
		c.GitHub = "https://github.com"
	}
	if err := c.checkURL(); err != nil {
		return Result{}, err
	}
	if err := c.patiently(ctx, func() error { return c.call(ctx, http.MethodGet, "/v1/config", nil, &c.cfg) }); err != nil {
		return Result{}, err
	}
	if want := hex.EncodeToString(c.SignKey); c.SignKey != nil && c.cfg.SignKey != want {
		signs := "signs nothing"
		if c.cfg.SignKey != "" {
			signs = "signs with the key " + printable(c.cfg.SignKey)
		}
		return Result{}, fmt.Errorf("the coordinator %s, not with %s, the key announced, which this program was built for: "+
			"is it the coordinator announced? Stopping, with nothing sent (ADR 0009)", signs, want)
	}
	if c.Round != 0 && c.cfg.DrandRound == 0 {
		return Result{}, fmt.Errorf("the coordinator does not say which drand round it signs for (a build from before it said so), so this "+
			"program cannot hold it to %d, the round announced: run it without -drand, and compare the round it prints with the announcement. "+
			"Stopping, with nothing sent", c.Round)
	}
	if c.Round != 0 && c.cfg.DrandRound != c.Round {
		return Result{}, fmt.Errorf("the coordinator signs for drand round %d, not %d, the round announced: it runs another run of the phase "+
			"than the one announced. Stopping, with nothing sent (ADR 0009)", c.cfg.DrandRound, c.Round)
	}
	// A GitHub phase's notice comes after the sign-in, never beside its
	// code, where a second code would look like the program's own (audit
	// L16).
	if c.cfg.Auth != coordinator.AuthGitHub {
		c.notice()
	}
	if c.Heartbeat == 0 && c.cfg.Heartbeat > 0 {
		// As often as the coordinator asks, within bounds (audit R-059).
		c.Heartbeat = min(max(time.Duration(c.cfg.Heartbeat*float64(time.Second)), 10*time.Millisecond), time.Minute)
	}
	var stopPrefetch func() error
	if c.Phase2Start != nil {
		if c.MaxBytes < 0 {
			return Result{}, fmt.Errorf("the Phase 2 history's byte limit must be positive")
		}
		c.prefix = ceremony.NewPhase2Prefix(*c.Phase2Start)
		c.prefixBytes = c.MaxBytes
		if c.prefixBytes == 0 {
			c.prefixBytes = transcript.DefaultMaxBytes
		}
		defer func() {
			if stopPrefetch != nil {
				_ = stopPrefetch() // leaving early: the error returned already says why
			}
			c.prefix = nil
		}()
		if err := c.prefetchPhase2(ctx); err != nil {
			return Result{}, err
		}
	}
	err := c.join(ctx)
	if c.cfg.Auth == coordinator.AuthGitHub {
		c.notice() // after the sign-in, whatever came of it
	}
	if err != nil {
		return Result{}, err
	}
	// rejoined counts the times the coordinator forgot this participant
	// since it last queued them, so one that forgets them at once each time
	// is given up on, rather than joined again for ever.
	full, rejoined, turns, goes := false, 0, 0, 0
	lastTurn := "" // the state the last turn built on: a go on it again is that turn, asked again
	rejoin := func(why string) error {
		fmt.Fprintf(c.Out, "%s; joining again.\n", why)
		c.lastWaiting, c.lastPlace, rejoined = "", [2]int{}, rejoined+1
		return c.join(ctx)
	}
	for {
		var r coordinator.Reply
		err := c.patiently(ctx, func() error { return c.call(ctx, http.MethodPost, "/v1/turn", nil, &r) })
		var h *httpError
		switch {
		case errors.Is(err, ErrUnauthorized) && rejoined < 3:
			// The coordinator restarted, or forgot a registration unused for long.
			lastTurn = ""
			if err := rejoin("The coordinator no longer knows this session"); err != nil {
				return Result{}, err
			}
			continue
		case errors.As(err, &h) && h.code == http.StatusTooManyRequests:
			if !full {
				fmt.Fprintf(c.Out, "Waiting for a place in the queue: %s\n", h.msg)
				c.event(Event{Stage: StageFull, Message: h.msg})
				full = true
				c.lastWaiting, c.lastPlace = "", [2]int{} // queued again, it says where
			}
			if err := c.wait(ctx, h.retryAfter); err != nil {
				return Result{}, err
			}
			continue
		case err != nil:
			return Result{}, err
		}
		full = false
		switch r.Status {
		case coordinator.Done:
			return c.done(ctx, r)
		case coordinator.MissedCutoff:
			c.unheard()
			return Result{}, ErrMissedCutoff
		case coordinator.Closed:
			c.unheard()
			if r.Notice != "" {
				return Result{}, fmt.Errorf("%w (%s)", ErrClosed, fromCoordinator(r.Notice))
			}
			return Result{}, ErrClosed
		case coordinator.Queued:
			rejoined, lastTurn = 0, "" // queued again, the next go is another turn
			c.waiting(r)
			if c.prefix != nil && stopPrefetch == nil {
				stopPrefetch = c.followPhase2WhileQueued(ctx)
			}
			if err := c.wait(ctx, pollFor(r.Poll)); err != nil {
				return Result{}, err
			}
		case coordinator.Go:
			if stopPrefetch != nil {
				err := stopPrefetch()
				stopPrefetch = nil
				if err != nil {
					return Result{}, err
				}
			}
			// A coordinator can hand out turn after turn, each a download
			// and a contribution: a run takes only so many turns, and so
			// many goes in all, a turn asked again after a dropped network
			// among them (audit L9). Its contributions not acknowledged
			// are shown first, as at a close.
			if goes++; goes > maxGoes {
				c.unheard()
				return Result{}, fmt.Errorf("the coordinator has said it was this program's turn more than %d times without saying it took a contribution "+
					"(a turn lost to a slow machine or network counts too): stopping", maxGoes)
			}
			if key := fmt.Sprint(r.Index, r.SHA256); key != lastTurn {
				lastTurn = key
				if turns++; turns > maxTurns {
					c.unheard()
					return Result{}, fmt.Errorf("the coordinator has given this program more than %d turns without saying it took a contribution "+
						"(a turn lost to a slow machine or network counts too): stopping", maxTurns)
				}
			}
			// Queued again, on whatever route, it says where it is again.
			c.lastWaiting, c.lastPlace = "", [2]int{}
			res, err := c.contribute(ctx, r)
			switch {
			case errors.Is(err, errTurnLost):
				lastTurn = "" // a turn given after this one is another, on the same state or not
				fmt.Fprintln(c.Out, "Your turn ended before your contribution was in; queueing again.")
				if err := c.wait(ctx, lostTurnWait); err != nil { // not straight back for another
					return Result{}, err
				}
				continue
			case errors.Is(err, ErrUnauthorized) && rejoined < 3:
				// The coordinator restarted during the turn, forgetting the
				// turn and the contribution under way: queue for another.
				lastTurn = ""
				if err := rejoin("The coordinator restarted during your turn, or forgot this program's registration for room"); err != nil {
					return Result{}, err
				}
				continue
			case err != nil && unreachable(ctx, err):
				// Still this participant's turn until its deadline, or the
				// upload went in: asking again says which.
				c.retrying("Lost the coordinator during your turn", err, "asking again")
				if err := c.wait(ctx, 5*time.Second); err != nil {
					return Result{}, err
				}
				continue
			}
			return res, err
		default:
			return Result{}, fmt.Errorf("the coordinator answered %q", fromCoordinator(r.Status))
		}
	}
}

// checkURL makes c.URL a coordinator's address: https:// when it names no
// scheme, as a participant may type it. An address that is no web address
// fails at once, rather than as a coordinator unreachable for c.Patience;
// so does plain http, but to this machine (audit R-055): over it, anyone in
// between could read the session and GitHub tokens, and change what the
// coordinator says.
func (c *Client) checkURL() error {
	if c.URL != "" && !strings.Contains(c.URL, "://") {
		c.URL = "https://" + c.URL
	}
	u, err := url.Parse(c.URL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return fmt.Errorf("%q is not a coordinator's address, such as https://ceremony.example.org", c.URL)
	}
	if u.Scheme == "http" && !loopback(u.Hostname()) {
		return fmt.Errorf("%q is plain http: a coordinator is reached over https (plain http only for one on this machine)", c.URL)
	}
	return nil
}

// loopback reports whether host is this machine.
func loopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// ReplyTimeout is how long a coordinator may take to start answering a
// request; the upload, which it answers once it has checked it, has
// coordinator.CheckTime and a minute more (uploadClient).
const ReplyTimeout = 5 * time.Minute

// uploadClient is c.HTTP for the upload: the coordinator answers it once it
// has checked the contribution, which it may take coordinator.CheckTime to
// do, so the answer's headers are waited for that long and a minute more,
// where every other request waits ReplyTimeout (audit L8).
func (c *Client) uploadClient() *http.Client {
	rt, wrapped := c.HTTP.Transport, false
	if pe, ok := rt.(plainErrors); ok { // HTTPClient's
		rt, wrapped = pe.rt, true
	}
	t, ok := rt.(*http.Transport)
	if !ok || t.ResponseHeaderTimeout == 0 || t.ResponseHeaderTimeout >= coordinator.CheckTime+time.Minute {
		return c.HTTP
	}
	t = t.Clone()
	t.ResponseHeaderTimeout = coordinator.CheckTime + time.Minute
	longer := *c.HTTP
	longer.Transport = t
	if wrapped {
		longer.Transport = plainErrors{t}
	}
	return &longer
}

// HTTPClient is the HTTP client for a coordinator, as the ceremony program
// uses it:
//   - it follows no redirect (audit R-056): the protocol has none, and one
//     could carry the session or GitHub token elsewhere, or to plain http;
//   - it gives up on a reply whose headers do not come within ReplyTimeout
//     (R-057), so a coordinator that takes a connection and says nothing
//     cannot hang the program. A body, such as a state, takes as long as it
//     takes.
//   - its errors carry no words that whoever answered chose (audit M1): a
//     certificate that does not verify, whose names its maker chose, is
//     errCertificate, which trying again does not get past; a proxy that
//     refuses the connection is errProxy, with its status code but not its
//     reason phrase.
func HTTPClient() *http.Client {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.ResponseHeaderTimeout = ReplyTimeout
	t.OnProxyConnectResponse = func(_ context.Context, proxy *url.URL, _ *http.Request, resp *http.Response) error {
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("%w: %s answered %d", errProxy, proxy.Redacted(), resp.StatusCode)
		}
		return nil
	}
	return &http.Client{
		Transport: plainErrors{t},
		CheckRedirect: func(req *http.Request, _ []*http.Request) error {
			return fmt.Errorf("%w to %s://%s", errRedirected, req.URL.Scheme, req.URL.Host)
		},
	}
}

// errRedirected is a coordinator redirecting a request: not something trying
// again gets past.
var errRedirected = errors.New("a coordinator never redirects, and this one redirected")

// errCertificate is a TLS certificate that does not verify for the address
// asked: the server is not the one the address names, or something on the
// network answered in its place. Not something trying again gets past.
var errCertificate = errors.New("the TLS certificate presented does not verify for this address: it is not the server's own, or something on your network answered in its place")

// errProxy is the proxy this machine sends its connections through refusing
// to connect to the server.
var errProxy = errors.New("your network's proxy refused to connect")

// plainErrors is a transport whose failed TLS verification is errCertificate,
// naming the host asked for, and not the certificate's own text.
type plainErrors struct{ rt http.RoundTripper }

func (p plainErrors) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := p.rt.RoundTrip(req)
	if v := (*tls.CertificateVerificationError)(nil); errors.As(err, &v) {
		return nil, fmt.Errorf("%w (%s)", errCertificate, req.URL.Host)
	}
	return resp, err
}

// callTimeout bounds one of the small JSON exchanges with a coordinator.
const callTimeout = 30 * time.Second

// maxPoll and maxRetryAfter bound how long a coordinator can tell this
// program to wait before asking again (audit R-054): maxRetryAfter as long
// as the coordinator ever says, GitHub's longest hold (an hour), so a
// program does not come back sooner and spend a lookup for nothing (the
// remediation review, other table).
const (
	maxPoll       = 5 * time.Minute
	maxRetryAfter = time.Hour
)

// pollFor is how long to wait before asking again, as a coordinator asks:
// seconds, within minPoll and maxPoll.
func pollFor(seconds float64) time.Duration {
	if !(seconds > 0) { // also NaN
		return minPoll
	}
	if seconds >= maxPoll.Seconds() {
		return maxPoll
	}
	return max(time.Duration(seconds*float64(time.Second)), minPoll)
}

// waiting tells the participant where they are in the queue.
func (c *Client) waiting(r coordinator.Reply) {
	ahead := "you are next"
	if r.Position > 1 {
		ahead = fmt.Sprintf("%d ahead of you", r.Position-1)
	}
	if r.Draw > 1 {
		// Turns go first to the networks given fewest, drawn at random
		// among them (the coordinator's draw): no order is fixed among
		// them, and within one, it is the order queued.
		ahead = fmt.Sprintf("the next turn goes to one of %d networks, yours among them, drawn at random (within one, in the order queued)", r.Draw)
	}
	if r.Wait >= 60 && r.Wait <= 30*24*3600 { // an estimate past a month says nothing, and would overflow
		ahead += fmt.Sprintf(", about %s", (time.Duration(r.Wait) * time.Second).Round(time.Minute))
	}
	if line := fmt.Sprintf("Waiting for your turn: %s. Leave this running.\n", ahead); line != c.lastWaiting {
		// Said again only when it changes: in a large queue, who is drawn
		// among changes as programs come and go.
		fmt.Fprint(c.Out, line)
		c.lastWaiting = line
	}
	if place := [2]int{r.Position, r.Draw}; place != c.lastPlace {
		c.lastPlace = place
		c.event(Event{Stage: StageQueued, Position: r.Position, Draw: r.Draw, Wait: r.Wait})
	}
}

// notice shows the coordinator's notice, as fromCoordinator shows it, and
// says so when parts of it are hidden.
func (c *Client) notice() {
	if c.cfg.Notice == "" {
		return
	}
	shown := fromCoordinator(c.cfg.Notice)
	fmt.Fprintf(c.Out, "Notice from the coordinator: %s\n", shown)
	if shown != printable(c.cfg.Notice) {
		fmt.Fprintln(c.Out, "(Parts of it are hidden: they name a GitHub sign-in page or code, and this program takes none from a coordinator.)")
	}
}

// fromCoordinator is text a coordinator chose (a notice, an error, a name),
// as the program shows it: printable, with what names GitHub's sign-in page,
// or looks like a sign-in code, hidden. This program takes no code from a
// coordinator, and a coordinator could start a sign-in of its own, for an
// app with access to the participant's repositories, and ask for that code
// too (audit L16, M5). It is a filter, so best-effort: a code written some
// other way passes.
func fromCoordinator(s string) string {
	s = devicePage.ReplaceAllString(printable(s), "[a GitHub sign-in page, hidden]")
	return deviceCode.ReplaceAllStringFunc(s, func(m string) string {
		if strings.IndexFunc(m, unicode.IsLetter) < 0 {
			return m // digits alone: a time or a year range, not a code
		}
		return "[a code, hidden]"
	})
}

// clientID matches a GitHub OAuth app's client ID.
var clientID = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

// devicePage matches GitHub's device sign-in page, with or without its
// scheme and host.
var devicePage = regexp.MustCompile(`(?i)(https?://)?(www\.)?(github\.com/)?login/device\S*`)

// deviceCode matches what looks like a GitHub device-flow code: two
// groups of four capitals or digits, joined by a dash of any kind
// (WDJB-MJHT); fromCoordinator hides those holding a letter. Ordinary
// words, in lower case, do not match; nor does a code written in lower
// case, or without its dash.
var deviceCode = regexp.MustCompile(`\b[A-Z0-9]{4}[-\x{2010}\x{2011}\x{2013}\x{2014}\x{2212}][A-Z0-9]{4}\b`)

// join gets the session token the coordinator will know this participant by.
func (c *Client) join(ctx context.Context) error {
	switch c.cfg.Auth {
	case coordinator.AuthOpen:
		// Asked once a run: a rejoin, after the coordinator restarted, uses
		// the answer given, an empty one too, rather than stop at a prompt
		// nobody is watching (audit L7).
		if c.Name == "" && c.AskName != nil && !c.nameAsked {
			c.Name, c.nameAsked = c.AskName(), true
		}
		name, err := coordinator.OpenName(c.Name)
		if err != nil {
			return err
		}
		return c.register(ctx, coordinator.Registration{Name: name}, attribution{name: name})
	case coordinator.AuthGitHub:
		// A client ID is letters, digits, dots, dashes and underscores: one
		// that is anything else is no app's, and could carry a message.
		if !clientID.MatchString(c.cfg.GitHubClientID) {
			return errors.New("the coordinator names no GitHub app a sign-in could be for: stopping, with nothing asked of GitHub")
		}
		if c.GitHubApp != "" && c.cfg.GitHubClientID != c.GitHubApp {
			return fmt.Errorf("the coordinator signs in with the GitHub app %s, not %s, the ceremony's, this program was built for: "+
				"stopping, with nothing asked of GitHub (audit M4)", printable(c.cfg.GitHubClientID), printable(c.GitHubApp))
		}
		if c.githubToken == "" {
			token, err := c.githubSignIn(ctx, c.cfg.GitHubClientID)
			if err != nil {
				return err
			}
			account, err := c.githubIdentity(ctx, token)
			if err != nil {
				return fmt.Errorf("checking your account with GitHub before registration: %w", err)
			}
			c.githubToken, c.account = token, account
		}
		return c.register(ctx, coordinator.Registration{GitHubToken: c.githubToken}, c.account)
	}
	return fmt.Errorf("the coordinator admits participants by %q, which this program does not know: is it out of date?", fromCoordinator(string(c.cfg.Auth)))
}

// register registers with the coordinator, waiting while it takes no more
// registrations from this network address.
func (c *Client) register(ctx context.Context, reg coordinator.Registration, want attribution) error {
	body, err := json.Marshal(reg)
	if err != nil {
		return err
	}
	for {
		var s coordinator.Session
		err := c.patiently(ctx, func() error {
			return c.call(ctx, http.MethodPost, "/v1/register", bytes.NewReader(body), &s)
		})
		var h *httpError
		if errors.As(err, &h) && h.code == http.StatusTooManyRequests {
			fmt.Fprintf(c.Out, "The coordinator takes no more registrations from your network address for now (%s); waiting.\n", h.msg)
			if err := c.wait(ctx, h.retryAfter); err != nil {
				return err
			}
			continue
		}
		if err != nil {
			return fmt.Errorf("joining: %w", err)
		}
		if !want.matches(s.Participant, s.Identity) {
			return errors.New("the coordinator registered a different participant name or account")
		}
		if c.cfg.Auth == coordinator.AuthOpen {
			handle, open := strings.CutPrefix(s.Identity, "open:")
			if !open || handle == "" || len(s.Identity) > transcript.MaxIdentity {
				return errors.New("the coordinator supplied no valid public open registration identity")
			}
		}
		c.registered = attribution{name: s.Participant, id: s.Identity}
		c.session = s.Token
		name := fromCoordinator(s.Participant)
		fmt.Fprintf(c.Out, "Joined as %s.\n", name)
		c.event(Event{Stage: StageJoined, Name: name})
		return nil
	}
}

// patiently runs try until it succeeds, fails in a way trying again cannot
// fix, or the coordinator has been unreachable for longer than c.Patience.
// A 503 saying when to try again is waited out as told, and counts not as
// unreachable but against toldPatience times c.Patience of its own.
func (c *Client) patiently(ctx context.Context, try func() error) error {
	var failingSince, toldSince time.Time
	for {
		err := try()
		if err == nil || !unreachable(ctx, err) {
			return err
		}
		// A coordinator saying when to try again (a 503 with Retry-After,
		// GitHub holding it back) has answered: waiting as told is not
		// patience running out (audit M6).
		if h := (*httpError)(nil); errors.As(err, &h) && h.code == http.StatusServiceUnavailable && h.toldWhen {
			if toldSince.IsZero() {
				toldSince = time.Now()
			}
			// A wait as told is bounded too, if far more loosely: a 503
			// that never ends is no coordinator to wait for.
			if time.Since(toldSince) > toldPatience*c.Patience {
				return fmt.Errorf("the coordinator has asked to wait for over %s: %w", toldPatience*c.Patience, err)
			}
			c.retrying("The coordinator asks to wait", err, "trying again when it says")
			// No longer than the patience left for waiting as told: the last
			// wait would otherwise run up to maxRetryAfter past it (the second
			// review, other table: M6).
			left := toldPatience*c.Patience - time.Since(toldSince)
			if err := c.wait(ctx, max(min(retryWait(err), left), time.Second)); err != nil {
				return err
			}
			failingSince = time.Time{}
			continue
		}
		if failingSince.IsZero() {
			failingSince = time.Now()
		}
		if time.Since(failingSince) > c.Patience {
			return fmt.Errorf("the coordinator has not answered for %s: %w", c.Patience, err)
		}
		c.retrying("Cannot reach the coordinator", err, "trying again")
		// A Retry-After is waited out, but no longer than Patience has
		// left: the last try comes before it runs out, not after.
		if err := c.wait(ctx, min(retryWait(err), max(c.Patience-time.Since(failingSince), time.Second))); err != nil {
			return err
		}
	}
}

// maxTurns is how many turns a run takes, each a download and a
// contribution, before it stops: an honest coordinator gives one, and
// another or two after a turn lost to a network or a slow machine; more is
// a coordinator spending the participant's time, each turn new randomness
// drawn for it (audit L9). maxGoes is how many times in
// all a coordinator may say it is the run's turn, the same turn asked again
// after a dropped network or a proxy's timeout among them, each again a
// download and a contribution. lostTurnWait is how long the run waits
// after a turn lost before asking again.
const (
	maxTurns     = 5
	maxGoes      = 20
	lostTurnWait = 7 * time.Second
)

// toldPatience is how many times Patience the program waits as a
// coordinator tells it to (a 503 with Retry-After) before giving up.
const toldPatience = 12

// wait waits d: every wait between tries, in Run, register and patiently,
// goes through it, so a test can make them short.
func (c *Client) wait(ctx context.Context, d time.Duration) error {
	if c.pause != nil {
		return c.pause(ctx, d)
	}
	return sleep(ctx, d)
}

// retryWait is how long to wait before trying again what failed with err:
// 5 s, or as long as the coordinator said (Retry-After, at most
// maxRetryAfter), when longer: a coordinator holding back GitHub sign-ins
// says when (audit M6).
func retryWait(err error) time.Duration {
	wait := 5 * time.Second
	if h := (*httpError)(nil); errors.As(err, &h) && h.retryAfter > wait {
		wait = h.retryAfter
	}
	return wait
}

// retrying tells the participant that what failed with err is being tried
// again. The error is one short line (termsafe.Short): it may carry the
// words of whatever answered, which must not draw a line of this program's
// own, such as a receipt (audit M1).
func (c *Client) retrying(what string, err error, next string) {
	fmt.Fprintf(c.Out, "%s (%s); %s.\n", what, termsafe.Short(err.Error(), 300), next)
}

// contribute takes a turn: downloads the state, contributes, uploads, all
// in memory, telling the coordinator throughout that it is still at it.
func (c *Client) contribute(ctx context.Context, turn coordinator.Reply) (Result, error) {
	fmt.Fprintf(c.Out, "Your turn: contributing on top of state %d.\n", turn.Index)
	c.event(Event{Stage: StageTurn, Index: turn.Index, Deadline: turn.Deadline, Session: c.session})
	want, err := parseHash(turn.SHA256)
	if err != nil {
		return Result{}, err
	}
	defer c.keepTurn(ctx)()

	fmt.Fprintln(c.Out, "Downloading the latest state.")
	c.event(Event{Stage: StageDownloading})
	state, err := c.download(ctx, want)
	if err != nil {
		return Result{}, err
	}
	// What the state is, read here from the bytes handed to the child: the
	// child's receipt names no Phase 2's protocol or circuits (audit I15),
	// and a signed acceptance names them all (ADR 0009).
	info, err := ceremony.Describe(bytes.NewReader(state), int64(len(state)))
	if info.Kind == ceremony.KindPhase2 {
		// What decoding a Phase 2 held goes back before the child decodes it
		// again, so the two together hold no more than one (audit R-037).
		debug.FreeOSMemory()
	}
	if err != nil {
		c.unheard()
		return Result{}, fmt.Errorf("the state handed over: %w", err)
	}
	if c.SRS != nil && (info.Kind != ceremony.KindPhase2 || info.SRS != *c.SRS) {
		c.unheard()
		return Result{}, fmt.Errorf("the coordinator handed over %s, not a Phase 2 on the SRS announced, of sha256 %x: "+
			"stopping before any randomness is drawn (audit H1)", phaseOf(info), *c.SRS)
	}
	if c.Phase2SRS != nil && info.Kind == ceremony.KindPhase2 && info.SRS != *c.Phase2SRS {
		c.unheard()
		return Result{}, fmt.Errorf("the coordinator handed over %s, not one on the SRS of Hermez's powers of tau, of sha256 %x, that this program takes: "+
			"stopping before any randomness is drawn (a rehearsal's participant gives its SRS with -srs-sha256)", phaseOf(info), *c.Phase2SRS)
	}
	if c.Phase2Start != nil && info.Kind == ceremony.KindPhase2 {
		if err := c.verifyPhase2Turn(ctx, info, state, turn); err != nil {
			c.unheard()
			return Result{}, fmt.Errorf("stopping before drawing contribution randomness: %w", err)
		}
	}
	fmt.Fprintf(c.Out, "It is %s; compare with the announcement.\n%s", phaseOf(info), ceremony.Circuits(info, circuitLines))
	fmt.Fprintln(c.Out, "Contributing. Your randomness comes from this machine's operating system and is gone when this exits.")
	c.event(Event{Stage: StageContributing})
	var next bytes.Buffer
	contributeTo := c.Contribute
	if contributeTo == nil {
		contributeTo = ceremony.ContributeWithProgress
	}
	receipt, err := contributeTo(bytes.NewReader(state), int64(len(state)), &next, func(p ceremony.Progress) {
		if p.Part == ceremony.PartRandomizing {
			fmt.Fprintf(c.Out, "Adding your randomness: about %s on this machine.\n", p.Estimate.Round(time.Second))
		}
		c.event(Event{
			Stage: StageContributing, Part: p.Part, Done: p.Done, Total: p.Total,
			Fraction: p.Fraction, Until: p.Until, Estimate: p.Estimate.Seconds(),
		})
	})
	if err != nil {
		return Result{}, err
	}
	if receipt.In != info.Hash {
		c.unheard()
		return Result{}, fmt.Errorf("the contribution is on top of sha256 %x, not the state of sha256 %x handed over", receipt.In, info.Hash)
	}
	// The child's receipt, with the names it leaves out read here.
	receipt.Ceremony, receipt.Circuits, receipt.R1CS = info.Ceremony, info.Circuits, info.R1CS
	phase := transcript.Phase(info)
	// Kept before the upload: if its answer is lost, the coordinator's later
	// "done" is checked against this, not taken on its word.
	c.made = append(c.made, made{Receipt: receipt, phase: phase, registered: c.registered})
	state = nil // the next state is all an upload needs
	fmt.Fprintln(c.Out, "Uploading; the coordinator checks your contribution before answering.")
	r, err := c.upload(ctx, next.Bytes())
	if h := (*httpError)(nil); errors.Is(err, errTurnLost) || errors.Is(err, ErrUnauthorized) || errors.As(err, &h) && h.code >= 400 && h.code < 500 {
		// Refused, not lost: unheard does not show it as one that may be in
		// the transcript, though as one to check (a proxy that sent the
		// upload twice gets the second refused, the first taken).
		c.refused = append(c.refused, receipt.Hash)
	}
	if err != nil {
		return Result{}, err
	}
	if r.Status == coordinator.MissedCutoff {
		fmt.Fprintf(c.Out, "Keep your contribution sha256 %x as a record of this attempt. Publication missed the announcement cutoff. The phase must be run again.\n", receipt.Hash)
		return Result{}, ErrMissedCutoff
	}
	if r.Status == coordinator.Unconfirmed {
		// In place, the coordinator says, but not confirmed to last: no
		// acceptance. The receipt, in this program's words, at once (the
		// remediation review, §6).
		fmt.Fprintf(c.Out, "Your contribution sha256 %x is in place as number %d, but the coordinator could not confirm publication completed "+
			"and returned no acceptance. Publish this sha256 now, as your receipt, and check after the close that it is in the "+
			"chain announced.\n", receipt.Hash, receipt.Index)
		return Result{}, ErrUnconfirmed
	}
	got, err := parseHash(r.SHA256)
	if err != nil {
		return Result{}, err
	}
	if got != receipt.Hash || r.Index != receipt.Index {
		return Result{}, fmt.Errorf("the coordinator recorded contribution %d sha256 %x, but yours is %d sha256 %x",
			r.Index, got, receipt.Index, receipt.Hash)
	}
	return c.accepted(ctx, r, receipt.Index, receipt.Hash, &receipt.In, receipt.Info, phase, c.registered, false)
}

// circuitLines is the most circuits a turn lists, a line each: a protocol
// has a few, and the state handed over could claim tens of thousands.
const circuitLines = 64

// phaseOf names the phase of a state, as the announcement does.
func phaseOf(i ceremony.Info) string {
	switch i.Kind {
	case ceremony.KindPhase1:
		return fmt.Sprintf("Phase 1 for circuits of up to %d constraints", i.N)
	case ceremony.KindPhase2:
		return fmt.Sprintf("%s's Phase 2, on the SRS of sha256 %x", i.Ceremony, i.SRS)
	}
	return i.Kind.String()
}

// accepted reports a contribution of this participant's that the
// coordinator says it holds, as number index with sha256 hash. The receipt
// is printed first, before anything else can fail (audit L5): a coordinator
// stopping at the close right after its reply used to leave the head's
// contributor with none. Then the transcript is read back: one that cannot
// be read leaves the receipt standing, unconfirmed; one read that does not
// hold it, or is no chain, is the coordinator contradicting itself.
func (c *Client) accepted(ctx context.Context, r coordinator.Reply, index uint32, hash [32]byte, prev *[32]byte, of ceremony.Info, phase string, want attribution, already bool) (Result, error) {
	description := "your contribution"
	if already {
		description = "the contribution matching your saved hash"
		if want.id == "" {
			fmt.Fprintln(c.Out, "Your saved hash identifies the contribution. This run cannot check the earlier participant name or identity from that hash.")
		} else {
			fmt.Fprintln(c.Out, "This run can check the contribution's GitHub account ID. Your saved hash does not identify its earlier display name.")
		}
	}
	if c.SignKey == nil {
		if e := r.Entry; e == nil || e.Index != index || e.SHA256 != hex.EncodeToString(hash[:]) ||
			prev != nil && e.Prev != hex.EncodeToString(prev[:]) || !want.matches(e.Participant, e.Identity) {
			return Result{}, fmt.Errorf("the coordinator supplied no matching entry with the expected participant name and identity. Keep contribution sha256 %x", hash)
		}
		fmt.Fprintf(c.Out, "The coordinator accepted %s as number %d: sha256 %x\n", description, index, hash)
	} else {
		// Its word, until its signature checks: someone between the
		// program and the coordinator, without its key, can say as much.
		fmt.Fprintf(c.Out, "The coordinator says it accepted %s as number %d: sha256 %x. Checking its signature.\n", description, index, hash)
		if err := c.signed(r, index, hash, prev, phase, want); err != nil {
			return Result{}, err
		}
	}
	res := Result{Index: index, SHA256: hash, Of: of, Already: already}
	if prev != nil {
		res.Prev = *prev
	}
	switch err := c.confirm(ctx, index, hash, prev, r); {
	case err != nil && unreachable(ctx, err):
		c.retrying("Could not read the coordinator's transcript back", err, "check your contribution is in it after the close")
	case err != nil:
		return Result{}, err
	default:
		res.Confirmed = true
	}
	c.event(Event{Stage: StageDone, Index: index, SHA256: hex.EncodeToString(hash[:]), Already: already})
	return res, nil
}

// signed checks that r, the coordinator's acceptance of contribution index
// with sha256 hash, built on prev when prev is not nil, of phase (as this run
// read it from the state it contributed to; empty when this run made none),
// is signed with the key announced (Client.SignKey; ADR 0009), and prints it
// for the participant to keep: should the chain announced at the close not
// hold their contribution, it shows the coordinator accepted it.
func (c *Client) signed(r coordinator.Reply, index uint32, hash [32]byte, prev *[32]byte, phase string, want attribution) error {
	var err error
	switch e := r.Entry; {
	case e == nil:
		err = errors.New("it sent no entry")
	case e.Index != index || e.SHA256 != hex.EncodeToString(hash[:]) || prev != nil && e.Prev != hex.EncodeToString(prev[:]):
		err = errors.New("the entry it sent is of another contribution")
	case phase != "" && r.Phase != phase:
		// Signed for another phase than the one contributed to, it would
		// prove nothing of this one.
		err = errors.New("it names another phase than the one you contributed to")
	case c.Round != 0 && e.Round != c.Round:
		// Of another run of the phase, it proves nothing of the one
		// announced.
		err = fmt.Errorf("it is signed for drand round %d, not %d, the round announced", e.Round, c.Round)
	default:
		err = e.CheckSig(c.SignKey, r.Phase)
	}
	if err != nil {
		return fmt.Errorf("the coordinator's acceptance does not stand (%v): take your contribution as not accepted, "+
			"publish its sha256 %x all the same, and tell the organizers", err, hash)
	}
	line, err := transcript.Acceptance{Phase: r.Phase, Entry: *r.Entry}.Line()
	if err != nil {
		return fmt.Errorf("the coordinator's acceptance cannot be written out (%v): take your contribution as not accepted, "+
			"publish its sha256 %x all the same, and tell the organizers", err, hash)
	}
	if !want.matches(r.Entry.Participant, r.Entry.Identity) {
		fmt.Fprintf(c.Out, "The coordinator signed a different attribution. Keep this signed record as evidence:\n%s\n", line)
		return fmt.Errorf("the signed entry names a different participant or identity. Keep contribution sha256 %x and tell the organizers", hash)
	}
	if phase == "" {
		// An earlier run's contribution: this run downloaded no state of
		// the phase to check the one it names against.
		fmt.Fprintln(c.Out, "This run made no contribution, so it could not check the phase the acceptance names against one it contributed to: compare it with the announcement yourself.")
	}
	fmt.Fprintf(c.Out, "The coordinator signed its acceptance with the key announced, for drand round %d of %s: check they are the round "+
		"and the phase announced. Keep this line, in a file: should the chain announced at the close not hold this contribution, it shows the "+
		"coordinator accepted it (rayls-ceremony verify ... -accepted <the file>):\n%s\n", r.Entry.Round, printable(r.Phase), line)
	return nil
}

// unheard prints the receipts of contributions this run made whose
// acceptance it never heard, as when the coordinator's reply to an upload
// is lost and it then closes (audit L5): each may be in the transcript.
func (c *Client) unheard() {
	for _, m := range c.made {
		if slices.Contains(c.refused, m.Hash) {
			fmt.Fprintf(c.Out, "Your contribution sha256 %x was refused when uploaded, so is in no transcript, unless something between you and "+
				"the coordinator sent it twice: check after the close whether number %d is it.\n", m.Hash, m.Index)
			continue
		}
		fmt.Fprintf(c.Out, "Your contribution sha256 %x was uploaded, but the coordinator's answer was lost: it may be in the "+
			"transcript, as number %d. Publish this sha256 yourself, and check it after the close.\n", m.Hash, m.Index)
	}
}

// done answers a coordinator saying this participant has contributed
// already. Its word is taken only for a contribution this run made, or the
// one the participant says they made in an earlier run (Client.Mine), and
// only once its transcript holds that contribution: otherwise a coordinator
// could hand a participant a contribution of its own as their receipt, and
// leave theirs out.
func (c *Client) done(ctx context.Context, r coordinator.Reply) (Result, error) {
	h, err := parseHash(r.SHA256)
	if err != nil {
		return Result{}, err
	}
	for _, m := range c.made {
		if m.Hash == h && m.Index == r.Index {
			// This run's, its upload's answer lost: as contribute would have
			// reported it.
			return c.accepted(ctx, r, m.Index, m.Hash, &m.In, m.Info, m.phase, m.registered, false)
		}
	}
	if c.Mine != "" {
		mine, err := parseHash(c.Mine)
		if err != nil {
			return Result{}, fmt.Errorf("%q is not a sha256 of a contribution", c.Mine)
		}
		if mine == h {
			// The login may have changed since the prior contribution. Only
			// GitHub's numeric ID persists across separate registrations.
			var want attribution
			if c.cfg.Auth == coordinator.AuthGitHub {
				want.id = c.account.id
			}
			return c.accepted(ctx, r, r.Index, h, nil, ceremony.Info{}, "", want, true)
		}
	}
	return Result{}, fmt.Errorf("the coordinator says you have contributed already, as contribution %d with sha256 %x, "+
		"but this program made no such contribution: if you contributed in an earlier run, "+
		"give the sha256 it printed (rayls-ceremony join -mine <sha256>), and do not publish this one", r.Index, h)
}

// confirm checks that the coordinator's transcript holds contribution index
// with sha256 hash, built on prev when prev is not nil. It is still the
// coordinator's word, but asked as anyone asks, with no session token, so
// that it is the transcript it serves everyone, and read as verify reads
// one (audit H2, L10): an entry at a time, and as a chain from its start.
// Whether the contribution is in the chain announced at the close is for
// verify -head to check, from a copy the coordinator does not serve.
func (c *Client) confirm(ctx context.Context, index uint32, hash [32]byte, prev *[32]byte, r coordinator.Reply) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSuffix(c.URL, "/")+"/v1/transcript", nil)
	if err != nil {
		return err
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("checking the transcript holds your contribution: %w", err)
	}
	defer resp.Body.Close()
	if err := statusError(resp); err != nil {
		return fmt.Errorf("checking the transcript holds your contribution: %w", err)
	}
	// Read whole first: a transfer cut short is the network's failure, as a
	// failed request is, not the coordinator saying anything.
	data, err := io.ReadAll(io.LimitReader(resp.Body, transcript.MaxJSON))
	if err != nil {
		return fmt.Errorf("checking the transcript holds your contribution: %w", &url.Error{Op: req.Method, URL: req.URL.Redacted(), Err: err})
	}
	t, err := transcript.ReadTranscript(bytes.NewReader(data))
	if err != nil {
		return fmt.Errorf("checking the transcript holds your contribution: %w", err)
	}
	want := hex.EncodeToString(hash[:])
	for _, e := range t.Contributions {
		if e.Index != index {
			continue
		}
		if !strings.EqualFold(e.SHA256, want) || (prev != nil && !strings.EqualFold(e.Prev, hex.EncodeToString(prev[:]))) {
			break
		}
		if c.SignKey != nil {
			if err := e.CheckSig(c.SignKey, r.Phase); err != nil {
				return fmt.Errorf("the coordinator's public transcript entry for your contribution has an invalid signature: %w", err)
			}
		}
		if !transcript.SameEntry(e, *r.Entry) {
			return errors.New("the coordinator's public transcript entry differs from its acceptance of your contribution")
		}
		return nil
	}
	return fmt.Errorf("the coordinator's transcript does not hold your contribution %d with sha256 %s", index, want)
}

// printable is s, from the coordinator, as one line of plain text, which a
// terminal shows and does not act on (termsafe.Line), no longer than a line
// or two.
func printable(s string) string { return termsafe.Short(s, 300) }

// keepTurn tells the coordinator every c.Heartbeat, until the returned stop
// is called, that this participant is still taking its turn, so that a turn
// whose holder has gone (a laptop closed) passes on long before its deadline.
func (c *Client) keepTurn(ctx context.Context) (stop func()) {
	every := c.Heartbeat
	if every == 0 {
		every = 10 * time.Second
	}
	if every < 0 {
		return func() {}
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		t := time.NewTicker(every)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				// Not /v1/turn: asking for a turn queues a participant whose
				// turn has passed on, who would then be handed a new one
				// while this one's contribution is still under way.
				_ = c.call(ctx, http.MethodPost, "/v1/heartbeat", nil, nil) // a missed heartbeat is retried at the next tick
			}
		}
	}()
	return func() {
		cancel()
		<-done
	}
}

// upload sends the contribution, reporting the bytes sent about every 1%,
// and returns the coordinator's answer once it has checked it.
func (c *Client) upload(ctx context.Context, data []byte) (coordinator.Reply, error) {
	total := int64(len(data))
	next := int64(0)
	sent := func(n int64) {
		if n >= next || n >= total {
			c.event(Event{Stage: StageUploading, Done: min(n, total), Total: total})
			next = n + max(total/100, 1)
		}
	}
	sent(0)
	target := strings.TrimSuffix(c.URL, "/") + "/v1/contribution"
	body := &uploadProgress{r: bytes.NewReader(data), sent: sent}
	req, err := c.request(ctx, http.MethodPut, "/v1/contribution", body)
	if err != nil {
		return coordinator.Reply{}, err
	}
	req.ContentLength = total
	resp, err := c.uploadClient().Do(req)
	if err != nil {
		return coordinator.Reply{}, err
	}
	defer resp.Body.Close()
	code, retryAfter := resp.StatusCode, resp.Header.Get("Retry-After")
	reply, err := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	if err != nil {
		return coordinator.Reply{}, &url.Error{Op: http.MethodPut, URL: target, Err: err}
	}
	if err := replyError(code, reply, retryAfter); err != nil {
		return coordinator.Reply{}, err
	}
	var r coordinator.Reply
	return r, json.Unmarshal(reply, &r)
}

// uploadProgress counts the bytes of an upload read off it, as the HTTP
// client sends them.
type uploadProgress struct {
	r    io.Reader
	n    int64
	sent func(int64)
}

func (u *uploadProgress) Read(b []byte) (int, error) {
	n, err := u.r.Read(b)
	u.n += int64(n)
	u.sent(u.n)
	return n, err
}

// download returns the latest state, checked to be the one the coordinator
// announced.
func (c *Client) download(ctx context.Context, want [32]byte) ([]byte, error) {
	req, err := c.request(ctx, http.MethodGet, "/v1/state", nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if err := statusError(resp); err != nil {
		return nil, err
	}
	limit := c.MaxState
	if limit <= 0 {
		limit = ceremony.DefaultMaxState
	}
	if resp.ContentLength > limit {
		return nil, fmt.Errorf("the coordinator would send %d bytes for a state, more than %d (join -max-state raises it)", resp.ContentLength, limit)
	}
	body := &downloadProgress{r: io.LimitReader(resp.Body, limit+1), total: resp.ContentLength, event: c.event}
	state, err := io.ReadAll(body)
	if err != nil {
		// A transfer cut short is the network's failure, as a failed request is.
		return nil, &url.Error{Op: req.Method, URL: req.URL.String(), Err: err}
	}
	if int64(len(state)) > limit {
		return nil, fmt.Errorf("the coordinator sent more than %d bytes for a state (join -max-state raises it)", limit)
	}
	if got := sha256.Sum256(state); got != want {
		return nil, fmt.Errorf("the coordinator sent a state of sha256 %x, having announced %x", got, want)
	}
	return state, nil
}

// downloadProgress reports the bytes of the state downloaded so far, about
// every 1% of total (the response's length; no report when it is unknown).
type downloadProgress struct {
	r           io.Reader
	done, total int64
	next        int64
	event       func(Event)
}

func (d *downloadProgress) Read(b []byte) (int, error) {
	n, err := d.r.Read(b)
	d.done += int64(n)
	if d.total > 0 && (d.done >= d.next || err == io.EOF) {
		d.event(Event{Stage: StageDownloading, Done: min(d.done, d.total), Total: d.total})
		d.next = d.done + max(d.total/100, 1)
	}
	return n, err
}

// call sends a request with body and decodes the JSON reply into v, unless
// v is nil.
func (c *Client) call(parent context.Context, method, path string, body io.Reader, v any) error {
	ctx, cancel := context.WithTimeout(parent, callTimeout)
	defer cancel()
	req, err := c.request(ctx, method, path, body)
	if err != nil {
		return err
	}
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		if parent.Err() == nil && errors.Is(err, context.DeadlineExceeded) {
			// No answer in time: the coordinator unreachable for now, as a
			// connection refused is, not a reason to stop.
			return &url.Error{Op: method, URL: req.URL.Redacted(), Err: fmt.Errorf("no answer within %s", callTimeout)}
		}
		return err
	}
	defer resp.Body.Close()
	if err := statusError(resp); err != nil {
		return err
	}
	if v == nil {
		return nil
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(v)
}

// request builds a request to the coordinator carrying the session token.
func (c *Client) request(ctx context.Context, method, path string, body io.Reader) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimSuffix(c.URL, "/")+path, body)
	if err != nil {
		return nil, err
	}
	if c.session != "" {
		req.Header.Set("Authorization", "Bearer "+c.session)
	}
	return req, nil
}

// ErrMissedCutoff ends participation in a phase that cannot be sealed.
var ErrMissedCutoff = errors.New("the coordinator could not confirm publication before the beacon cutoff. This phase must be run again")

// ErrUnconfirmed is a contribution the coordinator put in place but could not
// confirm survives a crash (coordinator.Unconfirmed): the phase is paused
// until it is started again, and the run ends, its receipt shown.
var ErrUnconfirmed = errors.New("the coordinator could not confirm publication of your contribution, and paused the phase: publish the sha256 shown")

// httpError is an error status from the coordinator.
type httpError struct {
	code       int
	msg        string
	retryAfter time.Duration // when the coordinator says to try again: Retry-After, or 5 s
	toldWhen   bool          // the answer said, in Retry-After
}

func (e *httpError) Error() string {
	return fmt.Sprintf("%d %s: %s", e.code, http.StatusText(e.code), e.msg)
}

// statusError turns an error status into an error (replyError).
func statusError(resp *http.Response) error {
	if resp.StatusCode == http.StatusOK {
		return nil
	}
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16)) // the status alone says enough if this fails
	return replyError(resp.StatusCode, data, resp.Header.Get("Retry-After"))
}

// replyError turns an answer of status code with body into an error:
// errTurnLost for 409, ErrUnauthorized for 401, and an httpError with the
// coordinator's message otherwise; nil for 200.
func replyError(code int, data []byte, retryAfter string) error {
	if code == http.StatusOK {
		return nil
	}
	var body struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(data, &body) != nil || body.Error == "" {
		body.Error = strings.TrimSpace(string(data))
	}
	body.Error = fromCoordinator(body.Error)
	switch code {
	case http.StatusConflict:
		return fmt.Errorf("%w: %s", errTurnLost, body.Error)
	case http.StatusUnauthorized:
		return fmt.Errorf("%w: %s", ErrUnauthorized, body.Error)
	}
	e := &httpError{code: code, msg: body.Error, retryAfter: 5 * time.Second}
	if s, err := strconv.Atoi(retryAfter); err == nil && s > 0 {
		e.toldWhen = true
		e.retryAfter = time.Duration(min(s, int(maxRetryAfter/time.Second))) * time.Second
	}
	return e
}

// unreachable reports whether err, from a request made under ctx, is the
// coordinator unreachable, or answering that it is failing: what trying
// again may get past. A request's own timeout is one (audit L6): over
// HTTP/1.1, a reply slower than ReplyTimeout fails as a deadline exceeded,
// which is the coordinator's, not ctx's.
func unreachable(ctx context.Context, err error) bool {
	if ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, errRedirected) || errors.Is(err, errCertificate) {
		return false
	}
	var h *httpError
	if errors.As(err, &h) {
		return h.code >= 500
	}
	var u *url.Error
	return errors.As(err, &u)
}

// parseHash reads a sha256 in hex.
func parseHash(s string) ([32]byte, error) {
	var h [32]byte
	b, err := hex.DecodeString(s)
	if err != nil || len(b) != len(h) {
		return h, fmt.Errorf("the coordinator sent %q for a sha256", fromCoordinator(s))
	}
	copy(h[:], b)
	return h, nil
}

// sleep waits for d, or until ctx is done.
func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
