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
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"enygma_ceremony/ceremony"
)

// TestReadTranscript (audit L10): a transcript is read an entry at a time,
// and refused past MaxEntries, so a host's JSON costs its reader little
// whatever it holds; it holds only a start and a chain of contributions.
func TestReadTranscript(t *testing.T) {
	start := strings.Repeat("ab", 32)
	t.Run("refuses more than MaxEntries", func(t *testing.T) {
		var body bytes.Buffer
		fmt.Fprintf(&body, `{"start":%q,"contributions":[`, start)
		body.WriteString(strings.Repeat("{},", MaxEntries))
		body.WriteString("{}]}")
		if _, err := ReadTranscript(&body); err == nil || !strings.Contains(err.Error(), "more than") {
			t.Fatalf("%d entries: %v, want them refused", MaxEntries+1, err)
		}
	})
	t.Run("reads none, given as null", func(t *testing.T) {
		tr, err := ReadTranscript(strings.NewReader(fmt.Sprintf(`{"start":%q,"contributions":null}`, start)))
		if err != nil || tr.Start != start || len(tr.Contributions) != 0 {
			t.Fatalf("got %+v, %v", tr, err)
		}
	})
	t.Run("refuses what a transcript never holds", func(t *testing.T) {
		if _, err := ReadTranscript(strings.NewReader(fmt.Sprintf(`{"start":%q,"extra":[1,2,3]}`, start))); err == nil {
			t.Fatal("a transcript with another field was read")
		}
	})
	t.Run("refuses JSON of another shape", func(t *testing.T) {
		for _, body := range []string{`[]`, fmt.Sprintf(`{"start":%q,"contributions":{}}`, start)} {
			if _, err := ReadTranscript(strings.NewReader(body)); err == nil {
				t.Errorf("%s was read as a transcript", body)
			}
		}
	})
	t.Run("refuses entries that are no chain", func(t *testing.T) {
		if _, err := ReadTranscript(strings.NewReader(fmt.Sprintf(`{"start":%q,"contributions":[{}]}`, start))); err == nil {
			t.Fatal("an empty entry was read")
		}
	})
}

// TestFetchComparesFirst (audit L13, I4): a host that now serves another
// history than a copy holds, an entry rewritten or a contribution of
// another sha256, is refused before Fetch writes anything, and said to have
// changed its story; with Sync, what it contradicts is moved aside, not
// deleted.
func TestFetchComparesFirst(t *testing.T) {
	ctx := context.Background()
	t.Run("an entry rewritten", func(t *testing.T) {
		src := phase(t, 2, nil)
		url, _ := serve(t, src, nil)
		dir := t.TempDir()
		if _, err := Fetch(ctx, http.DefaultClient, url, dir, io.Discard, FetchOptions{}); err != nil {
			t.Fatal(err)
		}
		saved := readFile(t, Path(dir, 1)+".json")
		tr, err := Load(src)
		if err != nil {
			t.Fatal(err)
		}
		e := tr.Contributions[0]
		e.Participant = "someone else"
		writeEntry(t, src, e)
		rewritten, _ := serve(t, src, nil)
		if _, err := Fetch(ctx, http.DefaultClient, rewritten, dir, io.Discard, FetchOptions{}); err == nil || !strings.Contains(err.Error(), "rewritten its record") {
			t.Fatalf("Fetch of a rewritten entry: %v, want it refused", err)
		}
		if !bytes.Equal(readFile(t, Path(dir, 1)+".json"), saved) {
			t.Fatal("a refused fetch rewrote the saved entry")
		}
	})
	t.Run("an entry that is no entry, or no file", func(t *testing.T) {
		src := phase(t, 1, nil)
		url, _ := serve(t, src, nil)
		for name, plant := range map[string]func(path string) error{
			"rewritten its record": func(path string) error { return os.WriteFile(path, []byte("not JSON"), 0o644) },
			"not a regular file":   func(path string) error { return os.Mkdir(path, 0o755) },
		} {
			dir := t.TempDir()
			if err := plant(Path(dir, 1) + ".json"); err != nil {
				t.Fatal(err)
			}
			if _, err := Fetch(ctx, http.DefaultClient, url, dir, io.Discard, FetchOptions{}); err == nil || !strings.Contains(err.Error(), name) {
				t.Errorf("Fetch into a directory whose entry 1 is %s: %v, want it refused", name, err)
			}
		}
	})
	t.Run("another phase", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(Path(dir, 0), []byte("another start"), 0o644); err != nil {
			t.Fatal(err)
		}
		url, _ := serve(t, phase(t, 1, nil), nil)
		if _, err := Fetch(ctx, http.DefaultClient, url, dir, io.Discard, FetchOptions{}); err == nil || !strings.Contains(err.Error(), "holds another phase") {
			t.Fatalf("Fetch into a directory of another phase: %v, want it refused", err)
		}
	})
	t.Run("a contribution of another sha256", func(t *testing.T) {
		src := phase(t, 2, nil)
		url, _ := serve(t, src, nil)
		dir := t.TempDir()
		if _, err := Fetch(ctx, http.DefaultClient, url, dir, io.Discard, FetchOptions{}); err != nil {
			t.Fatal(err)
		}
		old := readFile(t, Path(dir, 2))
		for _, path := range []string{Path(src, 2), Path(src, 2) + ".json"} {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
		}
		addContribution(t, src, 2, Path(src, 1))
		fork, _ := serve(t, src, nil)
		if _, err := Fetch(ctx, http.DefaultClient, fork, dir, io.Discard, FetchOptions{}); err == nil || !strings.Contains(err.Error(), "changed its story") {
			t.Fatalf("Fetch of a fork: %v, want it refused", err)
		}
		if !bytes.Equal(readFile(t, Path(dir, 2)), old) {
			t.Fatal("a refused fetch replaced state 2")
		}
		if _, err := Fetch(ctx, http.DefaultClient, fork, dir, io.Discard, FetchOptions{Sync: true}); err != nil {
			t.Fatal(err)
		}
		kept, err := filepath.Glob(filepath.Join(dir, "superseded-*", "state-2"))
		if err != nil || len(kept) != 1 || !bytes.Equal(readFile(t, kept[0]), old) {
			t.Fatalf("the contradicted state 2 was not kept aside: %v, %v", kept, err)
		}
	})
}

