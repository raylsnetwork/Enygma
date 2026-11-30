package transcript

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"enygma_ceremony/ceremony"
)

// hexSHA is the hex sha256 of data.
func hexSHA(data []byte) string {
	h := sha256.Sum256(data)
	return hex.EncodeToString(h[:])
}

// entryJSON is the JSON of an entry, as a coordinator writes it.
func entryJSON(tb testing.TB, e Entry) []byte {
	tb.Helper()
	data, err := json.Marshal(e)
	if err != nil {
		tb.Fatal(err)
	}
	return data
}

// FuzzLoad: whatever a transcript's entries hold, Load never panics, and what
// it returns is a chain: entry i is contribution i, built on the state before
// it, starting from state-0, with every contribution in the directory in it.
func FuzzLoad(f *testing.F) {
	states := [][]byte{[]byte("state 0"), []byte("state 1"), []byte("state 2")}
	at := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	f.Add(entryJSON(f, Entry{Index: 1, Participant: "alice", Identity: "open:a", SHA256: hexSHA(states[1]), Prev: hexSHA(states[0]), At: at}),
		entryJSON(f, Entry{Index: 2, Participant: "bob", Identity: "open:b", SHA256: hexSHA(states[2]), Prev: hexSHA(states[1]), At: at}))
	f.Add([]byte(`{"index":1}`), []byte(`not an entry`))
	// A second entry on top of the wrong state, and one numbered out of turn.
	f.Add(entryJSON(f, Entry{Index: 1, SHA256: hexSHA(states[1]), Prev: hexSHA(states[0])}),
		entryJSON(f, Entry{Index: 2, SHA256: hexSHA(states[2]), Prev: hexSHA(states[0])}))
	f.Add(entryJSON(f, Entry{Index: 1, SHA256: hexSHA(states[1]), Prev: hexSHA(states[0])}),
		entryJSON(f, Entry{Index: 3, SHA256: hexSHA(states[2]), Prev: hexSHA(states[1])}))
	f.Fuzz(func(t *testing.T, first, second []byte) {
		dir := t.TempDir()
		for i, data := range states {
			if err := os.WriteFile(Path(dir, uint32(i)), data, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		for i, data := range [][]byte{first, second} {
			if err := os.WriteFile(Path(dir, uint32(i+1))+".json", data, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		tr, err := Load(dir)
		if err != nil {
			return
		}
		if tr.Start != hexSHA(states[0]) || len(tr.Contributions) != 2 {
			t.Fatalf("loaded start %s and %d contributions, want %s and 2", tr.Start, len(tr.Contributions), hexSHA(states[0]))
		}
		prev := tr.Start
		for i, e := range tr.Contributions {
			if e.Index != uint32(i+1) || e.Prev != prev {
				t.Fatalf("contribution %d is %+v, not number %d on top of %s", i, e, i+1, prev)
			}
			prev = e.SHA256
		}
	})
}

// stateFile is the name of a file Fetch may write: a state, or its entry.
var stateFile = regexp.MustCompile(`^state-[0-9]+(\.json)?$`)

// FuzzFetch: whatever a coordinator serves, Fetch never panics, and writes
// only state files and their entries, inside its directory: a verifier
// fetches from a coordinator they need not trust. When it succeeds, every
// state it wrote has the sha256 the transcript gives it.
func FuzzFetch(f *testing.F) {
	s0, s1 := []byte("state 0"), []byte("state 1")
	good, err := json.Marshal(Transcript{Start: hexSHA(s0), Contributions: []Entry{
		{Index: 1, Participant: "alice", Identity: "open:a", SHA256: hexSHA(s1), Prev: hexSHA(s0)},
	}})
	if err != nil {
		f.Fatal(err)
	}
	f.Add(good, s0, s1)
	f.Add(good, s0, []byte("not the state the transcript names"))
	f.Add([]byte(`{"start":"`+hexSHA(s0)+`","contributions":[{"index":4294967295,"sha256":"`+hexSHA(s1)+`"}]}`), s0, s1)
	f.Add([]byte(`{"start":"../../escape","contributions":[]}`), s0, s1)
	type served struct{ transcript, s0, s1 []byte }
	var now atomic.Pointer[served]
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s := now.Load()
		switch {
		case r.URL.Path == "/v1/transcript":
			w.Write(s.transcript)
		case r.URL.Path == "/v1/states/0":
			w.Write(s.s0)
		case strings.HasPrefix(r.URL.Path, "/v1/states/"):
			w.Write(s.s1)
		default:
			http.NotFound(w, r)
		}
	}))
	f.Cleanup(srv.Close)
	f.Fuzz(func(t *testing.T, transcript, s0, s1 []byte) {
		now.Store(&served{transcript, s0, s1})
		parent := t.TempDir()
		dir := filepath.Join(parent, "transcript")
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		tr, err := Fetch(ctx, srv.Client(), srv.URL, dir, io.Discard, FetchOptions{})
		walkErr := filepath.WalkDir(parent, func(path string, d fs.DirEntry, err error) error {
			if err != nil || path == parent || path == dir {
				return err
			}
			if filepath.Dir(path) != dir || d.IsDir() || !stateFile.MatchString(d.Name()) {
				t.Errorf("Fetch wrote %s", path)
			}
			return nil
		})
		if walkErr != nil {
			t.Fatal(walkErr)
		}
		if err != nil {
			return
		}
		want := []string{tr.Start}
		for _, e := range tr.Contributions {
			want = append(want, e.SHA256)
		}
		for i, hash := range want {
			data, err := os.ReadFile(Path(dir, uint32(i)))
			if err != nil || hexSHA(data) != hash {
				t.Fatalf("state %d: %v, sha256 %s, the transcript says %s", i, err, hexSHA(data), hash)
			}
		}
	})
}

// FuzzFetchSync: whatever a coordinator serves, verify -sync over a directory
// holding a copy writes nothing outside it, and loses nothing of the copy:
// each file it held is still there, or moved, as it was, into a
// superseded-<time> directory inside it (audit L13, I4, I20).
func FuzzFetchSync(f *testing.F) {
	s0, s1 := []byte("state 0"), []byte("state 1")
	held := Transcript{Start: hexSHA(s0), Contributions: []Entry{
		{Index: 1, Participant: "alice", Identity: "open:a", SHA256: hexSHA(s1), Prev: hexSHA(s0)},
	}}
	good, err := json.Marshal(held)
	if err != nil {
		f.Fatal(err)
	}
	other, err := json.Marshal(Transcript{Start: hexSHA(s0), Contributions: []Entry{
		{Index: 1, Participant: "mallory", Identity: "open:m", SHA256: hexSHA([]byte("another state 1")), Prev: hexSHA(s0)},
	}})
	if err != nil {
		f.Fatal(err)
	}
	f.Add(good, s0, s1)
	f.Add(other, s0, []byte("another state 1"))
	f.Add([]byte(`{"start":"`+hexSHA(s0)+`","contributions":[]}`), s0, s1)
	f.Add([]byte(`{"start":"`+hexSHA([]byte("another start"))+`","contributions":[]}`), []byte("another start"), s1)
	type served struct{ transcript, s0, s1 []byte }
	var now atomic.Pointer[served]
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s := now.Load()
		switch {
		case r.URL.Path == "/v1/transcript":
			w.Write(s.transcript)
		case r.URL.Path == "/v1/states/0":
			w.Write(s.s0)
		case strings.HasPrefix(r.URL.Path, "/v1/states/"):
			w.Write(s.s1)
		default:
			http.NotFound(w, r)
		}
	}))
	f.Cleanup(srv.Close)
	f.Fuzz(func(t *testing.T, transcript, served0, served1 []byte) {
		now.Store(&served{transcript, served0, served1})
		parent := t.TempDir()
		dir := filepath.Join(parent, "transcript")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		before := map[string][]byte{"state-0": s0, "state-1": s1}
		if err := os.WriteFile(Path(dir, 0), s0, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(Path(dir, 1), s1, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := saveEntry(dir, held.Contributions[0]); err != nil {
			t.Fatal(err)
		}
		entry, err := os.ReadFile(Path(dir, 1) + ".json")
		if err != nil {
			t.Fatal(err)
		}
		before["state-1.json"] = entry
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, _ = Fetch(ctx, srv.Client(), srv.URL, dir, io.Discard, FetchOptions{Sync: true})
		found := map[string][][]byte{}
		walkErr := filepath.WalkDir(parent, func(path string, d fs.DirEntry, err error) error {
			if err != nil || path == parent || path == dir {
				return err
			}
			rel, _ := filepath.Rel(dir, path)
			parts := strings.Split(rel, string(filepath.Separator))
			switch {
			case len(parts) == 1 && d.IsDir() && strings.HasPrefix(parts[0], "superseded-"):
				return nil
			case len(parts) == 1 && !d.IsDir() && stateFile.MatchString(parts[0]),
				len(parts) == 2 && !d.IsDir() && strings.HasPrefix(parts[0], "superseded-") && stateFile.MatchString(parts[1]):
				data, err := os.ReadFile(path)
				if err != nil {
					return err
				}
				found[d.Name()] = append(found[d.Name()], data)
				return nil
			}
			t.Errorf("Fetch -sync wrote %s", path)
			return nil
		})
		if walkErr != nil {
			t.Fatal(walkErr)
		}
		for name, data := range before {
			kept := false
			for _, got := range found[name] {
				kept = kept || bytes.Equal(got, data)
			}
			if !kept {
				t.Fatalf("Fetch -sync lost %s of the copy it was given", name)
			}
		}
	})
}

// FuzzReadProof: evidence from anyone is read and checked without
// panicking, and printed back (Line) as printable ASCII that reads as the
// same evidence.
func FuzzReadProof(f *testing.F) {
	key := ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize))
	pub := key.Public().(ed25519.PublicKey)
	phase := Phase(ceremony.Info{Kind: ceremony.KindPhase1, N: 8})
	e := Entry{Index: 2, Participant: "alice", Identity: "open:a", SHA256: hexSHA([]byte("a")), Prev: hexSHA([]byte("p")), At: time.Unix(2, 0).UTC(), Round: 7}
	a := Sign(key, phase, e)
	e.Participant = "bob\u200d"
	b := Sign(key, phase, e)
	f.Add([]byte(lineOf(f, Equivocated(pub, phase, a, b, "").Proof)))
	f.Add([]byte(lineOf(f, LeftOut(pub, Acceptance{Phase: phase, Entry: a}, b.SHA256, 1, &b).Proof)))
	f.Add([]byte(`{"verdict":"LEFT OUT","records":[{}],"length":-1}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		p, err := ReadProof(bytes.NewReader(data))
		if err != nil {
			return
		}
		_, _ = p.Check(pub)
		line, err := p.Line()
		if err != nil {
			return // a time JSON cannot write: Line says so, and nothing is printed
		}
		for _, r := range line {
			if r < 0x20 || r >= 0x7f {
				t.Fatalf("a proof printed holds %U", r)
			}
		}
		back, err := ReadProof(strings.NewReader(line))
		if err != nil {
			t.Fatalf("a proof read, printed and read again: %v", err)
		}
		if again := lineOf(t, back); again != line {
			t.Fatalf("a proof printed reads as another:\n%s\n%s", line, again)
		}
	})
}
