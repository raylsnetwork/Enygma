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
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	neturl "net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"enygma_ceremony/ceremony"
	"enygma_ceremony/internal/durable"
	"enygma_ceremony/internal/termsafe"
)

// Entry is one accepted contribution.
type Entry struct {
	Index       uint32 `json:"index"`
	Participant string `json:"participant"` // the name shown for them
	// Identity is what the coordinator admitted them as, and counts one
	// contribution each for: github:<user id> (signed in with GitHub), in
	// an open phase open:<random>, a value of the registration's own, or
	// hand:<the contribution's sha256, cut short> for one the organizers
	// added by hand (rayls-ceremony append). It is published, so it is never the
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

// Path is state i's file in dir.
func Path(dir string, i uint32) string { return filepath.Join(dir, fmt.Sprintf("state-%d", i)) }

// Load reads the transcript in dir: state-0's sha256 and each contribution's
// entry, in order, checking that each entry is numbered in turn and builds
// on the one before it, and that its name is fit to show. It hashes state-0
// only, not the contributions: LoadHashed and Check do that. On a broken
// link, RecordsRead includes separate records for signature checks.
func Load(dir string) (Transcript, error) {
	start, _, err := HashFile(Path(dir, 0))
	if err != nil {
		return Transcript{}, err
	}
	reader := entryChain{Transcript: Transcript{Start: hex.EncodeToString(start[:]), Contributions: []Entry{}}}
	left := int64(MaxJSON)
	for i := uint32(1); ; i++ {
		if _, err := os.Stat(Path(dir, i)); errors.Is(err, os.ErrNotExist) {
			return reader.result(nil)
		}
		var e Entry
		name := Path(dir, i) + ".json"
		var data []byte
		if reader.unlinked == nil {
			data, err = os.ReadFile(name)
		} else {
			if i > MaxEntries {
				return reader.result(errors.New("reached the entry limit while reading unlinked records"))
			}
			f, ferr := os.Open(name)
			err = ferr
			if err == nil {
				limit := min(maxEntryJSON, left)
				data, err = io.ReadAll(io.LimitReader(f, limit+1))
				_ = f.Close()
				if int64(len(data)) > limit {
					return reader.result(errors.New("reached the byte limit while reading unlinked records"))
				}
				left -= int64(len(data))
			}
		}
		if errors.Is(err, os.ErrNotExist) {
			// A state with no entry, last, is a commit cut short: a
			// coordinator puts the entry beside its state last. No
			// contribution, as for a static copy's reader, which reads
			// the entries (the second review, 1).
			if _, err := os.Stat(Path(dir, i+1)); errors.Is(err, os.ErrNotExist) {
				return reader.result(nil)
			}
		}
		if err == nil {
			err = json.Unmarshal(data, &e)
		}
		// On an error, the entries checked before it, for evidence a signed
		// pair among them gives (the second review, 8).
		if err != nil {
			return reader.result(fmt.Errorf("state %d's entry: %w", i, err))
		}
		// Each entry checked once, on top of the one before it: linear in
		// the chain, where checking the chain whole at each was quadratic
		// (the remediation review, other table).
		if err := reader.add(int(i), e); err != nil {
			return reader.result(fmt.Errorf("%s: %w", name, err))
		}
	}
}

// LoadHashed reads the transcript in dir as Load does, and checks each
// contribution's state has the sha256 its entry gives, reading each state
// once and replaying none, as Check does: it says nothing of whether each is
// a valid step, which holds only for a directory whose contributions were
// each checked as they came in (a coordinator's own). An entry with no state
// beside it is no contribution, nor is a last state with no entry, as for
// Load.
func LoadHashed(dir string) (Transcript, error) {
	t, err := Load(dir)
	if err != nil {
		return t, err
	}
	for _, e := range t.Contributions {
		h, _, err := HashFile(Path(dir, e.Index))
		if err != nil {
			return t, err
		}
		if got := hex.EncodeToString(h[:]); got != e.SHA256 {
			return t, fmt.Errorf("state %d has sha256 %s, but its entry says %s", e.Index, got, e.SHA256)
		}
	}
	return t, nil
}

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

// Phase2Start is what a Phase 2 starts from: the SRS phase1-seal wrote, and
// the circuits (ceremony.CircuitsIn). CheckStart recomputes the start from
// them, as phase2-seal does.
type Phase2Start struct {
	SRS      ceremony.SRS // the SRS, pinned to the sha256 announced for it
	Circuits []ceremony.Circuit
}

// ErrStartNotChecked is a Phase 2 checked without what it starts from: every
// step may be valid, but on top of a start that nothing checked.
var ErrStartNotChecked = errors.New("the start of this Phase 2 was not checked: it is made from the SRS and the circuits, so give them (-srs and -r1cs, as phase2-seal takes them)")

// Check checks the phase in dir from end to end:
//   - state-0 is the real start of its phase (CheckStart): for a Phase 2,
//     which Check cannot recompute, it checks every step and then returns
//     ErrStartNotChecked (CheckWith recomputes it);
//   - every state file has the sha256 its entry says;
//   - every contribution is a valid step on top of the state before it
//     (ceremony.Check).
//
// It reports each step to out.
func Check(dir string, out io.Writer) (Transcript, error) { return CheckWith(dir, nil, out) }

// CheckWith is Check, recomputing a Phase 2's start from p2.
func CheckWith(dir string, p2 *Phase2Start, out io.Writer) (Transcript, error) {
	t, err := Load(dir)
	if err != nil {
		return t, err
	}
	startErr := CheckStart(dir, p2, out)
	if startErr != nil && !errors.Is(startErr, ErrStartNotChecked) {
		return t, startErr
	}
	for _, e := range t.Contributions {
		if err := checkStep(dir, e, out); err != nil {
			return t, err
		}
	}
	return t, startErr
}

// CheckStart checks that state-0 in dir is the real start of its phase: for
// a Phase 1, the start of every Phase 1 of its size; for a Phase 2, the start
// recomputed from p2, or ErrStartNotChecked without it.
func CheckStart(dir string, p2 *Phase2Start, out io.Writer) (err error) {
	info, err := ceremony.Inspect(Path(dir, 0))
	if err != nil {
		return err
	}
	if info.Kind == ceremony.KindPhase2 && p2 == nil {
		fmt.Fprintf(out, "state-0: the start of %s's Phase 2: NOT CHECKED, without the SRS and the circuits\n", info.Ceremony)
		return ErrStartNotChecked
	}
	if info.Kind != ceremony.KindPhase1 && info.Kind != ceremony.KindPhase2 {
		return fmt.Errorf("state-0 holds a %s, not the start of a phase", info.Kind)
	}
	if info.Kind == ceremony.KindPhase1 && p2 != nil {
		return errors.New("this is a Phase 1; -srs and -r1cs are for a Phase 2 opening")
	}
	tmp, err := os.MkdirTemp("", "ceremony-check-")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(tmp)) }()
	fresh := filepath.Join(tmp, "start")
	if info.Kind == ceremony.KindPhase1 {
		r, err := ceremony.NewPhase1(fresh, info.N)
		if err != nil {
			return err
		}
		if r.Hash != info.Hash {
			return fmt.Errorf("state-0 is not the start of a Phase 1 of domain %d: sha256 %x, want %x", info.N, info.Hash, r.Hash)
		}
		fmt.Fprintf(out, "state-0: the start of Phase 1 for domain %d\n", info.N)
		return nil
	}
	r, err := ceremony.NewPhase2(fresh, info.Ceremony, p2.SRS, p2.Circuits)
	if err != nil {
		return err
	}
	if r.Hash != info.Hash {
		return fmt.Errorf("state-0 is not the start of %s's Phase 2 from that SRS and those circuits: sha256 %x, want %x", info.Ceremony, info.Hash, r.Hash)
	}
	fmt.Fprintf(out, "state-0: the start of %s's Phase 2, recomputed from the SRS and the circuits\n", info.Ceremony)
	return nil
}

