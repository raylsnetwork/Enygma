package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	neturl "net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"enygma_ceremony/transcript"
)

// twoJoined is a signed phase that alice and bob joined: its directory, its
// head, the key's file and public half, and alice's acceptance.
func twoJoined(t *testing.T) (dir, head, keyFile, pub string, alice transcript.Acceptance) {
	t.Helper()
	dir, url, _, keyFile, pub := signedPhase(t)
	code, stdout, stderr := runCommand("join", "-url", url, "-name", "alice", "-sign-key", pub)
	if code != 0 {
		t.Fatalf("join alice: exit %d\n%s%s", code, stdout, stderr)
	}
	alice, err := transcript.ReadAcceptance(acceptanceLine(t, stdout))
	if err != nil {
		t.Fatal(err)
	}
	if code, stdout, stderr := runCommand("join", "-url", url, "-name", "bob", "-sign-key", pub); code != 0 {
		t.Fatalf("join bob: exit %d\n%s%s", code, stdout, stderr)
	}
	return dir, sha256Hex(t, filepath.Join(dir, "state-2")), keyFile, pub, alice
}

// copyPhase copies the states and entries of dir, through contribution n,
// into a new directory, the bytes of name f changed by change[f] when given.
func copyPhase(t *testing.T, dir string, n int, change map[string]func([]byte) []byte) string {
	t.Helper()
	to := t.TempDir()
	for i := 0; i <= n; i++ {
		names := []string{fmt.Sprintf("state-%d", i)}
		if i > 0 {
			names = append(names, fmt.Sprintf("state-%d.json", i))
		}
		for _, f := range names {
			data := readFile(t, filepath.Join(dir, f))
			if c := change[f]; c != nil {
				data = c(data)
			}
			if err := os.WriteFile(filepath.Join(to, f), data, 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	return to
}

// damageSig changes the first hex digit of the signature in an entry's JSON.
func damageSig(data []byte) []byte {
	s := string(data)
	i := strings.Index(s, `"sig": "`) + len(`"sig": "`)
	if s[i] == 'a' {
		return []byte(s[:i] + "b" + s[i+1:])
	}
	return []byte(s[:i] + "a" + s[i+1:])
}

// TestAcceptedVerdictsArePrecise (the second review, 3): an acceptance of
// a contribution the chain holds under another number is no LEFT OUT: it
// is in, and verify says the coordinator signed two numbers for it. Two
// records of one contribution's bytes are two statements of it, as
// check-evidence says.
func TestAcceptedVerdictsArePrecise(t *testing.T) {
	dir, head, keyFile, pub, alice := twoJoined(t)
	moved := resigned(t, alice, keyFile, func(e *transcript.Entry) { e.Index, e.Prev = 3, head })
	code, stdout, stderr := runCommand("verify", "-dir", dir, "-entries", "-size", "8", "-key", pub, "-head", head, "-accepted", moved)
	if code == 0 || !strings.Contains(stdout+stderr, "it is in, and the coordinator signed two numbers for it") || strings.Contains(stdout+stderr, "LEFT OUT") {
		t.Fatalf("verify -accepted <alice's contribution, as number 3>: exit %d\n%s%s", code, stdout, stderr)
	}
	// Accepted as number 2, its bytes are bob's there: EQUIVOCATION, and
	// alice's bytes are in all the same, as number 1.
	second := resigned(t, alice, keyFile, func(e *transcript.Entry) { e.Index, e.Prev = 2, e.SHA256 })
	code, stdout, stderr = runCommand("verify", "-dir", dir, "-entries", "-size", "8", "-key", pub, "-head", head, "-accepted", second)
	if code == 0 || !strings.Contains(stdout+stderr, "EQUIVOCATION") || !strings.Contains(stdout+stderr, "as contribution 1") {
		t.Fatalf("verify -accepted <alice's contribution, as number 2>: exit %d\n%s%s", code, stdout, stderr)
	}
	renamed := resigned(t, alice, keyFile, func(e *transcript.Entry) { e.Participant = "mallory" })
	code, stdout, stderr = runCommand("verify", "-dir", dir, "-entries", "-size", "8", "-key", pub, "-head", head, "-accepted", renamed)
	if code == 0 || !strings.Contains(stdout+stderr, "two different records of one contribution") {
		t.Fatalf("verify -accepted <alice's contribution, renamed>: exit %d\n%s%s", code, stdout, stderr)
	}
	provenBy(t, stdout, pub)
	file := filepath.Join(t.TempDir(), "evidence")
	if err := os.WriteFile(file, []byte(evidenceLine(t, stdout)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, out, errOut := runCommand("check-evidence", "-key", pub, file); code != 0 || !strings.Contains(out, "the bytes contributed are the same") {
		t.Fatalf("check-evidence of alice's contribution, renamed: exit %d\n%s%s", code, out, errOut)
	}
}

// TestEvidenceDespiteADamagedEntry (the second review, 8 and 15): an
// acceptance and another record the key signed as the same contribution
// are evidence, written whole, though an entry elsewhere in the chain is
// damaged (verify still fails, naming it), or a static copy's later entry
// is malformed; with the pair's own entry damaged, there is none.
func TestEvidenceDespiteADamagedEntry(t *testing.T) {
	dir, head, keyFile, pub, alice := twoJoined(t)
	forged := resigned(t, alice, keyFile, func(e *transcript.Entry) { e.SHA256, e.Participant = strings.Repeat("ee", 32), "mallory" })
	for _, c := range []struct {
		what    string
		damaged string
		proven  bool
	}{
		{"contribution 2's signature damaged", "state-2.json", true},
		{"the pair's own entry damaged", "state-1.json", false},
	} {
		copied := copyPhase(t, dir, 2, map[string]func([]byte) []byte{c.damaged: damageSig})
		evidence := filepath.Join(t.TempDir(), "evidence.json")
		code, stdout, stderr := runCommand("verify", "-dir", copied, "-entries", "-size", "8", "-key", pub, "-head", head, "-accepted", forged, "-evidence", evidence)
		_, written := os.Stat(evidence)
		switch {
		case code == 0 || !strings.Contains(stdout+stderr, "NOT SIGNED"):
			t.Errorf("%s: exit %d, want NOT SIGNED\n%s%s", c.what, code, stdout, stderr)
		case c.proven && (written != nil || !strings.Contains(stdout, "contribution 2")):
			t.Errorf("%s: no evidence written (%v), or contribution 2 not named\n%s%s", c.what, written, stdout, stderr)
		case c.proven:
			if code, out, errOut := runCommand("check-evidence", "-key", pub, evidence); code != 0 || !strings.HasPrefix(out, "PROVEN") {
				t.Errorf("%s: check-evidence: exit %d\n%s%s", c.what, code, out, errOut)
			}
		case written == nil:
			t.Errorf("%s: evidence written\n%s%s", c.what, stdout, stderr)
		}
	}
	// Of another round than the one announced, an acceptance is no
	// evidence about this run, the chain damaged or not.
	round := fmt.Sprint(alice.Entry.Round + 1)
	copied := copyPhase(t, dir, 2, map[string]func([]byte) []byte{"state-2.json": damageSig})
	if code, stdout, stderr := runCommand("verify", "-dir", copied, "-entries", "-size", "8", "-key", pub, "-head", head, "-accepted", forged, "-drand", round); code == 0 ||
		strings.Contains(stdout+stderr, "EQUIVOCATION") {
		t.Errorf("an acceptance of another round, the chain damaged: exit %d, want no evidence\n%s%s", code, stdout, stderr)
	}
	malformed := copyPhase(t, dir, 2, map[string]func([]byte) []byte{"state-2.json": func([]byte) []byte { return []byte("{") }})
	// Checked as it stands, whole or its entries alone, or against another
	// head: the pair read is evidence all the same.
	for _, args := range [][]string{
		{"-dir", malformed, "-entries", "-head", head},
		{"-dir", malformed, "-head", head},
		{"-dir", dir, "-entries", "-head", sha256Hex(t, filepath.Join(dir, "state-1"))},
	} {
		args = append([]string{"verify", "-size", "8", "-key", pub, "-accepted", forged}, args...)
		code, stdout, stderr := runCommand(args...)
		if code == 0 || !strings.Contains(stdout+stderr, "EQUIVOCATION") || !strings.Contains(stdout, "NOT VERIFIED") {
			t.Errorf("%v: exit %d, want the pair's evidence\n%s%s", args, code, stdout, stderr)
			continue
		}
		provenBy(t, stdout, pub)
	}
	host := httptest.NewServer(http.FileServer(http.Dir(malformed)))
	t.Cleanup(host.Close)
	code, stdout, stderr := runCommand("verify", "-static", host.URL, "-dir", t.TempDir(), "-size", "8", "-key", pub, "-head", head, "-accepted", forged)
	if code == 0 || !strings.Contains(stdout+stderr, "EQUIVOCATION") || !strings.Contains(stdout, "NOT VERIFIED: the transcript served: state-2.json") {
		t.Fatalf("verify -static, a later entry malformed: exit %d, want the pair's evidence\n%s%s", code, stdout, stderr)
	}
	provenBy(t, stdout, pub)
}

// TestVerifyKeepsTheAddressPrivate (the second review, 9): verify names a
// static copy's address by its scheme and host alone, in what it prints,
// in its errors (a host refusing it, a redirect it refuses) and in the
// evidence it writes, though the address carries credentials, a path, a
// query and a fragment, all of which still reach the host.
func TestVerifyKeepsTheAddressPrivate(t *testing.T) {
	dir, head, keyFile, pub, alice := twoJoined(t)
	forged := resigned(t, alice, keyFile, func(e *transcript.Entry) { e.SHA256, e.Participant = strings.Repeat("ee", 32), "mallory" })
	secrets := []string{"user9", "pass9", "path9secret", "query9", "frag9"}
	files := http.StripPrefix("/path9secret", http.FileServer(http.Dir(copyPhase(t, dir, 2, nil))))
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if user, pass, ok := r.BasicAuth(); !ok || user != "user9" || pass != "pass9" || r.URL.Query().Get("q") != "query9" {
			http.Error(w, "who are you", http.StatusUnauthorized)
			return
		}
		files.ServeHTTP(w, r)
	}))
	t.Cleanup(host.Close)
	redirecting := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://127.0.0.1:1"+r.URL.Path+"?q=query9", http.StatusFound)
	}))
	t.Cleanup(redirecting.Close)
	malformed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", "/path9secret/%zz?q=query9")
		w.WriteHeader(http.StatusFound)
	}))
	t.Cleanup(malformed.Close)
	at := func(server *httptest.Server, pass string) string {
		u, err := neturl.Parse(server.URL)
		if err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("http://user9:%s@%s/path9secret/?q=query9#frag9", pass, u.Host)
	}
	for _, c := range []struct {
		what, address, want string
	}{
		{"evidence found", at(host, "pass9"), "EQUIVOCATION"},
		{"a host refusing it (401)", at(host, "wrong9"), "answered 401"},
		{"a redirect refused", at(redirecting, "pass9"), "not over HTTPS"},
		{"an invalid Location", at(malformed, "pass9"), "HTTP request failed"},
	} {
		evidence := filepath.Join(t.TempDir(), "evidence.json")
		code, stdout, stderr := runCommand("verify", "-static", c.address, "-dir", t.TempDir(), "-size", "8", "-key", pub, "-head", head,
			"-accepted", forged, "-evidence", evidence)
		saved, _ := os.ReadFile(evidence)
		if code == 0 || !strings.Contains(stdout+stderr, c.want) {
			t.Errorf("%s: exit %d, want %q\n%s%s", c.what, code, c.want, stdout, stderr)
		}
		for _, v := range secrets {
			if strings.Contains(stdout+stderr+string(saved), v) {
				t.Errorf("%s: names %q\n%s%s%s", c.what, v, stdout, stderr, saved)
			}
		}
	}
}

