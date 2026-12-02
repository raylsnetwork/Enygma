package transcript

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	neturl "net/url"
	"os"
	"strings"
	"testing"
	"time"

	"enygma_ceremony/ceremony"
)

// TestFetchKeepsTheAddressPrivate (the second review, 9): Fetch asks for
// each file at the address given, its credentials, path and query kept,
// and names none of them in what it prints or in an error: a host refusing
// it, a host not there, or a coordinator failing.
func TestFetchKeepsTheAddressPrivate(t *testing.T) {
	ctx := context.Background()
	src := phase(t, 2, nil)
	secrets := []string{"user9", "pass9", "path9secret", "query9", "frag9"}
	files := http.StripPrefix("/path9secret", http.FileServer(http.Dir(src)))
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if user, pass, ok := r.BasicAuth(); !ok || user != "user9" || pass != "pass9" || r.URL.Query().Get("q") != "query9" {
			http.Error(w, "who are you", http.StatusUnauthorized)
			return
		}
		files.ServeHTTP(w, r)
	}))
	t.Cleanup(host.Close)
	u, err := neturl.Parse(host.URL)
	if err != nil {
		t.Fatal(err)
	}
	at := func(hostport, pass string) string {
		return fmt.Sprintf("http://user9:%s@%s/path9secret/?q=query9#frag9", pass, hostport)
	}
	names := func(what, text string) {
		t.Helper()
		for _, v := range secrets {
			if strings.Contains(text, v) {
				t.Errorf("%s names %q:\n%s", what, v, text)
			}
		}
	}
	var out bytes.Buffer
	tr, err := Fetch(ctx, http.DefaultClient, at(u.Host, "pass9"), t.TempDir(), &out, FetchOptions{Static: true, Check: true})
	if err != nil || len(tr.Contributions) != 2 {
		t.Fatalf("a fetch through credentials, a path and a query: %d contributions, %v", len(tr.Contributions), err)
	}
	names("a fetch's output", out.String())
	failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "down", http.StatusInternalServerError)
	}))
	t.Cleanup(failing.Close)
	fu, err := neturl.Parse(failing.URL)
	if err != nil {
		t.Fatal(err)
	}
	statesFail := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".json") {
			files.ServeHTTP(w, r)
			return
		}
		http.Error(w, "down", http.StatusInternalServerError)
	}))
	t.Cleanup(statesFail.Close)
	su, err := neturl.Parse(statesFail.URL)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		what, address string
		static        bool
	}{
		{"a host refusing it (401)", at(u.Host, "wrong9"), true},
		{"a host failing its states (500)", at(su.Host, "pass9"), true},
		{"a host not there", at("127.0.0.1:1", "pass9"), true},
		{"a coordinator failing (500)", at(fu.Host, "pass9"), false},
	} {
		_, err := Fetch(ctx, http.DefaultClient, c.address, t.TempDir(), io.Discard, FetchOptions{Static: c.static})
		if err == nil {
			t.Fatalf("%s: fetched", c.what)
		}
		names(c.what, err.Error())
	}
}

// TestPrivateRequestError keeps cancellation available to callers while a
// URL in either layer of the transport error stays private.
func TestPrivateRequestError(t *testing.T) {
	urlErr := &neturl.Error{Op: "Get", URL: "https://example.test/private", Err: fmt.Errorf("redirect to /private: %w", context.Canceled)}
	err := plain(urlErr)
	var original *neturl.Error
	if !errors.Is(err, context.Canceled) || !errors.As(err, &original) || original != urlErr || err.Error() != context.Canceled.Error() {
		t.Errorf("private request error: got %q, want cancellation and the original cause", err)
	}
}

