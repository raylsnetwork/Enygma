package participant

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strings"
	"time"

	"enygma_ceremony/ceremony"
	"enygma_ceremony/coordinator"
	"enygma_ceremony/transcript"
)

// prefetchPhase2 catches up before asking for a turn, and while queued. The
// public status is a scheduling hint. The turn's bytes always undergo the
// same ancestry check even if the coordinator withheld or misstated it.
func (c *Client) prefetchPhase2(ctx context.Context) error {
	pin := c.Phase2SRS
	if pin == nil {
		pin = c.SRS
	}
	for {
		var s struct {
			SRS           string `json:"srs_sha256"`
			Contributions uint32 `json:"contributions"`
			Closed        bool   `json:"closed"`
		}
		if err := c.call(ctx, http.MethodGet, "/v1/status", nil, &s); err != nil {
			return ctx.Err() // an unavailable hint is harmless
		}
		if s.Closed || pin == nil || s.SRS != hex.EncodeToString(pin[:]) || s.Contributions == 0 || c.prefix.NextIndex() > s.Contributions {
			return nil
		}
		fmt.Fprintf(c.Out, "Checking the Phase 2 history through state %d before contributing.\n", s.Contributions)
		if err := c.readPhase2History(ctx, s.Contributions); err != nil {
			return err
		}
		// A long first replay can span many new contributions. Catch up on
		// those before registering and taking a timed turn.
	}
}

// followPhase2WhileQueued leaves polling (and therefore queue presence) in
// the foreground. The worker owns the prefix until stop joins it; it has
// no registration token and writes nothing to the foreground's output.
func (c *Client) followPhase2WhileQueued(parent context.Context) func() error {
	ctx, cancel := context.WithCancel(parent)
	worker := &Client{
		HTTP: c.HTTP, URL: c.URL, Out: io.Discard, Patience: c.Patience,
		MaxState: c.MaxState, SRS: c.SRS, Phase2SRS: c.Phase2SRS,
		prefix: c.prefix, prefixBytes: c.prefixBytes,
	}
	done := make(chan error, 1)
	go func() {
		for {
			if err := worker.prefetchPhase2(ctx); err != nil {
				done <- err
				return
			}
			if err := sleep(ctx, time.Minute); err != nil {
				done <- err
				return
			}
		}
	}()
	return func() error {
		cancel()
		err := <-done
		c.prefixBytes = worker.prefixBytes
		if errors.Is(err, context.Canceled) {
			return nil
		}
		return err
	}
}

// readPhase2History extends only the prefix this process already verified,
// retaining one decoded public state. Each numbered response has to be a
// valid update to it, whatever the coordinator said about hashes or entries.
func (c *Client) readPhase2History(ctx context.Context, through uint32) error {
	if through > transcript.MaxEntries {
		return fmt.Errorf("Phase 2 index %d exceeds the transcript limit", through)
	}
	for i := c.prefix.NextIndex(); i <= through; i++ {
		if err := c.patiently(ctx, func() error { return c.readPhase2State(ctx, i) }); err != nil {
			return fmt.Errorf("checking the Phase 2 history at state %d: %w", i, err)
		}
	}
	return nil
}

func (c *Client) readPhase2State(parent context.Context, index uint32) error {
	limit := c.MaxState
	if limit <= 0 {
		limit = ceremony.DefaultMaxState
	}
	limit = min(limit, c.prefixBytes, math.MaxInt64-1)
	if limit < 1 {
		return fmt.Errorf("Phase 2 history exceeds the byte verification limit (join -max-bytes raises it)")
	}
	// The coordinator permits 30 seconds per MiB on a public download.
	// Allow its entire byte limit at that pace in addition to header time.
	const chunkTime = 30 * time.Second
	chunks := min((limit-1)/(1<<20)+1, int64((math.MaxInt64-ReplyTimeout)/chunkTime))
	ctx, cancel := context.WithTimeout(parent, ReplyTimeout+time.Duration(chunks)*chunkTime)
	defer cancel()
	path := fmt.Sprintf("%s/v1/states/%d", strings.TrimSuffix(c.URL, "/"), index)
	// This is the public numbered state. No session or GitHub token belongs
	// on its request.
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, path, nil)
	if err != nil {
		return err
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if err := statusError(resp); err != nil {
		return err
	}
	if resp.ContentLength > limit {
		return fmt.Errorf("state %d exceeds the remaining verification limit of %d bytes (check -max-state and -max-bytes)", index, limit)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	c.prefixBytes -= int64(len(data))
	if err != nil {
		return &url.Error{Op: req.Method, URL: req.URL.String(), Err: err}
	}
	if int64(len(data)) > limit {
		return fmt.Errorf("state %d exceeds the remaining verification limit of %d bytes (check -max-state and -max-bytes)", index, limit)
	}
	return c.prefix.Advance(bytes.NewReader(data), int64(len(data)))
}

func (c *Client) verifyPhase2Turn(ctx context.Context, info ceremony.Info, state []byte, turn coordinator.Reply) (err error) {
	if !turn.Deadline.IsZero() {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadlineCause(ctx, turn.Deadline, errTurnLost)
		defer cancel()
	}
	// Expiry during a download or an expensive proof check returns the
	// participant to the queue, retaining each completed checkpoint.
	defer func() {
		if ctx.Err() != nil {
			err = context.Cause(ctx)
		}
	}()
	if err := ctx.Err(); err != nil {
		return err
	}
	if info.Index != turn.Index || info.Index > transcript.MaxEntries {
		return fmt.Errorf("offered Phase 2 state %d, expected turn index %d within the transcript limit", info.Index, turn.Index)
	}
	if c.prefix.Matches(info) {
		return nil
	}
	if info.Index > 0 {
		if err := c.readPhase2History(ctx, info.Index-1); err != nil {
			return err
		}
	}
	if c.prefix.NextIndex() != info.Index {
		return fmt.Errorf("offered state %d of sha256 %x disagrees with the verified prefix", info.Index, info.Hash)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return c.prefix.Advance(bytes.NewReader(state), int64(len(state)))
}