// TestJoinRoundTakesTheKey: join -drand, the round announced, checks the
// coordinator's signatures against it, so it takes the key announced.
func TestJoinRoundTakesTheKey(t *testing.T) {
	if code, stdout, stderr := runCommand("join", "-url", "ftp://127.0.0.1:1", "-drand", "5", "-sign-key", ""); code != 2 || !strings.Contains(stdout+stderr, "-drand takes the key announced") {
		t.Fatalf("join -drand with no key: exit %d, want 2\n%s%s", code, stdout, stderr)
	}
}

// TestEvidenceInAMisnumberedChain (the second review, 8): a coordinator
// serving a transcript misnumbered, its signed entry for a number in
// another place, is caught all the same: the pair is found wherever the
// entry stands.
func TestEvidenceInAMisnumberedChain(t *testing.T) {
	dir, head, keyFile, pub, alice := twoJoined(t)
	key, err := readSigningKey(keyFile)
	if err != nil {
		t.Fatal(err)
	}
	var first, second transcript.Entry
	for _, c := range []struct {
		e    *transcript.Entry
		name string
	}{{&first, "state-1.json"}, {&second, "state-2.json"}} {
		if err := json.Unmarshal(readFile(t, filepath.Join(dir, c.name)), c.e); err != nil {
			t.Fatal(err)
		}
	}
	bob := filepath.Join(t.TempDir(), "bob")
	if err := os.WriteFile(bob, []byte(lineOf(t, transcript.Acceptance{Phase: alice.Phase, Entry: second})+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	other := second
	other.SHA256, other.Participant = strings.Repeat("ee", 32), "mallory"
	other = transcript.Sign(key, alice.Phase, other)
	start := first.Prev
	wrongPrev := other
	wrongPrev.Prev = start
	for _, c := range []struct {
		name    string
		records []transcript.Entry
	}{
		{"misnumbered", []transcript.Entry{first, first, other}},
		{"wrong predecessor", []transcript.Entry{first, transcript.Sign(key, alice.Phase, wrongPrev)}},
	} {
		t.Run(c.name, func(t *testing.T) {
			copyDir := copyPhase(t, dir, 2, nil)
			for i, e := range c.records {
				path := transcript.Path(copyDir, uint32(i+1))
				data, err := json.Marshal(e)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path+".json", data, 0o644); err != nil {
					t.Fatal(err)
				}
				if i >= 2 {
					if err := os.WriteFile(path, nil, 0o644); err != nil {
						t.Fatal(err)
					}
				}
			}
			local, err := transcript.Load(copyDir)
			if err == nil || len(local.Contributions) != 1 || local.Latest() != first.SHA256 {
				t.Fatalf("invalid chain became part of the local transcript: %v, %v", local, err)
			}
			static := httptest.NewServer(http.FileServer(http.Dir(copyDir)))
			defer static.Close()
			live := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/transcript" {
					t.Errorf("asked for a state from an invalid chain")
					http.NotFound(w, r)
					return
				}
				_ = json.NewEncoder(w).Encode(transcript.Transcript{Start: start, Contributions: c.records})
			}))
			defer live.Close()
			for _, args := range [][]string{{"-url", live.URL, "-dir", t.TempDir()}, {"-static", static.URL, "-dir", t.TempDir()}, {"-dir", copyDir}, {"-dir", copyDir, "-entries"}} {
				code, stdout, stderr := runCommand(append([]string{"verify", "-size", "8", "-key", pub, "-head", head, "-accepted", bob}, args...)...)
				if code != 1 || !strings.Contains(stdout+stderr, "EQUIVOCATION") || !strings.Contains(stdout, "NOT VERIFIED") {
					t.Errorf("%s %s: exit %d, want independently signed evidence and chain rejected\n%s%s", c.name, args[0], code, stdout, stderr)
					continue
				}
				provenBy(t, stdout, pub)
			}
			for _, source := range [][]string{{"-static", static.URL}, {"-url", live.URL}} {
				cache := copyPhase(t, dir, 2, nil)
				saved := filepath.Join(cache, "state-2.json")
				before := string(readFile(t, saved))
				args := append([]string{"verify", "-sync", "-dir", cache, "-size", "8", "-key", pub, "-head", head}, source...)
				code, out, errOut := runCommand(args...)
				if code != 1 || !strings.Contains(out+errOut, "EQUIVOCATION") || !strings.Contains(out, "NOT VERIFIED") ||
					string(readFile(t, saved)) != before {
					t.Errorf("saved copy of %s %s: exit %d, want signed conflict and intact cache\n%s%s", c.name, source[0], code, out, errOut)
					continue
				}
				provenBy(t, out, pub)
				if code, out, errOut := runCommand(append(args, "-drand", fmt.Sprint(alice.Entry.Round+1))...); code != 1 ||
					!strings.Contains(errOut, "outside the announced round") || strings.Contains(out+errOut, "EQUIVOCATION") ||
					string(readFile(t, saved)) != before {
					t.Errorf("saved conflict from another round: exit %d\n%s%s", code, out, errOut)
				}
			}
		})
	}
}

