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
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode"

	"enygma_ceremony/ceremony"
	"enygma_ceremony/coordinator"
	"enygma_ceremony/internal/termsafe"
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
	// Round, when not zero, is the drand round announced for the phase: a
	// coordinator signing for another round is refused before anything is
	// uploaded, and an acceptance of another is not taken, as it is of
	// another run of the phase (ADR 0009; the second review, H2 and C12).
	// Zero checks nothing, and the program prints the round to compare.
	Round uint64

	cfg         coordinator.ClientConfig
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
	phase string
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
			if err := c.wait(ctx, pollFor(r.Poll)); err != nil {
				return Result{}, err
			}
		case coordinator.Go:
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
		return c.register(ctx, coordinator.Registration{Name: c.Name})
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
			c.githubToken = token
		}
		return c.register(ctx, coordinator.Registration{GitHubToken: c.githubToken})
	}
	return fmt.Errorf("the coordinator admits participants by %q, which this program does not know: is it out of date?", fromCoordinator(string(c.cfg.Auth)))
}

// register registers with the coordinator, waiting while it takes no more
// registrations from this network address.
func (c *Client) register(ctx context.Context, reg coordinator.Registration) error {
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
		c.session = s.Token
		name := fromCoordinator(s.Participant)
		fmt.Fprintf(c.Out, "Joined as %s.\n", name)
		c.event(Event{Stage: StageJoined, Name: name})
		return nil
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

// printable is s, from the coordinator, as one line of plain text, which a
// terminal shows and does not act on (termsafe.Line), no longer than a line
// or two.
func printable(s string) string { return termsafe.Short(s, 300) }
