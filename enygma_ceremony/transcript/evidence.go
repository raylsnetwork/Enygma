package transcript

import (
	"bytes"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"
)

// Equivocation reports whether a and b, two entries of phase, are each
// signed with key as the same contribution of the same run of the phase
// (one index, one round), and are not the same entry: the coordinator
// holding key said two things of one place in one chain.
func Equivocation(key ed25519.PublicKey, phase string, a, b Entry) bool {
	return a.Index == b.Index && a.Round == b.Round && !SameEntry(a, b) &&
		a.CheckSig(key, phase) == nil && b.CheckSig(key, phase) == nil
}

// Evidence prints a and b, two entries of phase that Equivocation found, as
// acceptances anyone can check with the key.
func Evidence(phase string, a, b Entry) string {
	var lines []string
	for _, e := range []Entry{a, b} {
		line, err := Acceptance{Phase: phase, Entry: e}.Line()
		if err != nil {
			line = fmt.Sprintf("(contribution %d's entry, which JSON cannot write: %v)", e.Index, err)
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}

// The verdicts a Proof carries.
const (
	VerdictEquivocation = "EQUIVOCATION"
	VerdictLeftOut      = "LEFT OUT"
)

// Proof is evidence against a coordinator that signs its acceptances (ADR
// 0009), whole, as one JSON document: what verify finds, for anyone to
// check with the key, and a LEFT OUT against an independently replayed chain
// (Check; ceremony check-evidence). An error line
// is cut short on a terminal; a Proof is printed and saved whole (the
// remediation review, §4).
type Proof struct {
	// Verdict is VerdictEquivocation, Records holding two contributions
	// the coordinator signed as one; or VerdictLeftOut, Records holding a
	// contribution it signed as accepted, which the chain ending at Head
	// ends before. HeadEntry records what index the coordinator signed for
	// the head hash. Only replay establishes its actual position.
	Verdict string `json:"verdict"`
	Key     string `json:"key"` // the coordinator's key, in hex
	Phase   string `json:"phase"`
	Round   uint64 `json:"round"`
	Index   uint32 `json:"index"` // the contribution's number
	// Head is the sha256 the chain checked ends at, given as the head
	// announced (-head); Length, how many contributions that chain holds;
	// HeadEntry, for LEFT OUT, the coordinator's signed entry of the
	// chain's last contribution (none for a chain of none). Where the chain
	// was downloaded from is not part of it: an address can carry the
	// credentials that reach it (the second review, 9).
	Head      string       `json:"head,omitempty"`
	Length    int          `json:"length"`
	HeadEntry *Entry       `json:"head_entry,omitempty"`
	Records   []Acceptance `json:"records"`
}

// Line is p as one line of JSON, in printable ASCII (asciiJSON), its
// records' times in UTC, as Acceptance.Line writes them.
func (p Proof) Line() (string, error) {
	p.Records = slices.Clone(p.Records)
	for i := range p.Records {
		p.Records[i].Entry.At = p.Records[i].Entry.At.UTC()
	}
	if p.HeadEntry != nil {
		h := *p.HeadEntry
		h.At = h.At.UTC()
		p.HeadEntry = &h
	}
	return asciiJSON(p)
}

// ProofError is what finds a Proof: its Error is the verdict, short, and
// the Proof is printed whole elsewhere.
type ProofError struct {
	Proof Proof
	msg   string
}

func (e *ProofError) Error() string { return e.msg }

// Equivocated is the ProofError for a and b, two entries of phase that
// Equivocation found with key; what says which two they are. Of the same
// sha256, they are two statements of one contribution, differing in its
// name, identity, time or the state built on: said so, not as two
// contributions (the second review, 3).
func Equivocated(key ed25519.PublicKey, phase string, a, b Entry, what string) *ProofError {
	signed := "two different contributions"
	if a.SHA256 == b.SHA256 {
		signed = fmt.Sprintf("two different records of one contribution, sha256 %s,", a.SHA256)
	}
	return &ProofError{
		Proof: Proof{Verdict: VerdictEquivocation, Key: hex.EncodeToString(key), Phase: phase, Round: a.Round, Index: a.Index,
			Records: []Acceptance{{Phase: phase, Entry: a}, {Phase: phase, Entry: b}}},
		msg: fmt.Sprintf("EQUIVOCATION: the coordinator signed %s as number %d of this run of the phase, %s", signed, a.Index, what),
	}
}

// LeftOut is the ProofError for a, an acceptance signed with key, of a
// contribution past the end of the chain ending at head, of length
// contributions, whose last is last (signed with key; nil for a chain of
// none), and which holds no contribution of a's sha256.
func LeftOut(key ed25519.PublicKey, a Acceptance, head string, length int, last *Entry) *ProofError {
	return &ProofError{
		Proof: Proof{Verdict: VerdictLeftOut, Key: hex.EncodeToString(key), Phase: a.Phase, Round: a.Entry.Round, Index: a.Entry.Index,
			Head: head, Length: length, HeadEntry: last, Records: []Acceptance{a}},
		msg: fmt.Sprintf("LEFT OUT: the coordinator signed its acceptance of contribution %d, sha256 %s, and the chain announced ends at "+
			"contribution %d, holding no contribution of that sha256: it accepted a contribution and left it out", a.Entry.Index, a.Entry.SHA256, length),
	}
}

// Check checks p with key, the key announced: p made for it, each record
// signed with it as contribution p.Index of p.Phase for drand round
// p.Round. For a well-formed omission claim it returns the authenticated
// statements and a non-nil error: only an independent replay can establish
// that the accepted bytes were left out.
func (p Proof) Check(key ed25519.PublicKey) (string, error) {
	if p.Key != hex.EncodeToString(key) {
		return "", fmt.Errorf("the evidence is of the key %q, not %x", p.Key, []byte(key))
	}
	for i, r := range p.Records {
		if r.Phase != p.Phase || r.Entry.Round != p.Round || r.Entry.Index != p.Index {
			return "", fmt.Errorf("record %d is not of contribution %d of the phase and drand round the evidence names", i+1, p.Index)
		}
		if err := r.Entry.CheckSig(key, r.Phase); err != nil {
			return "", fmt.Errorf("record %d: %w", i+1, err)
		}
	}
	switch p.Verdict {
	case VerdictEquivocation:
		if len(p.Records) != 2 || SameEntry(p.Records[0].Entry, p.Records[1].Entry) {
			return "", errors.New("EQUIVOCATION takes two records, of two different contributions")
		}
		a, b := p.Records[0].Entry, p.Records[1].Entry
		if a.SHA256 == b.SHA256 {
			// One contribution, said two ways: conflicting statements of
			// number Index, not two sets of bytes (the second review, 3).
			return fmt.Sprintf("PROVEN: the coordinator holding the key %x signed two different records of contribution %d of the run of "+
				"the phase %q with drand round %d, both of sha256 %s: by %q (%q) at %s on top of %s, and by %q (%q) at %s on top of %s. It made "+
				"two statements of one contribution: the bytes contributed are the same.", []byte(key), p.Index, p.Phase, p.Round, a.SHA256,
				a.Participant, a.Identity, a.At.UTC().Format(time.RFC3339Nano), a.Prev, b.Participant, b.Identity, b.At.UTC().Format(time.RFC3339Nano), b.Prev), nil
		}
		return fmt.Sprintf("PROVEN: the coordinator holding the key %x signed two different contributions as number %d of the run of "+
			"the phase %q with drand round %d: sha256 %s by %q at %s, and sha256 %s by %q at %s.", []byte(key), p.Index, p.Phase, p.Round,
			a.SHA256, a.Participant, a.At.UTC().Format(time.RFC3339Nano), b.SHA256, b.Participant, b.At.UTC().Format(time.RFC3339Nano)), nil
	case VerdictLeftOut:
		if len(p.Records) != 1 || p.Length < 0 || int64(p.Length) >= int64(p.Index) {
			return "", errors.New("LEFT OUT takes one record, and the head of a chain that ends before its contribution")
		}
		a := p.Records[0].Entry
		if !isSHA256(p.Head) {
			return "", errors.New("LEFT OUT takes the sha256 of the announced head")
		}
		statement := fmt.Sprintf("SIGNATURE VERIFIED: the coordinator signed acceptance of contribution %d, sha256 %s, on top of %s, for phase %q and drand round %d.",
			a.Index, a.SHA256, a.Prev, p.Phase, p.Round)
		if p.Length == 0 {
			if p.HeadEntry != nil {
				return "", errors.New("a chain of length zero has no head entry")
			}
			if a.Index == 1 && a.Prev != p.Head {
				return "", errors.New("the acceptance of contribution 1 names a different predecessor from the claimed start")
			}
		} else {
			h := p.HeadEntry
			if h == nil || h.Index != uint32(p.Length) || h.SHA256 != p.Head || h.Round != p.Round {
				return "", errors.New("LEFT OUT takes a signed entry matching the claimed head, index and round")
			}
			if err := h.CheckSig(key, p.Phase); err != nil {
				return "", fmt.Errorf("the head's entry: %w", err)
			}
			if a.SHA256 == h.SHA256 {
				return "", fmt.Errorf("the accepted sha256 is the head's: both records name %s", a.SHA256)
			}
			statement += fmt.Sprintf(" The coordinator also signed sha256 %s as contribution %d of this run.", h.SHA256, h.Index)
		}
		// The signer can assign any index to a hash, including index 1 to
		// a state built on a later contribution. Only replay establishes
		// the length, membership and true start of the announced chain.
		return statement, errUnverifiedOmission
	}
	return "", fmt.Errorf("a verdict %q, which evidence never has", p.Verdict)
}

var errUnverifiedOmission = errors.New("the signed records alone cannot establish an omission. " + checkAtHead)

const checkAtHead = "Save records[0] as an acceptance file. Replay an independent copy with ceremony verify -dir DIR -head HEAD -key KEY -drand ROUND -accepted FILE, using the announced head, key and round. " +
	"For Phase 1 add -size N. For Phase 2 add -ceremony NAME -srs SRS -srs-sha256 DIGEST -r1cs DIR, with the independently resealed Phase 1 digest and the announced circuits. Add -circuits NAMES if the circuit directory has no keys.json."

// MaxProof is the most of a Proof's JSON ReadProof reads.
const MaxProof = 1 << 20

// ReadProof reads evidence as verify writes it: one JSON document, of at
// most MaxProof bytes. Older files may have an unsigned source address,
// which is discarded before any proof can be printed again.
func ReadProof(r io.Reader) (Proof, error) {
	data, err := io.ReadAll(io.LimitReader(r, MaxProof+1))
	if err != nil {
		return Proof{}, err
	}
	if len(data) > MaxProof {
		return Proof{}, fmt.Errorf("more than %d bytes: not evidence as verify writes it", MaxProof)
	}
	// Saved on Windows, it may open with a byte order mark: UTF-8's is
	// dropped; UTF-16 (PowerShell 5.1's >) is named, as for an acceptance.
	if bytes.HasPrefix(data, []byte("\xff\xfe")) || bytes.HasPrefix(data, []byte("\xfe\xff")) {
		return Proof{}, errors.New("the evidence is saved as UTF-16: save it as UTF-8 (in PowerShell, Set-Content -Encoding utf8)")
	}
	d := json.NewDecoder(bytes.NewReader(bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))))
	d.DisallowUnknownFields()
	var saved struct {
		Proof
		Source string `json:"source"`
	}
	if err := d.Decode(&saved); err != nil {
		return Proof{}, fmt.Errorf("not evidence as verify writes it: %w", err)
	}
	if _, err := d.Token(); err != io.EOF {
		return Proof{}, errors.New("more than one JSON document: give each piece of evidence alone")
	}
	return saved.Proof, nil
}
