package transcript

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"enygma_ceremony/ceremony"
)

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
	fmt.Fprintf(out, "state-%d: a valid contribution by %q%s, sha256 %s\n", e.Index, e.Participant, e.Account(), e.SHA256)
	return nil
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