// TestTranscriptJSONBudget (the second review, 15): a transcript's JSON,
// live or a static copy's entries, comes to at most MaxJSON in all, and is
// charged to -max-bytes as the states are; an entry's identity and
// signature are bounded before it is kept.
func TestTranscriptJSONBudget(t *testing.T) {
	ctx := context.Background()
	src := phase(t, 3, nil)
	var entries, states int64
	for i := uint32(0); i <= 3; i++ {
		states += int64(len(readFile(t, Path(src, i))))
		if i > 0 {
			entries += int64(len(readFile(t, Path(src, i)+".json")))
		}
	}
	host := httptest.NewServer(http.FileServer(http.Dir(src)))
	t.Cleanup(host.Close)
	defer func(n int64) { jsonCap = n }(jsonCap)
	for _, c := range []struct {
		cap  int64
		want string
	}{
		{entries - 1, "the entries come to more than"},
		{entries, ""},
	} {
		jsonCap = c.cap
		_, err := Fetch(ctx, http.DefaultClient, host.URL, t.TempDir(), io.Discard, FetchOptions{Static: true})
		if c.want == "" && err != nil || c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
			t.Errorf("static entries of %d bytes, at most %d: %v, want %q", entries, c.cap, err, c.want)
		}
	}
	jsonCap = MaxJSON
	// So is an entry larger than an entry may be, though as much as is left.
	big := copyDir(t, src)
	if err := os.WriteFile(Path(big, 1)+".json", append(readFile(t, Path(src, 1)+".json"), strings.Repeat(" ", 70<<10)...), 0o644); err != nil {
		t.Fatal(err)
	}
	bigHost := httptest.NewServer(http.FileServer(http.Dir(big)))
	t.Cleanup(bigHost.Close)
	if _, err := Fetch(ctx, http.DefaultClient, bigHost.URL, t.TempDir(), io.Discard, FetchOptions{Static: true, MaxBytes: maxEntryJSON}); err == nil ||
		!strings.Contains(err.Error(), "more than an entry may be") {
		t.Errorf("an entry of 70 KiB, 64 KiB left to download: %v, want it named too large", err)
	}

	tr, err := Load(src)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		what   string
		change func(*Entry)
		want   string
	}{
		{"an identity", func(e *Entry) { e.Identity = strings.Repeat("i", MaxIdentity+1) }, "identity is longer"},
		{"a second value after it", nil, "more than one JSON value"},
		{"70 KiB of space after it", nil, "more than 65536 bytes, more than an entry may be"},
		{"a signature", func(e *Entry) { e.Sig = strings.Repeat("ab", ed25519.SignatureSize+1) }, "signature is longer"},
	} {
		dir := copyDir(t, src)
		e := tr.Contributions[1]
		if c.change == nil {
			after := "{}"
			if strings.HasPrefix(c.what, "70 KiB") {
				after = strings.Repeat(" ", 70<<10)
			}
			if err := os.WriteFile(Path(dir, 2)+".json", append(readFile(t, Path(src, 2)+".json"), after...), 0o644); err != nil {
				t.Fatal(err)
			}
		} else {
			c.change(&e)
			writeEntry(t, dir, e)
		}
		h := httptest.NewServer(http.FileServer(http.Dir(dir)))
		_, err := Fetch(ctx, http.DefaultClient, h.URL, t.TempDir(), io.Discard, FetchOptions{Static: true})
		h.Close()
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("an entry with %s too long: %v, want %q", c.what, err, c.want)
		}
	}

	// A coordinator's transcript is charged too: what it leaves, too
	// little for state-0, is refused there.
	live, _ := serve(t, src, nil)
	body, err := json.Marshal(tr)
	if err != nil {
		t.Fatal(err)
	}
	size := int64(len(body)) + 1 // the encoder's newline
	for _, c := range []struct {
		max  int64
		want string
	}{
		{size - 1, "the transcript: more than is left to download"},
		{size, "state 0: served more than 0 bytes"},
		{size + states, ""},
	} {
		_, err := Fetch(ctx, http.DefaultClient, live, t.TempDir(), io.Discard, FetchOptions{MaxBytes: c.max})
		if c.want == "" && err != nil || c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
			t.Errorf("a transcript of %d bytes and states of %d, %d to download: %v, want %q", size, states, c.max, err, c.want)
		}
	}
	// One larger than a transcript's JSON may be is named so, though as
	// much as is left to download.
	jsonCap = size - 5
	if _, err := Fetch(ctx, http.DefaultClient, live, t.TempDir(), io.Discard, FetchOptions{MaxBytes: size - 5}); err == nil ||
		!strings.Contains(err.Error(), "more than a transcript's JSON may be") {
		t.Errorf("a transcript of %d bytes, at most %d: %v, want it named too large", size, size-5, err)
	}
	jsonCap = MaxJSON
	// What follows the transcript is charged too.
	padded := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(append(body, strings.Repeat(" ", 1<<20)...))
	}))
	t.Cleanup(padded.Close)
	if _, err := Fetch(ctx, http.DefaultClient, padded.URL, t.TempDir(), io.Discard, FetchOptions{MaxBytes: size + 1<<19}); err == nil ||
		!strings.Contains(err.Error(), "the transcript: more than is left to download") {
		t.Errorf("a transcript followed by a MiB, half of one more than it left to download: %v, want it refused", err)
	}
}

