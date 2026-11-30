package transcript

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"syscall"
	"time"

	"enygma_ceremony/internal/durable"
	"enygma_ceremony/internal/termsafe"
)

// fetchTranscript reads the transcript a coordinator serves at url, at
// most jsonCap bytes, all it sends charged to budget.
func fetchTranscript(ctx context.Context, client *http.Client, url string, budget *int64) (Transcript, error) {
	body, err := get(ctx, client, url, "the transcript")
	if err != nil {
		return Transcript{}, err
	}
	defer body.Close()
	limit := min(jsonCap, *budget)
	r := &io.LimitedReader{R: body, N: limit + 1}
	t, err := readTranscript(r)
	if err == nil {
		_, err = io.Copy(io.Discard, r) // what follows it is charged too
	}
	n := limit + 1 - r.N
	switch {
	case n > limit && limit == jsonCap:
		return t, fmt.Errorf("the transcript: more than %d bytes, more than a transcript's JSON may be", limit)
	case n > limit:
		return t, errors.New("the transcript: more than is left to download (-max-bytes)")
	}
	*budget -= n
	return t, err
}

// maxEntryJSON is the most of one entry's JSON a static copy's reader
// reads.
const maxEntryJSON = 1 << 16

// fetchStatic reads the transcript of a phase directory published at the
// address at gives each file of: its entries, state-<i>.json from 1 until
// one is not there (404 or 403), at most entryCap, each read whole and
// charged to budget as it arrives, all of them within jsonCap, and checked
// to follow the one before it before it is kept; and the start's sha256
// from the first entry ("" when there is none, for Fetch to take from
// state-0 itself). On an error, the transcript holds the entries checked
// before it. RecordsRead includes separately decoded signature records.
func fetchStatic(ctx context.Context, client *http.Client, at func(string) string, budget *int64, signed bool) (Transcript, error) {
	reader := entryChain{Transcript: Transcript{Contributions: []Entry{}}}
	left := jsonCap
	for i := 1; ; i++ {
		name := fmt.Sprintf("state-%d.json", i)
		body, err := get(ctx, client, at("/"+name), name)
		if errors.Is(err, errNotThere) {
			break
		}
		if err != nil {
			return reader.result(err)
		}
		if i > entryCap {
			body.Close()
			return reader.result(fmt.Errorf("more than %d entries", entryCap))
		}
		limit := min(maxEntryJSON, left, *budget)
		data, err := io.ReadAll(io.LimitReader(body, limit+1))
		body.Close()
		n := int64(len(data))
		switch {
		case err != nil:
			return reader.result(fmt.Errorf("%s: %w", name, err))
		case n > limit && limit == maxEntryJSON:
			return reader.result(fmt.Errorf("%s: more than %d bytes, more than an entry may be", name, maxEntryJSON))
		case n > limit && limit == left:
			return reader.result(fmt.Errorf("%s: the entries come to more than %d bytes in all, more than a transcript's JSON may be", name, jsonCap))
		case n > limit:
			return reader.result(fmt.Errorf("%s: more than is left to download (-max-bytes)", name))
		}
		*budget -= n
		left -= n
		var e Entry
		d := json.NewDecoder(bytes.NewReader(data))
		if err := d.Decode(&e); err != nil {
			return reader.result(fmt.Errorf("%s: %w", name, err))
		}
		if rest := bytes.TrimSpace(data[d.InputOffset():]); len(rest) > 0 {
			return reader.result(fmt.Errorf("%s: more than one JSON value", name))
		}
		e.At = e.At.UTC()
		if i == 1 {
			if !isSHA256(e.Prev) {
				return reader.result(fmt.Errorf("the start's sha256 is %q", e.Prev))
			}
			reader.Start = e.Prev
		}
		if err := reader.add(i, e); err != nil {
			return reader.result(err)
		}
		if !signed && reader.unlinked != nil {
			return reader.result(nil)
		}
	}
	return reader.result(nil)
}

// errNotThere is a host answering 404, or 403 as object storage does: it
// has no such file.
var errNotThere = errors.New("not there (404 or 403)")

