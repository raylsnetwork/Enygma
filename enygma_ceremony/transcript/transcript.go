// Package transcript reads, fetches and checks a ceremony phase's
// transcript: the directory a coordinator keeps it in, and anyone can copy.
//
//	state-0          the phase's start, as phase1-new or phase2-new wrote it
//	state-<i>        the i-th accepted contribution
//	state-<i>.json   its Entry: who made it, when, its sha256 and the one it built on
//
// A state file is in the transcript only once its entry is published beside it.
package transcript

import (
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Entry is one accepted contribution.
type Entry struct {
	Index       uint32 `json:"index"`
	Participant string `json:"participant"` // the name shown for them
	// Identity is what the coordinator admitted them as, and counts one
	// contribution each for: github:<user id> (signed in with GitHub), in
	// an open phase open:<random>, a value of the registration's own, or
	// hand:<the contribution's sha256, cut short> for one the organizers
	// added by hand (ceremony append). It is published, so it is never the
	// registration's session token, which stays the participant's secret
	// (audit R-074).
	Identity string    `json:"identity"`
	SHA256   string    `json:"sha256"`
	Prev     string    `json:"prev"` // sha256 of the state it built on
	At       time.Time `json:"at"`
	// Round is the drand round the phase was run with, and Sig the
	// coordinator's Ed25519 signature of the entry (Signed), in hex, when
	// it signs what it accepts (ADR 0009); both empty when it does not.
	Round uint64 `json:"round,omitzero"`
	Sig   string `json:"sig,omitzero"`
}

// Account is ", GitHub account #<id>" for the entry of a participant
// signed in with GitHub (Identity github:<id>), to print beside their name,
// which they can change; "" for any other (audit L17).
func (e Entry) Account() string {
	if id, ok := strings.CutPrefix(e.Identity, "github:"); ok && id != "" && strings.Trim(id, "0123456789") == "" {
		return ", GitHub account #" + id
	}
	return ""
}

// MaxIdentity is the longest Entry.Identity a transcript read from
// elsewhere may hold: a coordinator's are tens of bytes.
const MaxIdentity = 256

// Transcript is a phase so far: its start and every accepted contribution.
type Transcript struct {
	Start         string  `json:"start"` // sha256 of state-0
	Contributions []Entry `json:"contributions"`
}

// MaxJSON is the most of a transcript's JSON a client reads: a
// coordinator's, or a static copy's entries in all.
const MaxJSON = 16 << 20

// jsonCap is MaxJSON, as a fetch charges the transcript's JSON to it; a
// test lowers it.
var jsonCap int64 = MaxJSON

// MaxEntries is the most contributions a transcript read from elsewhere may
// hold: far more than a phase takes (a coordinator stops at
// -max-contributions, 1000 by default), and few enough that reading them
// costs little whatever the JSON (audit L10). Decoded whole, MaxJSON bytes
// of empty entries, which gzip sends in kilobytes, took 2 GB.
const MaxEntries = 100_000

// entryCap is MaxEntries, as reads count to it; a test lowers it.
var entryCap = MaxEntries

// ReadTranscript reads a transcript's JSON from r: at most MaxJSON bytes,
// an entry at a time and at most MaxEntries of them, holding nothing but
// "start" and "contributions". It returns it checked to be a chain, with
// names fit to show (check).
func ReadTranscript(r io.Reader) (Transcript, error) {
	return readTranscript(io.LimitReader(r, MaxJSON))
}

// readTranscript is ReadTranscript, reading r to its end: the caller bounds
// it.
func readTranscript(r io.Reader) (Transcript, error) {
	dec := json.NewDecoder(r)
	t := Transcript{Contributions: []Entry{}}
	if err := delim(dec, '{'); err != nil {
		return t, err
	}
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return t, err
		}
		switch key {
		case "start":
			if err := dec.Decode(&t.Start); err != nil {
				return t, err
			}
		case "contributions":
			tok, err := dec.Token()
			if err != nil {
				return t, err
			}
			if tok == nil { // null: none yet
				continue
			}
			// tok opened the list: anything else fails at its end, below.
			for dec.More() {
				if len(t.Contributions) == entryCap {
					return t, fmt.Errorf("more than %d contributions", entryCap)
				}
				var e Entry
				if err := dec.Decode(&e); err != nil {
					return t, err
				}
				e.At = e.At.UTC() // as its signature covers it, and as JSON can write it again
				if err := checkSizes(e); err != nil {
					return t, err
				}
				t.Contributions = append(t.Contributions, e)
			}
			if err := delim(dec, ']'); err != nil {
				return t, err
			}
		default:
			return t, fmt.Errorf("a transcript holds %q, which it never does", key)
		}
	}
	if err := delim(dec, '}'); err != nil {
		return t, err
	}
	return t, t.check()
}

// delim reads the next token from dec, which must be d.
func delim(dec *json.Decoder, d json.Delim) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	if tok != d {
		return fmt.Errorf("%v where JSON has %q", tok, d)
	}
	return nil
}

// MaxName is the longest participant name an entry may hold, in characters.
const MaxName = 256

