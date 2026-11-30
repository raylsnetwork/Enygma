package transcript

import (
	"bytes"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf16"

	"enygma_ceremony/ceremony"
)

// A coordinator with a signing key signs every contribution it accepts, in
// its entry (ADR 0009): the key is announced, and built into the
// participant's program, which takes an acceptance only signed with it. A
// participant then holds the coordinator's signed word that it accepted
// their contribution as number i of the phase; a chain announced without it
// is a coordinator that signed two contributions as number i, or accepted
// one and left it out, and anyone can check either with the key (the second
// with the head announced too; audit H2). The head-bound check (ADR 0007)
// still decides what counts: a coordinator holding its key can sign a
// fork, but no longer without leaving proof of it; and a network attacker
// without the key can only refuse.

// signedPrefix opens every message a coordinator signs, so that no
// signature over anything else is one over an acceptance.
const signedPrefix = "enygma-ceremony acceptance v1\n"

// Phase names the phase that info, a state of it, belongs to, as a
// signature names it: what every state of the phase holds alike, and which
// makes its start (a Phase 1's domain size; a Phase 2's protocol, the SRS it
// starts from, and its circuits with their constraint systems). Any state of
// the phase gives the same name, so the participant's program checks it
// against the state it contributed to, which it showed them to compare with
// the announcement. Empty for anything else.
func Phase(info ceremony.Info) string {
	switch info.Kind {
	case ceremony.KindPhase1:
		return fmt.Sprintf("phase1 domain %d", info.N)
	case ceremony.KindPhase2:
		r1cs := make([]string, len(info.R1CS))
		for i, h := range info.R1CS {
			r1cs[i] = hex.EncodeToString(h[:])
		}
		return fmt.Sprintf("phase2 %s srs %x circuits %s r1cs %s", info.Ceremony, info.SRS, strings.Join(info.Circuits, ","), strings.Join(r1cs, ","))
	}
	return ""
}

// Signed is the message a coordinator signs for entry e of phase (Phase):
// every field of e but its signature, one per line, the names quoted as Go
// quotes them (strconv.Quote) and the time in UTC as RFC 3339 with
// nanoseconds. The phase and the round name one run of one phase: every
// Phase 1 of a size is the same phase, and a run again has a round of its
// own.
func Signed(phase string, e Entry) []byte {
	var b strings.Builder
	b.WriteString(signedPrefix)
	fmt.Fprintf(&b, "phase %s\nround %d\nindex %d\nprev %s\nsha256 %s\nidentity %s\nparticipant %s\nat %s\n",
		phase, e.Round, e.Index, e.Prev, e.SHA256, strconv.Quote(e.Identity), strconv.Quote(e.Participant),
		e.At.UTC().Format(time.RFC3339Nano))
	return []byte(b.String())
}

// Sign returns e signed with key, as contribution e.Index of phase: its Sig
// set over Signed. e.Round is what it holds.
func Sign(key ed25519.PrivateKey, phase string, e Entry) Entry {
	e.Sig = ""
	e.Sig = hex.EncodeToString(ed25519.Sign(key, Signed(phase, e)))
	return e
}

// CheckSig checks that e is signed with key, as contribution e.Index of
// phase, and that it is an entry fit to show: a contribution's index, each
// sha256 a sha256, the names text with no control characters.
func (e Entry) CheckSig(key ed25519.PublicKey, phase string) error {
	switch {
	case len(key) != ed25519.PublicKeySize:
		return errors.New("no signing key to check it with")
	case phase == "" || strings.IndexFunc(phase, func(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) }) >= 0:
		// One line of text to compare with the announcement: nothing in it
		// may act on a terminal, or reorder what is around it.
		return fmt.Errorf("contribution %d's acceptance names no phase, or one holding control characters", e.Index)
	case e.Index == 0:
		return errors.New("an acceptance of state 0, the start, which is no contribution")
	case e.Round == 0:
		return fmt.Errorf("contribution %d's entry names no drand round: every run of a phase that signs has one", e.Index)
	case !isSHA256(e.Prev) || !isSHA256(e.SHA256):
		return fmt.Errorf("contribution %d's entry names something that is not a sha256", e.Index)
	case e.Sig == "":
		return fmt.Errorf("contribution %d's entry is not signed", e.Index)
	}
	if err := checkName(e.Participant); err != nil {
		return fmt.Errorf("contribution %d: %w", e.Index, err)
	}
	if err := checkName(e.Identity); err != nil {
		return fmt.Errorf("contribution %d's identity: %w", e.Index, err)
	}
	sig, err := hex.DecodeString(e.Sig)
	if err != nil || strings.ToLower(e.Sig) != e.Sig || !ed25519.Verify(key, Signed(phase, e), sig) {
		return fmt.Errorf("contribution %d's entry is not signed with the key %x", e.Index, []byte(key))
	}
	return nil
}