// checkStep checks contribution e in dir: its file has the sha256 its entry
// gives it, and it is a valid step on top of the state before it.
func checkStep(dir string, e Entry, out io.Writer) error {
	h, _, err := HashFile(Path(dir, e.Index))
	if err != nil {
		return err
	}
	if got := hex.EncodeToString(h[:]); got != e.SHA256 {
		return fmt.Errorf("state-%d has sha256 %s, its entry says %s", e.Index, got, e.SHA256)
	}
	if err := ceremony.Check(Path(dir, e.Index-1), Path(dir, e.Index)); err != nil {
		return fmt.Errorf("contribution %d (%q): %w", e.Index, e.Participant, err)
	}
	fmt.Fprintf(out, "state-%d: a valid contribution, attributed by the coordinator to %q%s, sha256 %s\n", e.Index, e.Participant, e.Account(), e.SHA256)
	return nil
}

// DefaultMaxBytes bounds what one Fetch downloads in all: room for hundreds
// of Phase 1 contributions at 2^18, of 50 MB each.
const DefaultMaxBytes = 64 << 30

// FetchOptions says what Fetch may do.
type FetchOptions struct {
	// Static reads a phase's directory published as it stands (state-<i>
	// and state-<i>.json), at a URL the coordinator does not serve, rather
	// than a coordinator: a copy it cannot answer each reader of differently
	// (audit H2). The entries end at the first the host answers 404 or 403
	// for (object storage answers 403 for a file it does not have), so it
	// is the head a verifier gives that says the copy is whole.
	Static bool
	// Sync lets Fetch make dir match what is served: move the states and
	// entries it contradicts, and those past its end, into a new
	// superseded-<time> directory inside dir. Without it, Fetch only adds to
	// a directory that is empty or holds what the served transcript agrees
	// with, and refuses anything else before it writes a file (audit L13):
	// a copy is evidence of what a host served, and a host serving a
	// different history later has changed its story (I4).
	Sync bool
	// Key is the coordinator's announced signing key, when it signs (ADR
	// 0009): a saved entry and a served one that are each signed with it as
	// the same contribution, and differ, are reported as equivocation, and
	// nothing is written, Sync or not.
	Key ed25519.PublicKey
	// Check checks each contribution as it is in place (as Check does),
	// stopping at the first that is not a valid step, before downloading
	// more. The start is not checked: CheckStart does that.
	Check bool
	// MaxBytes bounds what Fetch downloads in all; DefaultMaxBytes when 0.
	MaxBytes int64
	// MaxState bounds what Fetch downloads as one state;
	// ceremony.DefaultMaxState when 0.
	MaxState int64
}

