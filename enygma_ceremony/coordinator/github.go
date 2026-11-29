package coordinator

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"enygma_ceremony/internal/termsafe"
)

// A participant of a GitHub phase signs in on GitHub's device flow from their
// own program, straight with GitHub, and passes the token on to register.
// The program refuses a token carrying any scope before it leaves the
// participant's machine (audit R-026), so a coordinator naming some other
// app, which the participant once gave more access, is handed nothing it can
// use. The coordinator, for its part, admits only tokens of its own OAuth app,
// as GitHub tells it (audit R-022), and relays nothing (audit R-023).

var (
	// errGitHubToken is a token GitHub does not accept, or not as one of
	// this coordinator's app.
	errGitHubToken = errors.New("GitHub did not accept the token")
	// errGitHubTokenForm is a token that cannot be one: not printable ASCII,
	// or too long (audit R-049), or not an OAuth app's (gho_), the only
	// kind a ceremony takes (audit M4).
	errGitHubTokenForm = errors.New("not a GitHub OAuth app's token")
)

// busyError is GitHub asked as often as the lookups allow, from one network
// or from everywhere, or GitHub limiting the coordinator: a registration
// to try again after wait (audit M6).
type busyError struct{ wait time.Duration }

func (b busyError) Error() string {
	return fmt.Sprintf("too many GitHub sign-ins at once; try again in %s", b.wait)
}

// githubLookups bounds how many registrations a minute the coordinator asks
// GitHub about, from everywhere: each asks GitHub twice, under the
// coordinator's app and address (audit R-023). githubRefusedPerNetwork
// bounds the lookups from one network (participant.network) that may
// confirm no valid token in a minute (refused, cut short, GitHub failing)
// before that network is asked about no more that minute, so one network
// cannot spend them all on tokens of its own making (audit M6); a token
// GitHub accepts costs its network nothing, nor does GitHub limiting the
// coordinator's app, which holds every network back (githubWait).
const (
	githubLookups           = 300
	githubRefusedPerNetwork = 10
	githubAskingWait        = 5 * time.Second // to try again after, held back by lookups under way
)

// githubAccount is who a GitHub token belongs to.
type githubAccount struct {
	Login   string    `json:"login"`
	ID      int64     `json:"id"`
	Created time.Time `json:"created_at"`
}

// githubClient asks GitHub's API, never for long.
var githubClient = &http.Client{Timeout: 15 * time.Second}

// githubUser asks GitHub whose token is token: one the participant's program
// was granted on GitHub's device flow for this coordinator's app. The token
// needs no scopes: an account's login, id and age are public.
func (s *Server) githubUser(ctx context.Context, token, network string) (githubAccount, error) {
	if len(token) == 0 || len(token) > 255 {
		return githubAccount{}, errGitHubTokenForm
	}
	for i := range len(token) {
		if token[i] < 0x21 || token[i] > 0x7e {
			return githubAccount{}, errGitHubTokenForm
		}
	}
	// A GitHub App's token (ghu_) carries account permissions no scope
	// shows, and is refused before GitHub is asked, so it costs none of the
	// lookups (audit M4, M6).
	if !strings.HasPrefix(token, "gho_") {
		return githubAccount{}, errGitHubTokenForm
	}
	if wait := s.githubLookup(s.cfg.now(), network); wait > 0 {
		return githubAccount{}, busyError{wait}
	}
	a, err := s.githubAsk(ctx, token)
	var busy appBusyError
	if errors.As(err, &busy) {
		s.githubWait(s.cfg.now(), busy.wait, busy.status)
	}
	// Charged to its network, any lookup that confirmed no valid token: one
	// refused, and one cancelled, cut short, or failing, which cost the
	// shared lookups all the same (the remediation review, other table:
	// M6); but not GitHub limiting the coordinator's app, which holds every
	// network back already (githubWait).
	s.githubDone(network, err != nil && !errors.As(err, &busy))
	return a, err
}