// CheckSigned checks that every contribution in t, of phase, is signed with
// key, all for the one drand round, which it returns (zero for a phase with
// none).
func CheckSigned(t Transcript, key ed25519.PublicKey, phase string) (uint64, error) {
	var round uint64
	for _, e := range t.Contributions {
		if err := e.CheckSig(key, phase); err != nil {
			return 0, err
		}
		if e.Index == 1 {
			round = e.Round
		} else if e.Round != round {
			return 0, fmt.Errorf("contribution %d is signed for drand round %d, contribution 1 for %d: one run of a phase has one round", e.Index, e.Round, round)
		}
	}
	return round, nil
}

// ParseKey reads a signing key's public half, as announced: 64 hex digits.
func ParseKey(s string) (ed25519.PublicKey, error) {
	b, err := hex.DecodeString(strings.TrimSpace(s))
	if err != nil || len(b) != ed25519.PublicKeySize {
		return nil, fmt.Errorf("%q is not a signing key: 64 hex digits", s)
	}
	return ed25519.PublicKey(b), nil
}

// Acceptance is a coordinator's signed acceptance of a contribution, as the
// participant's program prints it for its participant to keep: the entry,
// and the phase its signature names (Phase).
type Acceptance struct {
	Phase string `json:"phase"`
	Entry Entry  `json:"entry"`
}

// ReadAcceptance reads an acceptance as the participant's program printed
// it: s itself when it starts with "{", or else the file s names.
func ReadAcceptance(s string) (Acceptance, error) {
	s = strings.TrimPrefix(s, "\xef\xbb\xbf") // a UTF-8 byte order mark, as Windows tools write
	data := []byte(s)
	if !strings.HasPrefix(strings.TrimSpace(s), "{") {
		f, err := os.Open(s)
		if err != nil {
			return Acceptance{}, err
		}
		defer f.Close()
		if data, err = io.ReadAll(io.LimitReader(f, 64<<10)); err != nil { // an acceptance is a few hundred bytes
			return Acceptance{}, fmt.Errorf("%s: %w", s, err)
		}
	}
	// Saved on Windows, a file may open with a byte order mark: UTF-8's is
	// dropped; UTF-16 (PowerShell 5.1's >) is named, not guessed at.
	switch {
	case strings.HasPrefix(string(data), "\xff\xfe"), strings.HasPrefix(string(data), "\xfe\xff"):
		return Acceptance{}, errors.New("the acceptance is saved as UTF-16: save it as UTF-8 (in PowerShell, Set-Content -Encoding utf8)")
	}
	data = []byte(strings.TrimPrefix(string(data), "\xef\xbb\xbf"))
	var a Acceptance
	d := json.NewDecoder(strings.NewReader(string(data)))
	d.DisallowUnknownFields()
	if err := d.Decode(&a); err != nil {
		return Acceptance{}, fmt.Errorf("not an acceptance as the participant's program prints it: %w", err)
	}
	if d.More() {
		return Acceptance{}, errors.New("more than one acceptance: give each with an -accepted of its own")
	}
	return a, nil
}

// Equivocation reports whether a and b, two entries of phase, are each
// signed with key as the same contribution of the same run of the phase
// (one index, one round), and are not the same entry: the coordinator
// holding key said two things of one place in one chain.
func Equivocation(key ed25519.PublicKey, phase string, a, b Entry) bool {
	return a.Index == b.Index && a.Round == b.Round && !SameEntry(a, b) &&
		a.CheckSig(key, phase) == nil && b.CheckSig(key, phase) == nil
}

// Line is a as the participant's program prints it: one line of JSON, in
// printable ASCII (asciiJSON), its time in UTC, as its signature covers it
// (Signed): an offset read in that JSON cannot write again is not carried
// on (the second review, 19).
func (a Acceptance) Line() (string, error) {
	a.Entry.At = a.Entry.At.UTC()
	return asciiJSON(a)
}

