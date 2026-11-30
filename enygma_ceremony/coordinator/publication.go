package coordinator

import (
	"bytes"
	"cmp"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"enygma_ceremony/internal/durable"
	"enygma_ceremony/transcript"
)

// The decision is durable before a signed entry becomes visible, even to
// a reader of temporary files. Recovery reproduces the exact bytes with the
// same key (Ed25519 is deterministic) and checks their originally saved
// digest. The private journal itself contains no usable signature.
type publication struct {
	Entry  transcript.Entry `json:"entry"`
	Digest string           `json:"record_sha256"`
	Round  uint64           `json:"phase_round"`
}

const pendingFile = "publication-pending.json"

func pendingPath(dir string) string { return filepath.Join(dir, pendingFile) }

// CheckPublication refuses a phase with an unresolved publication. A sealer
// calls it before using a coordinator's directory, including after a crash.
func CheckPublication(dir string) error {
	_, err := os.Lstat(pendingPath(dir))
	switch {
	case errors.Is(err, os.ErrNotExist):
		return nil
	case err != nil:
		return err
	default:
		return errors.New("the phase has an unresolved contribution publication: do not announce or seal it. Restart the coordinator for recovery. If a scheduled publication remains unresolved, run the phase again from a fresh start")
	}
}

func entryBytes(e transcript.Entry) ([]byte, error) {
	b, err := json.MarshalIndent(e, "", "  ")
	return append(b, '\n'), err
}

func (s *Server) saveDecision(e transcript.Entry, record []byte) error {
	e.Sig = ""
	p := publication{Entry: e, Digest: fmt.Sprintf("%x", sha256.Sum256(record)), Round: s.round}
	data, err := json.Marshal(p)
	if err != nil {
		return err
	}
	return s.publishFile(pendingPath(s.cfg.Dir), data, os.CreateTemp)
}

// recoverPublication runs under the phase lock before New can set aside a
// state. It never overwrites a conflicting record or signs a replacement.
// If a scheduled publication was interrupted, the marker cannot establish
// that it finished before the cutoff. Preserve it and hold the entire phase,
// including across another restart or a backward clock adjustment.
func (s *Server) recoverPublication() error {
	dir := s.cfg.Dir
	data, err := os.ReadFile(pendingPath(dir))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var p publication
	if err := json.Unmarshal(data, &p); err != nil {
		return err
	}
	e := p.Entry
	if e.Index == 0 || e.Sig != "" {
		return errors.New("invalid pending contribution")
	}
	if s.cfg.SignKey != nil {
		e = transcript.Sign(s.cfg.SignKey, s.phase, e)
	}
	record, err := entryBytes(e)
	if err != nil {
		return err
	}
	if fmt.Sprintf("%x", sha256.Sum256(record)) != p.Digest {
		return errors.New("the pending entry does not match its saved digest: recover with the original phase and signing key")
	}
	path := s.path(e.Index)
	hash, _, err := transcript.HashFile(path)
	if err != nil {
		return err
	}
	if hex.EncodeToString(hash[:]) != e.SHA256 {
		return fmt.Errorf("pending contribution %d does not match the saved state", e.Index)
	}
	present, err := os.ReadFile(path + ".json")
	switch {
	case errors.Is(err, os.ErrNotExist):
		t, err := transcript.Load(dir)
		if err != nil {
			return err
		}
		if uint32(len(t.Contributions))+1 != e.Index || t.Latest() != e.Prev {
			return errors.New("pending contribution does not extend the saved chain")
		}
		if err := durable.WriteFile(dir, filepath.Base(path)+".json", record); err != nil {
			return err
		}
	case err != nil:
		return err
	case !bytes.Equal(present, record):
		return fmt.Errorf("public record for state %d conflicts with the pending decision", e.Index)
	}
	if p.Round != 0 || e.Round != 0 || s.cfg.DrandRound != 0 {
		s.missed = e.Index
		s.final = true
		s.cfg.Log.Printf("Contribution %d has no confirmed publication before the cutoff. Do not announce or seal this phase. Start a fresh phase.", e.Index)
		return nil
	}
	if err := os.Remove(pendingPath(dir)); err != nil {
		return err
	}
	return durable.SyncDir(dir)
}