// Fetch copies the transcript served at url into dir, in the layout Load
// reads, checking each state file against the sha256 the transcript gives
// it: a coordinator's, or with opt.Static a published copy of its
// directory. A state already in dir with the right sha256 is not downloaded
// again, so an interrupted fetch carries on. It writes only state files and
// their entries, never through a link.
func Fetch(ctx context.Context, client *http.Client, url, dir string, out io.Writer, opt FetchOptions) (Transcript, error) {
	if opt.MaxBytes <= 0 {
		opt.MaxBytes = DefaultMaxBytes
	}
	if opt.MaxState <= 0 {
		opt.MaxState = ceremony.DefaultMaxState
	}
	// Each file's address is built on the one given, its query kept (it can
	// carry what reaches the host); no message names it, as it can carry
	// credentials (the second review, 9).
	base, err := neturl.Parse(url)
	if err != nil || (base.Scheme != "http" && base.Scheme != "https") || base.Host == "" || base.Opaque != "" {
		return Transcript{}, errors.New("the address to download from is not an http or https address")
	}
	base.Fragment, base.RawFragment = "", ""
	at := func(path string) string {
		u := *base
		// On the path as given, its escapes kept: %2F stays a part of a
		// name, not a /.
		u.RawPath = strings.TrimSuffix(base.EscapedPath(), "/") + path
		var perr error
		if u.Path, perr = neturl.PathUnescape(u.RawPath); perr != nil {
			u.Path, u.RawPath = strings.TrimSuffix(base.Path, "/")+path, ""
		}
		return u.String()
	}
	stateURL := func(i int) string { return at(fmt.Sprintf("/v1/states/%d", i)) }
	// The saved start names the phase for independently comparing signatures.
	// An empty directory has no signed history to compare.
	phase := sync.OnceValue(func() string {
		start, err := ceremony.Inspect(Path(dir, 0))
		if err != nil {
			return ""
		}
		return Phase(start)
	})
	var t Transcript
	// The transcript's JSON is charged to the budget as it arrives, as the
	// states are, within MaxJSON in all, live or static (the remediation
	// review, other table; the second review, 15).
	budget := opt.MaxBytes
	if opt.Static {
		stateURL = func(i int) string { return at(fmt.Sprintf("/state-%d", i)) }
		t, err = fetchStatic(ctx, client, at, &budget, opt.Key != nil)
	} else {
		t, err = fetchTranscript(ctx, client, at("/v1/transcript"), &budget)
	}
	if err != nil {
		failed := fmt.Errorf("the transcript served: %w", err)
		if opt.Key != nil {
			if proof := savedConflict(dir, opt.Key, phase(), t.RecordsRead(err)); proof != nil {
				fmt.Fprintf(out, "NOT VERIFIED: %v\n", failed)
				return t, errors.Join(proof, failed)
			}
		}
		return t, failed
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return t, err
	}
	// Nothing is written before what dir holds is compared with what is
	// served, but for the start, staged beside it at a name of its own
	// when only state-0 names it: a fetch it then refuses has changed
	// nothing.
	downloaded := "" // state-0, when it was downloaded to learn its sha256
	if t.Start == "" {
		// A static copy of a phase with no contributions names its start
		// nowhere but in state-0: downloaded as any state is, beside it at
		// a name of its own (no file there is touched), it is what state-0
		// has.
		f, err := os.CreateTemp(dir, ".start-")
		if err != nil {
			return t, err
		}
		downloaded = f.Name()
		defer func() { _ = os.Remove(downloaded) }() // gone already, once in place
		if err := f.Close(); err != nil {
			return t, err
		}
		start, n, err := download(ctx, client, stateURL(0), dir, downloaded, "", min(opt.MaxState, budget))
		if err != nil {
			return t, fmt.Errorf("state 0: %w", err)
		}
		budget -= n
		t.Start = start
	}
	from, why, repair, err := contradicted(dir, t, opt.Key, phase)
	if err != nil {
		return t, err
	}
	if why != "" && opt.Key != nil && from >= 1 {
		// Two signed entries for one place: proof against the host, which no
		// -sync replaces (ADR 0009). Every place both hold is looked at, not
		// only the first that differs, before anything is written.
		if int(from) <= len(t.Contributions) {
			if proof := savedConflict(dir, opt.Key, phase(), t.Contributions[from-1:]); proof != nil {
				proof.Proof.Length = len(t.Contributions)
				return t, proof
			}
		}
	}
	if why != "" {
		switch {
		case !opt.Sync && repair:
			return t, errors.New(why + ": -sync replaces it with the entry served, keeping yours aside")
		case !opt.Sync:
			return t, errors.New(why + ": keep this copy, which is evidence of what was served before; " +
				"check into an empty directory (or -sync to replace it, keeping what it replaces)")
		}
		if err := supersede(dir, from, out); err != nil {
			return t, err
		}
	}
	for i := range len(t.Contributions) + 1 {
		hash, path := t.Start, Path(dir, uint32(i))
		var e Entry
		if i > 0 {
			e = t.Contributions[i-1]
			hash = e.SHA256
			// The entry first: an entry with no state is no contribution
			// (Load), so a copy cut short here is no longer than it was.
			// An entry already there is the one served: contradicted said
			// so.
			if _, err := os.Lstat(Path(dir, e.Index) + ".json"); errors.Is(err, os.ErrNotExist) {
				if err := saveEntry(dir, e); err != nil {
					return t, err
				}
			} else if err != nil {
				return t, err
			}
		}
		have, err := existing(path)
		if err != nil {
			return t, err
		}
		if i == 0 && have != hash && downloaded != "" {
			if err := os.Rename(downloaded, path); err != nil {
				return t, err
			}
			have = hash
		}
		if have != hash {
			fmt.Fprintf(out, "downloading state %d of %d\n", i, len(t.Contributions))
			_, n, err := download(ctx, client, stateURL(i), dir, path, hash, min(opt.MaxState, budget))
			if err != nil {
				return t, fmt.Errorf("state %d: %w", i, err)
			}
			budget -= n
		}
		if i > 0 && opt.Check {
			if err := checkStep(dir, e, out); err != nil {
				return t, err
			}
		}
	}
	return t, nil
}

