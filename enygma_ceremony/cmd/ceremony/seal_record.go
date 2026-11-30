package main

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"enygma_ceremony/ceremony"
	"enygma_ceremony/coordinator"
	"enygma_ceremony/internal/durable"
	"enygma_ceremony/transcript"
)

// sealRecord is what a seal writes beside what it sealed: which chain, which
// beacon, which circuits and keys, so that anyone resealing can compare.
type sealRecord struct {
	Kind          string          `json:"kind"` // srs or keys
	Ceremony      string          `json:"ceremony,omitzero"`
	Head          string          `json:"head"` // sha256 of the last contribution sealed
	Contributions int             `json:"contributions"`
	Beacon        beaconRecord    `json:"beacon"`
	SRS           string          `json:"srs_sha256"`         // Phase 1: the SRS written; Phase 2: the SRS it started from
	Phase1        *phase1Record   `json:"phase1,omitzero"`    // Phase 2: what that SRS was sealed from (audit H1)
	Included      []string        `json:"included,omitzero"`  // receipts found in the chain sealed (-include)
	Rehearsal     bool            `json:"rehearsal,omitzero"` // sealed with -rehearsal: fit for a rehearsal only, which verify-keys refuses
	Circuits      []circuitRecord `json:"circuits,omitzero"`
	SealedBy      string          `json:"sealed_by,omitzero"` // the commit of the program that sealed
}

// phase1Record is what a Phase 2's SRS was sealed from, as the SRS says.
type phase1Record struct {
	Head          string    `json:"head"`
	Contributions uint32    `json:"contributions"`
	DrandRound    uint64    `json:"drand_round,omitzero"`
	CloseAt       time.Time `json:"close_at,omitzero"`
	Unverified    bool      `json:"unverified,omitzero"` // a rehearsal's: its beacon not from drand
}

// circuitRecord is one circuit of a sealed Phase 2: its constraint system's
// sha256, and its keys' paths and sha256s.
type circuitRecord struct {
	Name   string `json:"name"`
	R1CS   string `json:"r1cs_sha256"`
	PK     string `json:"pk"`
	PKHash string `json:"pk_sha256"`
	VK     string `json:"vk"`
	VKHash string `json:"vk_sha256"`
}

// writeRecord writes r as JSON at path, which must not exist. It is a
// seal's last output, its mark that the seal is done, so it appears whole
// or not at all: written beside path, synced, linked into place (never over
// a file there), and its directory synced (audit I8).
func writeRecord(path string, r sealRecord) error {
	r.SealedBy = coordinator.Version()
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	f, err := durable.CreatePublic(dir, "."+filepath.Base(path)+".")
	if err != nil {
		return err
	}
	_, err = f.Write(append(data, '\n'))
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Link(f.Name(), path)
	}
	// The name written beside goes before the directory is synced: a crash
	// leaves the record, not a second copy of it under another name.
	rerr := os.Remove(f.Name())
	if err != nil {
		return errors.Join(err, rerr)
	}
	switch serr := durable.SyncDir(dir); {
	case serr != nil:
		return fmt.Errorf("%w: %w", errRecordUnsynced, errors.Join(rerr, serr))
	case rerr != nil: // the seal is done; only the name written beside is left
		return fmt.Errorf("%w, and the seal done, but %s, written beside it, is left over: remove it (%w)", errRecordInPlace, f.Name(), rerr)
	}
	return nil
}

// errRecordInPlace is writeRecord's error once the record is in place: what
// failed after (a sync, a name to remove) leaves the seal it ends complete.
// errRecordUnsynced is the one where the record's directory could not be
// synced, so the record may not be on disk yet.
var (
	errRecordInPlace  = errors.New("the record is in place")
	errRecordUnsynced = fmt.Errorf("%w, but its directory could not be synced", errRecordInPlace)
)

// outputDir makes the directory a seal writes into, syncing what it makes,
// and checks it takes hard links and a sync (durable.CheckDir): before the
// hours a seal can take, not after (audit I8).
func outputDir(dir string) error {
	if err := durable.MkdirAll(dir); err != nil {
		return err
	}
	return durable.CheckDir(dir)
}

// keysCollide refuses a Phase 2 seal's outputs that would land on one
// another (the remediation review, other table): two paths one file where
// letter case is not told apart (macOS's and Windows' file systems), a key
// named as the record is, or one output a directory another is written
// under. A key path is printable ASCII, no name in it ending in "." or " ",
// nor holding "~" and a digit: macOS's file systems take two spellings of
// one accented letter as one name, Windows drops a name's trailing dots and
// spaces, and NTFS may give a file a short name such as PAYMEN~1.KEY, so
// with those no comparison here would tell what one file system holds as
// one file. ceremony.CircuitsIn refuses two keys at one path as written.
func keysCollide(circuits []ceremony.Circuit) error {
	paths := []string{phase2SealFile}
	for _, c := range circuits {
		for _, k := range []string{c.PK, c.VK} {
			k = filepath.ToSlash(filepath.Clean(k))
			if strings.IndexFunc(k, func(r rune) bool { return r < 0x20 || r > 0x7e }) >= 0 {
				return fmt.Errorf("%s's key path %q holds a character beyond printable ASCII", c.Name, k)
			}
			for _, name := range strings.Split(k, "/") {
				if strings.HasSuffix(name, ".") || strings.HasSuffix(name, " ") {
					return fmt.Errorf("%s's key path %q has a name ending in a dot or a space, which Windows drops", c.Name, k)
				}
				for i := 0; i+1 < len(name); i++ {
					if name[i] == '~' && name[i+1] >= '0' && name[i+1] <= '9' {
						return fmt.Errorf("%s's key path %q has a name like a Windows short name (~ and a digit), which another file may have", c.Name, k)
					}
				}
			}
			paths = append(paths, k)
		}
	}
	for i, a := range paths {
		for _, b := range paths[i+1:] {
			la, lb := strings.ToLower(a), strings.ToLower(b)
			switch {
			case la == lb:
				return fmt.Errorf("two of the seal's outputs, %s and %s, would be one file where letter case is not told apart", a, b)
			case strings.HasPrefix(lb, la+"/"), strings.HasPrefix(la, lb+"/"):
				return fmt.Errorf("of the seal's outputs %s and %s, one is a directory the other is written under", a, b)
			}
		}
	}
	return nil
}

// mustBeNew refuses if any of a seal's outputs is there already, or cannot
// be checked: before the hours a seal can take, not after (audit I8).
func mustBeNew(paths ...string) error {
	for _, p := range paths {
		if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("%s: an output is there already, or cannot be checked (%v)", p, err)
		}
	}
	return nil
}

// hashHex is the sha256, in hex, of the file at path.
func hashHex(path string) (string, error) {
	h, _, err := transcript.HashFile(path)
	return hex.EncodeToString(h[:]), err
}