// githubAsk asks GitHub whether token is one of this coordinator's app's,
// and whose.
func (s *Server) githubAsk(ctx context.Context, token string) (githubAccount, error) {
	if err := s.githubOurs(ctx, token); err != nil {
		return githubAccount{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.cfg.GitHubAPI+"/user", nil)
	if err != nil {
		return githubAccount{}, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	githubHeaders(req)
	resp, err := githubClient.Do(req)
	if err != nil {
		return githubAccount{}, err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusTooManyRequests:
		// Asked with the participant's token, a 403 or 429 is that
		// token's own rate limit, or an account suspended: a token
		// refused, never the coordinator held back for everyone (audit M6).
		return githubAccount{}, errGitHubToken
	default:
		return githubAccount{}, fmt.Errorf("GitHub answered %s", termsafe.Status(resp.StatusCode))
	}
	var a githubAccount
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&a); err != nil {
		return githubAccount{}, err
	}
	// An answer missing a field would admit an account of no age, or many
	// accounts as github:0 (audit R-047); a login is shown, so it is a name.
	if a.ID <= 0 || a.Created.IsZero() {
		return githubAccount{}, fmt.Errorf("GitHub's answer has no account id or creation time (id %d)", a.ID)
	}
	if name, err := cleanName(a.Login); err != nil || name != a.Login {
		return githubAccount{}, fmt.Errorf("GitHub's answer has a login %q that is not a name", a.Login)
	}
	return a, nil
}

// githubOurs asks GitHub whether token is one of this coordinator's OAuth
// app, signed in as the app (GitHub's "check a token"). A token GET /user
// accepts may be any app's, such as one the participant's account gave
// another site, or another coordinator; only the app's own are admitted
// (audit R-022).
func (s *Server) githubOurs(ctx context.Context, token string) error {
	body, err := json.Marshal(map[string]string{"access_token": token})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		s.cfg.GitHubAPI+"/applications/"+url.PathEscape(s.cfg.GitHubClientID)+"/token", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.SetBasicAuth(s.cfg.GitHubClientID, s.cfg.GitHubClientSecret)
	req.Header.Set("Content-Type", "application/json")
	githubHeaders(req)
	resp, err := githubClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	// Read to its end, so the connection to GitHub serves the next lookup.
	defer func() { _, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20)) }()
	switch resp.StatusCode {
	case http.StatusOK:
		// The app's own, and opening nothing: a token with scopes, or one
		// of an installation, is not one a ceremony asks for (audit M4).
		var check struct {
			Scopes       []string        `json:"scopes"`
			Installation json.RawMessage `json:"installation"`
		}
		if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&check); err != nil {
			return fmt.Errorf("GitHub's answer checking the token: %w", err)
		}
		if len(check.Scopes) > 0 || (len(check.Installation) > 0 && string(check.Installation) != "null") {
			return errGitHubToken
		}
		return nil
	case http.StatusNotFound, http.StatusUnprocessableEntity: // not a token of this app
		return errGitHubToken
	case http.StatusTooManyRequests:
		// GitHub's rate limit, on the app's own credentials: to try again
		// later, and until then to ask nothing (audit M6).
		return appBusyError{githubBusy(resp, s.cfg.now()), resp.StatusCode}
	case http.StatusForbidden:
		// A 403 is GitHub's rate limit when it says so: a Retry-After, or
		// no requests left. Any other is something wrong with the app, for
		// the operator to see in the log.
		if resp.Header.Get("Retry-After") != "" || resp.Header.Get("X-RateLimit-Remaining") == "0" {
			return appBusyError{githubBusy(resp, s.cfg.now()), resp.StatusCode}
		}
		return fmt.Errorf("GitHub answered %s checking the token", termsafe.Status(resp.StatusCode))
	case http.StatusUnauthorized:
		return errors.New("GitHub refused the app's client ID and secret: check -github-client-secret-file")
	default:
		return fmt.Errorf("GitHub answered %s checking the token", termsafe.Status(resp.StatusCode))
	}
}

// githubHeaders asks for GitHub's API as this coordinator was written for.
func githubHeaders(req *http.Request) {
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
}

// appBusyError is GitHub limiting the coordinator's app (githubOurs),
// which holds back every question to GitHub until its wait (githubWait).
type appBusyError struct {
	busyError
	status int // GitHub's answer
}

func (a appBusyError) Unwrap() error { return a.busyError }

// githubBusy is GitHub's answer resp limiting the coordinator now, as a
// busyError to try again after its Retry-After; or, naming none, when its
// X-RateLimit-Reset says the limit resets; or a minute, naming neither. At
// most an hour.
func githubBusy(resp *http.Response, now time.Time) busyError {
	wait := time.Minute
	if secs, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && secs > 0 {
		wait = time.Duration(min(secs, 3600)) * time.Second // capped before it can overflow
	} else if at, err := strconv.ParseInt(resp.Header.Get("X-RateLimit-Reset"), 10, 64); err == nil && time.Unix(at, 0).After(now) {
		wait = time.Unix(at, 0).Sub(now)
	}
	return busyError{min(wait, time.Hour)}
}

// githubLookup counts a registration's questions to GitHub now, from
// network, and returns zero; or how long to wait, when GitHub limits the
// coordinator (githubWait), githubLookups have been asked this minute, or
// githubRefusedPerNetwork of network's confirmed no valid token this
// minute.
func (s *Server) githubLookup(now time.Time, network string) time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	if wait := s.githubWaitFor(now, network); wait > 0 {
		return wait
	}
	s.githubAsked++
	s.githubAsking[network]++
	return 0
}

// githubWaitFor is how long a registration from network must wait before
// GitHub is asked about it, as githubLookup says, counting nothing: zero
// when it need not. s.mu is held.
func (s *Server) githubWaitFor(now time.Time, network string) time.Duration {
	if now.Before(s.githubUntil) {
		return s.githubUntil.Sub(now)
	}
	if minute := now.Truncate(time.Minute); !minute.Equal(s.githubMinute) {
		s.githubMinute, s.githubAsked, s.githubRefusedFrom = minute, 0, map[string]int{}
	}
	// A network's lookups still under way count as refused until GitHub
	// answers: many at once would otherwise all pass before any came back
	// refused.
	switch {
	case s.githubAsked >= githubLookups || s.githubRefusedFrom[network] >= githubRefusedPerNetwork:
		return s.githubMinute.Add(time.Minute).Sub(now)
	case s.githubRefusedFrom[network]+s.githubAsking[network] >= githubRefusedPerNetwork:
		return githubAskingWait // GitHub answers those under way in moments
	}
	return 0
}

// githubDone counts a lookup from network ended: refused (any that
// confirmed no valid token), or not.
func (s *Server) githubDone(network string, refused bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.githubAsking[network]--; s.githubAsking[network] <= 0 {
		delete(s.githubAsking, network)
	}
	if refused {
		s.githubRefusedFrom[network]++
	}
}

// githubWait holds back every question to GitHub for wait from now, and
// logs it: GitHub answered status to the app's check of a token, saying to
// wait, and asking it all the same prolongs its limit.
func (s *Server) githubWait(now time.Time, wait time.Duration, status int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if until := now.Add(wait); until.After(s.githubUntil) {
		s.githubUntil = until
		s.cfg.Log.Printf("GitHub answered %d to the app's check of a token: asking GitHub nothing for %s", status, wait)
	}
}