// get returns url's body, if it answers 200. Its errors name what was
// asked for, what, never url, which can carry credentials (the second
// review, 9).
func get(ctx context.Context, client *http.Client, url, what string) (io.ReadCloser, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, plain(err))
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, plain(err))
	}
	switch resp.StatusCode {
	case http.StatusOK:
		return privateBody{resp.Body}, nil
	case http.StatusNotFound, http.StatusForbidden:
		resp.Body.Close()
		return nil, fmt.Errorf("%s: %w", what, errNotThere)
	}
	resp.Body.Close()
	return nil, fmt.Errorf("%s: %w", what, statusError(resp.StatusCode))
}

// These redirect failures contain no addresses and can be printed to an operator.
var (
	ErrInsecureRedirect = errors.New("a redirect was refused because its destination is not over HTTPS")
	ErrTooManyRedirects = errors.New("more than 10 redirects")
)

// A requestFailure retains the cause for errors.Is/As. Neither a URL
// error's outer URL nor its cause is safe to display: net/http includes the
// entire Location in its error when a redirect cannot be parsed.
type requestFailure struct{ cause error }

func (e requestFailure) Unwrap() error { return e.cause }
func (e requestFailure) Error() string {
	for _, reason := range []error{ErrInsecureRedirect, ErrTooManyRedirects, context.Canceled, context.DeadlineExceeded, io.ErrUnexpectedEOF, syscall.ECONNREFUSED} {
		if errors.Is(e.cause, reason) {
			return reason.Error()
		}
	}
	var n net.Error
	if errors.As(e.cause, &n) && n.Timeout() {
		return "the HTTP request timed out"
	}
	var dns *net.DNSError
	if errors.As(e.cause, &dns) {
		return "the host lookup failed"
	}
	return "the HTTP request failed (check the address, TLS connection and redirects)"
}

func plain(err error) error { return requestFailure{err} }

// privateBody applies the same rule to network errors while reading a
// response. Local JSON and filesystem errors retain their usual detail.
type privateBody struct{ io.ReadCloser }

func (b privateBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil && err != io.EOF {
		return n, plain(err)
	}
	return n, err
}

// busyTries is how many times getState asks a coordinator too busy to send a
// state (503), waiting as it says between (Retry-After, at most busyWait).
const (
	busyTries = 20
	busyWait  = time.Minute
)

// getState asks for the state at url, waiting out a coordinator that has as
// many downloads under way as it serves at once (audit R-010): a verifier
// gave up at the first 503, so a few slow downloads elsewhere stopped it.
func getState(ctx context.Context, client *http.Client, url string) (*http.Response, error) {
	for try := 1; ; try++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return nil, plain(err)
		}
		resp, err := client.Do(req)
		if err != nil {
			return nil, plain(err)
		}
		if resp.StatusCode != http.StatusServiceUnavailable || try == busyTries {
			resp.Body = privateBody{resp.Body}
			return resp, nil
		}
		resp.Body.Close()
		wait := 10 * time.Second
		if secs, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil {
			wait = min(max(time.Duration(secs)*time.Second, 0), busyWait)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(wait):
		}
	}
}

// download saves url's body at path, in dir, which must have sha256 hash
// (any, when hash is "") and be at most limit bytes, and returns its sha256
// and how many bytes it read. It writes a new file, renamed in place once
// it is right.
func download(ctx context.Context, client *http.Client, url, dir, path, hash string, limit int64) (string, int64, error) {
	resp, err := getState(ctx, client, url)
	if err != nil {
		return "", 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", 0, statusError(resp.StatusCode)
	}
	f, err := durable.CreatePublic(dir, ".download-")
	if err != nil {
		return "", 0, err
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(resp.Body, limit+1))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil && n > limit {
		err = fmt.Errorf("served more than %d bytes: more than a state may be (-max-state), or than is left to download (-max-bytes)", limit)
	}
	got := hex.EncodeToString(h.Sum(nil))
	if err == nil && hash != "" && got != hash {
		err = fmt.Errorf("served with sha256 %s, the transcript says %s", got, hash)
	}
	if err == nil {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		return "", n, errors.Join(err, os.Remove(f.Name()))
	}
	return got, n, nil
}

// statusError is an answer other than 200, by its code: never the reason
// phrase a server sent beside it, which it chose (audit M2).
func statusError(code int) error {
	return fmt.Errorf("answered %s", termsafe.Status(code))
}
