package transcript

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"enygma_ceremony/ceremony"
)

// TestSignature: a signature covers every field of the entry and the phase,
// survives the entry's JSON, and is checked against the key alone (ADR
// 0009).
func TestSignature(t *testing.T) {
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	phase := Phase(ceremony.Info{Kind: ceremony.KindPhase1, N: 8})
	start := strings.Repeat("00", 32)
	e := Sign(key, phase, Entry{
		Index: 1, Participant: "alice \"a\\b\" é", Identity: "open:abc", SHA256: strings.Repeat("11", 32), Prev: start,
		At: time.Date(2026, 12, 1, 12, 0, 0, 123456789, time.FixedZone("x", 3600)), Round: 42,
	})
	if err := e.CheckSig(pub, phase); err != nil {
		t.Fatalf("a signed entry: %v", err)
	}
	data, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	var back Entry
	if err := json.Unmarshal(data, &back); err != nil {
		t.Fatal(err)
	}
	if err := back.CheckSig(pub, phase); err != nil {
		t.Fatalf("a signed entry, through its JSON: %v", err)
	}
	other, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		what  string
		phase string
		key   ed25519.PublicKey
		edit  func(*Entry)
		// signed again after the edit: the entry itself is refused, not
		// its signature
		resign bool
	}{
		{"another phase", Phase(ceremony.Info{Kind: ceremony.KindPhase1, N: 16}), pub, nil, false},
		{"another key", phase, other, nil, false},
		{"another index", phase, pub, func(e *Entry) { e.Index = 2 }, false},
		{"another name", phase, pub, func(e *Entry) { e.Participant = "bob" }, false},
		{"another identity", phase, pub, func(e *Entry) { e.Identity = "open:abd" }, false},
		{"another sha256", phase, pub, func(e *Entry) { e.SHA256 = strings.Repeat("33", 32) }, false},
		{"another prev", phase, pub, func(e *Entry) { e.Prev = strings.Repeat("44", 32) }, false},
		{"another time", phase, pub, func(e *Entry) { e.At = e.At.Add(time.Nanosecond) }, false},
		{"another round", phase, pub, func(e *Entry) { e.Round = 43 }, false},
		{"no signature", phase, pub, func(e *Entry) { e.Sig = "" }, false},
		{"the signature in capitals", phase, pub, func(e *Entry) { e.Sig = strings.ToUpper(e.Sig) }, false},
		{"a name with a control character", phase, pub, func(e *Entry) { e.Participant = "a\x1b[2J" }, true},
		{"an identity with a control character", phase, pub, func(e *Entry) { e.Identity = "open:‮" }, true},
		{"a prev that is no sha256", phase, pub, func(e *Entry) { e.Prev = "x" }, true},
		{"state 0, the start", phase, pub, func(e *Entry) { e.Index = 0 }, true},
		{"no round", phase, pub, func(e *Entry) { e.Round = 0 }, true},
		{"no phase", "", pub, nil, true},
		{"a phase of two lines", phase + "\nround 1", pub, nil, true},
		{"a phase that reorders the text around it", "phase1 domain \u202e8", pub, nil, true},
		{"a phase with an escape", "phase1 domain \x1b[2J8", pub, nil, true},
	} {
		f := back
		if c.edit != nil {
			c.edit(&f)
		}
		if c.resign {
			f = Sign(key, c.phase, f)
		}
		if err := f.CheckSig(c.key, c.phase); err == nil {
			t.Errorf("%s: the signature still checks", c.what)
		}
	}
	if !strings.HasPrefix(string(Signed(phase, e)), "enygma-ceremony acceptance v1\n") {
		t.Errorf("the message signed does not open with its own heading:\n%s", Signed(phase, e))
	}

	// An acceptance reads back as the program printed it, and nothing else.
	line := Acceptance{Phase: phase, Entry: e}.Line()
	if a, err := ReadAcceptance(line); err != nil || a.Entry.CheckSig(pub, a.Phase) != nil {
		t.Errorf("an acceptance as printed: %v", err)
	}
	if _, err := ReadAcceptance(line + "\n" + line + "\n"); err == nil || !strings.Contains(err.Error(), "more than one") {
		t.Errorf("two acceptances in one: %v", err)
	}
	if _, err := ReadAcceptance("\xef\xbb\xbf" + line); err != nil {
		t.Errorf("an acceptance given with a UTF-8 byte order mark: %v", err)
	}
	if _, err := ReadAcceptance(strings.Replace(line, `{"phase":`, `{"start":"x","phase":`, 1)); err == nil {
		t.Error("an acceptance with a field of its own: taken")
	}
	// Saved by Windows tools: a UTF-8 byte order mark is dropped, and UTF-16
	// named.
	dir := t.TempDir()
	for _, c := range []struct {
		what, data string
		ok         bool
	}{
		{"UTF-8 with a byte order mark", "\xef\xbb\xbf" + line + "\r\n", true},
		{"UTF-16", "\xff\xfe{\x00", false},
	} {
		path := filepath.Join(dir, "acceptance")
		if err := os.WriteFile(path, []byte(c.data), 0o644); err != nil {
			t.Fatal(err)
		}
		_, err := ReadAcceptance(path)
		if c.ok != (err == nil) || !c.ok && !strings.Contains(err.Error(), "UTF-16") {
			t.Errorf("an acceptance saved as %s: %v", c.what, err)
		}
	}
}

