package transcript

import (
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	neturl "net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"enygma_ceremony/ceremony"
	"enygma_ceremony/internal/durable"
)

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