// asciiJSON is v as one line of JSON in printable ASCII, every other rune
// escaped (\uXXXX): printed through a terminal-safe writer, which drops
// what a terminal could act on (a joiner, as in an emoji, in a name), it
// reaches its reader whole, and the signatures in it still check (the
// remediation review, §4).
func asciiJSON(v any) (string, error) {
	j, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	for _, r := range string(j) {
		switch {
		case r >= 0x20 && r < 0x7f:
			b.WriteRune(r)
		case r > 0xffff:
			hi, lo := utf16.EncodeRune(r)
			fmt.Fprintf(&b, "\\u%04x\\u%04x", hi, lo)
		default:
			fmt.Fprintf(&b, "\\u%04x", r)
		}
	}
	return b.String(), nil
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
// check with the key, and a LEFT OUT's head against the announcement
// (Check; ceremony check-evidence). An error line
// is cut short on a terminal; a Proof is printed and saved whole (the
// remediation review, §4).
type Proof struct {
	// Verdict is VerdictEquivocation, Records holding two contributions
	// the coordinator signed as one; or VerdictLeftOut, Records holding a
	// contribution it signed as accepted, which the chain ending at Head
	// ends before: HeadEntry, its signed entry of the same run, says the
	// chain ending at Head holds Length contributions.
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
// p.Round, and the records what p.Verdict takes. It returns what they
// prove, to print.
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
		accepted := fmt.Sprintf("PROVEN: the coordinator holding the key %x signed its acceptance of contribution %d, sha256 %s by %q at %s, "+
			"of the run of the phase %q with drand round %d", []byte(key), p.Index, a.SHA256, a.Participant, a.At.UTC().Format(time.RFC3339Nano),
			p.Phase, p.Round)
		h := p.HeadEntry
		switch {
		case p.Length > 0:
			// The coordinator's own signature says the chain ending at the
			// head holds Length contributions, in this run: no one else
			// can say it for them (the remediation review, R4).
			if h == nil || h.Index != uint32(p.Length) || h.SHA256 != p.Head || h.Round != p.Round {
				return "", errors.New("LEFT OUT of a chain of contributions takes the coordinator's signed entry of its last, at the head, of the same run")
			}
			if err := h.CheckSig(key, p.Phase); err != nil {
				return "", fmt.Errorf("the head's entry: %w", err)
			}
			if a.SHA256 == h.SHA256 {
				// Its bytes are the head's: in the chain, under another
				// number (the second review, 3).
				return "", fmt.Errorf("the record's contribution, sha256 %s, is the head's, contribution %d: it is in the chain ending at the "+
					"head, under another number. This is no LEFT OUT: the coordinator signed two numbers for one contribution", a.SHA256, p.Length)
			}
			// Signed, the two records say the chain ending at the head has no
			// contribution numbered Index; whether it holds these bytes
			// under another number only the chain itself shows.
			return accepted + fmt.Sprintf(", and signed contribution %d of the same run as sha256 %s. If that is the head announced for this "+
				"run, the chain announced ends at contribution %d: it holds no contribution %d, though the coordinator accepted one. "+
				"Whether it holds sha256 %s under another number, this evidence does not show. %s. Compare the head with the announcement.",
				p.Length, p.Head, p.Length, p.Index, a.SHA256, checkAtHead), nil
		case a.Index != 1:
			// Nothing signed says the head is the start: a stated length of
			// none beside a genuine acceptance and the true head would pass.
			return "", fmt.Errorf("LEFT OUT of a chain of no contribution is proven only by an acceptance of contribution 1, "+
				"which names the start it is on top of; this is of contribution %d. %s", a.Index, checkAtHead)
		case a.Prev != p.Head:
			return "", fmt.Errorf("the acceptance of contribution 1 is on top of sha256 %s, not the head %s: it says nothing of a "+
				"chain of no contribution ending there. %s", a.Prev, p.Head, checkAtHead)
		}
		return accepted + fmt.Sprintf(", on top of sha256 %s, the start of the run. If that is the head announced for this run, the "+
			"chain announced holds no contribution: the coordinator accepted this one and left it out. Compare the head with the "+
			"announcement.", p.Head), nil
	}
	return "", fmt.Errorf("a verdict %q, which evidence never has", p.Verdict)
}

// checkAtHead says how to check, oneself, a LEFT OUT that the evidence does
// not prove alone: the chain at the head, from the host.
const checkAtHead = "To check the chain at the head yourself, save the evidence's record (records[0]) alone, as an acceptance, " +
	"and run: ceremony verify (-url URL | -static URL) -dir <a new directory> -head <the head> -key <the key announced> " +
	"-drand <the round announced> (-size N | -ceremony NAME, as announced) -accepted <that file>"

// MaxProof is the most of a Proof's JSON ReadProof reads.
const MaxProof = 1 << 20

// ReadProof reads evidence as verify writes it: one JSON document, of at
// most MaxProof bytes, holding nothing a Proof does not.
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
	var p Proof
	if err := d.Decode(&p); err != nil {
		return Proof{}, fmt.Errorf("not evidence as verify writes it: %w", err)
	}
	if d.More() {
		return Proof{}, errors.New("more than one JSON document: give each piece of evidence alone")
	}
	return p, nil
}
