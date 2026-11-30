package participant

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"runtime/debug"
	"slices"
	"strings"
	"time"

	"enygma_ceremony/ceremony"
	"enygma_ceremony/coordinator"
	"enygma_ceremony/transcript"
)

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
	c.made = append(c.made, made{Receipt: receipt, phase: phase})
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
	return c.accepted(ctx, r, receipt.Index, receipt.Hash, &receipt.In, receipt.Info, phase, false)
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
func (c *Client) accepted(ctx context.Context, r coordinator.Reply, index uint32, hash [32]byte, prev *[32]byte, of ceremony.Info, phase string, already bool) (Result, error) {
	if c.SignKey == nil {
		fmt.Fprintf(c.Out, "The coordinator accepted your contribution as number %d: sha256 %x\n", index, hash)
	} else {
		// Its word, until its signature checks: someone between the
		// program and the coordinator, without its key, can say as much.
		fmt.Fprintf(c.Out, "The coordinator says it accepted your contribution as number %d: sha256 %x. Checking its signature.\n", index, hash)
		if err := c.signed(r, index, hash, prev, phase); err != nil {
			return Result{}, err
		}
	}
	res := Result{Index: index, SHA256: hash, Of: of, Already: already}
	if prev != nil {
		res.Prev = *prev
	}
	switch err := c.confirm(ctx, index, hash, prev); {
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
func (c *Client) signed(r coordinator.Reply, index uint32, hash [32]byte, prev *[32]byte, phase string) error {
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
	if phase == "" {
		// An earlier run's contribution: this run downloaded no state of
		// the phase to check the one it names against.
		fmt.Fprintln(c.Out, "This run made no contribution, so it could not check the phase the acceptance names against one it contributed to: compare it with the announcement yourself.")
	}
	fmt.Fprintf(c.Out, "The coordinator signed its acceptance with the key announced, for drand round %d of %s: check they are the round "+
		"and the phase announced. Keep this line, in a file: should the chain announced at the close not hold your contribution, it shows the "+
		"coordinator accepted it (ceremony verify ... -accepted <the file>):\n%s\n", r.Entry.Round, printable(r.Phase), line)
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
			return c.accepted(ctx, r, m.Index, m.Hash, &m.In, m.Info, m.phase, false)
		}
	}
	if c.Mine != "" {
		mine, err := parseHash(c.Mine)
		if err != nil {
			return Result{}, fmt.Errorf("%q is not a sha256 of a contribution", c.Mine)
		}
		if mine == h {
			return c.accepted(ctx, r, r.Index, h, nil, ceremony.Info{}, "", true)
		}
	}
	return Result{}, fmt.Errorf("the coordinator says you have contributed already, as contribution %d with sha256 %x, "+
		"but this program made no such contribution: if you contributed in an earlier run, "+
		"give the sha256 it printed (ceremony join -mine <sha256>), and do not publish this one", r.Index, h)
}

// confirm checks that the coordinator's transcript holds contribution index
// with sha256 hash, built on prev when prev is not nil. It is still the
// coordinator's word, but asked as anyone asks, with no session token, so
// that it is the transcript it serves everyone, and read as verify reads
// one (audit H2, L10): an entry at a time, and as a chain from its start.
// Whether the contribution is in the chain announced at the close is for
// verify -head to check, from a copy the coordinator does not serve.
func (c *Client) confirm(ctx context.Context, index uint32, hash [32]byte, prev *[32]byte) error {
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
		return nil
	}
	return fmt.Errorf("the coordinator's transcript does not hold your contribution %d with sha256 %s", index, want)
}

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

// ErrMissedCutoff ends participation in a phase that cannot be sealed.
var ErrMissedCutoff = errors.New("the coordinator could not confirm publication before the beacon cutoff. This phase must be run again")

// ErrUnconfirmed is a contribution the coordinator put in place but could not
// confirm survives a crash (coordinator.Unconfirmed): the phase is paused
// until it is started again, and the run ends, its receipt shown.
var ErrUnconfirmed = errors.New("the coordinator could not confirm publication of your contribution, and paused the phase: publish the sha256 shown")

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