// check checks that t is a chain: each entry numbered in turn, built on the
// one before it from the start, with a sha256 and a name fit to show.
func (t Transcript) check() error {
	if !isSHA256(t.Start) {
		return fmt.Errorf("the start's sha256 is %q", t.Start)
	}
	prev := t.Start
	for i, e := range t.Contributions {
		if err := checkEntry(i+1, prev, e); err != nil {
			return err
		}
		prev = e.SHA256
	}
	return nil
}

// unlinkedEntriesError carries signed records decoded at or after a broken
// link. These records are never part of the returned chain. A verifier can
// still check two signatures independently of their file positions.
type unlinkedEntriesError struct {
	Records []Entry
	cause   error
}

func (e *unlinkedEntriesError) Error() string { return e.cause.Error() }
func (e *unlinkedEntriesError) Unwrap() error { return e.cause }

// RecordsRead returns the decoded records available for independent
// signature checks, including records outside the validated prefix if err
// reports a broken link. It establishes no chain membership.
func (t Transcript) RecordsRead(err error) []Entry {
	var unlinked *unlinkedEntriesError
	if errors.As(err, &unlinked) && len(unlinked.Records) > 0 {
		return slices.Concat(t.Contributions, unlinked.Records)
	}
	return t.Contributions
}

// entryChain maintains the validated prefix while reading individual entry
// files. After a link failure only bounded signature candidates are kept.
type entryChain struct {
	Transcript
	unlinked *unlinkedEntriesError
}

func (r *entryChain) add(i int, e Entry) error {
	if r.unlinked == nil {
		err := checkEntry(i, r.Latest(), e)
		if err == nil {
			r.Contributions = append(r.Contributions, e)
			return nil
		}
		if e.Index == uint32(i) && e.Prev == r.Latest() {
			return err // malformed entry, not just a broken link
		}
		r.unlinked = &unlinkedEntriesError{cause: err}
	}
	if !isSHA256(e.Prev) {
		return errors.New("an unlinked entry's predecessor is not a sha256")
	}
	if err := checkFields(e); err != nil {
		return err
	}
	if len(e.Sig) == 2*ed25519.SignatureSize {
		r.unlinked.Records = append(r.unlinked.Records, e)
	}
	return nil
}

func (r *entryChain) result(err error) (Transcript, error) {
	if r.unlinked != nil {
		err = errors.Join(r.unlinked, err)
	}
	return r.Transcript, err
}

// checkEntry checks that e is contribution i on top of the state of sha256
// prev, with a sha256 and a name fit to show.
func checkEntry(i int, prev string, e Entry) error {
	if e.Index != uint32(i) || e.Prev != prev {
		return fmt.Errorf("entry %d is not contribution %d on top of %s", i, i, prev)
	}
	return checkFields(e)
}

func checkFields(e Entry) error {
	if !isSHA256(e.SHA256) {
		return fmt.Errorf("contribution %d's sha256 is %q", e.Index, e.SHA256)
	}
	if err := checkName(e.Participant); err != nil {
		return fmt.Errorf("contribution %d: %w", e.Index, err)
	}
	return checkSizes(e)
}

// checkSizes bounds e's identity and signature, as checkName bounds its
// name, before an entry read from elsewhere is kept: 100,000 entries of 64
// KiB each would otherwise be held (the second review, 15).
func checkSizes(e Entry) error {
	if len(e.Identity) > MaxIdentity {
		return fmt.Errorf("contribution %d's identity is longer than %d bytes", e.Index, MaxIdentity)
	}
	if len(e.Sig) > 2*ed25519.SignatureSize {
		return fmt.Errorf("contribution %d's signature is longer than an Ed25519 signature's %d hex digits", e.Index, 2*ed25519.SignatureSize)
	}
	return nil
}

// isSHA256 reports whether s is a sha256 in lower-case hex.
func isSHA256(s string) bool {
	if len(s) != 64 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil && strings.ToLower(s) == s
}

// checkName refuses a participant name a terminal could take as commands
// (control characters, which start escape sequences) or that reorders the
// text around it (the bidirectional controls): a verifier prints the names a
// coordinator serves.
func checkName(name string) error {
	if !utf8.ValidString(name) || utf8.RuneCountInString(name) > MaxName {
		return fmt.Errorf("a participant name that is not text of at most %d characters", MaxName)
	}
	for _, r := range name {
		if unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) {
			return fmt.Errorf("a participant name holding the control character %U", r)
		}
	}
	return nil
}

// Latest is the sha256 of the transcript's latest state.
func (t Transcript) Latest() string {
	if n := len(t.Contributions); n > 0 {
		return t.Contributions[n-1].SHA256
	}
	return t.Start
}

// Find returns the entry of the contribution with sha256 hash, the hash a
// participant published.
func (t Transcript) Find(hash string) (Entry, bool) {
	for _, e := range t.Contributions {
		if strings.EqualFold(e.SHA256, hash) {
			return e, true
		}
	}
	return Entry{}, false
}

// SameEntry reports whether a and b say the same of a contribution: every
// field a signature covers (Signed), their round included, but not the
// signature itself. Ed25519 takes many signatures of one message (a signer
// may draw its nonce at random), so two signatures of the same entry are not
// two entries.
func SameEntry(a, b Entry) bool {
	return a.Index == b.Index && a.Participant == b.Participant && a.Identity == b.Identity &&
		a.SHA256 == b.SHA256 && a.Prev == b.Prev && a.At.Equal(b.At) && a.Round == b.Round
}
