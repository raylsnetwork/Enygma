package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"enygma_ceremony/coordinator"
	"enygma_ceremony/drand"
	"enygma_ceremony/transcript"
)

// TestSealHoldsToTheSchedule (the second review, 5): a phase stopped before
// its close has its schedule and no closed marker; the seal holds to the
// schedule as to a marker: another close with its round is refused, and,
// on a phase that signs nothing, another round otherwise fit; two records
// disagreeing are refused; the values they hold seal.
func TestSealHoldsToTheSchedule(t *testing.T) {
	needsCoordinator(t)
	dir := t.TempDir()
	if code, stdout, stderr := runCommand("phase1-new", "-size", "8", "-out", filepath.Join(dir, "state-0")); code != 0 {
		t.Fatalf("phase1-new: %d\n%s%s", code, stdout, stderr)
	}
	closes := time.Now().Add(time.Hour).Truncate(time.Second).UTC()
	round, err := drand.RoundAt(closes.Add(time.Minute + coordinator.BeaconMargin + time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	c, err := coordinator.New(coordinator.Config{Dir: dir, CloseAt: closes, DrandRound: round, Turn: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	c.Release() // stopped before its close: a schedule, no marker
	in := filepath.Join(t.TempDir(), "carol")
	if code, stdout, stderr := runCommand("contribute", "-in", filepath.Join(dir, "state-0"), "-out", in); code != 0 {
		t.Fatalf("contribute: exit %d\n%s%s", code, stdout, stderr)
	}
	if code, stdout, stderr := runCommand("append", "-dir", dir, "-in", in, "-name", "carol"); code != 0 {
		t.Fatalf("append: exit %d\n%s%s", code, stdout, stderr)
	}
	if _, err := os.Stat(filepath.Join(dir, coordinator.ClosedFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a phase stopped before its close has a closed marker: %v", err)
	}
	head := sha256Hex(t, filepath.Join(dir, "state-1"))
	defer func(f func(uint64) ([32]byte, error)) { fetchBeacon = f }(fetchBeacon)
	fetchBeacon = func(uint64) ([32]byte, error) { return [32]byte{0xa5}, nil }
	seal := func(round uint64, closes time.Time) (int, string) {
		code, stdout, stderr := runCommand("phase1-seal", "-unsigned", "-transcript", dir, "-head", head, "-include", head,
			"-drand", fmt.Sprint(round), "-close-at", closes.Format(time.RFC3339), "-out", filepath.Join(t.TempDir(), "srs"))
		return code, stdout + stderr
	}
	for _, c := range []struct {
		what   string
		round  uint64
		closes time.Time
		want   string
	}{
		{"another close, with its round", round, closes.Add(time.Minute), "was run to close at"},
		{"another round, fit otherwise", round + 1, closes, "was run to drand round"},
	} {
		if code, out := seal(c.round, c.closes); code == 0 || !strings.Contains(out, c.want) {
			t.Errorf("a seal of a phase stopped before its close, %s: exit %d, want %q\n%s", c.what, code, c.want, out)
		}
	}
	marker := filepath.Join(dir, coordinator.ClosedFile)
	if err := os.WriteFile(marker, fmt.Appendf(nil, "%s\ndrand %d\n", closes.Format(time.RFC3339), round+2), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, out := seal(round, closes); code == 0 || !strings.Contains(out, "closed with drand round") {
		t.Errorf("a seal of a phase whose marker and schedule disagree: exit %d, want it refused\n%s", code, out)
	}
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	if code, out := seal(round, closes); code != 0 {
		t.Errorf("a seal with the schedule's round and close: exit %d\n%s", code, out)
	}
	// A schedule an earlier build kept, finer than a second, seals with
	// nothing.
	if err := os.WriteFile(filepath.Join(dir, coordinator.ScheduleFile), fmt.Appendf(nil, "%s\ndrand %d\nturn 1m0s\n",
		closes.Add(time.Second/2).Format(time.RFC3339Nano), round), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, out := seal(round, closes); code == 0 || !strings.Contains(out, "finer than a second") {
		t.Errorf("a seal of a phase whose schedule closes finer than a second: exit %d, want it refused\n%s", code, out)
	}
}

// TestCloseInWholeSeconds (the second review, 6): a close finer than a
// second, which the closed marker and an SRS would not record, is refused
// where it is chosen (beacon) and where it is taken (coordinate, a seal).
func TestCloseInWholeSeconds(t *testing.T) {
	const fine = "2030-12-08T15:00:00.5Z"
	for _, args := range [][]string{
		{"beacon", "-close-at", fine, "-turn", "60m"},
		{"phase1-seal", "-transcript", t.TempDir(), "-head", strings.Repeat("ab", 32), "-include", strings.Repeat("ab", 32),
			"-drand", "1000", "-close-at", fine, "-out", filepath.Join(t.TempDir(), "srs")},
	} {
		if code, stdout, stderr := runCommand(args...); code == 0 || !strings.Contains(stdout+stderr, "in whole seconds") {
			t.Errorf("%s -close-at %s: exit %d, want it refused\n%s%s", args[0], fine, code, stdout, stderr)
		}
	}
}

// TestVerifyHoldsToTheRoundsTime (the second review, 7): verify -drand
// refuses a chain the seal would, its last contribution accepted at or
// after the round came out, in both modes, after the evidence.
func TestVerifyHoldsToTheRoundsTime(t *testing.T) {
	dir, head, keyFile, pub, alice := twoJoined(t)
	key, err := readSigningKey(keyFile)
	if err != nil {
		t.Fatal(err)
	}
	round := alice.Entry.Round
	out, err := drand.Time(round)
	if err != nil {
		t.Fatal(err)
	}
	var second transcript.Entry
	if err := json.Unmarshal(readFile(t, filepath.Join(dir, "state-2.json")), &second); err != nil {
		t.Fatal(err)
	}
	for _, at := range []time.Time{out, out.Add(time.Second)} {
		e := second
		e.At = at
		data, err := json.Marshal(transcript.Sign(key, alice.Phase, e))
		if err != nil {
			t.Fatal(err)
		}
		copied := copyPhase(t, dir, 2, map[string]func([]byte) []byte{"state-2.json": func([]byte) []byte { return data }})
		for _, mode := range [][]string{{"-entries"}, nil} {
			args := append([]string{"verify", "-dir", copied, "-size", "8", "-head", head, "-key", pub, "-drand", fmt.Sprint(round)}, mode...)
			if code, stdout, stderr := runCommand(args...); code == 0 || !strings.Contains(stdout+stderr, "no seal takes this chain with drand round") {
				t.Errorf("verify %v, the last accepted at %s, the round out at %s: exit %d\n%s%s", mode, at, out, code, stdout, stderr)
			}
		}
	}
	if code, stdout, stderr := runCommand("verify", "-dir", dir, "-entries", "-size", "8", "-head", head, "-key", pub, "-drand", fmt.Sprint(round)); code != 0 {
		t.Fatalf("verify -drand of the chain as it was: exit %d\n%s%s", code, stdout, stderr)
	}
}

// TestEmptyGivenIsRefused (the second review, 10 and 21): a pin or a
// receipt given with nothing in it, as an unset shell variable gives it,
// is refused, not taken as left out.
func TestEmptyGivenIsRefused(t *testing.T) {
	dir := t.TempDir()
	state := filepath.Join(dir, "state-0")
	if code, stdout, stderr := runCommand("phase1-new", "-size", "8", "-out", state); code != 0 {
		t.Fatalf("phase1-new: %d\n%s%s", code, stdout, stderr)
	}
	for _, args := range [][]string{
		{"contribute", "-in", state, "-out", filepath.Join(dir, "a"), "-srs-sha256", ""},
		{"contribute", "-in", state, "-out", filepath.Join(dir, "b"), "-prev", " \t "},
		{"join", "-url", "ftp://127.0.0.1:1", "-srs-sha256", ""},
		{"verify", "-dir", dir, "-entries", "-size", "8", "-key", "", "-mine", ""},
		{"verify", "-dir", dir, "-entries", "-size", "8", "-key", "", "-head", ""},
		{"phase1-seal", "-rehearsal", "-transcript", dir, "-head", strings.Repeat("ab", 32), "-include", "", "-unverified-beacon", strings.Repeat("a5", 32),
			"-out", filepath.Join(dir, "srs")},
		{"phase2-seal", "-ceremony", "x", "-srs", state, "-srs-sha256", strings.Repeat("ab", 32), "-r1cs", dir, "-transcript", dir,
			"-head", strings.Repeat("ab", 32), "-include", "", "-drand", "1000", "-close-at", "2030-01-01T00:00:00Z", "-keys", filepath.Join(dir, "keys")},
		{"join", "-url", "ftp://127.0.0.1:1", "-mine", ""},
		{"coordinate", "-dir", dir, "-insecure-http", "-close-at", "", "-max-queue", "0"},
		{"beacon", "-close-at", ""},
	} {
		if code, stdout, stderr := runCommand(args...); code != 2 || !strings.Contains(stdout+stderr, "nothing in it") {
			t.Errorf("%v: exit %d, want 2\n%s%s", args, code, stdout, stderr)
		}
	}
	// Nor is an -out that is there already written over, nor read past.
	if code, stdout, stderr := runCommand("contribute", "-in", state, "-out", state); code == 0 || !strings.Contains(stdout+stderr, "there already") {
		t.Errorf("contribute -out <a file there>: exit %d\n%s%s", code, stdout, stderr)
	}
	for _, f := range []string{"a", "b", "srs", "keys"} {
		if _, err := os.Stat(filepath.Join(dir, f)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s written: %v", f, err)
		}
	}
}

// TestVerifyOfASignedChainTakesTheKey (the second review, other table): a
// signed chain verified with no key, an empty -key or a program built for
// none, is refused but in a rehearsal, as a seal refuses it; and an empty
// -url or -static is refused, not taken as the directory as it is.
func TestVerifyOfASignedChainTakesTheKey(t *testing.T) {
	dir, head, _, _, _ := twoJoined(t)
	for _, c := range []struct {
		extra []string
		code  int
		want  string
	}{
		{nil, 2, "give -key <the announced public key>"},
		{[]string{"-rehearsal"}, 0, "ENTRIES OK"},
		{[]string{"-url", ""}, 2, "nothing in it"},
		{[]string{"-static", " "}, 2, "nothing in it"},
	} {
		args := append([]string{"verify", "-dir", dir, "-size", "8", "-head", head, "-key", ""}, c.extra...)
		if c.code != 2 {
			args = append(args, "-entries")
		}
		if code, stdout, stderr := runCommand(args...); code != c.code || !strings.Contains(stdout+stderr, c.want) {
			t.Errorf("%v: exit %d, want %d and %q\n%s%s", c.extra, code, c.code, c.want, stdout, stderr)
		}
	}
}

// TestSealOfASignedChainTakesTheKey (the second review, 12): a signed
// transcript is sealed with its signatures checked: with no key given (a
// program built without one), only a rehearsal seals it.
func TestSealOfASignedChainTakesTheKey(t *testing.T) {
	dir, head, _, _, _ := twoJoined(t)
	for _, c := range []struct {
		extra []string
		want  bool // refused for want of the key
	}{{nil, true}, {[]string{"-rehearsal"}, false}} {
		args := append([]string{"phase1-seal", "-key", "", "-transcript", dir, "-head", head, "-include", head,
			"-unverified-beacon", strings.Repeat("a5", 32), "-out", filepath.Join(t.TempDir(), "srs")}, c.extra...)
		if c.extra == nil {
			args = []string{"phase1-seal", "-key", "", "-transcript", dir, "-head", head, "-include", head,
				"-drand", "1000", "-close-at", "2023-01-01T00:00:00Z", "-out", filepath.Join(t.TempDir(), "srs")}
		}
		code, stdout, stderr := runCommand(args...)
		if refused := strings.Contains(stdout+stderr, "give -key <the announced public key>"); refused != c.want || (c.want && code == 0) {
			t.Errorf("%v: exit %d, refused for the key %v, want %v\n%s%s", c.extra, code, refused, c.want, stdout, stderr)
		}
	}
}

// TestContributeWithNoLinks (the second review, 12): on a filesystem with
// no links, a complete, checked copy is renamed exclusively to -out. If
// it cannot be published, the original is retained and identified.
func TestContributeWithNoLinks(t *testing.T) {
	dir := t.TempDir()
	state := filepath.Join(dir, "state-0")
	if code, stdout, stderr := runCommand("phase1-new", "-size", "8", "-out", state); code != 0 {
		t.Fatalf("phase1-new: %d\n%s%s", code, stdout, stderr)
	}
	defer func(f func(string, string) error) { link = f }(link)
	link = func(string, string) error { return &os.LinkError{Op: "link", Err: errors.ErrUnsupported} }
	out := filepath.Join(dir, "next")
	code, stdout, stderr := runCommand("contribute", "-in", state, "-out", out)
	switch runtime.GOOS {
	case "linux", "android", "darwin", "ios", "windows":
		if code != 0 {
			t.Fatalf("contribute with no links: exit %d\n%s%s", code, stdout, stderr)
		}
	default:
		paths, _ := filepath.Glob(filepath.Join(dir, ".contribute-*", "out"))
		if _, err := os.Lstat(out); code == 0 || len(paths) != 1 || !errors.Is(err, os.ErrNotExist) ||
			!strings.Contains(stderr, paths[0]) || !strings.Contains(stderr, sha256Hex(t, paths[0])) {
			t.Fatalf("unsupported exclusive rename must retain original and no -out: exit %d, %v\n%s%s", code, err, stdout, stderr)
		}
		return
	}
	if fi, err := os.Stat(out); err != nil || runtime.GOOS != "windows" && fi.Mode().Perm() != 0o644 {
		t.Fatalf("contribute with no links: %s %v, %v; want it written, readable by all", out, fi, err)
	}
	// A competing writer between the initial check and publication wins.
	link = func(_, to string) error {
		if err := os.WriteFile(to, []byte("in the way"), 0o644); err != nil {
			t.Fatal(err)
		}
		return &os.LinkError{Op: "link", Err: errors.ErrUnsupported}
	}
	again := filepath.Join(dir, "again")
	code, stdout, stderr = runCommand("contribute", "-in", state, "-out", again)
	kept, _ := filepath.Glob(filepath.Join(dir, ".contribute-*", "out"))
	if code == 0 || len(kept) != 1 || !strings.Contains(stdout+stderr, kept[0]) {
		t.Fatalf("contribute that cannot write -out: exit %d, kept %v\n%s%s", code, kept, stdout, stderr)
	}
	if got := string(readFile(t, again)); got != "in the way" {
		t.Fatalf("exclusive publication replaced the competing output with %q", got)
	}
	// -out made meanwhile: kept too.
	link = func(string, string) error { return &os.LinkError{Op: "link", Err: os.ErrExist} }
	code, stdout, stderr = runCommand("contribute", "-in", state, "-out", filepath.Join(dir, "third"))
	if kept, _ = filepath.Glob(filepath.Join(dir, ".contribute-*", "out")); code == 0 || len(kept) != 2 {
		t.Fatalf("contribute whose -out was made meanwhile: exit %d, kept %v\n%s%s", code, kept, stdout, stderr)
	}
	// Written, its directory not synced: said, and the receipt printed.
	link = os.Link
	defer func(f func(string) error) { syncOut = f }(syncOut)
	syncOut = func(string) error { return errors.New("injected: no sync here") }
	code, stdout, stderr = runCommand("contribute", "-in", state, "-out", filepath.Join(dir, "fourth"))
	if code != 0 || !strings.Contains(stdout, "could not be synced") || !strings.Contains(stdout, "publish this yourself") {
		t.Fatalf("contribute whose -out's directory does not sync: exit %d, want the receipt and a warning\n%s%s", code, stdout, stderr)
	}
	// A copy that is not the contribution checked: kept, -out left as it was.
	link = func(from, _ string) error {
		if err := os.WriteFile(from, []byte("changed"), 0o600); err != nil {
			t.Fatal(err)
		}
		return &os.LinkError{Op: "link", Err: errors.ErrUnsupported}
	}
	fifth := filepath.Join(dir, "fifth")
	code, stdout, stderr = runCommand("contribute", "-in", state, "-out", fifth)
	if _, err := os.Stat(fifth); code == 0 || !strings.Contains(stdout+stderr, "not the contribution's") || !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("contribute whose copy to -out differs: exit %d, %s: %v\n%s%s", code, fifth, err, stdout, stderr)
	}
	link = os.Link
	// A filesystem that offers neither operation leaves the private,
	// verified result for recovery, and never creates the public name.
	link = func(string, string) error { return errors.ErrUnsupported }
	rename := renameContribution
	defer func() { renameContribution = rename }()
	unsupported := filepath.Join(dir, "unsupported")
	var staged string
	renameContribution = func(from, to string) error {
		if _, err := os.Lstat(to); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("before exclusive rename, -out is already visible: %v", err)
		}
		staged = sha256Hex(t, from)
		return errors.ErrUnsupported
	}
	code, stdout, stderr = runCommand("contribute", "-in", state, "-out", unsupported)
	paths, _ := filepath.Glob(filepath.Join(dir, ".contribute-*", "out"))
	found := false
	for _, path := range paths {
		if staged != "" && sha256Hex(t, path) == staged && strings.Contains(stderr, path) && strings.Contains(stderr, staged) {
			found = true
		}
	}
	if _, err := os.Stat(unsupported); code == 0 || !found || !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected retained checked original and absent final output on unsupported rename: %v; exit %d\n%s%s", err, code, stdout, stderr)
	}
	// A copy that fails leaves nothing.
	to := filepath.Join(dir, "copy")
	if _, err := copyFile(dir, to, 0o644); err == nil {
		t.Fatal("copyFile of a directory: copied")
	}
	if _, err := os.Stat(to); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("copyFile that failed left %s: %v", to, err)
	}
}

// TestResealTakesPhase1sKey (the second review, 12): a Phase 2 command's
// reseal of Phase 1 (-phase1) checks Phase 1's signatures with -key, or
// with -phase1-key when Phase 1 was signed with another, or with none; a
// signed Phase 1 checked with no key is refused.
func TestResealTakesPhase1sKey(t *testing.T) {
	dir, head, _, pub, _ := twoJoined(t)
	closes, round, err := coordinator.ScheduledWith(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func(f func(uint64) ([32]byte, error)) { fetchBeacon = f }(fetchBeacon)
	fetchBeacon = func(uint64) ([32]byte, error) { return [32]byte{0xa5}, nil }
	srs := filepath.Join(t.TempDir(), "srs")
	if code, stdout, stderr := runCommand("phase1-seal", "-transcript", dir, "-head", head, "-include", head, "-drand", fmt.Sprint(round),
		"-close-at", closes.Format(time.RFC3339), "-key", pub, "-out", srs); code != 0 {
		t.Fatalf("phase1-seal: exit %d\n%s%s", code, stdout, stderr)
	}
	r1cs := cubic(t)
	// -phase1-key goes with -phase1 alone.
	if code, stdout, stderr := runCommand("verify", "-dir", t.TempDir(), "-ceremony", "x", "-srs", srs, "-srs-sha256", sha256Hex(t, srs), "-r1cs", r1cs,
		"-circuits", "Cubic", "-unsigned", "-phase1-key", pub); code != 2 || !strings.Contains(stdout+stderr, "go with -phase1") {
		t.Errorf("verify -srs-sha256 -phase1-key: exit %d, want it refused\n%s%s", code, stdout, stderr)
	}
	for _, c := range []struct {
		keys []string
		want string
	}{
		{[]string{"-key", pub}, "Resealed Phase 1"},
		{[]string{"-unsigned", "-phase1-key", pub}, "Resealed Phase 1"},
		{[]string{"-unsigned"}, "carries a signature or signing round"},
		{[]string{"-key", pub, "-phase1-unsigned"}, "carries a signature or signing round"},
		{[]string{"-key", pub, "-phase1-key", ""}, "-phase1-key:"},
	} {
		args := append([]string{"verify", "-dir", t.TempDir(), "-ceremony", "x", "-srs", srs, "-phase1", dir, "-phase1-head", head,
			"-phase1-drand", fmt.Sprint(round), "-phase1-close-at", closes.Format(time.RFC3339), "-r1cs", r1cs, "-circuits", "Cubic"}, c.keys...)
		if _, stdout, stderr := runCommand(args...); !strings.Contains(stdout+stderr, c.want) {
			t.Errorf("verify -phase1, %v: want %q\n%s%s", c.keys, c.want, stdout, stderr)
		}
	}
}

// A source build cannot learn the expected signature policy from an archive.
// Both a partial metadata loss and the loss of every signature and round must
// leave the signed default intact. A deliberately unsigned archive is usable.
func TestArchiveCannotSelectSignaturePolicy(t *testing.T) {
	dir, head, _, pub, _ := twoJoined(t)
	for _, keepRound := range []bool{true, false} {
		strip := func(b []byte) []byte {
			var e transcript.Entry
			if err := json.Unmarshal(b, &e); err != nil {
				t.Fatal(err)
			}
			e.Sig = ""
			if !keepRound {
				e.Round = 0
			}
			data, err := json.Marshal(e)
			if err != nil {
				t.Fatal(err)
			}
			return data
		}
		archive := copyPhase(t, dir, 2, map[string]func([]byte) []byte{"state-1.json": strip, "state-2.json": strip})
		full := []string{"verify", "-dir", archive, "-size", "8", "-head", head}
		seal := []string{"phase1-seal", "-transcript", archive, "-head", head, "-include", head, "-drand", "1000", "-close-at", "2023-01-01T00:00:00Z", "-out", filepath.Join(t.TempDir(), "srs")}
		for _, cmd := range [][]string{full, append(append([]string{}, full...), "-entries"), seal} {
			for _, c := range []struct {
				opts []string
				want string
			}{{nil, "give -key"}, {[]string{"-key", ""}, "give -key"}, {[]string{"-key", pub}, "NOT SIGNED"}, {[]string{"-unsigned", "-key", pub}, "either -key or -unsigned"}} {
				if code, out, errs := runCommand(append(cmd, c.opts...)...); code == 0 || !strings.Contains(out+errs, c.want) {
					t.Errorf("%s %v keepRound=%v: exit %d, want %q\n%s%s", cmd[0], c.opts, keepRound, code, c.want, out, errs)
				}
			}
			if keepRound {
				if code, out, errs := runCommand(append(cmd, "-unsigned")...); code == 0 || !strings.Contains(out+errs, "signing round") {
					t.Errorf("%s -unsigned accepted signing-round metadata: %d\n%s%s", cmd[0], code, out, errs)
				}
			}
		}
		if !keepRound {
			if code, out, errs := runCommand(append(full, "-unsigned")...); code != 0 {
				t.Errorf("explicit unsigned verification: %d\n%s%s", code, out, errs)
			}
		}
	}
}

func TestDigestFlagsRefuseBlankMembers(t *testing.T) {
	d := t.TempDir()
	h := strings.Repeat("12", 32)
	for _, cmds := range [][]string{
		{"verify", "-unsigned", "-dir", d, "-mine", h, "-mine"},
		{"verify", "-unsigned", "-dir", d, "-head"},
		{"phase1-seal", "-rehearsal", "-head", h, "-transcript", d, "-out", filepath.Join(d, "srs"), "-unverified-beacon", h, "-include"},
		{"join", "-url", "ftp://127.0.0.1:1", "-srs-sha256"},
		{"join", "-url", "ftp://127.0.0.1:1", "-mine"},
		{"contribute", "-in", d, "-out", filepath.Join(d, "next"), "-prev"},
		{"contribute", "-in", d, "-out", filepath.Join(d, "next"), "-srs-sha256"},
	} {
		for _, value := range []string{"\r", "\r\n", "\u00a0", "," + h, h + ",", h + ",\t," + h} {
			if code, out, errs := runCommand(append(cmds, value)...); code != 2 {
				t.Errorf("%v %q: exit %d, want usage error\n%s%s", cmds, value, code, out, errs)
			}
		}
	}
}

// onHeadRead simulates a coordinator starting publication between the sealer's
// initial directory check and its validation of the announced head.
type onHeadRead func()

func (f onHeadRead) Write(p []byte) (int, error) {
	f()
	return len(p), nil
}

func TestPendingPublicationRefusesDirectAndNestedSeals(t *testing.T) {
	dir, srs, _ := phase1Transcript(t)
	head := sha256Hex(t, filepath.Join(dir, "state-2"))
	mark := func() {
		if err := os.WriteFile(filepath.Join(dir, "publication-pending.json"), []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := loadChain(dir, head, onHeadRead(mark), nil, true); err == nil || !strings.Contains(err.Error(), "unresolved contribution publication") {
		t.Fatalf("publication started while reading the head: %v", err)
	}
	out := filepath.Join(t.TempDir(), "blocked")
	for _, args := range [][]string{
		{"phase1-seal", "-rehearsal", "-transcript", dir, "-head", head, "-include", head, "-unverified-beacon", strings.Repeat("a5", 32), "-out", out},
		{"verify", "-rehearsal", "-dir", t.TempDir(), "-srs", srs, "-phase1", dir, "-phase1-head", head, "-r1cs", cubic(t), "-circuits", "Cubic"},
	} {
		if code, stdout, stderr := runCommand(args...); code == 0 || !strings.Contains(stdout+stderr, "unresolved contribution publication") {
			t.Errorf("%s pending publication: exit %d\n%s%s", args[0], code, stdout, stderr)
		}
	}
	if _, err := os.Stat(out); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("blocked seal produced an SRS: %v", err)
	}
}

func TestVerifyRefusesUnusedSRSFlags(t *testing.T) {
	dir := t.TempDir()
	if code, out, errs := runCommand("phase1-new", "-size", "8", "-out", filepath.Join(dir, "state-0")); code != 0 {
		t.Fatalf("creating phase: %s%s", out, errs)
	}
	for _, opts := range [][]string{{"-srs-sha256", strings.Repeat("12", 32)}, {"-phase1-key", strings.Repeat("12", 32)}, {"-phase1-unsigned"}} {
		args := append([]string{"verify", "-unsigned", "-dir", dir}, opts...)
		if code, out, errs := runCommand(args...); code != 2 || !strings.Contains(errs, "require -srs") {
			t.Errorf("%v: exit %d\n%s%s", opts, code, out, errs)
		}
	}
}