// TestStaticRedirectHeaders uses different HTTPS origins on the same
// hostname, where the HTTP client's normal header forwarding permits
// credentials. The destination still receives its own signed target URL.
func TestStaticRedirectHeaders(t *testing.T) {
	target := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, h := range []string{"Referer", "Authorization", "Cookie", "Proxy-Authorization"} {
			if v := r.Header.Get(h); v != "" {
				t.Errorf("redirect forwarded %s", h)
			}
		}
		if r.URL.Query().Get("download") != "target-ticket" {
			t.Error("redirect lost the target query")
		}
	}))
	defer target.Close()
	origin := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "" {
			t.Error("origin lost its authentication")
		}
		http.Redirect(w, r, target.URL+"/file?download=target-ticket", http.StatusFound)
	}))
	defer origin.Close()
	// An explicit default port names the same HTTPS origin.
	same, _ := http.NewRequest(http.MethodGet, "https://example.test:443/file", nil)
	first, _ := http.NewRequest(http.MethodGet, "https://example.test/entry", nil)
	same.SetBasicAuth("reader", "ticket")
	if err := followHTTPS(same, []*http.Request{first}); err != nil || same.Header.Get("Authorization") == "" {
		t.Errorf("same origin with explicit default port lost its authentication: %v", err)
	}
	client := origin.Client()
	client.CheckRedirect = staticClient().CheckRedirect
	req, err := http.NewRequest(http.MethodGet, origin.URL+"/private?ticket=origin-ticket", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.SetBasicAuth("reader", "ticket")
	req.Header.Set("Cookie", "reader=ticket")
	req.Header.Set("Proxy-Authorization", "private")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
}