// TestPhase: a phase is named alike from any of its states, and otherwise
// from another phase's.
func TestPhase(t *testing.T) {
	p2 := ceremony.Info{Kind: ceremony.KindPhase2, Ceremony: "x", Circuits: []string{"A", "B"}, R1CS: [][32]byte{{1}, {2}}, SRS: [32]byte{3}}
	later := p2
	later.Index, later.Hash = 4, [32]byte{9}
	if Phase(p2) != Phase(later) {
		t.Errorf("two states of one Phase 2 named %q and %q", Phase(p2), Phase(later))
	}
	for _, edit := range []func(*ceremony.Info){
		func(i *ceremony.Info) { i.Ceremony = "y" },
		func(i *ceremony.Info) { i.SRS = [32]byte{4} },
		func(i *ceremony.Info) { i.Circuits = []string{"A", "C"} },
		func(i *ceremony.Info) { i.R1CS = [][32]byte{{1}, {5}} },
	} {
		other := p2
		other.Circuits, other.R1CS = append([]string(nil), p2.Circuits...), append([][32]byte(nil), p2.R1CS...)
		edit(&other)
		if Phase(other) == Phase(p2) {
			t.Errorf("another Phase 2 named alike: %q", Phase(other))
		}
	}
	if Phase(ceremony.Info{Kind: ceremony.KindPhase1, N: 8}) == Phase(ceremony.Info{Kind: ceremony.KindPhase1, N: 16}) {
		t.Error("Phase 1s of two sizes named alike")
	}
}

// TestEquivocation: two entries signed as one contribution of one run of the
// phase, and not the same, are equivocation; the same entry twice (signed
// alike or not), entries of two places or two runs, or one not signed with
// the key, are not.
func TestEquivocation(t *testing.T) {
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	phase := Phase(ceremony.Info{Kind: ceremony.KindPhase1, N: 8})
	start := strings.Repeat("00", 32)
	e := Entry{Index: 1, Participant: "alice", Identity: "open:a", SHA256: strings.Repeat("11", 32), Prev: start, At: time.Unix(1, 0).UTC(), Round: 7}
	a := Sign(key, phase, e)
	e.Participant = "bob"
	b := Sign(key, phase, e)
	e.Round = 8
	otherRun := Sign(key, phase, e)
	unsigned := b
	unsigned.Sig = strings.Repeat("00", 64)
	switch {
	case !Equivocation(pub, phase, a, b):
		t.Error("two entries signed as contribution 1 of one run: not equivocation")
	case Equivocation(pub, phase, a, a):
		t.Error("one entry twice: equivocation")
	case Equivocation(pub, phase, a, otherRun):
		t.Error("entries of two runs: equivocation")
	case Equivocation(pub, phase, a, unsigned), Equivocation(pub, phase, unsigned, a):
		t.Error("an entry not signed with the key: equivocation")
	}
	// A signer may draw its nonce at random, and sign one entry many ways:
	// another signature is not another entry.
	resigned := a
	resigned.Sig = b.Sig
	if !SameEntry(a, resigned) {
		t.Error("one entry with two signatures: two entries")
	}
	e.Index, e.Prev, e.Round = 2, a.SHA256, 7
	if Equivocation(pub, phase, a, Sign(key, phase, e)) {
		t.Error("entries of two places: equivocation")
	}
	tr := Transcript{Start: start, Contributions: []Entry{a, Sign(key, phase, Entry{Index: 2, Participant: "c", Identity: "open:c", SHA256: strings.Repeat("22", 32), Prev: a.SHA256, At: a.At, Round: 8})}}
	if _, err := CheckSigned(tr, pub, phase); err == nil || !strings.Contains(err.Error(), "one run of a phase has one round") {
		t.Errorf("CheckSigned of a chain signed for two rounds: %v", err)
	}
	tr.Contributions[1] = Sign(key, phase, Entry{Index: 2, Participant: "c", Identity: "open:c", SHA256: strings.Repeat("22", 32), Prev: a.SHA256, At: a.At, Round: 7})
	if round, err := CheckSigned(tr, pub, phase); err != nil || round != 7 {
		t.Errorf("CheckSigned of a chain signed for one round: %d, %v", round, err)
	}
}