// checkSigned checks that t, the phase so far, is signed as s signs
// (Config.SignKey): every entry with its key and one round, or, when it
// signs nothing, none. It sets the round s signs with: DrandRound, or that
// of the phase's signed contributions, or that of its closed marker.
func (s *Server) checkSigned(t transcript.Transcript) error {
	if s.cfg.SignKey == nil {
		for _, e := range t.Contributions {
			if e.Sig != "" {
				return fmt.Errorf("coordinator: contribution %d is signed: a phase is signed from its first contribution on, so give the key it signs with", e.Index)
			}
		}
		return nil
	}
	for _, e := range t.Contributions {
		if e.Sig == "" {
			return fmt.Errorf("coordinator: contribution %d is not signed: a phase is signed from its first contribution or not at all", e.Index)
		}
	}
	_, closed, err := ClosedWith(s.cfg.Dir)
	if err != nil {
		return err
	}
	round := s.cfg.DrandRound
	if round == 0 && len(t.Contributions) > 0 {
		round = t.Contributions[0].Round
	}
	if closed != 0 && round != 0 && closed != round {
		return fmt.Errorf("coordinator: the phase closed with drand round %d (%s), and its contributions are signed for %d: one run of a phase has one round", closed, ClosedFile, round)
	}
	if round = cmp.Or(round, closed); round == 0 {
		return errors.New("coordinator: signing takes the phase's drand round, which each signature names, telling this run of the phase from any other: " +
			"coordinate takes it as -drand; append signs with the round of the phase's contributions, or of its closed marker, so it adds none to a phase " +
			"that has neither")
	}
	for _, e := range t.Contributions {
		if e.Round != round {
			return fmt.Errorf("coordinator: contribution %d is signed for drand round %d, not %d: one run of a phase has one round", e.Index, e.Round, round)
		}
		if err := e.CheckSig(s.cfg.SignKey.Public().(ed25519.PublicKey), s.phase); err != nil {
			return fmt.Errorf("coordinator: %w, the one given", err)
		}
	}
	s.signRound = round
	return nil
}

// entryTime is the time an entry is stamped with: now, or the entry
// before's, should the clock have gone back (corrected after a reboot, or
// the phase moved to another host). The times stay in order, as a seal
// holds them to be, which a signature makes it too late to mend after
// (audit L12). s.mu is held.
func (s *Server) entryTime(now time.Time) time.Time {
	if n := len(s.entries); n > 0 && now.Before(s.entries[n-1].At) {
		s.cfg.Log.Printf("WARNING: the clock reads %s, before contribution %d's time, %s: it went back; the next is stamped with that time, "+
			"and the beacon round's cut-off reads the clock as it is: set it right", now.UTC().Format(time.RFC3339Nano), n,
			s.entries[n-1].At.UTC().Format(time.RFC3339Nano))
		return s.entries[n-1].At.UTC()
	}
	return now.UTC()
}

// Unsynced returns the state whose publication or journal cleanup failed.
// It is zero on a healthy run.
func (s *Server) Unsynced() uint32 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.unsynced
}

// SignRound is the drand round s signs with (Config.SignKey); zero when it
// signs nothing.
func (s *Server) SignRound() uint64 { return s.signRound }

// sign signs e, when s signs (Config.SignKey): its round, then its
// signature.
func (s *Server) sign(e transcript.Entry) transcript.Entry {
	if s.cfg.SignKey == nil {
		return e
	}
	e.Round = s.signRound
	return transcript.Sign(s.cfg.SignKey, s.phase, e)
}

// add saves the state, saves a recoverable decision, then publishes its
// signed entry. Once the decision is written, its index can never be
// reused. A scheduled publication may clear the decision only after its
// public name is durable and the clock is still before the cutoff.
// The caller holds writer and mu; readers may observe the committed head
// while the journal removal is made durable.
func (s *Server) add(tmp string, hash [32]byte, prev state, e transcript.Entry) (transcript.Entry, error) {
	now := s.cfg.now()
	if err := s.sealable(now); err != nil {
		return transcript.Entry{}, fmt.Errorf("%w: %v", errLate, err)
	}
	switch {
	case s.final:
		return transcript.Entry{}, errFinal
	case s.unsynced != 0:
		return transcript.Entry{}, fmt.Errorf("publication of state %d is unresolved: nothing is added on top of it until the coordinator is "+
			"started again", s.unsynced)
	}
	e.Index, e.SHA256, e.Prev, e.At = prev.index+1, hex.EncodeToString(hash[:]), hex.EncodeToString(prev.hash[:]), s.entryTime(now)
	e = s.sign(e)
	record, err := entryBytes(e)
	if err != nil {
		return transcript.Entry{}, err
	}
	path := s.path(e.Index)
	if err := os.Rename(tmp, path); err != nil {
		return transcript.Entry{}, err
	}
	if err := s.cfg.syncDir(s.cfg.Dir); err != nil {
		s.cfg.Log.Printf("WARNING: the phase's directory could not be synced (%v): check the filesystem (the kernel's log; remount it) "+
			"before more contributions come in", err)
		return transcript.Entry{}, s.setAside(e.Index, fmt.Errorf("syncing its state: %w", err))
	}
	// Saved, but storage slow to sync can have taken it past the cut-off:
	// not added then, as were it checked so late (the second review, 4).
	if err := s.sealable(s.cfg.now()); err != nil {
		return transcript.Entry{}, s.setAside(e.Index, fmt.Errorf("%w: its state was saved only then: %v", errLate, err))
	}
	// Even a failed sync of the private decision may have left it in place.
	// Freeze on every error from here; only recovery may resolve this index.
	if err := s.saveDecision(e, record); err != nil {
		s.unsynced = e.Index
		return e, fmt.Errorf("%w: saving the publication decision: %v", errUncertain, err)
	}
	if err := s.publishFile(path+".json", record, durable.CreatePublic); err != nil {
		s.unsynced = e.Index
		return e, fmt.Errorf("%w: %v", errUncertain, err)
	}
	size := prev.size
	if fi, err := os.Stat(path); err == nil {
		size = fi.Size()
	}
	s.done[identity(e.Identity)] = len(s.entries)
	s.entries = append(s.entries, e)
	s.transcriptJSON = nil
	s.latest = state{index: e.Index, hash: hash, size: size}
	if cutoffErr := s.sealable(s.cfg.now()); cutoffErr != nil {
		s.missed = e.Index
		s.final = true
		return e, fmt.Errorf("%w: %v", errMissedCutoff, cutoffErr)
	}
	// The head can now be announced. Clearing the marker is housekeeping:
	// never hold up Freeze, status or transcript readers on this I/O.
	// Wait for its deletion to be durable before an HTTP reply or poll
	// may say Done, so a subsequent crash cannot resurrect this marker.
	s.completing = e.Index
	s.mu.Unlock()
	if strings.HasPrefix(e.Identity, "hand:") {
		s.cfg.Log.Printf("By-hand state %d is durably published, head sha256 %s. Check the planned contributors. For a scheduled phase, only a head independently announced before the beacon is eligible.", e.Index, e.SHA256)
	}
	err = os.Remove(pendingPath(s.cfg.Dir))
	if err == nil {
		err = s.cfg.syncDir(s.cfg.Dir)
	}
	s.mu.Lock()
	s.completing = 0
	if err != nil {
		s.unsynced = e.Index
		return e, fmt.Errorf("%w: clearing the publication decision: %v", errUncertain, err)
	}
	return e, nil
}

