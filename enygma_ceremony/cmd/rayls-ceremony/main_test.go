package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"enygma_ceremony/coordinator"
	"enygma_ceremony/internal/testcircuits"
)

// TestCommandsRunACeremony runs a whole ceremony through the commands, as a
// coordinator and participants would, and checks that the keys it seals prove.
func TestCommandsRunACeremony(t *testing.T) {
	dir := t.TempDir()
	p := func(name string) string { return filepath.Join(dir, name) }
	if err := os.Mkdir(p("r1cs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := testcircuits.WriteR1CS(p("r1cs")); err != nil {
		t.Fatal(err)
	}
	beacon := strings.Repeat("a5", 32)
	head := func(name string) string { return fmt.Sprintf("%x", sha256.Sum256(readFile(t, p(name)))) }
	circuits := "Cubic,Committed" // the test circuits' directory has no keys.json

	steps := []func() []string{
		func() []string { return []string{"phase1-new", "-size", "64", "-out", p("p1-0")} },
		func() []string { return []string{"contribute", "-in", p("p1-0"), "-out", p("p1-1")} },
		func() []string { return []string{"check", "-prev", p("p1-0"), "-next", p("p1-1")} },
		func() []string {
			return []string{"phase1-seal", "-rehearsal", "-unverified-beacon", beacon, "-head", head("p1-1"), "-out", p("srs"), p("p1-1")}
		},
		func() []string {
			return []string{"phase2-new", "-ceremony", "test", "-srs", p("srs"), "-srs-sha256", head("srs"), "-rehearsal",
				"-r1cs", p("r1cs"), "-circuits", circuits, "-out", p("p2-0")}
		},
		func() []string {
			return []string{"contribute", "-in", p("p2-0"), "-out", p("p2-1"), "-srs-sha256", head("srs")}
		},
		func() []string {
			return []string{"contribute", "-in", p("p2-1"), "-out", p("p2-2"), "-srs-sha256", head("srs")}
		},
		func() []string { return []string{"check", "-prev", p("p2-1"), "-next", p("p2-2")} },
		func() []string { return []string{"info", p("p2-2")} },
		func() []string {
			return []string{"phase2-seal", "-ceremony", "test", "-srs", p("srs"), "-srs-sha256", head("srs"), "-rehearsal", "-r1cs", p("r1cs"), "-circuits", circuits,
				"-unverified-beacon", beacon, "-head", head("p2-2"), "-keys", p("keys"), p("p2-1"), p("p2-2")}
		},
	}
	outputs := map[string]string{}
	for _, step := range steps {
		args := step()
		code, stdout, stderr := runCommand(args...)
		if code != 0 {
			t.Fatalf("rayls-ceremony %s: exit %d\n%s%s", strings.Join(args, " "), code, stdout, stderr)
		}
		outputs[strings.Join(args, " ")] = stdout
	}
	if err := testcircuits.CheckKeys(p("keys"), p("r1cs")); err != nil {
		t.Fatal(err)
	}
	if record := string(readFile(t, filepath.Join(p("keys"), phase2SealFile))); !strings.Contains(record, `"rehearsal": true`) {
		t.Errorf("the record of a phase2-seal made with -rehearsal does not say so:\n%s", record)
	}

	t.Run("contribute prints the sha256 of the contribution it wrote", func(t *testing.T) {
		data, err := os.ReadFile(p("p2-2"))
		if err != nil {
			t.Fatal(err)
		}
		want := fmt.Sprintf("your contribution sha256 %x", sha256.Sum256(data))
		printed := outputs[strings.Join([]string{"contribute", "-in", p("p2-1"), "-out", p("p2-2"), "-srs-sha256", head("srs")}, " ")]
		if !strings.Contains(printed, want) {
			t.Fatalf("contribute printed\n%s\nwant a line with %q", printed, want)
		}
	})

	t.Run("check exits 1 on a contribution that does not follow", func(t *testing.T) {
		if code, stdout, stderr := runCommand("check", "-prev", p("p2-0"), "-next", p("p2-2")); code != 1 {
			t.Fatalf("exit %d, want 1\n%s%s", code, stdout, stderr)
		}
	})
}

// TestJoin: join takes a participant through a phase with nothing but its
// address, printing the sha256 the transcript records for their
// contribution; given no coordinator's address, it says so at once.
func TestJoin(t *testing.T) {
	needsCoordinator(t)
	dir, url := openPhase(t)
	for i, name := range []string{"alice", "bob"} {
		code, stdout, stderr := runCommand("join", "-url", url, "-name", name)
		if code != 0 {
			t.Fatalf("%s's join: %d\n%s%s", name, code, stdout, stderr)
		}
		state := filepath.Join(dir, fmt.Sprintf("state-%d", i+1))
		if want := fmt.Sprintf("your contribution sha256 %x", sha256.Sum256(readFile(t, state))); !strings.Contains(stdout, want) {
			t.Fatalf("%s's join printed\n%s\nwant a line with %q", name, stdout, want)
		}
		if want := "-head 'ANNOUNCED_HEAD'"; !strings.Contains(stdout, want) { // audit H2: the check that counts
			t.Fatalf("%s's join printed\n%s\nwant a line with %q", name, stdout, want)
		}
		if want := "\n  Phase 1 for circuits of up to 8 constraints\n"; !strings.Contains(stdout, want) { // audit H1
			t.Fatalf("%s's join printed\n%s\nwant a line with %q", name, stdout, want)
		}
	}
	if code, stdout, stderr := runCommand("join", "-url", "ftp://not.a.coordinator"); code != 1 {
		t.Fatalf("join to no coordinator: exit %d, want 1\n%s%s", code, stdout, stderr)
	}
}

// openPhase starts an open Phase 1 at domain 8 in a new directory and serves it.
func openPhase(t *testing.T) (dir, url string) {
	needsCoordinator(t)
	t.Helper()
	dir = t.TempDir()
	if code, stdout, stderr := runCommand("phase1-new", "-size", "8", "-out", filepath.Join(dir, "state-0")); code != 0 {
		t.Fatalf("phase1-new: %d\n%s%s", code, stdout, stderr)
	}
	c, err := coordinator.New(coordinator.Config{
		Dir: dir, Auth: coordinator.AuthOpen, Turn: time.Minute, Presence: 5 * time.Second, Poll: 20 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(c.Handler())
	t.Cleanup(srv.Close)
	return dir, srv.URL
}

// TestRunWithNoCommandJoinsItsCeremony: a program built for a ceremony needs
// nothing from its participant: run with no command, it joins its
// coordinator, contributes, and prints the sha256 to publish.
func TestRunWithNoCommandJoinsItsCeremony(t *testing.T) {
	dir, url := openPhase(t)
	defaultURL = url
	t.Cleanup(func() { defaultURL = "" })
	code, stdout, stderr := runCommand()
	if code != 0 {
		t.Fatalf("exit %d\n%s%s", code, stdout, stderr)
	}
	if want := fmt.Sprintf("your contribution sha256 %x", sha256.Sum256(readFile(t, filepath.Join(dir, "state-1")))); !strings.Contains(stdout, want) {
		t.Fatalf("printed\n%s\nwant a line with %q", stdout, want)
	}

	t.Run("without a ceremony built in, it says how to use it", func(t *testing.T) {
		defaultURL = ""
		if code, _, stderr := runCommand(); code != 2 || !strings.Contains(stderr, "usage:") {
			t.Fatalf("exit %d, %q; want 2 and the usage", code, stderr)
		}
	})
}

// TestVerify: verify downloads a phase's transcript, checks every step, and
// finds a participant's contribution by the sha256 they published.
func TestVerify(t *testing.T) {
	dir, url := openPhase(t)
	for range 2 {
		if code, stdout, stderr := runCommand("join", "-url", url); code != 0 {
			t.Fatalf("join: %d\n%s%s", code, stdout, stderr)
		}
	}
	mine := fmt.Sprintf("%x", sha256.Sum256(readFile(t, filepath.Join(dir, "state-2"))))
	code, stdout, stderr := runCommand("verify", "-unsigned", "-url", url, "-dir", t.TempDir(), "-head", mine, "-mine", mine)
	if code != 0 || !strings.Contains(stdout, "OK: Phase 1 for circuits of up to 8 constraints: the start, and 2 contributions") || !strings.Contains(stdout, "Contribution 2 is sha256 "+mine) {
		t.Fatalf("verify: exit %d\n%s%s", code, stdout, stderr)
	}
	// Found in a chain no head names, a receipt is found in the chain this
	// host served: no verdict (the remediation review, other table).
	code, stdout, stderr = runCommand("verify", "-unsigned", "-url", url, "-dir", t.TempDir(), "-mine", mine)
	if code != 1 || !strings.Contains(stdout, "Contribution 2 is sha256 "+mine) || !strings.Contains(stdout+stderr, "NOT VERIFIED: without -head") {
		t.Fatalf("verify -mine without -head: exit %d, want 1\n%s%s", code, stdout, stderr)
	}
	if code, stdout, stderr := runCommand("verify", "-unsigned", "-url", url, "-dir", t.TempDir(), "-head", mine, "-mine", strings.Repeat("0", 64)); code != 1 {
		t.Fatalf("verify of a contribution nobody made: exit %d, want 1\n%s%s", code, stdout, stderr)
	}
}

// TestBeacon checks the round published after the submission deadline and
// verification margin, and the round/time lookup commands.
func TestBeacon(t *testing.T) {
	needsCoordinator(t)
	// 14:10:00 is a round's time. Choose the next one.
	code, stdout, stderr := runCommand("beacon", "-close-at", "2026-12-01T14:00:00Z")
	if want := "drand quicknet round 34443613, out at 2026-12-01T14:10:03Z"; code != 0 || !strings.Contains(stdout, want) {
		t.Fatalf("beacon -close-at: exit %d\n%s%s\nwant %q", code, stdout, stderr, want)
	}
	// -when says when a round comes out, or came out, as a verifier checks a
	// head was announced before it (the runbook).
	for round, want := range map[string]string{
		"1":          "drand quicknet round 1 came out at 2023-08-23T15:09:27Z",
		"3000000000": "drand quicknet round 3000000000 comes out at 2308-11-04T07:09:24Z",
	} {
		if code, stdout, stderr := runCommand("beacon", "-when", round); code != 0 || !strings.Contains(stdout, want) {
			t.Fatalf("beacon -when %s: exit %d, want %q\n%s%s", round, code, want, stdout, stderr)
		}
	}
	if code, stdout, stderr := runCommand("beacon", "-when", "34444813", "-round", "34444813"); code != 2 {
		t.Fatalf("beacon -when -round: exit %d, want 2\n%s%s", code, stdout, stderr)
	}
	if code, stdout, stderr := runCommand("beacon", "-when", "34444813", "-turn", "5m"); code != 2 {
		t.Fatalf("beacon -when -turn: exit %d, want 2\n%s%s", code, stdout, stderr)
	}
	// No round is out in 2400: quicknet's last is in 2315.
	if code, stdout, stderr := runCommand("beacon", "-close-at", "2400-01-01T00:00:00Z"); code != 1 || !strings.Contains(stderr, "no such round") {
		t.Fatalf("beacon for a close in 2400: exit %d\n%s%s", code, stdout, stderr)
	}
	// coordinate refuses a round at the boundary of its verification margin.
	dir := t.TempDir()
	if code, stdout, stderr := runCommand("phase1-new", "-size", "8", "-out", filepath.Join(dir, "state-0")); code != 0 {
		t.Fatalf("phase1-new: %d\n%s%s", code, stdout, stderr)
	}
	if code, stdout, stderr := runCommand("coordinate", "-dir", dir, "-insecure-http", "-close-at", "2026-12-01T14:00:00Z", "-drand", "34443612"); code != 1 || !strings.Contains(stderr, "announce a later round") {
		t.Fatalf("coordinate -drand out at the end of the margin: exit %d\n%s%s", code, stdout, stderr)
	}
	code, stdout, stderr = runCommand("phase1-seal", "-rehearsal", "-unverified-beacon", strings.Repeat("a5", 32), "-drand", "1000",
		"-head", strings.Repeat("0", 64), "-out", "srs", "p1-1")
	if code != 2 {
		t.Fatalf("phase1-seal with -unverified-beacon and -drand: exit %d, want 2\n%s%s", code, stdout, stderr)
	}
}

// TestCoordinateNeedsTLS (audit R-006, R-062): coordinate serves
// participants over TLS unless told it is a test on this machine, and takes
// its flags one way only.
func TestCoordinateNeedsTLS(t *testing.T) {
	dir, _ := openPhase(t)
	for _, args := range [][]string{
		{"coordinate", "-dir", dir},
		{"coordinate", "-dir", dir, "-insecure-http", "-trusted-proxy", "127.0.0.1"},
		{"coordinate", "-dir", dir, "-acme-domain", "ceremony.example.org", "-trusted-proxy", "127.0.0.1"},
		{"coordinate", "-dir", dir, "-trusted-proxy", "not-an-address"},
		{"coordinate", "-dir", dir, "-insecure-http", "-max-per-address", "0"},
		{"coordinate", "-dir", dir, "-acme-domain", "ceremony.example.org", "-listen", ":8443"},
		{"coordinate", "-dir", dir, "-acme-domain", "ceremony.example.org", "-acme-cache", "relative/cache"},
		// Audit R-022: a GitHub phase admits only its app's tokens, which takes the app's secret.
		{"coordinate", "-dir", dir, "-insecure-http", "-auth", "github", "-github-client-id", "Iv1.test"},
		// Audit R-012, R-013: limits are positive.
		{"coordinate", "-dir", dir, "-insecure-http", "-max-contributions", "0"},
		// An empty directory: were the limit taken, coordinate would fail
		// there (exit 1), not serve.
		{"coordinate", "-dir", t.TempDir(), "-insecure-http", "-max-contributions-per-network", "0"},
		{"coordinate", "-dir", dir, "-insecure-http", "-min-free-mib", "-1"},
		{"coordinate", "-dir", dir, "-insecure-http", "-max-sessions", "0"},
		// Audit I13, L12: a turn is more than zero, a beacon round is for a
		// close, and a close outside a rehearsal has its round.
		{"coordinate", "-dir", dir, "-insecure-http", "-turn", "0"},
		{"coordinate", "-dir", dir, "-insecure-http", "-drand", "34444713"},
		{"coordinate", "-dir", dir, "-insecure-http", "-close-at", "2030-01-01T00:00:00Z"},
	} {
		if code, stdout, stderr := runCommand(args...); code != 2 {
			t.Errorf("%s: exit %d, want 2\n%s%s", strings.Join(args, " "), code, stdout, stderr)
		}
	}

	t.Run("HTTPS answers tell browsers to come back over HTTPS only", func(t *testing.T) {
		rec := httptest.NewRecorder()
		strictTransport(http.NotFoundHandler()).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
		if got := rec.Header().Get("Strict-Transport-Security"); !strings.HasPrefix(got, "max-age=") {
			t.Fatalf("Strict-Transport-Security %q", got)
		}
		rec = httptest.NewRecorder()
		toHTTPS(rec, httptest.NewRequest(http.MethodGet, "http://ceremony.example.org/v1/status?x=1", nil))
		if got := rec.Header().Get("Location"); rec.Code != http.StatusMovedPermanently || got != "https://ceremony.example.org/v1/status?x=1" {
			t.Fatalf("port 80: %d to %q", rec.Code, got)
		}
	})
}

// TestCircuitsMustBeNamed (audit R-036): without a keys.json, a Phase 2's
// circuits must be named, and every .r1cs file there must be one of them: a
// stray file never becomes a circuit of the keys.
func TestCircuitsMustBeNamed(t *testing.T) {
	r1cs := filepath.Join(t.TempDir(), "r1cs")
	if err := os.Mkdir(r1cs, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := testcircuits.WriteR1CS(r1cs); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "p2-0")
	code, stdout, stderr := runCommand("phase2-new", "-ceremony", "test", "-srs", "srs", "-r1cs", r1cs, "-out", out)
	if code != 2 || !strings.Contains(stderr, "-circuits") {
		t.Fatalf("phase2-new with no keys.json and no -circuits: exit %d, want 2\n%s%s", code, stdout, stderr)
	}
	code, stdout, stderr = runCommand("phase2-new", "-ceremony", "test", "-srs", "srs", "-r1cs", r1cs, "-circuits", "Cubic", "-out", out)
	if code != 1 || !strings.Contains(stderr, "must be the same circuits") {
		t.Fatalf("phase2-new with a .r1cs that -circuits does not name: exit %d, want 1\n%s%s", code, stdout, stderr)
	}
	// Audit I9: names compared in the order they are listed, whatever
	// order their files sort in ("Cubic-2.r1cs" before "Cubic.r1cs").
	if err := os.Remove(filepath.Join(r1cs, "Committed.r1cs")); err != nil {
		t.Fatal(err)
	}
	if err := testcircuits.WriteCircuit(r1cs, "Cubic-2", &testcircuits.Cubic{}); err != nil {
		t.Fatal(err)
	}
	code, stdout, stderr = runCommand("phase2-new", "-ceremony", "test", "-srs", "srs", "-r1cs", r1cs, "-circuits", "Cubic-2,Cubic", "-out", out)
	if strings.Contains(stderr, "must be the same circuits") {
		t.Fatalf("phase2-new -circuits naming every .r1cs there: exit %d\n%s%s", code, stdout, stderr)
	}
}

// TestSealBindings: a seal seals the chain up to the head announced at the
// close and no other (audit R-003), with a drand round out after the close
// and the last contribution (R-005), and records what it sealed.
func TestSealBindings(t *testing.T) {
	dir, url := openPhase(t)
	for range 2 {
		if code, stdout, stderr := runCommand("join", "-url", url); code != 0 {
			t.Fatalf("join: %d\n%s%s", code, stdout, stderr)
		}
	}
	head := fmt.Sprintf("%x", sha256.Sum256(readFile(t, filepath.Join(dir, "state-2"))))
	beacon := strings.Repeat("a5", 32)
	srs := filepath.Join(t.TempDir(), "srs")

	t.Run("refuses a chain that does not end at the announced head", func(t *testing.T) {
		first := fmt.Sprintf("%x", sha256.Sum256(readFile(t, filepath.Join(dir, "state-1"))))
		code, stdout, stderr := runCommand("phase1-seal", "-rehearsal", "-transcript", dir, "-head", first, "-unverified-beacon", beacon, "-out", srs)
		if code != 1 || !strings.Contains(stderr, "would leave contributions out") {
			t.Fatalf("seal to a head short of the transcript's end: exit %d\n%s%s", code, stdout, stderr)
		}
		code, stdout, stderr = runCommand("phase1-seal", "-rehearsal", "-head", head, "-unverified-beacon", beacon, "-out", srs, filepath.Join(dir, "state-1"))
		if code != 1 || !strings.Contains(stderr, "would leave contributions out") {
			t.Fatalf("seal of files short of the head: exit %d\n%s%s", code, stdout, stderr)
		}
	})
	t.Run("refuses a drand round out before the close", func(t *testing.T) {
		closes := "2026-12-01T15:00:00Z"
		code, stdout, stderr := runCommand("phase1-seal", "-rehearsal", "-transcript", dir, "-head", head, "-drand", "34444611", "-close-at", closes, "-out", srs)
		if code != 1 || !strings.Contains(stderr, "not after the close") {
			t.Fatalf("seal with a round out before the close: exit %d\n%s%s", code, stdout, stderr)
		}
		if code, stdout, stderr := runCommand("phase1-seal", "-rehearsal", "-transcript", dir, "-head", head, "-drand", "34444612", "-out", srs); code != 2 {
			t.Fatalf("-drand without -close-at: exit %d, want 2\n%s%s", code, stdout, stderr)
		}
	})
	t.Run("refuses a drand round out before the last contribution", func(t *testing.T) {
		// The contributions above were accepted just now; this round came out in 2020.
		code, stdout, stderr := runCommand("phase1-seal", "-rehearsal", "-transcript", dir, "-head", head, "-drand", "2", "-close-at", "2020-01-01T00:00:00Z", "-out", srs)
		if code != 1 || !strings.Contains(stderr, "not after the last contribution") {
			t.Fatalf("seal with a round out before the last contribution: exit %d\n%s%s", code, stdout, stderr)
		}
	})
	t.Run("seals the transcript to its head, and records it", func(t *testing.T) {
		code, stdout, stderr := runCommand("phase1-seal", "-rehearsal", "-transcript", dir, "-head", head, "-unverified-beacon", beacon, "-out", srs)
		if code != 0 || !strings.Contains(stdout, "WARNING: -unverified-beacon") {
			t.Fatalf("seal: exit %d\n%s%s", code, stdout, stderr)
		}
		var record struct {
			Kind          string
			Head          string
			Contributions int
			Beacon        struct{ Unverified bool }
		}
		if err := json.Unmarshal(readFile(t, srs+".json"), &record); err != nil {
			t.Fatal(err)
		}
		if record.Kind != "srs" || record.Head != head || record.Contributions != 2 || !record.Beacon.Unverified {
			t.Fatalf("record %+v, want the SRS of 2 contributions to head %s, its beacon unverified", record, head)
		}
	})
	// Audit L12: a phase that closed with a drand round takes that one alone.
	t.Run("refuses another beacon than the round the phase closed with", func(t *testing.T) {
		srs := filepath.Join(t.TempDir(), "phase1.srs") // not the one sealed above, which the seal refuses first (audit I8)
		if err := os.WriteFile(filepath.Join(dir, coordinator.ClosedFile), []byte("2026-12-01T14:00:00Z\ndrand 34444713\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		code, stdout, stderr := runCommand("phase1-seal", "-rehearsal", "-transcript", dir, "-head", head, "-unverified-beacon", beacon, "-out", srs)
		if code != 1 || !strings.Contains(stderr, "seal with -drand 34444713") {
			t.Fatalf("seal with another beacon than the round announced: exit %d\n%s%s", code, stdout, stderr)
		}
		// A marker it cannot read is no pin: the seal stops.
		if err := os.WriteFile(filepath.Join(dir, coordinator.ClosedFile), []byte("2026-12-01T14:00:00Z\ndrand 12x\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		code, stdout, stderr = runCommand("phase1-seal", "-rehearsal", "-transcript", dir, "-head", head, "-unverified-beacon", beacon, "-out", srs)
		if code != 1 || !strings.Contains(stderr, "names no drand round") {
			t.Fatalf("seal of a phase whose marker names no round it can read: exit %d\n%s%s", code, stdout, stderr)
		}
	})
}

// readFile reads path or fails the test.
func readFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// runCommand runs the CLI with fixture commands available.
func runCommand(args ...string) (int, string, string) {
	var stdout, stderr bytes.Buffer
	code := runFixtureCLI(args, &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func TestPublicCLIRequiresSignedPhase2(t *testing.T) {
	for _, tt := range []struct {
		args []string
		want string
	}{
		{[]string{"phase1-new"}, `unknown command "phase1-new"`},
		{[]string{"phase1-seal"}, `unknown command "phase1-seal"`},
		{[]string{"srs-import", "-rehearsal"}, "flag provided but not defined: -rehearsal"},
		{[]string{"coordinate", "-rehearsal"}, "flag provided but not defined: -rehearsal"},
		{[]string{"phase2-seal", "-unverified-beacon", strings.Repeat("11", 32)}, "flag provided but not defined: -unverified-beacon"},
		{[]string{"phase2-seal", "-unsigned"}, "flag provided but not defined: -unsigned"},
		{[]string{"join", "-url", "ftp://127.0.0.1", "-sign-key", ""}, "give the coordinator's announced public -sign-key"},
		{[]string{"join", "-url", "ftp://127.0.0.1", "-sign-key", strings.Repeat("ab", 32), "-drand", "1", "-srs-sha256", strings.Repeat("cd", 32)}, "must be the pinned Hermez import"},
	} {
		t.Run(strings.Join(tt.args[:min(2, len(tt.args))], " ")+"/"+tt.want, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			if code := run(tt.args, &stdout, &stderr); code != 2 || !strings.Contains(stderr.String(), tt.want) {
				t.Fatalf("exit %d, want 2 and %q\n%s%s", code, tt.want, stdout.String(), stderr.String())
			}
		})
	}
}

func TestJoinRequiresIndependentSigningIdentity(t *testing.T) {
	_, addr, server, _, key := signedPhase(t)
	defer server.Release()
	server.Close()

	var stdout, stderr bytes.Buffer
	code := run([]string{"join", "-url", addr, "-name", "alice"}, &stdout, &stderr)
	if code != 2 || !strings.Contains(stderr.String(), "give the coordinator's announced public -sign-key") {
		t.Fatalf("join exit %d, want the independently announced signing key\n%s%s", code, &stdout, &stderr)
	}

	stdout.Reset()
	stderr.Reset()
	code = run([]string{"join", "-url", addr, "-sign-key", key}, &stdout, &stderr)
	if code != 2 || !strings.Contains(stderr.String(), "round from the independent ceremony announcement") {
		t.Fatalf("join exit %d, want the independently announced drand round\n%s%s", code, &stdout, &stderr)
	}

	round := fmt.Sprint(server.SignRound())
	stdout.Reset()
	stderr.Reset()
	code = run([]string{"join", "-url", addr, "-name", "alice", "-sign-key", key, "-drand", round}, &stdout, &stderr)
	if code != 1 || !strings.Contains(stderr.String(), "the phase is closed") || strings.Contains(stdout.String(), "from the coordinator") {
		t.Fatalf("join exit %d, want the pinned identity to reach the closed phase\n%s%s", code, &stdout, &stderr)
	}

	stdout.Reset()
	stderr.Reset()
	code = run([]string{"join", "-url", addr, "-sign-key", strings.Repeat("ab", 32), "-drand", round}, &stdout, &stderr)
	if code != 1 || !strings.Contains(stderr.String(), "the key announced") {
		t.Fatalf("join exit %d, want the key mismatch\n%s%s", code, &stdout, &stderr)
	}
}