// TestLineInUTC (the second review, 19): an acceptance read with a time
// JSON reads but cannot write again (an offset of +24:00) is written in
// UTC, as its signature covers it; a time JSON cannot write even so is an
// error, never a blank line.
func TestLineInUTC(t *testing.T) {
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	phase := Phase(ceremony.Info{Kind: ceremony.KindPhase1, N: 8})
	e := Sign(key, phase, Entry{Index: 1, Participant: "alice", Identity: "open:a", SHA256: strings.Repeat("11", 32),
		Prev: strings.Repeat("00", 32), At: time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC), Round: 7})
	line := lineOf(t, Acceptance{Phase: phase, Entry: e})
	odd := strings.Replace(line, `"at":"2026-12-01T12:00:00Z"`, `"at":"2026-12-02T12:00:00+24:00"`, 1)
	if odd == line {
		t.Fatalf("no time to rewrite in %s", line)
	}
	a, err := ReadAcceptance(odd)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Entry.CheckSig(pub, a.Phase); err != nil {
		t.Fatalf("the acceptance, its time at +24:00: %v", err)
	}
	if got := lineOf(t, a); got != line {
		t.Fatalf("the acceptance, its time at +24:00, written again:\n%s\nwant\n%s", got, line)
	}
	// Made so, not read: Line writes it in UTC all the same, as a proof's.
	odder := Acceptance{Phase: phase, Entry: e}
	odder.Entry.At = e.At.In(time.FixedZone("", 24*3600))
	if got := lineOf(t, odder); got != line {
		t.Fatalf("the acceptance, its time in a zone of +24:00, written:\n%s\nwant\n%s", got, line)
	}
	if _, err := Equivocated(pub, phase, odder.Entry, odder.Entry, "").Proof.Line(); err != nil {
		t.Fatalf("evidence, its times in a zone of +24:00: %v", err)
	}
	far := a
	far.Entry.At = time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)
	if got, err := far.Line(); err == nil || got != "" {
		t.Fatalf("an acceptance of the year 10000: %q, %v; want an error", got, err)
	}
	if got, err := Equivocated(pub, phase, a.Entry, far.Entry, "").Proof.Line(); err == nil || got != "" {
		t.Fatalf("evidence of the year 10000: %q, %v; want an error", got, err)
	}
}

// TestReplayNamesTheAccount (audit L17): a replay names a GitHub
// contributor with their account's id, which a renamed login is not.
func TestReplayNamesTheAccount(t *testing.T) {
	dir := phase(t, 1, nil)
	tr, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	e := tr.Contributions[0]
	e.Identity = "github:583231"
	writeEntry(t, dir, e)
	var out bytes.Buffer
	if _, err := Check(dir, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `attributed by the coordinator to "p1", GitHub account #583231`) {
		t.Fatalf("a replay says\n%s\nwant the coordinator's attribution and the account ID", out.String())
	}
}

// TestVerdictsArePrecise (the second review, 3): evidence says what its
// records prove and no more. Two records of one contribution's bytes are
// two statements of it, not two contributions; a contribution accepted
// past the head whose bytes are the head's is in the chain, no LEFT OUT;
// and of other bytes, the evidence says what it does not show.
func TestVerdictsArePrecise(t *testing.T) {
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	phase := Phase(ceremony.Info{Kind: ceremony.KindPhase1, N: 8})
	start, x, y := strings.Repeat("00", 32), strings.Repeat("11", 32), strings.Repeat("22", 32)
	at := time.Unix(2, 0).UTC()
	signed := func(i uint32, name, sha, prev string) Entry {
		return Sign(key, phase, Entry{Index: i, Participant: name, Identity: "open:" + name, SHA256: sha, Prev: prev, At: at, Round: 7})
	}
	for _, c := range []struct {
		what string
		a, b Entry
		want string
	}{
		{"the same bytes, renamed", signed(2, "alice", x, start), signed(2, "mallory", x, start), "the bytes contributed are the same"},
		{"other bytes", signed(2, "alice", x, start), signed(2, "mallory", y, start), "two different contributions"},
		{"the same bytes, on another state", signed(2, "alice", x, start), signed(2, "alice", x, y), `("open:alice") at 1970-01-01T00:00:02Z on top of ` + y},
	} {
		p := Equivocated(pub, phase, c.a, c.b, "")
		got, err := p.Proof.Check(pub)
		if err != nil || !strings.Contains(got, c.want) || !strings.Contains(p.Error(), "EQUIVOCATION") {
			t.Errorf("EQUIVOCATION, %s: %q, %v; want %q", c.what, got, err, c.want)
		}
	}
	head := signed(1, "bob", x, start)
	if got, err := LeftOut(pub, Acceptance{Phase: phase, Entry: signed(2, "alice", x, x)}, x, 1, &head).Proof.Check(pub); err == nil ||
		!strings.Contains(err.Error(), "is the head's") {
		t.Errorf("LEFT OUT of the head's own bytes: %q, %v; want it refused", got, err)
	}
	if got, err := LeftOut(pub, Acceptance{Phase: phase, Entry: signed(2, "alice", y, x)}, x, 1, &head).Proof.Check(pub); err == nil ||
		!strings.Contains(got, "also signed") || !strings.Contains(err.Error(), "Replay an independent copy") {
		t.Errorf("LEFT OUT of other bytes: %q, %v; want the signed statements and a requirement to replay", got, err)
	}
}

