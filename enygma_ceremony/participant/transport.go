package participant

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"enygma_ceremony/coordinator"
	"enygma_ceremony/internal/termsafe"
)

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
