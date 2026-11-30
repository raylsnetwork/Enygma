package transcript

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"enygma_ceremony/ceremony"
	"enygma_ceremony/internal/termsafe"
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
	line := lineOf(t, Acceptance{Phase: phase, Entry: e})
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

// TestProof (the remediation review, §4): evidence of equivocation, a
// Phase 2's longer than the 1,000 runes an error line is cut to, with a
// name holding a joiner that a terminal-safe writer drops, comes through
// that writer whole, as one line of JSON, and anyone checks it with the key
// alone; evidence that does not prove its verdict is refused.
func TestProof(t *testing.T) {
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	info := ceremony.Info{Kind: ceremony.KindPhase2, Ceremony: "enygma_retail_payments"}
	for i := range 12 {
		info.Circuits = append(info.Circuits, fmt.Sprintf("Circuit%d", i))
		info.R1CS = append(info.R1CS, [32]byte{byte(i)})
	}
	phase := Phase(info)
	e := Entry{Index: 3, Participant: "ada \U0001F469\u200d\U0001F4BB", Identity: "github:1", SHA256: strings.Repeat("11", 32),
		Prev: strings.Repeat("00", 32), At: time.Unix(3, 0).UTC(), Round: 7}
	a := Sign(key, phase, e)
	e.SHA256, e.Participant = strings.Repeat("22", 32), "mallory"
	b := Sign(key, phase, e)
	proof := Equivocated(pub, phase, a, b, "these two")
	line := lineOf(t, proof.Proof)
	if n := len([]rune(line)); n <= 1000 {
		t.Fatalf("the evidence is %d runes, want more than an error line's 1,000", n)
	}
	for _, r := range line {
		if r < 0x20 || r >= 0x7f {
			t.Fatalf("the evidence holds %U, not printable ASCII", r)
		}
	}
	var printed bytes.Buffer
	if _, err := termsafe.NewWriter(&printed).Write([]byte(line + "\n")); err != nil {
		t.Fatal(err)
	}
	back, err := ReadProof(&printed)
	if err != nil {
		t.Fatal(err)
	}
	if proven, err := back.Check(pub); err != nil || !strings.HasPrefix(proven, "PROVEN") {
		t.Fatalf("the evidence, through a terminal-safe writer: %q, %v", proven, err)
	}
	// The optional unsigned source from older files is accepted, discarded
	// before re-encoding, and gives no permission to accept other fields.
	legacy := strings.Replace(line, "{", `{"source":"https://example.test/private",`, 1)
	old, err := ReadProof(strings.NewReader(legacy))
	if err != nil || lineOf(t, old) != line {
		t.Fatalf("legacy evidence: did not preserve exactly the signed evidence: %v", err)
	}
	if _, err := ReadProof(strings.NewReader(strings.Replace(legacy, `"source"`, `"unrecognized"`, 1))); err == nil {
		t.Error("legacy evidence reader accepted unknown field")
	}
	// An acceptance's line comes through it whole too.
	printed.Reset()
	if _, err := termsafe.NewWriter(&printed).Write([]byte(lineOf(t, Acceptance{Phase: phase, Entry: a}))); err != nil {
		t.Fatal(err)
	}
	if acc, err := ReadAcceptance(printed.String()); err != nil || acc.Entry.CheckSig(pub, acc.Phase) != nil || acc.Entry.Participant != a.Participant {
		t.Fatalf("an acceptance, through a terminal-safe writer: %+v, %v", acc, err)
	}

	// Authentic signatures establish the signer's statements. The signed
	// indices alone say nothing about a state's position in the replay.
	head := Sign(key, phase, Entry{Index: 2, Participant: "bob", Identity: "open:b", SHA256: strings.Repeat("33", 32), Prev: strings.Repeat("44", 32),
		At: time.Unix(2, 0).UTC(), Round: 7})
	left := LeftOut(pub, Acceptance{Phase: phase, Entry: a}, head.SHA256, 2, &head).Proof
	first := a
	first.Index, first.Prev = 1, strings.Repeat("55", 32)
	first = Sign(key, phase, first)
	for _, claim := range []Proof{left, LeftOut(pub, Acceptance{Phase: phase, Entry: first}, first.Prev, 0, nil).Proof,
		LeftOut(pub, Acceptance{Phase: phase, Entry: a}, first.Prev, 0, nil).Proof} {
		statement, err := claim.Check(pub)
		if err == nil || !strings.HasPrefix(statement, "SIGNATURE VERIFIED:") || !strings.Contains(err.Error(), "Replay an independent copy") ||
			strings.Contains(statement, "the chain") || strings.Contains(statement, "start of the run") {
			t.Errorf("detached LEFT OUT of length %d: %q, %v; want only signed statements and replay required", claim.Length, statement, err)
		}
	}
	otherHead := head
	otherHead.Round = 8
	otherHead = Sign(key, phase, otherHead)
	// A head entry, signed, at the contribution's own place: the chain
	// holds it.
	holding := head
	holding.Index, holding.SHA256 = 3, strings.Repeat("77", 32)
	holding = Sign(key, phase, holding)
	other, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		what  string
		edit  func(p *Proof)
		key   ed25519.PublicKey
		proof Proof
	}{
		{"another key", nil, other, proof.Proof},
		{"named for another key", func(p *Proof) { p.Key = hex.EncodeToString(other) }, pub, proof.Proof},
		{"a record changed", func(p *Proof) { p.Records[1].Entry.Participant = "bob" }, pub, proof.Proof},
		{"one entry twice", func(p *Proof) { p.Records[1] = p.Records[0] }, pub, proof.Proof},
		{"one record", func(p *Proof) { p.Records = p.Records[:1] }, pub, proof.Proof},
		{"a record of another round", func(p *Proof) { p.Round++ }, pub, proof.Proof},
		{"named for another phase", func(p *Proof) { p.Phase = Phase(ceremony.Info{Kind: ceremony.KindPhase1, N: 8}) }, pub, proof.Proof},
		{"another verdict", func(p *Proof) { p.Verdict = "GUILTY" }, pub, proof.Proof},
		{"a head holding the contribution", func(p *Proof) { p.Length = 3 }, pub, left},
		{"no head", func(p *Proof) { p.Head = "" }, pub, left},
		{"a shorter chain than the head's entry says", func(p *Proof) { p.Length = 1 }, pub, left},
		{"another head than the head's entry", func(p *Proof) { p.Head = strings.Repeat("66", 32) }, pub, left},
		{"no head entry", func(p *Proof) { p.HeadEntry = nil }, pub, left},
		{"a head entry of another run", func(p *Proof) { p.HeadEntry = &otherHead }, pub, left},
		{"a head entry not signed", func(p *Proof) { h := *p.HeadEntry; h.Participant = "eve"; p.HeadEntry = &h }, pub, left},
		{"a head entry for a chain of none", func(p *Proof) { p.Length = 0 }, pub, left},
		{"two records", func(p *Proof) { p.Records = append(p.Records, p.Records[0]) }, pub, left},
		{"a length below none", func(p *Proof) { p.Length, p.HeadEntry = -1, nil }, pub, left},
		{"a chain holding the contribution, its head signed", func(p *Proof) { p.Length, p.Head, p.HeadEntry = 3, holding.SHA256, &holding }, pub, left},
		{"no head, for a chain of none", func(p *Proof) { p.Length, p.Head, p.HeadEntry = 0, "", nil }, pub, left},
		{"a length below none, of contribution 1 on top of the head", func(p *Proof) {
			p.Records, p.Index, p.Length, p.Head, p.HeadEntry = []Acceptance{{Phase: phase, Entry: first}}, 1, -1, first.Prev, nil
		}, pub, left},
		{"contribution 1 on top of another than the head", func(p *Proof) {
			p.Records, p.Index, p.Length, p.Head, p.HeadEntry = []Acceptance{{Phase: phase, Entry: first}}, 1, 0, strings.Repeat("66", 32), nil
		}, pub, left},
	} {
		p := c.proof
		p.Records = append([]Acceptance(nil), p.Records...)
		if c.edit != nil {
			c.edit(&p)
		}
		if proven, err := p.Check(c.key); err == nil {
			t.Errorf("%s: %q, want it refused", c.what, proven)
		}
	}
	for _, c := range []struct{ what, data string }{
		{"a field no evidence has", strings.Replace(line, `{"verdict"`, `{"x":1,"verdict"`, 1)},
		{"two documents", line + line},
		{"too much", line + strings.Repeat(" ", MaxProof)},
	} {
		if _, err := ReadProof(strings.NewReader(c.data)); err == nil {
			t.Errorf("ReadProof of %s: taken", c.what)
		}
	}
	if _, err := ReadProof(strings.NewReader("\xff\xfe" + line)); err == nil || !strings.Contains(err.Error(), "UTF-16") {
		t.Errorf("ReadProof of evidence saved as UTF-16: %v, want it named", err)
	}
	if hex.EncodeToString(pub) != proof.Proof.Key {
		t.Errorf("the evidence names the key %s, not %x", proof.Proof.Key, []byte(pub))
	}
}

// lineOf is v's Line, or a failed test.
func lineOf(t testing.TB, v interface{ Line() (string, error) }) string {
	t.Helper()
	line, err := v.Line()
	if err != nil {
		t.Fatal(err)
	}
	return line
}