// TestDetachedOmissionNeedsReplay checks both kinds of detached claim
// against one real chain in which Alice's bytes are included.
func TestDetachedOmissionNeedsReplay(t *testing.T) {
	dir, head, keyFile, pub, alice := twoJoined(t)
	key, err := readSigningKey(keyFile)
	if err != nil {
		t.Fatal(err)
	}
	chain, err := transcript.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	mislabeledHead := chain.Contributions[1]
	mislabeledHead.Index = 1
	mislabeledHead = transcript.Sign(key, alice.Phase, mislabeledHead)
	for _, c := range []struct {
		index uint32
		last  *transcript.Entry
	}{{3, &mislabeledHead}, {1, nil}} {
		record := alice
		record.Entry.Index, record.Entry.Prev = c.index, head
		record.Entry = transcript.Sign(key, alice.Phase, record.Entry)
		length := 0
		if c.last != nil {
			length = int(c.last.Index)
		}
		publicKey, err := transcript.ParseKey(pub)
		if err != nil {
			t.Fatal(err)
		}
		claim := transcript.LeftOut(publicKey, record, head, length, c.last)
		line, err := claim.Proof.Line()
		if err != nil {
			t.Fatal(err)
		}
		file := filepath.Join(t.TempDir(), "evidence.json")
		if err := os.WriteFile(file, []byte(line), 0o600); err != nil {
			t.Fatal(err)
		}
		if code, out, errOut := runCommand("check-evidence", "-key", pub, file); code != 1 || !strings.Contains(out, record.Entry.SHA256) || !strings.Contains(errOut, "NOT PROVEN") {
			t.Errorf("detached claim of length %d: exit %d, want signatures only\n%s%s", length, code, out, errOut)
		}
		if code, out, errOut := runCommand("verify", "-dir", dir, "-head", head, "-size", "8", "-key", pub, "-drand", fmt.Sprint(record.Entry.Round), "-accepted", lineOf(t, record)); code == 0 || strings.Contains(out+errOut, "LEFT OUT") {
			t.Errorf("replay of the chain holding the bytes: exit %d\n%s%s", code, out, errOut)
		}
	}
}