// TestFetchStatic (audit H2): a phase's directory published as it stands is
// fetched and checked as a coordinator's is, without the coordinator: a
// copy it cannot answer each reader of differently.
func TestFetchStatic(t *testing.T) {
	ctx := context.Background()
	for _, n := range []int{0, 3} {
		src := phase(t, n, nil)
		// Object storage answers 403 for a file it does not have; state-0 is
		// downloaded once, though a phase of no contributions names it
		// nowhere else.
		var starts atomic.Int32
		files := http.FileServer(http.Dir(src))
		host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if _, err := os.Stat(filepath.Join(src, filepath.Base(r.URL.Path))); err != nil {
				http.Error(w, "AccessDenied", http.StatusForbidden)
				return
			}
			if r.URL.Path == "/state-0" {
				starts.Add(1)
			}
			files.ServeHTTP(w, r)
		}))
		t.Cleanup(host.Close)
		dir := t.TempDir()
		tr, err := Fetch(ctx, http.DefaultClient, host.URL, dir, io.Discard, FetchOptions{Static: true, Check: true})
		if err != nil {
			t.Fatalf("%d contributions: %v", n, err)
		}
		want, err := Load(src)
		if err != nil {
			t.Fatal(err)
		}
		if tr.Start != want.Start || tr.Latest() != want.Latest() || len(tr.Contributions) != n {
			t.Fatalf("%d contributions: fetched %d ending at %s, want %s", n, len(tr.Contributions), tr.Latest(), want.Latest())
		}
		if _, err := Check(dir, io.Discard); err != nil {
			t.Fatalf("%d contributions: Check of the copy: %v", n, err)
		}
		if got := starts.Load(); got != 1 {
			t.Fatalf("%d contributions: state-0 downloaded %d times", n, got)
		}
	}
	t.Run("at most entryCap entries", func(t *testing.T) {
		defer func(n int) { entryCap = n }(entryCap)
		entryCap = 2
		host := httptest.NewServer(http.FileServer(http.Dir(phase(t, 3, nil))))
		t.Cleanup(host.Close)
		if _, err := Fetch(ctx, http.DefaultClient, host.URL, t.TempDir(), io.Discard, FetchOptions{Static: true}); err == nil || !strings.Contains(err.Error(), "more than 2 entries") {
			t.Fatalf("Fetch of 3 entries, at most 2: %v, want it refused", err)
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

// signAll signs every entry in dir with key, for drand round 7, as a
// coordinator that signs writes them.
func signAll(t *testing.T, dir string, key ed25519.PrivateKey) {
	t.Helper()
	tr, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	start, err := ceremony.Inspect(Path(dir, 0))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range tr.Contributions {
		e.Round = 7
		writeEntry(t, dir, Sign(key, Phase(start), e))
	}
}

// copyDir copies the files of src into a new directory.
func copyDir(t *testing.T, src string) string {
	t.Helper()
	dst := t.TempDir()
	files, err := os.ReadDir(src)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if err := os.WriteFile(filepath.Join(dst, f.Name()), readFile(t, filepath.Join(src, f.Name())), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dst
}

// TestFetchFindsEveryEquivocation (the remediation review, other table):
// two signed entries for one place are found behind an ordinary first
// difference, before anything is written; and an entry whose signature the
// copy damaged, which the host serves signed, is contradicted, and -sync
// replaces it, keeping it aside.
func TestFetchFindsEveryEquivocation(t *testing.T) {
	ctx := context.Background()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	src := phase(t, 3, nil)
	signAll(t, src, key)
	start, err := ceremony.Inspect(Path(src, 0))
	if err != nil {
		t.Fatal(err)
	}
	opt := FetchOptions{Static: true, Key: pub}

	saved := t.TempDir()
	host := httptest.NewServer(http.FileServer(http.Dir(src)))
	t.Cleanup(host.Close)
	if _, err := Fetch(ctx, http.DefaultClient, host.URL, saved, io.Discard, opt); err != nil {
		t.Fatal(err)
	}
	// The copy's entry 2 does not parse (an ordinary difference); the host
	// now serves another contribution 3, signed.
	if err := os.WriteFile(Path(saved, 2)+".json", []byte("garbled"), 0o644); err != nil {
		t.Fatal(err)
	}
	forked := copyDir(t, src)
	tr, err := Load(forked)
	if err != nil {
		t.Fatal(err)
	}
	third := tr.Contributions[2]
	third.Participant = "mallory"
	writeEntry(t, forked, Sign(key, Phase(start), third))
	fork := httptest.NewServer(http.FileServer(http.Dir(forked)))
	t.Cleanup(fork.Close)
	for _, sync := range []bool{false, true} {
		opt.Sync = sync
		_, err := Fetch(ctx, http.DefaultClient, fork.URL, saved, io.Discard, opt)
		var proof *ProofError
		if !errors.As(err, &proof) || proof.Proof.Index != 3 {
			t.Fatalf("-sync %v: %v, want contribution 3's equivocation found", sync, err)
		}
		if _, err := proof.Proof.Check(pub); err != nil {
			t.Fatalf("-sync %v: the evidence: %v", sync, err)
		}
		if string(readFile(t, Path(saved, 2)+".json")) != "garbled" {
			t.Fatalf("-sync %v: written to before the equivocation was found", sync)
		}
	}

	// An entry the scan cannot read, past the first difference, is no
	// evidence: -sync moves it aside with the rest.
	linked := t.TempDir()
	opt.Sync = false
	if _, err := Fetch(ctx, http.DefaultClient, host.URL, linked, io.Discard, opt); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(Path(linked, 2)+".json", []byte("garbled"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(Path(linked, 3) + ".json"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(Path(src, 3)+".json", Path(linked, 3)+".json"); err == nil {
		opt.Sync = true
		if _, err := Fetch(ctx, http.DefaultClient, host.URL, linked, io.Discard, opt); err != nil {
			t.Fatalf("-sync of a copy holding a link at entry 3, past a difference at 2: %v", err)
		}
	}

	// A signature the copy damaged, on the entry the host serves signed.
	repaired := t.TempDir()
	opt.Sync = false
	if _, err := Fetch(ctx, http.DefaultClient, host.URL, repaired, io.Discard, opt); err != nil {
		t.Fatal(err)
	}
	var e Entry
	if err := json.Unmarshal(readFile(t, Path(repaired, 2)+".json"), &e); err != nil {
		t.Fatal(err)
	}
	e.Sig = strings.Repeat("0", len(e.Sig))
	writeEntry(t, repaired, e)
	if _, err := Fetch(ctx, http.DefaultClient, host.URL, repaired, io.Discard, opt); err == nil || !strings.Contains(err.Error(), "not signed with the key") ||
		!strings.Contains(err.Error(), "-sync replaces it with the entry served") {
		t.Fatalf("a copy whose entry 2 is not signed: %v, want it contradicted", err)
	}
	opt.Sync = true
	if _, err := Fetch(ctx, http.DefaultClient, host.URL, repaired, io.Discard, opt); err != nil {
		t.Fatalf("-sync of a copy whose entry 2 is not signed: %v", err)
	}
	got, err := Load(repaired)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := CheckSigned(got, pub, Phase(start)); err != nil {
		t.Fatalf("after -sync, the copy: %v", err)
	}
}

// TestFetchStaticCharges (the remediation review, other table): a static
// copy's entries are charged to -max-bytes as they arrive, and each is
// checked as it comes, so a broken chain stops the fetch at once; and the
// start, staged beside the copy, touches no file already there.
func TestFetchStaticCharges(t *testing.T) {
	ctx := context.Background()
	src := phase(t, 3, nil)
	host := httptest.NewServer(http.FileServer(http.Dir(src)))
	t.Cleanup(host.Close)
	if _, err := Fetch(ctx, http.DefaultClient, host.URL, t.TempDir(), io.Discard, FetchOptions{Static: true, MaxBytes: 100}); err == nil ||
		!strings.Contains(err.Error(), "state-1.json: more than is left to download") {
		t.Fatalf("100 bytes to download in all: %v, want the first entry refused", err)
	}
	// Room for the first two entries: the third is refused, as the two
	// were charged.
	two := int64(len(readFile(t, Path(src, 1)+".json")) + len(readFile(t, Path(src, 2)+".json")))
	if _, err := Fetch(ctx, http.DefaultClient, host.URL, t.TempDir(), io.Discard, FetchOptions{Static: true, MaxBytes: two + 10}); err == nil ||
		!strings.Contains(err.Error(), "state-3.json: more than is left to download") {
		t.Fatalf("room for two entries: %v, want the third refused", err)
	}

	// A malformed entry is named so, though the budget ends with it.
	malformed := copyDir(t, src)
	if err := os.WriteFile(Path(malformed, 1)+".json", []byte(`{"index":1,}`), 0o644); err != nil {
		t.Fatal(err)
	}
	malformedHost := httptest.NewServer(http.FileServer(http.Dir(malformed)))
	t.Cleanup(malformedHost.Close)
	if _, err := Fetch(ctx, http.DefaultClient, malformedHost.URL, t.TempDir(), io.Discard, FetchOptions{Static: true, MaxBytes: int64(len(`{"index":1,}`))}); err == nil ||
		strings.Contains(err.Error(), "more than is left") {
		t.Fatalf("a malformed entry the budget ends with: %v, want it named malformed", err)
	}

	broken := copyDir(t, src)
	tr, err := Load(src)
	if err != nil {
		t.Fatal(err)
	}
	second := tr.Contributions[1]
	second.Prev = strings.Repeat("ee", 32)
	writeEntry(t, broken, second)
	var asked atomic.Int32
	files := http.FileServer(http.Dir(broken))
	brokenHost := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/state-3.json" {
			asked.Add(1)
		}
		files.ServeHTTP(w, r)
	}))
	t.Cleanup(brokenHost.Close)
	if _, err := Fetch(ctx, http.DefaultClient, brokenHost.URL, t.TempDir(), io.Discard, FetchOptions{Static: true}); err == nil || !strings.Contains(err.Error(), "not contribution 2") {
		t.Fatalf("a chain broken at entry 2: %v, want it refused", err)
	}
	if asked.Load() != 0 {
		t.Fatal("a chain broken at entry 2: entry 3 downloaded")
	}

	empty := phase(t, 0, nil)
	emptyHost := httptest.NewServer(http.FileServer(http.Dir(empty)))
	t.Cleanup(emptyHost.Close)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".start"), []byte("mine"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Fetch(ctx, http.DefaultClient, emptyHost.URL, dir, io.Discard, FetchOptions{Static: true}); err != nil {
		t.Fatal(err)
	}
	if got := string(readFile(t, filepath.Join(dir, ".start"))); got != "mine" {
		t.Fatalf("a file .start beside the copy holds %q after a fetch, want it untouched", got)
	}
	files2, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files2 {
		if strings.HasPrefix(f.Name(), ".start-") {
			t.Fatalf("a fetch left %s", f.Name())
		}
	}
}
