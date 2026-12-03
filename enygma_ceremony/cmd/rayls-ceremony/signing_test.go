package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"enygma_ceremony/ceremony"
	"enygma_ceremony/coordinator"
	"enygma_ceremony/drand"
	"enygma_ceremony/internal/testcircuits"
	"enygma_ceremony/transcript"
)

// signedPhase opens a Phase 1 whose coordinator signs what it accepts with a
// key signing-key made (ADR 0009), and returns its directory, its address,
// the coordinator (to release), the key file and the key's public half.
func signedPhase(t *testing.T) (dir, url string, c *coordinator.Server, keyFile, pub string) {
	needsCoordinator(t)
	t.Helper()
	dir = t.TempDir()
	if code, stdout, stderr := runCommand("phase1-new", "-size", "8", "-out", filepath.Join(dir, "state-0")); code != 0 {
		t.Fatalf("phase1-new: %d\n%s%s", code, stdout, stderr)
	}
	keyFile = filepath.Join(t.TempDir(), "sign.key")
	code, stdout, stderr := runCommand("signing-key", "-out", keyFile)
	if code != 0 {
		t.Fatalf("signing-key: %d\n%s%s", code, stdout, stderr)
	}
	lines := strings.Fields(stdout)
	pub = lines[len(lines)-1]
	key, err := readSigningKey(keyFile)
	if err != nil {
		t.Fatal(err)
	}
	if got := hex.EncodeToString(key.Public().(ed25519.PublicKey)); got != pub {
		t.Fatalf("signing-key printed %s, but its file holds the key %s", pub, got)
	}
	closeAt := time.Now().Add(time.Hour).Truncate(time.Second)
	round, err := drand.RoundAt(closeAt.Add(time.Minute + coordinator.BeaconMargin + time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	c, err = coordinator.New(coordinator.Config{
		Dir: dir, Auth: coordinator.AuthOpen, Turn: time.Minute, Presence: 5 * time.Second, Poll: 20 * time.Millisecond,
		CloseAt: closeAt, DrandRound: round, SignKey: key,
	})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(c.Handler())
	t.Cleanup(srv.Close)
	return dir, srv.URL, c, keyFile, pub
}

// acceptanceLine is the acceptance join printed, as a participant keeps it.
func acceptanceLine(t *testing.T, stdout string) string {
	t.Helper()
	for line := range strings.Lines(stdout) {
		if strings.HasPrefix(line, `{"phase":`) {
			return strings.TrimSpace(line)
		}
	}
	t.Fatalf("join printed no acceptance:\n%s", stdout)
	return ""
}

// resigned is acceptance a with its entry changed by change and signed
// again with the key in keyFile, written to a new file.
func resigned(t *testing.T, a transcript.Acceptance, keyFile string, change func(*transcript.Entry)) string {
	t.Helper()
	key, err := readSigningKey(keyFile)
	if err != nil {
		t.Fatal(err)
	}
	e := a.Entry
	change(&e)
	a.Entry = transcript.Sign(key, a.Phase, e)
	path := filepath.Join(t.TempDir(), "acceptance")
	if err := os.WriteFile(path, []byte(lineOf(t, a)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestSignedAcceptances: a coordinator with a key signs each contribution it
// accepts; join takes an acceptance signed with the key announced and prints
// it, and refuses a coordinator naming another; verify -key checks every
// entry, and -accepted finds an acceptance in the chain, or shows the
// coordinator signed two contributions as one, or accepted one and left it
// out (ADR 0009, audit H2).
func TestSignedAcceptances(t *testing.T) {
	dir, url, _, keyFile, pub := signedPhase(t)
	other := strings.Repeat("ab", 32)
	if code, stdout, stderr := runCommand("join", "-url", url, "-name", "eve", "-sign-key", other); code == 0 || !strings.Contains(stdout+stderr, "not with "+other+", the key announced") {
		t.Fatalf("join -sign-key <another key>: exit %d\n%s%s", code, stdout, stderr)
	}
	code, stdout, stderr := runCommand("join", "-url", url, "-name", "alice", "-sign-key", pub)
	if code != 0 || !strings.Contains(stdout, "Signature verified for drand round") ||
		!strings.Contains(stdout, "-key "+pub) || !strings.Contains(stdout, "-drand 'ANNOUNCED_ROUND' -accepted 'ACCEPTANCE_FILE'") {
		t.Fatalf("join -sign-key: exit %d\n%s%s", code, stdout, stderr)
	}
	line := acceptanceLine(t, stdout)
	accepted := filepath.Join(t.TempDir(), "alice")
	if err := os.WriteFile(accepted, []byte(line+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, stdout, stderr := runCommand("join", "-url", url, "-name", "bob", "-sign-key", pub); code != 0 {
		t.Fatalf("join: exit %d\n%s%s", code, stdout, stderr)
	}
	head := sha256Hex(t, filepath.Join(dir, "state-2"))
	resp, err := http.Get(url + "/v1/status")
	if err != nil {
		t.Fatal(err)
	}
	var status coordinator.Status
	err = json.NewDecoder(resp.Body).Decode(&status)
	_ = resp.Body.Close()
	if err != nil || status.SignKey != pub || status.DrandRound == 0 {
		t.Fatalf("/v1/status: sign_key %q, drand_round %d (%v), want the key %s and its round", status.SignKey, status.DrandRound, err, pub)
	}

	// An acceptance found in a chain no head names is found in the chain
	// this host served: no verdict.
	if code, stdout, stderr := runCommand("verify", "-dir", dir, "-entries", "-size", "8", "-key", pub, "-accepted", accepted); code != 1 ||
		!strings.Contains(stdout+stderr, "NOT VERIFIED: without -head") {
		t.Errorf("verify -accepted without -head: exit %d, want 1\n%s%s", code, stdout, stderr)
	}
	code, stdout, stderr = runCommand("verify", "-dir", dir, "-head", head, "-size", "8", "-key", pub, "-accepted", accepted, "-accepted", line)
	if code != 0 || !strings.Contains(stdout, "each signed with the key "+pub) || strings.Count(stdout, "accepted and signed") != 2 {
		t.Fatalf("verify -key -accepted: exit %d\n%s%s", code, stdout, stderr)
	}
	if code, stdout, stderr := runCommand("verify", "-dir", dir, "-entries", "-head", head, "-size", "8", "-key", other); code == 0 || !strings.Contains(stdout+stderr, "NOT SIGNED") {
		t.Fatalf("verify -key <another key>: exit %d\n%s%s", code, stdout, stderr)
	}

	a, err := transcript.ReadAcceptance(accepted)
	if err != nil {
		t.Fatal(err)
	}
	// Each forged acceptance is of a contribution the chain does not hold,
	// whose receipt -mine looks for too, as a contributor left out checks.
	missing := strings.Repeat("ee", 32)
	for _, c := range []struct {
		what   string
		change func(*transcript.Entry)
		head   bool // -head given: the chain checked is the one announced
		want   string
	}{
		{"another contribution signed as alice's", func(e *transcript.Entry) { e.SHA256, e.Participant = missing, "mallory" }, true, "EQUIVOCATION"},
		{"a contribution accepted past the head", func(e *transcript.Entry) { e.Index, e.Prev, e.SHA256 = 3, head, missing }, true, "LEFT OUT"},
		{"a contribution past the chain checked, with no head", func(e *transcript.Entry) { e.Index, e.Prev, e.SHA256 = 3, head, missing }, false, "so that it is the chain announced that is checked"},
		{"an acceptance of another run of the phase", func(e *transcript.Entry) { e.Round++ }, true, "of the run of this phase with drand round"},
	} {
		forged := resigned(t, a, keyFile, c.change)
		args := []string{"verify", "-dir", dir, "-entries", "-size", "8", "-key", pub, "-accepted", forged, "-mine", missing}
		if c.head {
			args = append(args, "-head", head)
		}
		code, stdout, stderr := runCommand(args...)
		if code == 0 || !strings.Contains(stdout+stderr, c.want) {
			t.Errorf("verify -accepted <%s>: exit %d, want %q\n%s%s", c.what, code, c.want, stdout, stderr)
		}
		if c.want == "EQUIVOCATION" {
			provenBy(t, stdout, pub)
		}
		if c.want == "LEFT OUT" {
			if !strings.Contains(stdout, "Independent confirmation requires a full replay") {
				t.Errorf("local entry check of omission did not identify its scope: %s", stdout)
			}
			file := filepath.Join(t.TempDir(), "evidence")
			if err := os.WriteFile(file, []byte(evidenceLine(t, stdout)), 0o600); err != nil {
				t.Fatal(err)
			}
			if code, out, errOut := runCommand("check-evidence", "-key", pub, file); code != 1 ||
				!strings.HasPrefix(out, "SIGNATURE VERIFIED:") || !strings.Contains(errOut, "NOT PROVEN") {
				t.Fatalf("detached omission: exit %d, want the signed statements and NOT PROVEN\n%s%s", code, out, errOut)
			}
		}
	}
	if code, stdout, stderr := runCommand("verify", "-dir", dir, "-entries", "-size", "8", "-key", "", "-evidence", filepath.Join(t.TempDir(), "e")); code != 2 {
		t.Errorf("verify -evidence with no key: exit %d, want 2\n%s%s", code, stdout, stderr)
	}
	// -evidence writes it to a new file too; never over one.
	forged := resigned(t, a, keyFile, func(e *transcript.Entry) { e.SHA256, e.Participant = missing, "mallory" })
	evidence := filepath.Join(t.TempDir(), "evidence.json")
	for again := range 2 {
		code, stdout, stderr := runCommand("verify", "-dir", dir, "-entries", "-size", "8", "-key", pub, "-accepted", forged, "-head", head, "-evidence", evidence)
		if code == 0 || string(readFile(t, evidence)) != evidenceLine(t, stdout)+"\n" || (again == 1) != strings.Contains(stderr, "writing the evidence to") {
			t.Fatalf("verify -evidence, run %d: exit %d, the file holds %q\n%s%s", again+1, code, readFile(t, evidence), stdout, stderr)
		}
	}
	// Against a chain with no contribution, only the round announced tells
	// this run of the phase from an earlier one with the same name.
	fresh := t.TempDir()
	if code, stdout, stderr := runCommand("phase1-new", "-size", "8", "-out", filepath.Join(fresh, "state-0")); code != 0 {
		t.Fatalf("phase1-new: %d\n%s%s", code, stdout, stderr)
	}
	start := sha256Hex(t, filepath.Join(fresh, "state-0"))
	for _, c := range []struct {
		drand []string
		want  string
	}{{nil, "give -drand"}, {[]string{"-drand", fmt.Sprint(a.Entry.Round)}, "LEFT OUT"}} {
		args := append([]string{"verify", "-dir", fresh, "-entries", "-head", start, "-size", "8", "-key", pub, "-accepted", accepted}, c.drand...)
		if code, stdout, stderr := runCommand(args...); code == 0 || !strings.Contains(stdout+stderr, c.want) {
			t.Errorf("verify -accepted against a chain with no contribution, %v: exit %d, want %q\n%s%s", c.drand, code, c.want, stdout, stderr)
		}
	}
	// An acceptance of a later contribution against a chain of none: LEFT
	// OUT to its holder, who checked the chain, but nothing signed binds
	// the head to the start, and verify says check-evidence cannot prove it
	// alone.
	later := resigned(t, a, keyFile, func(e *transcript.Entry) { e.Index, e.Prev = 2, e.SHA256 })
	code, stdout, stderr = runCommand("verify", "-dir", fresh, "-entries", "-head", start, "-size", "8", "-key", pub, "-accepted", later, "-drand", fmt.Sprint(a.Entry.Round))
	if code == 0 || !strings.Contains(stdout+stderr, "LEFT OUT") || !strings.Contains(stdout, "which check-evidence cannot prove alone") ||
		!strings.Contains(stdout, "records[0]") || !strings.Contains(stderr, "for others to check the chain at that head themselves") {
		t.Errorf("verify -accepted <contribution 2> against a chain of none: exit %d\n%s%s", code, stdout, stderr)
	}
	round := a.Entry.Round
	if code, stdout, stderr := runCommand("verify", "-dir", dir, "-entries", "-head", head, "-size", "8", "-key", pub, "-drand", fmt.Sprint(round)); code != 0 || !strings.Contains(stdout, fmt.Sprintf("for drand round %d", round)) {
		t.Errorf("verify -drand <the round>: exit %d\n%s%s", code, stdout, stderr)
	}
	if code, stdout, stderr := runCommand("verify", "-dir", dir, "-entries", "-head", head, "-size", "8", "-key", pub, "-drand", fmt.Sprint(round+1)); code == 0 || !strings.Contains(stdout+stderr, "NOT SIGNED for the round announced") {
		t.Errorf("verify -drand <another round>: exit %d\n%s%s", code, stdout, stderr)
	}
	for _, args := range [][]string{{"-drand", "5"}, {"-key", "abcd"}} {
		if code, _, _ := runCommand(append([]string{"verify", "-dir", dir, "-entries", "-key", ""}, args...)...); code != 2 {
			t.Errorf("verify %s: exit %d, want 2", args, code)
		}
	}
	// A signed chain seals only with the round it was run with.
	if code, stdout, stderr := runCommand("phase1-seal", "-rehearsal", "-transcript", dir, "-head", head, "-unverified-beacon", strings.Repeat("a5", 32), "-out", filepath.Join(t.TempDir(), "srs")); code == 0 || !strings.Contains(stdout+stderr, "signed for drand round") {
		t.Errorf("phase1-seal of a signed chain with another beacon: exit %d\n%s%s", code, stdout, stderr)
	}
	key, err := readSigningKey(keyFile)
	if err != nil {
		t.Fatal(err)
	}
	another := transcript.Acceptance{Phase: transcript.Phase(ceremony.Info{Kind: ceremony.KindPhase1, N: 16}), Entry: a.Entry}
	another.Entry = transcript.Sign(key, another.Phase, another.Entry)
	if code, stdout, stderr := runCommand("verify", "-dir", dir, "-entries", "-key", pub, "-accepted", lineOf(t, another)); code == 0 || !strings.Contains(stdout+stderr, "of another phase") {
		t.Errorf("verify -accepted <an acceptance of another phase>: exit %d\n%s%s", code, stdout, stderr)
	}
	unsigned := a
	unsigned.Entry.Sig = ""
	if code, stdout, stderr := runCommand("verify", "-dir", dir, "-entries", "-key", pub, "-accepted", lineOf(t, unsigned)); code == 0 || !strings.Contains(stdout+stderr, "no acceptance by the coordinator announced") {
		t.Errorf("verify -accepted <an unsigned acceptance>: exit %d\n%s%s", code, stdout, stderr)
	}
	if code, _, _ := runCommand("verify", "-dir", dir, "-entries", "-accepted", accepted); code != 2 {
		t.Errorf("verify -accepted without -key: exit %d, want 2", code)
	}
}

// TestFetchFindsEquivocation: a host that now serves, signed, another entry
// for a contribution than the one a saved copy holds, signed, has said two
// things of one place; verify -key says so, and writes nothing, -sync or
// not (ADR 0009).
func TestFetchFindsEquivocation(t *testing.T) {
	dir, url, _, keyFile, pub := signedPhase(t)
	for _, name := range []string{"alice", "bob"} {
		if code, stdout, stderr := runCommand("join", "-url", url, "-name", name, "-sign-key", pub); code != 0 {
			t.Fatalf("join: exit %d\n%s%s", code, stdout, stderr)
		}
	}
	saved, served := t.TempDir(), t.TempDir()
	for _, f := range []string{"state-0", "state-1", "state-1.json", "state-2", "state-2.json"} {
		for _, to := range []string{saved, served} {
			if err := os.WriteFile(filepath.Join(to, f), readFile(t, filepath.Join(dir, f)), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	t2, err := transcript.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	phase := transcript.Phase(ceremony.Info{Kind: ceremony.KindPhase1, N: 8})
	other := resigned(t, transcript.Acceptance{Phase: phase, Entry: t2.Contributions[1]}, keyFile, func(e *transcript.Entry) { e.Participant = "mallory" })
	a, err := transcript.ReadAcceptance(other)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.MarshalIndent(a.Entry, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(served, "state-2.json"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	host := httptest.NewServer(http.FileServer(http.Dir(served)))
	defer host.Close()
	for _, sync := range []bool{false, true} {
		args := []string{"verify", "-static", host.URL, "-dir", saved, "-size", "8", "-key", pub}
		if sync {
			args = append(args, "-sync")
		}
		code, stdout, stderr := runCommand(args...)
		if code == 0 || !strings.Contains(stdout+stderr, "EQUIVOCATION") || !strings.Contains(stdout+stderr, "mallory") {
			t.Fatalf("verify %s: exit %d\n%s%s", strings.Join(args[1:], " "), code, stdout, stderr)
		}
		provenBy(t, stdout, pub)
		if got := readFile(t, filepath.Join(saved, "state-2.json")); string(got) != string(readFile(t, filepath.Join(dir, "state-2.json"))) {
			t.Fatalf("verify, -sync %v, changed the saved entry it found equivocation against", sync)
		}
	}
	// A host that now serves fewer contributions than the copy holds has
	// dropped some: said so, with a key as without.
	for _, f := range []string{"state-2", "state-2.json"} {
		if err := os.Remove(filepath.Join(served, f)); err != nil {
			t.Fatal(err)
		}
	}
	if code, stdout, stderr := runCommand("verify", "-static", host.URL, "-dir", saved, "-size", "8", "-key", pub); code == 0 || !strings.Contains(stdout+stderr, "dropped contributions") {
		t.Fatalf("verify -key of a host that dropped a contribution: exit %d\n%s%s", code, stdout, stderr)
	}
}

// TestAppendSigns: append signs what it adds with the phase's key and round,
// and refuses to add to a signed phase without its key, or to sign a phase
// whose contributions are not signed (ADR 0009).
func TestAppendSigns(t *testing.T) {
	dir, url, c, keyFile, pub := signedPhase(t)
	if code, stdout, stderr := runCommand("join", "-url", url, "-name", "alice", "-sign-key", pub); code != 0 {
		t.Fatalf("join: exit %d\n%s%s", code, stdout, stderr)
	}
	c.Release()
	// Started again, a coordinator signs with the phase's key and round, or
	// not at all.
	_, otherKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signed, err := transcript.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	key, err := readSigningKey(keyFile)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		what string
		cfg  coordinator.Config
		want string
	}{
		{"another key", coordinator.Config{Dir: dir, SignKey: otherKey}, "not signed with the key"},
		{"another round", coordinator.Config{Dir: dir, SignKey: key, Turn: time.Minute, CloseAt: time.Now().Add(time.Hour).Truncate(time.Second), DrandRound: signed.Contributions[0].Round + 1}, "started to close at"},
		{"no key", coordinator.Config{Dir: dir}, "is signed"},
	} {
		again, err := coordinator.New(c.cfg)
		if err == nil {
			again.Release()
		}
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("a coordinator started again on a signed phase, with %s: %v, want %q", c.what, err, c.want)
		}
	}
	// With no schedule kept (a phase started before schedules were), the
	// round its entries are signed for is held to all the same.
	if err := os.Remove(filepath.Join(dir, coordinator.ScheduleFile)); err != nil {
		t.Fatal(err)
	}
	if again, err := coordinator.New(coordinator.Config{Dir: dir, SignKey: key, Turn: time.Minute, CloseAt: time.Now().Add(time.Hour).Truncate(time.Second),
		DrandRound: signed.Contributions[0].Round + 1}); err == nil || !strings.Contains(err.Error(), "signed for drand round") {
		if err == nil {
			again.Release()
		}
		t.Errorf("a coordinator started again with another round than its entries are signed for: %v", err)
	}
	// A closed marker naming another round than the contributions' is no run
	// of a phase either.
	closed := filepath.Join(dir, coordinator.ClosedFile)
	if err := os.WriteFile(closed, fmt.Appendf(nil, "2026-12-08T15:00:00Z\ndrand %d\n", signed.Contributions[0].Round+1), 0o644); err != nil {
		t.Fatal(err)
	}
	if again, err := coordinator.New(coordinator.Config{Dir: dir, SignKey: key}); err == nil || !strings.Contains(err.Error(), "one run of a phase has one round") {
		if err == nil {
			again.Release()
		}
		t.Errorf("a coordinator signing a phase whose closed marker names another round: %v", err)
	}
	if err := os.Remove(closed); err != nil {
		t.Fatal(err)
	}
	in := filepath.Join(t.TempDir(), "carol")
	if code, stdout, stderr := runCommand("contribute", "-in", filepath.Join(dir, "state-1"), "-out", in); code != 0 {
		t.Fatalf("contribute: exit %d\n%s%s", code, stdout, stderr)
	}
	if code, stdout, stderr := runCommand("append", "-dir", dir, "-in", in, "-name", "carol"); code == 0 || !strings.Contains(stdout+stderr, "is signed") {
		t.Fatalf("append to a signed phase without -sign-key: exit %d\n%s%s", code, stdout, stderr)
	}
	// Signed for a round already out, a phase takes no contribution more:
	// the seal would refuse it (audit L12), closed marker or not.
	past := t.TempDir()
	for _, f := range []string{"state-0", "state-1"} {
		if err := os.WriteFile(filepath.Join(past, f), readFile(t, filepath.Join(dir, f)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	old := signed.Contributions[0]
	old.Round = 1000 // out in 2023
	data, err := json.Marshal(transcript.Sign(key, transcript.Phase(ceremony.Info{Kind: ceremony.KindPhase1, N: 8}), old))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(past, "state-1.json"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	if code, stdout, stderr := runCommand("append", "-dir", past, "-in", in, "-name", "carol", "-sign-key", keyFile); code == 0 || !strings.Contains(stdout+stderr, "could not be sealed with it") {
		t.Fatalf("append to a phase signed for a round already out: exit %d\n%s%s", code, stdout, stderr)
	}
	// The entry was published in time, but the CLI finishes reporting after the beacon.
	// Only an independent announcement already made in time could qualify this head.
	late := t.TempDir()
	for _, f := range []string{"state-0", "state-1", "state-1.json"} {
		if err := os.WriteFile(filepath.Join(late, f), readFile(t, filepath.Join(dir, f)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	out, err := drand.Time(signed.Contributions[0].Round)
	if err != nil {
		t.Fatal(err)
	}
	now = func() time.Time { return out }
	code, stdout, stderr := runCommand("append", "-dir", late, "-in", in, "-name", "carol", "-sign-key", keyFile)
	now = time.Now
	if code == 0 || !strings.Contains(stderr, "a head announced now binds nothing") || !strings.Contains(stderr, "independently announced before then") || strings.Contains(stdout, "announce this head") {
		t.Fatalf("append whose saving ended as the round came out: exit %d, want the head not to be announced\n%s%s", code, stdout, stderr)
	}
	code, stdout, stderr = runCommand("append", "-dir", dir, "-in", in, "-name", "carol", "-sign-key", keyFile)
	if code != 0 || strings.Count(stdout, fmt.Sprintf(" -size 8 -key %s -drand %d -mine", pub, signed.Contributions[0].Round)) != 2 ||
		!strings.Contains(stdout, fmt.Sprintf("then announce this head before drand round %d, the phase's beacon, comes out at", signed.Contributions[0].Round)) ||
		!strings.Contains(stdout, "phase1-seal -out <the SRS to write> -key "+pub+" -transcript") ||
		!strings.Contains(stdout, "Give carol their signed acceptance") {
		t.Fatalf("append -sign-key: exit %d, want its checks with the round, and carol's acceptance\n%s%s", code, stdout, stderr)
	}
	carol, err := transcript.ReadAcceptance(acceptanceLine(t, stdout))
	if err != nil || carol.Entry.CheckSig(key.Public().(ed25519.PublicKey), carol.Phase) != nil {
		t.Fatalf("the acceptance append printed: %v", err)
	}
	if code, stdout, stderr := runCommand("verify", "-dir", dir, "-entries", "-size", "8", "-key", pub); code != 0 || !strings.Contains(stdout, "2 contributions, each entry on the one before it, each signed") {
		t.Fatalf("verify -key after append: exit %d\n%s%s", code, stdout, stderr)
	}
	// A chain whose entries name two rounds is no run of a phase: the seal
	// refuses it.
	var e2 transcript.Entry
	if err := json.Unmarshal(readFile(t, filepath.Join(dir, "state-2.json")), &e2); err != nil {
		t.Fatal(err)
	}
	e2.Round++
	data, err = json.Marshal(e2)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "state-2.json"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	head := sha256Hex(t, filepath.Join(dir, "state-2"))
	if code, stdout, stderr := runCommand("phase1-seal", "-rehearsal", "-transcript", dir, "-head", head, "-drand", fmt.Sprint(e2.Round), "-close-at", "2026-12-08T15:00:00Z",
		"-out", filepath.Join(t.TempDir(), "srs")); code == 0 || !strings.Contains(stdout+stderr, "one run of a phase has one round") {
		t.Fatalf("phase1-seal of a chain signed for two rounds: exit %d\n%s%s", code, stdout, stderr)
	}

	// A closed phase with no contribution yet signs with its closed marker's
	// round: the rescue adds its first.
	empty := t.TempDir()
	if code, stdout, stderr := runCommand("phase1-new", "-size", "8", "-out", filepath.Join(empty, "state-0")); code != 0 {
		t.Fatalf("phase1-new: %d\n%s%s", code, stdout, stderr)
	}
	if err := os.WriteFile(filepath.Join(empty, coordinator.ClosedFile), fmt.Appendf(nil, "2026-12-08T15:00:00Z\ndrand %d\n", signed.Contributions[0].Round), 0o644); err != nil {
		t.Fatal(err)
	}
	first := filepath.Join(t.TempDir(), "first")
	if code, stdout, stderr := runCommand("contribute", "-in", filepath.Join(empty, "state-0"), "-out", first); code != 0 {
		t.Fatalf("contribute: exit %d\n%s%s", code, stdout, stderr)
	}
	if code, stdout, stderr := runCommand("append", "-dir", empty, "-in", first, "-name", "dave", "-sign-key", keyFile); code != 0 ||
		!strings.Contains(stdout, fmt.Sprintf("-drand %d", signed.Contributions[0].Round)) {
		t.Fatalf("append -sign-key to a closed phase with no contribution: exit %d\n%s%s", code, stdout, stderr)
	}

	served, _, _ := phase1Transcript(t)
	unsigned := t.TempDir() // a copy, which no coordinator serves
	for _, f := range []string{"state-0", "state-1", "state-1.json", "state-2", "state-2.json"} {
		if err := os.WriteFile(filepath.Join(unsigned, f), readFile(t, filepath.Join(served, f)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if code, stdout, stderr := runCommand("append", "-dir", unsigned, "-in", in, "-name", "carol", "-sign-key", keyFile); code == 0 || !strings.Contains(stdout+stderr, "is not signed") {
		t.Fatalf("append -sign-key to a phase not signed: exit %d\n%s%s", code, stdout, stderr)
	}
}

// TestBuiltKey: a program built for a signing key signs with no other, and
// signs (coordinate and append take -sign-key); verify and join check with
// it unless told otherwise.
func TestBuiltKey(t *testing.T) {
	needsCoordinator(t)
	keyFile := filepath.Join(t.TempDir(), "sign.key")
	if code, stdout, stderr := runCommand("signing-key", "-out", keyFile); code != 0 {
		t.Fatalf("signing-key: %d\n%s%s", code, stdout, stderr)
	}
	if code, _, _ := runCommand("signing-key", "-out", keyFile); code == 0 {
		t.Fatal("signing-key -out <a file that is there>: exit 0, want it kept")
	}
	if code, _, _ := runCommand("signing-key"); code != 2 {
		t.Fatalf("signing-key with no -out: exit %d, want 2", code)
	}
	short := filepath.Join(t.TempDir(), "short.key")
	if err := os.WriteFile(short, []byte("ed25519-seed:abcd\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readSigningKey(short); err == nil || !strings.Contains(err.Error(), "not a signing key") {
		t.Fatalf("readSigningKey of a file of 2 bytes: %v", err)
	}
	// The seed alone, as a public key is written, is refused: a key file is
	// never one a public key could be pasted from.
	bare := filepath.Join(t.TempDir(), "bare.key")
	if err := os.WriteFile(bare, []byte(strings.Repeat("ab", 32)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readSigningKey(bare); err == nil {
		t.Fatal("readSigningKey of a file of 64 hex digits alone: taken")
	}
	if made := string(readFile(t, keyFile)); !strings.HasPrefix(made, "ed25519-seed:") {
		t.Fatalf("signing-key wrote %q, not ed25519-seed:<hex>", made)
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(keyFile, 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := readSigningKey(keyFile); err == nil || !strings.Contains(err.Error(), "chmod 600") {
			t.Fatalf("readSigningKey of a key others can read: %v", err)
		}
		if err := os.Chmod(keyFile, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	fresh := t.TempDir()
	if code, stdout, stderr := runCommand("phase1-new", "-size", "8", "-out", filepath.Join(fresh, "state-0")); code != 0 {
		t.Fatalf("phase1-new: %d\n%s%s", code, stdout, stderr)
	}
	key, err := readSigningKey(keyFile)
	if err != nil {
		t.Fatal(err)
	}
	if c, err := coordinator.New(coordinator.Config{Dir: fresh, SignKey: key}); err == nil || !strings.Contains(err.Error(), "takes the phase's drand round") {
		if err == nil {
			c.Release()
		}
		t.Errorf("a coordinator signing a new phase with no drand round: %v", err)
	}
	dir, _, _ := phase1Transcript(t) // joined as a program built for no key
	defer func(was string) { defaultSignKey = was }(defaultSignKey)
	defaultSignKey = strings.Repeat("cd", 32)
	in := filepath.Join(t.TempDir(), "in")
	if err := os.WriteFile(in, readFile(t, filepath.Join(dir, "state-2")), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"append", "-dir", dir, "-in", in, "-name", "x"},
		{"append", "-dir", dir, "-in", in, "-name", "x", "-sign-key", keyFile},
	} {
		code, stdout, stderr := runCommand(args...)
		if code == 0 || !strings.Contains(stdout+stderr, "this program was built for") && !strings.Contains(stdout+stderr, "the one this program was built for") {
			t.Errorf("%s, built for another key: exit %d\n%s%s", strings.Join(args, " "), code, stdout, stderr)
		}
	}
	// Run with no command, it joins as join does, with the key built in.
	_, url := openPhase(t)
	defaultURL = url
	t.Cleanup(func() { defaultURL = "" })
	if code, stdout, stderr := runCommand(); code == 0 || !strings.Contains(stdout+stderr, "signs nothing") {
		t.Errorf("run with no command, built for a key, against a coordinator that signs nothing: exit %d\n%s%s", code, stdout, stderr)
	}
	if code, stdout, stderr := runCommand("verify", "-dir", dir, "-entries", "-size", "8"); code == 0 || !strings.Contains(stdout+stderr, "NOT SIGNED") {
		t.Errorf("verify of an unsigned phase, built for a key: exit %d\n%s%s", code, stdout, stderr)
	}
	if code, stdout, stderr := runCommand("verify", "-dir", dir, "-entries", "-size", "8", "-unsigned"); code != 0 {
		t.Errorf("verify -unsigned: exit %d\n%s%s", code, stdout, stderr)
	}
}

// TestSignedPhase2Join: a signed Phase 2 join, through the child the program
// contributes in, takes the coordinator's acceptance, which names the whole
// phase though the child's receipt names none of it (audit I15); the
// acceptance printed then verifies, in full, from a copy the coordinator
// does not serve, under the announced head; and a join pinned to another SRS
// stops before drawing any randomness (the remediation review, §1 and §2).
func TestSignedPhase2Join(t *testing.T) {
	needsCoordinator(t)
	work := t.TempDir()
	p := func(name string) string { return filepath.Join(work, name) }
	r1cs := p("r1cs")
	if err := os.Mkdir(r1cs, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := testcircuits.WriteR1CS(r1cs); err != nil {
		t.Fatal(err)
	}
	beacon, circuits := strings.Repeat("a5", 32), "Cubic,Committed"
	for _, args := range []func() []string{
		func() []string { return []string{"phase1-new", "-size", "64", "-out", p("p1-0")} },
		func() []string { return []string{"contribute", "-in", p("p1-0"), "-out", p("p1-1")} },
		func() []string {
			return []string{"phase1-seal", "-rehearsal", "-unverified-beacon", beacon, "-head", sha256Hex(t, p("p1-1")), "-out", p("srs"), p("p1-1")}
		},
	} {
		if code, stdout, stderr := runCommand(args()...); code != 0 {
			t.Fatalf("%s: exit %d\n%s%s", args()[0], code, stdout, stderr)
		}
	}
	srs := sha256Hex(t, p("srs"))
	dir := p("p2")
	if code, stdout, stderr := runCommand("phase2-new", "-ceremony", "test", "-srs", p("srs"), "-srs-sha256", srs, "-rehearsal",
		"-r1cs", r1cs, "-circuits", circuits, "-out", filepath.Join(dir, "state-0")); code != 0 {
		t.Fatalf("phase2-new: exit %d\n%s%s", code, stdout, stderr)
	}
	keyFile := filepath.Join(t.TempDir(), "sign.key")
	code, stdout, stderr := runCommand("signing-key", "-out", keyFile)
	if code != 0 {
		t.Fatalf("signing-key: %d\n%s%s", code, stdout, stderr)
	}
	pub := strings.Fields(stdout)[len(strings.Fields(stdout))-1]
	key, err := readSigningKey(keyFile)
	if err != nil {
		t.Fatal(err)
	}
	closeAt := time.Now().Add(time.Hour).Truncate(time.Second)
	round, err := drand.RoundAt(closeAt.Add(time.Minute + coordinator.BeaconMargin + time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	c, err := coordinator.New(coordinator.Config{
		Dir: dir, Auth: coordinator.AuthOpen, Turn: time.Minute, Presence: 5 * time.Second, Poll: 20 * time.Millisecond,
		CloseAt: closeAt, DrandRound: round, SignKey: key,
	})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(c.Handler())
	defer srv.Close()

	// Pinned to another SRS, the program stops before contributing.
	other := strings.Repeat("ee", 32)
	code, stdout, stderr = runCommand("join", "-url", srv.URL, "-name", "eve", "-sign-key", pub, "-srs-sha256", other)
	if code == 0 || !strings.Contains(stdout+stderr, "stopping before any randomness is drawn") || strings.Contains(stdout, "Contributing.") {
		t.Fatalf("join -srs-sha256 <another SRS>: exit %d\n%s%s", code, stdout, stderr)
	}

	code, stdout, stderr = runCommand("join", "-url", srv.URL, "-name", "alice", "-sign-key", pub, "-srs-sha256", srs)
	if code != 0 || !strings.Contains(stdout, "test's Phase 2, on the SRS of sha256 "+srs) ||
		!strings.Contains(stdout, "    Committed  "+sha256Hex(t, filepath.Join(r1cs, "Committed.r1cs"))) ||
		!strings.Contains(stdout, "Signature verified for drand round") {
		t.Fatalf("a signed Phase 2 join, pinned to the SRS: exit %d\n%s%s", code, stdout, stderr)
	}
	accepted := filepath.Join(t.TempDir(), "alice")
	if err := os.WriteFile(accepted, []byte(acceptanceLine(t, stdout)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mine := sha256Hex(t, filepath.Join(dir, "state-1"))
	if strings.Count(stdout, "accepted your contribution") != 1 ||
		!strings.Contains(stdout, "your contribution sha256 "+mine+"\n") ||
		strings.Count(stdout, "\n{\"phase\":") != 1 || !strings.Contains(stdout, "\nAfter the close\n") {
		t.Errorf("join should print one acceptance, a copyable receipt and the follow-up check:\n%s", stdout)
	}
	if code, _, _ := runCommand("join", "-url", srv.URL, "-srs-sha256", "zz"); code != 2 {
		t.Errorf("join -srs-sha256 zz: exit %d, want 2", code)
	}
	if code, _, _ := runCommand("contribute", "-in", filepath.Join(dir, "state-1"), "-out", filepath.Join(t.TempDir(), "next"), "-srs-sha256", "zz"); code != 2 {
		t.Errorf("contribute -srs-sha256 zz: exit %d, want 2", code)
	}
	// The file handed over, replaced as the contribution is made, changes
	// nothing: contribute described, checked and contributes to a copy of
	// its own, and the contribution appears at -out only once the checks
	// pass (the second review, 10).
	handed, made := filepath.Join(t.TempDir(), "state"), filepath.Join(t.TempDir(), "made")
	if err := os.WriteFile(handed, readFile(t, filepath.Join(dir, "state-1")), 0o644); err != nil {
		t.Fatal(err)
	}
	visible := false
	defer func(f func(string, string) (ceremony.Receipt, error)) { contributeByHand = f }(contributeByHand)
	contributeByHand = func(in, out string) (ceremony.Receipt, error) {
		if err := os.WriteFile(handed, readFile(t, filepath.Join(dir, "state-0")), 0o644); err != nil {
			t.Fatal(err)
		}
		r, err := ceremony.Contribute(in, out)
		_, serr := os.Stat(made)
		visible = serr == nil
		return r, err
	}
	code, stdout, stderr = runCommand("contribute", "-in", handed, "-out", made, "-srs-sha256", srs)
	contributeByHand = ceremony.Contribute
	if code != 0 || visible || !strings.Contains(stdout, "on top of sha256 "+sha256Hex(t, filepath.Join(dir, "state-1"))) {
		t.Errorf("contribute of a file replaced as it is contributed to: exit %d, visible before its checks %v, want its copy contributed to\n%s%s",
			code, visible, stdout, stderr)
	}
	if _, err := os.Stat(made); err != nil {
		t.Errorf("contribute: %s not written: %v", made, err)
	}
	// Its own copy changed meanwhile leaves nothing to publish.
	swapped, next := filepath.Join(t.TempDir(), "state"), filepath.Join(t.TempDir(), "next")
	if err := os.WriteFile(swapped, readFile(t, filepath.Join(dir, "state-1")), 0o644); err != nil {
		t.Fatal(err)
	}
	contributeByHand = func(in, out string) (ceremony.Receipt, error) {
		if err := os.WriteFile(in, readFile(t, filepath.Join(dir, "state-0")), 0o644); err != nil {
			t.Fatal(err)
		}
		return ceremony.Contribute(in, out)
	}
	code, stdout, stderr = runCommand("contribute", "-in", swapped, "-out", next, "-srs-sha256", srs)
	contributeByHand = ceremony.Contribute
	if code == 0 || !strings.Contains(stdout+stderr, "changed while it was contributed to") {
		t.Errorf("contribute of a file replaced meanwhile: exit %d\n%s%s", code, stdout, stderr)
	}
	if _, err := os.Stat(next); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("contribute of a file replaced meanwhile left %s: %v", next, err)
	}

	// By hand, contribute shows what it contributes to first, and holds to
	// the SRS given.
	for _, c := range []struct {
		pin  string
		want string
		ok   bool
	}{{other, "not a Phase 2 on the SRS of sha256", false}, {srs, "test Phase 2 (Committed, Cubic), after 1 contributions; compare with the announcement", true}} {
		code, stdout, stderr := runCommand("contribute", "-in", filepath.Join(dir, "state-1"), "-out", filepath.Join(t.TempDir(), "next"), "-srs-sha256", c.pin)
		if (code == 0) != c.ok || !strings.Contains(stdout+stderr, c.want) || !c.ok && strings.Contains(stdout, "Contributing.") {
			t.Errorf("contribute -srs-sha256 %s: exit %d\n%s%s", c.pin, code, stdout, stderr)
		}
	}

	// An unchecked Phase 2 start cannot establish omission. A signed pair
	// can still establish equivocation even when it follows that claim.
	a, err := transcript.ReadAcceptance(string(readFile(t, accepted)))
	if err != nil {
		t.Fatal(err)
	}
	later := resigned(t, a, keyFile, func(e *transcript.Entry) { e.Index, e.Prev, e.SHA256 = 2, mine, strings.Repeat("cd", 32) })
	args := []string{"verify", "-dir", dir, "-ceremony", "test", "-key", pub, "-drand", fmt.Sprint(round), "-head", mine, "-accepted", later}
	if code, out, errOut := runCommand(args...); code != 1 || strings.Contains(out+errOut, "LEFT OUT") || !strings.Contains(errOut, "phase start to be checked") {
		t.Errorf("omission with unchecked Phase 2 start: exit %d\n%s%s", code, out, errOut)
	}
	conflicting := resigned(t, a, keyFile, func(e *transcript.Entry) { e.Participant = "bob" })
	if code, out, errOut := runCommand(append(args, "-accepted", conflicting)...); code != 1 || !strings.Contains(errOut, "EQUIVOCATION") {
		t.Errorf("conflicting signed records with unchecked start: exit %d\n%s%s", code, out, errOut)
	}
	// The acceptance, checked in full from a copy the coordinator does not
	// serve, under the announced head.
	copied := t.TempDir()
	for _, f := range []string{"state-0", "state-1", "state-1.json"} {
		if err := os.WriteFile(filepath.Join(copied, f), readFile(t, filepath.Join(dir, f)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	host := httptest.NewServer(http.FileServer(http.Dir(copied)))
	defer host.Close()
	code, stdout, stderr = runCommand("verify", "-static", host.URL, "-dir", t.TempDir(), "-head", mine, "-ceremony", "test",
		"-srs", p("srs"), "-srs-sha256", srs, "-rehearsal", "-r1cs", r1cs, "-circuits", circuits,
		"-key", pub, "-drand", fmt.Sprint(round), "-accepted", accepted, "-mine", mine)
	if code != 0 || !strings.Contains(stdout, "OK: test's Phase 2") || !strings.Contains(stdout, "accepted and signed") {
		t.Fatalf("verify of the signed Phase 2, with the acceptance: exit %d\n%s%s", code, stdout, stderr)
	}

	t.Run("seal binds the signed archive to the requested start", func(t *testing.T) {
		oldFetch := fetchBeacon
		t.Cleanup(func() { fetchBeacon = oldFetch })
		fetchBeacon = func(uint64) ([32]byte, error) { return [32]byte{0xa5}, nil }
		seal := func(name, out string) (int, string) {
			code, stdout, stderr := runCommand("phase2-seal", "-transcript", copied, "-head", mine,
				"-include", mine, "-key", pub, "-drand", fmt.Sprint(round), "-close-at", closeAt.Format(time.RFC3339),
				"-ceremony", name, "-srs", p("srs"), "-srs-sha256", srs, "-rehearsal",
				"-r1cs", r1cs, "-circuits", circuits, "-keys", out)
			return code, stdout + stderr
		}
		keys := p("signed-keys")
		if code, output := seal("test", keys); code != 0 {
			t.Fatalf("matching signed archive: exit %d\n%s", code, output)
		}
		if _, err := os.Stat(filepath.Join(keys, phase2SealFile)); err != nil {
			t.Fatal(err)
		}
		other := p("other-keys")
		if code, output := seal("other", other); code != 1 || !strings.Contains(output, "archived state-0 has sha256") {
			t.Fatalf("different genesis: exit %d\n%s", code, output)
		}
		if _, err := os.Stat(other); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("genesis mismatch left a key bundle: %v", err)
		}
	})
}

// evidenceLine is the evidence verify printed in stdout, whole: its one
// line of JSON.
func evidenceLine(t *testing.T, stdout string) string {
	t.Helper()
	for _, line := range strings.Split(stdout, "\n") {
		if strings.HasPrefix(line, `{"verdict"`) {
			return line
		}
	}
	t.Fatalf("no evidence printed:\n%s", stdout)
	return ""
}

// provenBy checks the evidence verify printed in stdout, as a third
// party would, from a file: proven with pub, the key announced, and not
// with another (the remediation review, §4).
func provenBy(t *testing.T, stdout, pub string) {
	t.Helper()
	file := filepath.Join(t.TempDir(), "evidence")
	if err := os.WriteFile(file, []byte(evidenceLine(t, stdout)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, out, errOut := runCommand("check-evidence", "-key", pub, file); code != 0 || !strings.HasPrefix(out, "PROVEN") {
		t.Errorf("check-evidence: exit %d\n%s%s", code, out, errOut)
	}
	if code, out, errOut := runCommand("check-evidence", "-key", strings.Repeat("ab", 32), file); code != 1 || !strings.Contains(errOut, "NOT PROVEN") {
		t.Errorf("check-evidence -key <another key>: exit %d\n%s%s", code, out, errOut)
	}
	for _, args := range [][]string{{"-key", "", file}, {"-key", pub}, {"-key", pub, file, file}} {
		if code, out, errOut := runCommand(append([]string{"check-evidence"}, args...)...); code != 2 {
			t.Errorf("check-evidence %v: exit %d, want 2\n%s%s", args, code, out, errOut)
		}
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