// contradicted compares dir with t, writing nothing. It returns the first
// index from which dir holds something t contradicts (a state of another
// sha256, an entry that says otherwise, or, with key, one not signed with
// it where t's is, as contribution of phase, which repair reports: the
// copy's fault, not the host's; or states past t's end), and why; why is
// "" when dir holds nothing t contradicts.
func contradicted(dir string, t Transcript, key ed25519.PublicKey, phase func() string) (from uint32, why string, repair bool, err error) {
	for i := range len(t.Contributions) + 1 {
		hash := t.Start
		if i > 0 {
			hash = t.Contributions[i-1].SHA256
		}
		have, err := existing(Path(dir, uint32(i)))
		if err != nil {
			return 0, "", false, err
		}
		switch {
		case have == "" || have == hash:
		case i == 0:
			return 0, fmt.Sprintf("%s holds another phase: its state-0 has sha256 %s, the one served %s", dir, have, hash), false, nil
		default:
			return uint32(i), fmt.Sprintf("the host now serves a different contribution %d (sha256 %s) on top of the same chain as your copy, "+
				"which holds sha256 %s there: it has changed its story", i, hash, have), false, nil
		}
		if i == 0 {
			continue
		}
		saved, err := savedEntry(dir, uint32(i))
		if err != nil {
			return 0, "", false, err
		}
		if saved != nil && !SameEntry(*saved, t.Contributions[i-1]) {
			return uint32(i), fmt.Sprintf("the host now serves contribution %d's entry otherwise than your copy holds it "+
				"(by %q at %s, where your copy says by %q at %s): it has rewritten its record", i,
				t.Contributions[i-1].Participant, t.Contributions[i-1].At.Format(time.RFC3339), saved.Participant, saved.At.Format(time.RFC3339)), false, nil
		}
		// The same entry, its signature damaged or gone in the copy:
		// -sync replaces it, keeping it aside (the remediation review,
		// other table), where before no fetch could, and every verify with
		// the key refused the copy. (One saved before the coordinator
		// signed has no round, so is another entry, above.)
		if saved != nil && key != nil && saved.CheckSig(key, phase()) != nil && t.Contributions[i-1].CheckSig(key, phase()) == nil {
			return uint32(i), fmt.Sprintf("your copy holds contribution %d's entry not signed with the key, where the host serves it "+
				"signed", i), true, nil
		}
	}
	end := uint32(len(t.Contributions))
	for _, path := range []string{Path(dir, end+1), Path(dir, end+1) + ".json"} {
		switch _, err := os.Lstat(path); {
		case err == nil:
			return end + 1, fmt.Sprintf("your copy holds contribution %d, past the end of what the host now serves (%d contributions): "+
				"it has dropped contributions it served before", end+1, end), false, nil
		case !errors.Is(err, os.ErrNotExist):
			return 0, "", false, err
		}
	}
	return 0, "", false, nil
}

