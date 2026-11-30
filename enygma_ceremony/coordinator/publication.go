package coordinator

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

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