// errLate is add's error for a contribution not added as too near the
// phase's beacon round (sealable): before anything was put in place, or
// once its state was saved, which is then kept aside (UncommittedDir).
var errLate = errors.New("too near the phase's beacon round to be added")

// errFinal is add's error once the phase's transcript is final in this run
// (Freeze).
var errFinal = errors.New("the phase's transcript is final in this run: its head was printed")

// UncommittedDir, in a phase's directory, keeps the states put in place
// that no entry followed (add): saved past the cut-off, their directory not
// synced, or the coordinator stopped while saving them; and a signed entry
// a coordinator from before left with no state. None is in any transcript:
// each is kept for the operator to look at.
const UncommittedDir = "uncommitted"

// publishFile stages a complete file under incoming, then makes its final
// name in the phase directory durable. The journal is private and a public
// entry readable by all (create).
func (s *Server) publishFile(path string, data []byte, create func(string, string) (*os.File, error)) error {
	f, err := create(filepath.Join(s.cfg.Dir, "incoming"), "entry-")
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		return errors.Join(err, os.Remove(f.Name()))
	}
	return s.cfg.syncDir(s.cfg.Dir)
}

// MissedPublication is the index whose timely publication could not be
// established. A nonzero value disqualifies the phase from sealing.
func (s *Server) MissedPublication() uint32 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.missed
}

var errMissedCutoff = errors.New("publication was not confirmed before the beacon cutoff: do not announce or seal this phase. Run it again from a new start with a new round")

// setAside moves state i, put in place by add but not added, why, into
// UncommittedDir, and returns why, saying so. Left in place, it has no
// entry, so no reader takes it, and New sets it aside. s.mu is held.
func (s *Server) setAside(i uint32, why error) error {
	to, err := moveAside(s.cfg.Dir, s.path(i))
	switch {
	case to == "":
		s.cfg.Log.Printf("WARNING: state %d was put in place but not added (%v), and could not be set aside: %v; with no entry, it is in "+
			"no transcript, and the coordinator started next sets it aside", i, why, err)
		return why
	case err != nil:
		s.cfg.Log.Printf("WARNING: state %d was put in place but not added (%v): kept aside as %s, in no transcript, but %v", i, why, to, err)
	default:
		s.cfg.Log.Printf("WARNING: state %d was put in place but not added (%v): kept aside as %s, in no transcript", i, why, to)
	}
	return fmt.Errorf("%w; the state is kept aside, in no transcript", why)
}

// moveAside moves the file at path, in the phase directory dir, into its
// UncommittedDir, the coordinator's alone (an entry an older coordinator
// left there is signed), under a name of its own, and syncs both
// directories. It returns where the file went, "" when it did not move.
func moveAside(dir, path string) (string, error) {
	aside := filepath.Join(dir, UncommittedDir)
	if err := os.MkdirAll(aside, 0o700); err != nil {
		return "", err
	}
	to := filepath.Join(aside, filepath.Base(path)+"."+time.Now().UTC().Format("20060102T150405.000000000Z"))
	if err := os.Rename(path, to); err != nil {
		return "", err
	}
	if err := errors.Join(durable.SyncDir(aside), durable.SyncDir(dir)); err != nil {
		return to, fmt.Errorf("its directories could not be synced: %w", err)
	}
	return to, nil
}

// errUncertain holds the phase for recovery following a publication or
// housekeeping failure. No Done response can be returned for that entry.
var errUncertain = errors.New("the coordinator could not confirm completion of the publication")