// TestFetchKeepsAnEscapedPath (the second review, 9): a static copy's
// files are asked for under its address's path as given: %2F stays a part
// of a name.
func TestFetchKeepsAnEscapedPath(t *testing.T) {
	files := http.StripPrefix("/bucket/phase1%2Fcopy", http.FileServer(http.Dir(phase(t, 1, nil))))
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.EscapedPath(), "/bucket/phase1%2Fcopy/") {
			http.NotFound(w, r)
			return
		}
		r.URL.Path, r.URL.RawPath = r.URL.EscapedPath(), ""
		files.ServeHTTP(w, r)
	}))
	t.Cleanup(host.Close)
	tr, err := Fetch(context.Background(), http.DefaultClient, host.URL+"/bucket/phase1%2Fcopy/", t.TempDir(), io.Discard, FetchOptions{Static: true})
	if err != nil || len(tr.Contributions) != 1 {
		t.Fatalf("a copy under /bucket/phase1%%2Fcopy: %d contributions, %v; want its one", len(tr.Contributions), err)
	}
}

// TestFetchTakesTimesInUTC (the second review, 19): an entry served with a
// time JSON reads but cannot write again (+24:00), from a static copy or a
// coordinator, is saved in UTC; and an address that is not http(s) is
// refused, as no request could be made to it.
func TestFetchTakesTimesInUTC(t *testing.T) {
	ctx := context.Background()
	src := phase(t, 1, nil)
	odd := bytes.Replace(readFile(t, Path(src, 1)+".json"), []byte(`"at":"1970-01-01T00:00:01Z"`), []byte(`"at":"1970-01-02T00:00:01+24:00"`), 1)
	if bytes.Equal(odd, readFile(t, Path(src, 1)+".json")) {
		t.Fatal("no time to rewrite")
	}
	static := copyDir(t, src)
	if err := os.WriteFile(Path(static, 1)+".json", odd, 0o644); err != nil {
		t.Fatal(err)
	}
	host := httptest.NewServer(http.FileServer(http.Dir(static)))
	t.Cleanup(host.Close)
	tr, err := Load(src)
	if err != nil {
		t.Fatal(err)
	}
	body := fmt.Sprintf(`{"start":%q,"contributions":[%s]}`, tr.Start, odd)
	files := http.FileServer(http.Dir(src))
	live := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/transcript" {
			_, _ = io.WriteString(w, body)
			return
		}
		if i, ok := strings.CutPrefix(r.URL.Path, "/v1/states/"); ok {
			r.URL.Path = "/state-" + i
		}
		files.ServeHTTP(w, r)
	}))
	t.Cleanup(live.Close)
	for _, c := range []struct {
		what, url string
		static    bool
	}{{"a static copy", host.URL, true}, {"a coordinator", live.URL, false}} {
		dir := t.TempDir()
		if _, err := Fetch(ctx, http.DefaultClient, c.url, dir, io.Discard, FetchOptions{Static: c.static}); err != nil {
			t.Fatalf("%s, its entry's time at +24:00: %v", c.what, err)
		}
		if saved := readFile(t, Path(dir, 1)+".json"); !bytes.Contains(saved, []byte(`"at": "1970-01-01T00:00:01Z"`)) {
			t.Fatalf("%s, its entry's time at +24:00, saved as\n%s", c.what, saved)
		}
	}
	if _, err := Fetch(ctx, http.DefaultClient, "ftp://127.0.0.1/x", t.TempDir(), io.Discard, FetchOptions{Static: true}); err == nil ||
		!strings.Contains(err.Error(), "not an http or https address") {
		t.Fatalf("an ftp address: %v, want it refused", err)
	}
}
