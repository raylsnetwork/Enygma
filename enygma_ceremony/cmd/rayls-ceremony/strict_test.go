package main

import (
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"enygma_ceremony/ceremony"
	"enygma_ceremony/coordinator"
	"enygma_ceremony/drand"
	"enygma_ceremony/transcript"
)

// TestSealsTakeTheAnnounced: outside a rehearsal, a seal takes the phase's
// transcript, with its round, close and signatures, and a beacon from
// drand; files given alone, or a beacon nothing checks, take -rehearsal;
// and with a key, every contribution must be signed with it (the
// remediation review, §2).
func TestSealsTakeTheAnnounced(t *testing.T) {
	dir, _, _ := phase1Transcript(t)
	head := sha256Hex(t, filepath.Join(dir, "state-2"))
	beacon, out := strings.Repeat("a5", 32), func() string { return filepath.Join(t.TempDir(), "srs") }
	for _, c := range []struct {
		what string
		args []string
		want string
	}{
		{"contributions given as files", []string{"-unsigned", "-head", head, "-include", head, "-drand", "1", "-close-at", "2026-01-01T00:00:00Z",
			filepath.Join(dir, "state-1"), filepath.Join(dir, "state-2")}, "carry no round, close or signature"},
		{"a beacon nothing checks", []string{"-transcript", dir, "-head", head, "-include", head, "-unverified-beacon", beacon}, "-unverified-beacon is a rehearsal's beacon"},
		{"files, with a key to check them with", []string{"-rehearsal", "-head", head, "-unverified-beacon", beacon, "-key", strings.Repeat("ab", 32),
			filepath.Join(dir, "state-1"), filepath.Join(dir, "state-2")}, "carry no signature to check with -key"},
	} {
		code, stdout, stderr := runCommand(append([]string{"phase1-seal", "-out", out()}, c.args...)...)
		if code != 2 || !strings.Contains(stderr, c.want) {
			t.Errorf("phase1-seal, %s: exit %d, want 2 and %q\n%s%s", c.what, code, c.want, stdout, stderr)
		}
	}
	rehearsed := out()
	if code, stdout, stderr := runCommand("phase1-seal", "-rehearsal", "-head", head, "-unverified-beacon", beacon, "-out", rehearsed,
		filepath.Join(dir, "state-1"), filepath.Join(dir, "state-2")); code != 0 {
		t.Errorf("phase1-seal -rehearsal of files: exit %d\n%s%s", code, stdout, stderr)
	}
	if record := string(readFile(t, rehearsed+".json")); !strings.Contains(record, `"rehearsal": true`) {
		t.Errorf("the record of a seal made with -rehearsal does not say so:\n%s", record)
	}
	// A seal holds to the close the phase's closed marker records, before
	// it fetches the round.
	if err := os.WriteFile(filepath.Join(dir, coordinator.ClosedFile), []byte("2026-12-08T15:00:00Z\ndrand 34444611\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, stdout, stderr := runCommand("phase1-seal", "-unsigned", "-transcript", dir, "-head", head, "-include", head, "-drand", "34444611",
		"-close-at", "2026-12-08T16:00:00Z", "-out", out()); code == 0 || !strings.Contains(stdout+stderr, "the phase closed at 2026-12-08T15:00:00Z") {
		t.Errorf("phase1-seal with another close than the closed marker's: exit %d\n%s%s", code, stdout, stderr)
	}

	// Signed with the key given, or refused.
	signed, url, srv, _, pub := signedPhase(t)
	for _, name := range []string{"alice", "bob"} {
		if code, stdout, stderr := runCommand("join", "-url", url, "-name", name, "-sign-key", pub); code != 0 {
			t.Fatalf("join: exit %d\n%s%s", code, stdout, stderr)
		}
	}
	srv.Release()
	signedHead := sha256Hex(t, filepath.Join(signed, "state-2"))
	var e transcript.Entry
	if err := json.Unmarshal(readFile(t, filepath.Join(signed, "state-2.json")), &e); err != nil {
		t.Fatal(err)
	}
	e.Sig = strings.Repeat("00", 64)
	data, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(signed, "state-2.json"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	if code, stdout, stderr := runCommand("phase1-seal", "-transcript", signed, "-head", signedHead, "-include", signedHead, "-key", pub,
		"-drand", fmt.Sprint(e.Round), "-close-at", "2026-12-08T15:00:00Z", "-out", out()); code == 0 || !strings.Contains(stdout+stderr, "NOT SIGNED") {
		t.Errorf("phase1-seal -key of a chain with a signature that does not check: exit %d\n%s%s", code, stdout, stderr)
	}
}

// TestSealHoldsEachStateToItsEntry (audit 2026-12-01): a transcript's
// state swapped, after its entry was accepted, for another valid
// contribution on the same state is refused by the seal, naming it, though
// it replays and the seal is told its sha256 as the head; in both phases.
func TestSealHoldsEachStateToItsEntry(t *testing.T) {
	beacon := strings.Repeat("a5", 32)
	// swap writes another contribution on state-1 over dir's state-2, after
	// its entry was accepted, and returns the new file's sha256.
	swap := func(t *testing.T, dir string) string {
		other := filepath.Join(t.TempDir(), "other")
		if code, stdout, stderr := runCommand("contribute", "-in", filepath.Join(dir, "state-1"), "-out", other); code != 0 {
			t.Fatalf("contribute: exit %d\n%s%s", code, stdout, stderr)
		}
		if err := os.WriteFile(filepath.Join(dir, "state-2"), readFile(t, other), 0o644); err != nil {
			t.Fatal(err)
		}
		return sha256Hex(t, other)
	}
	refused := func(t *testing.T, seal string, code int, stdout, stderr string) {
		t.Helper()
		if code == 0 || !strings.Contains(stdout+stderr, "contribution 2 (") || !strings.Contains(stdout+stderr, "not the file the entry was accepted for") {
			t.Errorf("%s of a state swapped after its entry: exit %d, want it refused, naming contribution 2\n%s%s", seal, code, stdout, stderr)
		}
	}
	p1, srs, srsHash := phase1Transcript(t)

	// A Phase 2 on that SRS, served, with two contributions.
	r1cs := cubic(t)
	p2 := t.TempDir()
	if code, stdout, stderr := runCommand("phase2-new", "-ceremony", "test", "-srs", srs, "-srs-sha256", srsHash, "-rehearsal",
		"-r1cs", r1cs, "-circuits", "Cubic", "-out", filepath.Join(p2, "state-0")); code != 0 {
		t.Fatalf("phase2-new: exit %d\n%s%s", code, stdout, stderr)
	}
	c, err := coordinator.New(coordinator.Config{
		Dir: p2, Auth: coordinator.AuthOpen, Turn: time.Minute, Presence: 5 * time.Second, Poll: 20 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(c.Handler())
	for range 2 {
		if code, stdout, stderr := runCommand("join", "-url", srv.URL, "-srs-sha256", srsHash); code != 0 {
			t.Fatalf("join: exit %d\n%s%s", code, stdout, stderr)
		}
	}
	srv.Close()
	c.Release()

	t.Run("phase1-seal", func(t *testing.T) {
		code, stdout, stderr := runCommand("phase1-seal", "-rehearsal", "-transcript", p1, "-head", swap(t, p1), "-unverified-beacon", beacon,
			"-out", filepath.Join(t.TempDir(), "srs"))
		refused(t, "phase1-seal", code, stdout, stderr)
	})
	t.Run("phase2-seal", func(t *testing.T) {
		code, stdout, stderr := runCommand("phase2-seal", "-ceremony", "test", "-srs", srs, "-srs-sha256", srsHash, "-rehearsal", "-r1cs", r1cs,
			"-circuits", "Cubic", "-unverified-beacon", beacon, "-transcript", p2, "-head", swap(t, p2), "-keys", filepath.Join(t.TempDir(), "keys"))
		refused(t, "phase2-seal", code, stdout, stderr)
	})
}

// TestCoordinateChecksAPhase2sStart: coordinate serves a Phase 2 only from
// its start checked against the SRS announced and the circuits, but in a
// rehearsal, which it says (the remediation review, §2).
func TestCoordinateChecksAPhase2sStart(t *testing.T) {
	needsCoordinator(t)
	_, srs, srsHash := phase1Transcript(t)
	dir := t.TempDir()
	if code, stdout, stderr := runCommand("phase2-new", "-ceremony", "test", "-srs", srs, "-srs-sha256", srsHash, "-rehearsal",
		"-r1cs", cubic(t), "-circuits", "Cubic", "-out", filepath.Join(dir, "state-0")); code != 0 {
		t.Fatalf("phase2-new: exit %d\n%s%s", code, stdout, stderr)
	}
	signals := make(chan chan<- os.Signal, 1)
	notify := stopSignals
	stopSignals = func(c chan<- os.Signal) { signals <- c }
	t.Cleanup(func() { stopSignals = notify })
	// serve runs coordinate with extra, stopping it once it serves: it
	// reports whether it served, its exit code, and what it printed.
	serve := func(extra ...string) (bool, int, string) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		addr := ln.Addr().String()
		if err := ln.Close(); err != nil {
			t.Fatal(err)
		}
		var out lockedBuffer
		exited := make(chan int, 1)
		go func() {
			exited <- run(append([]string{"coordinate", "-dir", dir, "-insecure-http", "-listen", addr}, extra...), &out, &out)
		}()
		select {
		case interrupt := <-signals:
			interrupt <- os.Interrupt
			return true, <-exited, out.String()
		case code := <-exited:
			return false, code, out.String()
		case <-time.After(30 * time.Second):
			t.Fatalf("coordinate %v neither served nor exited:\n%s", extra, out.String())
			return false, 0, ""
		}
	}
	if served, code, out := serve(); served || code == 0 || !strings.Contains(out, "this Phase 2's start is not checked") {
		t.Fatalf("coordinate of a Phase 2 with no -srs or -r1cs: served %v, exit %d\n%s", served, code, out)
	}
	if served, _, out := serve("-rehearsal"); !served || !strings.Contains(out, "REHEARSAL: this Phase 2's start is not checked") {
		t.Fatalf("coordinate -rehearsal of an unchecked Phase 2: served %v\n%s", served, out)
	}
}

// TestResealHoldsToTheAnnounced: -phase1 reseals Phase 1 with the round
// and close announced, which the SRS must say it was sealed with, and holds
// to the closed marker of the directory it reseals from (the remediation
// review, §2).
func TestResealHoldsToTheAnnounced(t *testing.T) {
	p1, srs, srsHash := phase1Transcript(t)
	head := sha256Hex(t, filepath.Join(p1, "state-2"))
	r1cs := cubic(t)
	p2 := t.TempDir()
	if code, stdout, stderr := runCommand("phase2-new", "-ceremony", "test", "-srs", srs, "-srs-sha256", srsHash, "-rehearsal",
		"-r1cs", r1cs, "-circuits", "Cubic", "-out", filepath.Join(p2, "state-0")); code != 0 {
		t.Fatalf("phase2-new: exit %d\n%s%s", code, stdout, stderr)
	}
	verify := func(srs string, extra ...string) (int, string, string) {
		return runCommand(append([]string{"verify", "-unsigned", "-dir", p2, "-ceremony", "test", "-srs", srs, "-phase1", p1, "-phase1-head", head,
			"-r1cs", r1cs, "-circuits", "Cubic"}, extra...)...)
	}
	// A rehearsal's SRS, resealed as a rehearsal: then not if p1 says it
	// closed with a drand round.
	if code, stdout, stderr := verify(srs, "-rehearsal"); code != 0 || !strings.Contains(stdout, "the same SRS") {
		t.Fatalf("verify -phase1 of a rehearsal's SRS: exit %d\n%s%s", code, stdout, stderr)
	}
	closed := filepath.Join(p1, coordinator.ClosedFile)
	if err := os.WriteFile(closed, []byte("2026-12-08T15:00:00Z\ndrand 34444611\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, stdout, stderr := verify(srs, "-rehearsal"); code == 0 || !strings.Contains(stdout+stderr, "closed with drand round 34444611") {
		t.Fatalf("verify -phase1 of an SRS sealed with another beacon than the round p1 closed with: exit %d\n%s%s", code, stdout, stderr)
	}
	// The refusal of a rehearsal's SRS without -rehearsal comes before the
	// reseal, which would say otherwise here.
	if code, stdout, stderr := verify(srs); code == 0 || !strings.Contains(stdout+stderr, "a rehearsal's: give -rehearsal") {
		t.Fatalf("verify -phase1 of a rehearsal's SRS, without -rehearsal: exit %d\n%s%s", code, stdout, stderr)
	}
	if err := os.Remove(closed); err != nil {
		t.Fatal(err)
	}
	if code, stdout, stderr := verify(srs, "-rehearsal", "-phase1-drand", "34444611"); code == 0 || !strings.Contains(stdout+stderr, "names no round or close") {
		t.Fatalf("verify -phase1 -phase1-drand of a rehearsal's SRS: exit %d\n%s%s", code, stdout, stderr)
	}

	// An SRS that says it was sealed with a drand round takes the round and
	// close announced, which must be the ones it names.
	drandSRS := filepath.Join(t.TempDir(), "srs")
	var h [32]byte
	if _, err := hex.Decode(h[:], []byte(head)); err != nil {
		t.Fatal(err)
	}
	closes := time.Date(2026, 12, 8, 15, 0, 0, 0, time.UTC)
	if _, err := ceremony.SealPhase1(drandSRS, ceremony.Beacon{Value: make([]byte, 32), DrandRound: 34444611, CloseAt: closes},
		ceremony.Chain{Paths: []string{filepath.Join(p1, "state-1"), filepath.Join(p1, "state-2")}, Head: h, NoEntries: true}); err != nil {
		t.Fatal(err)
	}
	// -phase1-drand and -phase1-close-at go with -phase1.
	if code, stdout, stderr := runCommand("verify", "-dir", p2, "-ceremony", "test", "-srs", srs, "-srs-sha256", srsHash, "-rehearsal",
		"-phase1-drand", "34444611", "-r1cs", r1cs, "-circuits", "Cubic"); code != 2 || !strings.Contains(stderr, "go with -phase1") {
		t.Errorf("verify -srs-sha256 -phase1-drand: exit %d, want 2\n%s%s", code, stdout, stderr)
	}
	// phase2-seal says what its flags lack before it reseals Phase 1, which
	// can take hours: nothing of the SRS is read.
	code, stdout, stderr := runCommand("phase2-seal", "-unsigned", "-ceremony", "test", "-srs", drandSRS, "-phase1", p1, "-phase1-head", head,
		"-phase1-drand", "34444611", "-phase1-close-at", "2026-12-08T15:00:00Z", "-r1cs", r1cs, "-circuits", "Cubic",
		"-transcript", p2, "-head", sha256Hex(t, filepath.Join(p2, "state-0")), "-drand", "34444700", "-close-at", "2026-12-08T15:00:00Z",
		"-keys", filepath.Join(t.TempDir(), "keys"))
	if code != 2 || !strings.Contains(stderr, "-include: give the published receipts") || strings.Contains(stdout, "SRS ") {
		t.Errorf("phase2-seal -phase1 with no -include: exit %d, want 2 before the SRS is read\n%s%s", code, stdout, stderr)
	}
	for _, c := range []struct {
		what  string
		extra []string
		code  int
		want  string
	}{
		{"no round or close", nil, 2, "-phase1-drand, -phase1-close-at"},
		{"a close that is no time", []string{"-phase1-drand", "34444611", "-phase1-close-at", "8 Dec 2026"}, 2, "-phase1-close-at: parsing time"},
		{"another round", []string{"-phase1-drand", "34444612", "-phase1-close-at", "2026-12-08T15:00:00Z"}, 1, "not the announced round 34444612"},
		{"another close", []string{"-phase1-drand", "34444611", "-phase1-close-at", "2026-12-08T16:00:00Z"}, 1, "not the announced round 34444611 and close"},
	} {
		code, stdout, stderr := verify(drandSRS, c.extra...)
		if code != c.code || !strings.Contains(stdout+stderr, c.want) {
			t.Errorf("verify -phase1 of an SRS sealed with a drand round, %s: exit %d, want %d and %q\n%s%s", c.what, code, c.code, c.want, stdout, stderr)
		}
	}
}

// TestTurnGiven: coordinate passes -turn on only when given, so a phase
// started again takes the turn it was run with (the remediation review,
// §3).
func TestTurnGiven(t *testing.T) {
	for _, c := range []struct {
		args []string
		want time.Duration
	}{{nil, 0}, {[]string{"-turn", "30m"}, 30 * time.Minute}, {[]string{"-turn", "60m"}, 60 * time.Minute}} {
		fs := flag.NewFlagSet("coordinate", flag.ContinueOnError)
		turn := fs.Duration("turn", 60*time.Minute, "")
		if err := fs.Parse(c.args); err != nil {
			t.Fatal(err)
		}
		if got := turnGiven(fs, *turn); got != c.want {
			t.Errorf("turnGiven of %v: %s, want %s", c.args, got, c.want)
		}
	}
}

// TestSealHoldsToTheEntriesTimes (audit L12, rerun against the
// remediation): the seal holds the beacon round to be out after the last
// contribution, so it refuses a chain whose entries name no time, or times
// out of order; and coordinate takes a close with its round, but for a
// rehearsal.
func TestSealHoldsToTheEntriesTimes(t *testing.T) {
	needsCoordinator(t)
	dir, _, _ := phase1Transcript(t)
	head := sha256Hex(t, filepath.Join(dir, "state-2"))
	seal := func() (int, string) {
		code, stdout, stderr := runCommand("phase1-seal", "-rehearsal", "-key", "", "-transcript", dir, "-head", head,
			"-unverified-beacon", strings.Repeat("a5", 32), "-out", filepath.Join(t.TempDir(), "srs"))
		return code, stdout + stderr
	}
	entry := func(i int) map[string]any {
		var e map[string]any
		if err := json.Unmarshal(readFile(t, filepath.Join(dir, fmt.Sprintf("state-%d.json", i))), &e); err != nil {
			t.Fatal(err)
		}
		return e
	}
	write := func(i int, e map[string]any) {
		data, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("state-%d.json", i)), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	first, second := entry(1), entry(2)
	for _, c := range []struct {
		what string
		at   any
		want string
	}{
		{"no time", nil, "names no time it was accepted"},
		{"a time before the one before it", "2000-01-01T00:00:00Z", "out of order"},
	} {
		e := entry(2)
		if c.at == nil {
			delete(e, "at")
		} else {
			e["at"] = c.at
		}
		write(2, e)
		if code, out := seal(); code == 0 || !strings.Contains(out, c.want) {
			t.Errorf("a seal of a chain whose last entry has %s: exit %d\n%s", c.what, code, out)
		}
		// verify says so first, before the head is announced.
		if code, stdout, stderr := runCommand("verify", "-dir", dir, "-entries", "-head", head, "-size", "8", "-unsigned"); code == 0 ||
			!strings.Contains(stdout+stderr, "no seal takes this chain") {
			t.Errorf("verify -entries of a chain whose last entry has %s: exit %d\n%s%s", c.what, code, stdout, stderr)
		}
	}
	write(1, first)
	write(2, second)
	if code, out := seal(); code != 0 {
		t.Fatalf("a seal of the chain as it was: exit %d\n%s", code, out)
	}
	// coordinate: a close takes its round, but for a rehearsal (each run
	// ends at the later usage error, -max-queue 0, so neither serves).
	for _, c := range []struct {
		extra []string
		want  bool
	}{{nil, true}, {[]string{"-rehearsal"}, false}} {
		args := append([]string{"coordinate", "-dir", dir, "-insecure-http", "-close-at", "2030-01-01T00:00:00Z", "-max-queue", "0"}, c.extra...)
		code, stdout, stderr := runCommand(args...)
		if code != 2 || strings.Contains(stderr, "-close-at takes -drand") != c.want {
			t.Errorf("%s: exit %d, a close's round asked for: %v, want %v\n%s%s", strings.Join(args, " "), code, !c.want, c.want, stdout, stderr)
		}
	}
}

// TestCloseAdvice: at its close or stop, coordinate says to announce the
// head before the round, when it comes out and the time left; a stop, that
// the phase carries on; the round out, that a head announced now binds
// nothing, and never to announce it (the remediation review, §3).
func TestCloseAdvice(t *testing.T) {
	now := time.Date(2026, 12, 1, 14, 0, 0, 0, time.UTC)
	round := func(at time.Time) uint64 {
		r, err := drand.RoundAt(at)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	ahead, gone := round(now.Add(10*time.Minute)), round(now.Add(-time.Minute))
	for _, c := range []struct {
		what    string
		round   uint64
		closed  bool
		want    []string
		wantOut bool
	}{
		{"closed, no round", 0, true, []string{"Closed after 3 contributions. Announce the head now, before the beacon round is out:"}, false},
		{"one contribution", 0, true, []string{"Closed after 1 contribution. Announce"}, false},
		{"stopped, no round", 0, false, []string{"Stopped after 3 contributions. The phase is not closed", "If this stop ends it, announce the head now"}, false},
		{"closed, the round to come", ahead, true, []string{"Closed after 3 contributions. Announce the head now, before drand round", "(in 10m0s)"}, false},
		{"stopped, the round to come", ahead, false, []string{"carries on", "If this stop ends it, announce the head now, before drand round", "(in 10m0s)"}, false},
		{"closed, the round out", gone, true, []string{"a head announced now binds nothing", "the close failed"}, true},
		{"stopped, the round out", gone, false, []string{"Stopped after 3 contributions. The beacon, drand round", "a head announced now binds nothing", "the close failed"}, true},
	} {
		n := 3
		if c.what == "one contribution" {
			n = 1
		}
		got, out := closeAdvice(c.round, c.closed, n, now)
		for _, want := range c.want {
			if !strings.Contains(got, want) {
				t.Errorf("%s: %q, want %q in it", c.what, got, want)
			}
		}
		if out != c.wantOut || (out && (strings.Contains(strings.ToLower(got), "announce the head now") || strings.Contains(got, "carries on"))) {
			t.Errorf("%s: out %v, want %v: %q", c.what, out, c.wantOut, got)
		}
	}
}

// TestPublicAddress: verify names the address it downloads from by its
// scheme, host and port alone: credentials, a path or a query can be what
// reaches the host (the remediation review, §4; the second review, 9).
func TestPublicAddress(t *testing.T) {
	for in, want := range map[string]string{
		"https://bot:token@mirror.example/phase1":        "https://mirror.example",
		"https://bot@mirror.example/phase1":              "https://mirror.example",
		"https://mirror.example/phase1?token=t#fragment": "https://mirror.example",
		"https://mirror.example:8443/secret-path/":       "https://mirror.example:8443",
		"bot:token@mirror.example/phase1":                "the address given",
		"":                                               "the address given",
	} {
		if got := publicAddress(in); got != want {
			t.Errorf("publicAddress(%q) = %q, want %q", in, got, want)
		}
	}
}