// savedConflict compares by the index in the signed statement. A damaged
// file position is irrelevant to an independently signed conflict.
func savedConflict(dir string, key ed25519.PublicKey, phase string, records []Entry) *ProofError {
	if phase == "" {
		return nil
	}
	for _, served := range records {
		saved, err := savedEntry(dir, served.Index)
		if err == nil && saved != nil && Equivocation(key, phase, *saved, served) {
			return Equivocated(key, phase, *saved, served, "the one this directory holds and the one now served")
		}
	}
	return nil
}

// savedEntry reads state i's entry in dir: nil when there is none, and one
// that does not parse is taken as contradicted, as an entry of nothing.
func savedEntry(dir string, i uint32) (*Entry, error) {
	path := Path(dir, i) + ".json"
	fi, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var e Entry
	if json.Unmarshal(data, &e) != nil {
		return &Entry{}, nil
	}
	return &e, nil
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

// supersede moves every state and entry in dir from index from on into a
// new directory, superseded-<time>, inside dir, rather than delete them
// (audit I4): what a host served before is evidence when it serves
// otherwise now.
func supersede(dir string, from uint32, out io.Writer) error {
	to := filepath.Join(dir, "superseded-"+time.Now().UTC().Format("20060102T150405.000000000Z"))
	if err := os.Mkdir(to, 0o755); err != nil {
		return err
	}
	moved := 0
	for i := from; ; i++ {
		found := false
		for _, name := range []string{fmt.Sprintf("state-%d", i), fmt.Sprintf("state-%d.json", i)} {
			switch err := os.Rename(filepath.Join(dir, name), filepath.Join(to, name)); {
			case err == nil:
				found = true
				moved++
			case !errors.Is(err, os.ErrNotExist):
				return err
			}
		}
		if !found {
			fmt.Fprintf(out, "Moved %d files that the host now contradicts into %s.\n", moved, to)
			return nil
		}
	}
}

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

// existing returns the sha256, in hex, of the state at path, or "" when
// there is none. Anything there but a regular file is refused: through a
// link, Fetch would read or write outside its directory.
func existing(path string) (string, error) {
	fi, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if !fi.Mode().IsRegular() {
		return "", fmt.Errorf("%s is not a regular file", path)
	}
	h, _, err := HashFile(path)
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(h[:]), nil
}

// saveEntry writes e beside its state in dir, through a new file renamed in
// place, so never through a link.
func saveEntry(dir string, e Entry) error {
	data, err := json.MarshalIndent(e, "", "  ")
	if err != nil {
		return err
	}
	f, err := durable.CreatePublic(dir, ".entry-")
	if err != nil {
		return err
	}
	_, err = f.Write(append(data, '\n'))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(f.Name(), Path(dir, e.Index)+".json")
	}
	if err != nil {
		return errors.Join(err, os.Remove(f.Name()))
	}
	return nil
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

// HashFile returns the sha256 and size of the file at path.
func HashFile(path string) ([32]byte, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return [32]byte{}, 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	var digest [32]byte
	copy(digest[:], h.Sum(nil))
	return digest, n, err
}
