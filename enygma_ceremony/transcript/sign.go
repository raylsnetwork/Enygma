package transcript

import (
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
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
