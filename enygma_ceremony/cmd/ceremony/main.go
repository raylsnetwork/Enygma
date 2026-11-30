// Command ceremony runs Enygma's multi-party Groth16 setup (package
// enygma_ceremony/ceremony). Run with no arguments, a build made for a
// ceremony (make ceremony-dist CEREMONY_URL=…) joins that ceremony's
// coordinator and contributes: all a participant does. The coordinator runs
// the rest, and anyone can check the transcript and rerun the seals.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"enygma_ceremony/ceremony"
	"enygma_ceremony/internal/durable"
	"enygma_ceremony/internal/termsafe"
)

const usage = `usage: ceremony [<command> [flags]]

participant
  (no command)                            join the ceremony this program was built for, and contribute
  join        [-url URL] [-github-app ID] [-sign-key KEY] [-srs-sha256 SHA256] [-name NAME] [-mine SHA256]
                                          join a coordinator, contribute on your turn, upload
  contribute  -in STATE -out STATE [-prev SHA256] [-srs-sha256 SHA256]
                                          add your randomness to a state handed to you by hand

anyone
  verify      [(-url URL | -static URL) [-sync] | -entries] -dir DIR [-head SHA256] [-mine SHA256,...]
              [-key KEY [-drand N] [-accepted FILE] [-evidence FILE]] [-size N | -ceremony NAME]
              [-srs SRS (-srs-sha256 SHA256 | -phase1 DIR -phase1-head SHA256 -phase1-drand R -phase1-close-at TIME) -r1cs DIR]
                                          check a phase's transcript: downloaded into DIR, or DIR as it is
  verify-keys -ceremony NAME -srs SRS -r1cs DIR -keys DIR -phase1-seal-sha256 SHA256 -phase2-seal-sha256 SHA256
                                          check installed keys against independently approved seals
  check-evidence -key KEY FILE            check evidence verify found (EQUIVOCATION, LEFT OUT) with the key
  check       -prev STATE -next STATE     verify one contribution
  info        STATE                       describe a state file
  version                                 the commit this program was built from

coordinator
  coordinate  -dir DIR [-listen ADDR | -acme-domain HOST] …
                                          run a phase from DIR/state-0 for anyone with its address
                                          (ceremony coordinate -h)
  phase1-new  -size N -out STATE          start Phase 1 for circuits of up to N constraints
  phase2-new  -ceremony NAME -srs SRS -srs-sha256 SHA256 -r1cs DIR [-circuits A,B] -out STATE
                                          start Phase 2 for DIR's circuits (keys.json, or -circuits),
                                          from the SRS announced
  append      -dir DIR -in STATE -name NAME [-sign-key FILE]
                                          add a lined-up contributor's contribution, made by hand on
                                          the latest state, to a phase no coordinator is serving
  signing-key -out FILE                   make the key the coordinator signs acceptances with
  beacon      -close-at TIME [-turn D] | -round N | -when N
                                          the drand round to announce for a close, round N's beacon, or when N comes out
  phase1-seal -head SHA256 -include SHA256,... -transcript DIR [-key KEY] BEACON -out SRS
                                          replay Phase 1 up to the announced head, apply the beacon,
                                          write the SRS and its record
  phase2-seal -ceremony NAME -srs SRS (-srs-sha256 SHA256 | -phase1 DIR -phase1-head SHA256 -phase1-drand R -phase1-close-at TIME)
              -r1cs DIR [-circuits A,B] -head SHA256 -include SHA256,... -transcript DIR [-key KEY] BEACON -keys DIR
                                          replay Phase 2 up to the announced head, apply the beacon,
                                          write the keys and their record

  BEACON is -drand ROUND -close-at TIME (the round announced, out after the close and the last
  contribution).
  An SRS is given with the sha256 announced for it (-srs-sha256), or, to verify and phase2-seal,
  with the Phase 1 transcript it is the seal of (-phase1) and that Phase 1's announced head, round
  and close (-phase1-head, -phase1-drand, -phase1-close-at): the transcript is resealed.
  -rehearsal, for tests and rehearsals only, takes what only a rehearsal may: an SRS or a beacon
  nothing checks (-unverified-beacon HEX), a seal with no -include or of contributions given as
  files (STATE...), a Phase 2 served with its start unchecked, a phase closing with no drand round.
`

// defaultURL is the coordinator this program joins when run with no
// command, set when it is built for a ceremony:
//
//	go build -ldflags "-X main.defaultURL=https://ceremony.example.org" ./cmd/ceremony
var defaultURL string

// defaultGitHubApp is the client ID of the ceremony's GitHub OAuth app, set
// as defaultURL is (-X main.defaultGitHubApp=...): a coordinator whose GitHub
// phase names another app is refused before anything is asked of GitHub
// (audit M4).
var defaultGitHubApp string

func main() {
	disableCoreDumps()
	if isChild() {
		os.Exit(runChild(os.Stdin, os.Stdout, os.Stderr)) // stdout carries the contribution, and stderr JSON, to the parent
	}
	// Everything a command prints goes through termsafe's writer: text a
	// coordinator, a transcript's host or a state chose may reach any line,
	// and none of it may act on the terminal (audit M1 to M3).
	os.Exit(run(os.Args[1:], termsafe.NewWriter(os.Stdout), termsafe.NewWriter(os.Stderr)))
}

// errUsage marks an error in how a command was called, not in what it did.
var errUsage = errors.New("usage")

// command declares a command's flags on fs and returns its body, which takes
// the arguments left after the flags.
type command func(fs *flag.FlagSet) func(args []string, out io.Writer) error

// commands are the commands by name.
var commands = map[string]command{
	"join":           join,
	"verify":         verify,
	"version":        versionCmd,
	"coordinate":     coordinate,
	"beacon":         beacon,
	"contribute":     contribute,
	"phase1-new":     phase1New,
	"check":          check,
	"phase1-seal":    phase1Seal,
	"phase2-new":     phase2New,
	"phase2-seal":    phase2Seal,
	"info":           info,
	"verify-keys":    verifyKeys,
	"check-evidence": checkEvidence,
	"append":         appendCmd,
	"signing-key":    signingKey,
}

// run executes one command and returns its exit code: 0 done, 1 failed, 2 called wrongly.
func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		if defaultURL == "" {
			fmt.Fprint(stderr, usage)
			return 2
		}
		return joinDefault(stdout, stderr)
	}
	cmd, ok := commands[args[0]]
	if !ok {
		fmt.Fprintf(stderr, "unknown command %q\n\n%s", args[0], usage)
		return 2
	}
	fs := flag.NewFlagSet(args[0], flag.ContinueOnError)
	fs.SetOutput(stderr)
	body := cmd(fs)
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}
	if err := body(fs.Args(), stdout); err != nil {
		printError(stderr, "ceremony "+args[0], err)
		if errors.Is(err, errUsage) {
			fs.Usage()
			return 2
		}
		return 1
	}
	return 0
}

// printError prints a command's error on w, after what: as one line, and
// not an endless one, since an error can carry a server's words, which must
// not start a line that looks like this program's (audit M1).
func printError(w io.Writer, what string, err error) {
	fmt.Fprintf(w, "%s: %s\n", what, termsafe.Short(err.Error(), 1000))
}

// provenance says, a line each, what a Phase 2 state builds on (the SRS and
// each circuit's constraint system), or what an SRS was sealed from, for
// comparing with the announcement (audit H1); nothing for a Phase 1.
func provenance(i ceremony.Info) string {
	var b strings.Builder
	switch i.Kind {
	case ceremony.KindPhase2:
		fmt.Fprintf(&b, "  on the SRS of sha256 %x\n", i.SRS)
		b.WriteString(ceremony.Circuits(i, 0))
	case ceremony.KindSRS:
		fmt.Fprintf(&b, "  %s\n", sealedFrom(*i.Phase1))
	}
	return b.String()
}

// contributeByHand contributes to the file at in, writing out:
// ceremony.Contribute, but for a test that replaces in as it is read.
var contributeByHand = ceremony.Contribute

// contribute adds this machine's randomness to a state handed over by hand.
func contribute(fs *flag.FlagSet) func([]string, io.Writer) error {
	in := fs.String("in", "", "the latest state, as the coordinator hands it to you")
	out := fs.String("out", "", "where to write your contribution (must not exist)")
	prev := fs.String("prev", "", "the sha256 the state handed to you must have, such as the latest one a copy of the transcript you checked ends at: any other is refused")
	srsPin := fs.String("srs-sha256", "", "a Phase 2: the sha256 of the SRS announced for it; a state that is not a Phase 2 on that SRS is refused before any randomness is drawn")
	return func(args []string, w io.Writer) error {
		if *in == "" || *out == "" || len(args) != 0 {
			return fmt.Errorf("%w: contribute takes -in and -out", errUsage)
		}
		if err := emptyGiven(fs, "prev", "srs-sha256"); err != nil {
			return err
		}
		want, err := sha256List(*prev)
		if err != nil || len(want) > 1 {
			return fmt.Errorf("%w: -prev is one sha256", errUsage)
		}
		wantSRS, err := sha256List(*srsPin)
		if err != nil || len(wantSRS) > 1 {
			return fmt.Errorf("%w: -srs-sha256 is one sha256", errUsage)
		}
		if err := mustBeNew(*out); err != nil {
			return err
		}
		// What the state is, before the minutes a contribution takes, to
		// compare with the announcement (audit H1), and refused on its pins
		// at once, before anything is copied.
		f, err := os.Open(*in)
		if err != nil {
			return err
		}
		st, err := f.Stat()
		var info ceremony.Info
		if err == nil {
			info, err = ceremony.Describe(f, st.Size())
		}
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return fmt.Errorf("%s: %w", *in, err)
		}
		if len(wantSRS) == 1 && (info.Kind != ceremony.KindPhase2 || info.SRS != wantSRS[0]) {
			return fmt.Errorf("%s is %s, not a Phase 2 on the SRS of sha256 %x given (-srs-sha256): not contributing", *in, describe(info), wantSRS[0])
		}
		fmt.Fprintf(w, "%s is %s; compare with the announcement.\n%s", *in, describe(info), provenance(info))
		if len(want) == 1 && info.Hash != want[0] {
			return fmt.Errorf("%s has sha256 %x, not the %x given (-prev): not contributing", *in, info.Hash, want[0])
		}
		// Then copied where only this program writes, beside -out, and
		// contributed to there, the copy holding the sha256 described: a
		// file replaced meanwhile changes nothing. The contribution, made
		// there too, appears at -out only once every check has passed (the
		// second review, 10).
		work, err := os.MkdirTemp(filepath.Dir(*out), ".contribute-")
		if err != nil {
			return err
		}
		keep := false // a contribution checked that could not be put at -out: kept, and said where
		defer func() {
			if !keep {
				_ = os.RemoveAll(work) // the copy, and a contribution not published
			}
		}()
		state, made := filepath.Join(work, "in"), filepath.Join(work, "out")
		copied, err := copyFile(*in, state, 0o600)
		if err != nil {
			return fmt.Errorf("%s: %w", *in, err)
		}
		if copied != info.Hash {
			return fmt.Errorf("%s changed after it was described: it had sha256 %x as described, and %x copied: not contributing", *in, info.Hash, copied)
		}
		fmt.Fprintln(w, "Contributing. Your randomness comes from this machine's operating system and is gone when this exits.")
		r, err := contributeByHand(state, made)
		if err != nil {
			return err
		}
		// The input's sha256 is that of the bytes contributed to (audit M3):
		// a decoy handed over by hand is found here, not after the fact.
		if len(want) == 1 && r.In != want[0] {
			return fmt.Errorf("%s has sha256 %x, not the %x given (-prev): nothing to publish", *in, r.In, want[0])
		}
		// And they are the bytes described above, and checked against
		// -srs-sha256: the copy changed meanwhile is found here.
		if r.In != info.Hash {
			return fmt.Errorf("%s changed while it was contributed to: it had sha256 %x as described, and %x contributed to: nothing to publish",
				*in, info.Hash, r.In)
		}
		// Published at -out, which must still be new, only now: linked, or,
		// on a filesystem with no links (exFAT, FAT, many shares), copied
		// to a new file there. One that cannot be put there is kept, and
		// said where (the second review, 10).
		kept := func(why error) error {
			keep = true
			return fmt.Errorf("%w: your contribution, checked, is %s, sha256 %x: put it at -out yourself, then remove %s", why, made, r.Hash, work)
		}
		if err := link(made, *out); err != nil {
			if errors.Is(err, os.ErrExist) {
				return kept(fmt.Errorf("writing %s: %w", *out, err))
			}
			copied, cerr := copyFile(made, *out, 0o644)
			if cerr == nil && copied != r.Hash {
				cerr = errors.Join(fmt.Errorf("the copy has sha256 %x, not the contribution's", copied), os.Remove(*out))
			}
			if cerr != nil {
				return kept(fmt.Errorf("writing %s: %v, %w", *out, err, cerr))
			}
		}
		// In place: a directory that will not sync (some shares) is said,
		// and the receipt printed all the same.
		if err := syncOut(filepath.Dir(*out)); err != nil {
			fmt.Fprintf(w, "WARNING: %s is written, but its directory could not be synced (%v): it may not last a crash; check it is there before handing it over.\n", *out, err)
		}
		fmt.Fprintf(w, "Wrote %s to %s\n", describe(r.Info), *out)
		fmt.Fprint(w, provenance(r.Info))
		fmt.Fprintf(w, "  on top of sha256 %x\n", r.In)
		fmt.Fprintf(w, "  your contribution sha256 %x  <- publish this yourself, where the coordinator has no say\n", r.Hash)
		fmt.Fprint(w, checkAdvice(r.Hash, r.Kind))
		return nil
	}
}

// publishTree makes the directory dir, and every directory and file
// under it, readable by all: directories 0755, files 0644, each synced, so
// a crash after the rename that publishes it leaves no mode undone. A link
// in it is refused, not followed: a seal writes none, and a chmod through
// one would reach outside the tree.
func publishTree(dir string) error {
	return filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type()&fs.ModeSymlink != 0 {
			return fmt.Errorf("%s is a link, which no seal writes", path)
		}
		mode := os.FileMode(0o644)
		if d.IsDir() {
			mode = 0o755
		}
		if err := os.Chmod(path, mode); err != nil {
			return err
		}
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		return errors.Join(f.Sync(), f.Close())
	})
}

// link is os.Link, and syncOut durable.SyncDir: a test of a filesystem
// with no links, or whose directories do not sync, sets them.
var (
	link    = os.Link
	syncOut = durable.SyncDir
)

// copyFile copies the file at from to a new file at to, of mode perm,
// synced, and returns the sha256 of what it copied. A copy that fails is
// removed: no part of it is left at to.
func copyFile(from, to string, perm os.FileMode) ([32]byte, error) {
	src, err := os.Open(from)
	if err != nil {
		return [32]byte{}, err
	}
	defer src.Close()
	dst, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return [32]byte{}, err
	}
	h := sha256.New()
	_, err = io.Copy(io.MultiWriter(dst, h), src)
	if err == nil && perm&0o044 == 0o044 {
		err = durable.Readable(dst) // perm, whatever the umask (audit I19)
	}
	if err == nil {
		err = dst.Sync()
	}
	if err = errors.Join(err, dst.Close()); err != nil {
		return [32]byte{}, errors.Join(err, os.Remove(to))
	}
	var sum [32]byte
	copy(sum[:], h.Sum(nil))
	return sum, nil
}

// phase1New writes the start of Phase 1.
func phase1New(fs *flag.FlagSet) func([]string, io.Writer) error {
	size := fs.Uint64("size", 0, "domain size: a power of two from 2 to 2^28 (268435456), at least the largest circuit's constraint count")
	out := fs.String("out", "", "where to write the start (must not exist)")
	return func(args []string, w io.Writer) error {
		if *size == 0 || *out == "" || len(args) != 0 {
			return fmt.Errorf("%w: phase1-new takes -size and -out", errUsage)
		}
		if err := durable.MkdirAll(filepath.Dir(*out)); err != nil { // p1/state-0, with p1 not made yet (audit I19)
			return err
		}
		r, err := ceremony.NewPhase1(*out, *size)
		if err != nil {
			return err
		}
		if err := durable.SyncDir(filepath.Dir(*out)); err != nil { // the start announced keeps its name
			return err
		}
		fmt.Fprintf(w, "Wrote %s to %s\n  sha256 %x\n", describe(r.Info), *out, r.Hash)
		return nil
	}
}

// check verifies one contribution.
func check(fs *flag.FlagSet) func([]string, io.Writer) error {
	prev := fs.String("prev", "", "the state contributed to")
	next := fs.String("next", "", "the contribution")
	return func(args []string, w io.Writer) error {
		if *prev == "" || *next == "" || len(args) != 0 {
			return fmt.Errorf("%w: check takes -prev and -next", errUsage)
		}
		if err := ceremony.Check(*prev, *next); err != nil {
			return err
		}
		// One step, not a transcript: prev itself, and how it was reached, are
		// not checked here (audit R-034); verify checks a phase from its start.
		fmt.Fprintf(w, "OK: %s is a valid step from %s (%s itself not checked: verify checks a whole phase)\n", *next, *prev, *prev)
		return nil
	}
}

// phase1Seal replays Phase 1 and writes the SRS, and beside it a record of
// what it sealed (<out>.json).
func phase1Seal(fs *flag.FlagSet) func([]string, io.Writer) error {
	rehearsal := fs.Bool("rehearsal", false, "a rehearsal: take a beacon nothing checks (-unverified-beacon), no -include, or the contributions as files; the SRS is fit for a rehearsal only")
	chain := chainFlags(fs, rehearsal)
	beacon := beaconFlags(fs, rehearsal)
	out := fs.String("out", "", "where to write the SRS (must not exist; the record goes to <out>.json)")
	return func(args []string, w io.Writer) error {
		if *out == "" {
			return fmt.Errorf("%w: phase1-seal takes -transcript, -head, -include, the beacon (-drand with -close-at) and -out "+
				"(a rehearsal, -rehearsal: the contributions as files, no -include, -unverified-beacon)", errUsage)
		}
		if err := emptyGiven(fs, "head", "include", "close-at"); err != nil {
			return err
		}
		if err := beacon.usage(); err != nil {
			return err
		}
		if _, _, _, err := chain.usage(args); err != nil {
			return err
		}
		if err := mustBeNew(*out, *out+".json"); err != nil { // before the hours a seal can take (audit I8)
			return err
		}
		c, err := chain.read(args, w)
		if err != nil {
			return err
		}
		b, rec, err := beacon.read(w, c)
		if err != nil {
			return err
		}
		if err := outputDir(filepath.Dir(*out)); err != nil { // after the chain and the beacon are checked, before the replay
			return err
		}
		r, err := ceremony.SealPhase1(*out, b, c.sealed())
		if err != nil {
			return err
		}
		if err := durable.SyncDir(filepath.Dir(*out)); err != nil { // the SRS's name, as well as its bytes
			return fmt.Errorf("the SRS is in place, but: %w (remove it before sealing again)", err)
		}
		record := sealRecord{Kind: "srs", Head: c.head, Contributions: len(c.paths), Beacon: rec, SRS: hex.EncodeToString(r.Hash[:]), Included: c.included(), Rehearsal: *rehearsal}
		if err := writeRecord(*out+".json", record); errors.Is(err, errRecordUnsynced) {
			return fmt.Errorf("%w (remove the seal's outputs before sealing again)", err)
		} else if err != nil {
			return err
		}
		fmt.Fprintf(w, "Wrote %s to %s\n  %s\n  sha256 %x: announce it, for every Phase 2 to start from\n  and its record to %s.json\n",
			describe(r.Info), *out, sealedFrom(*r.Phase1), r.Hash, *out)
		return nil
	}
}

// phase2New writes the start of a protocol's Phase 2.
func phase2New(fs *flag.FlagSet) func([]string, io.Writer) error {
	name := fs.String("ceremony", "", "the ceremony's name, e.g. enygma_retail_payments")
	srsIn := srsFlags(fs, false)
	r1cs, circuitsIn := circuitsFlags(fs)
	out := fs.String("out", "", "where to write the start (must not exist)")
	return func(args []string, w io.Writer) error {
		if *name == "" || !srsIn.given() || *r1cs == "" || *out == "" || len(args) != 0 {
			return fmt.Errorf("%w: phase2-new takes -ceremony, -srs with -srs-sha256, -r1cs and -out", errUsage)
		}
		circuits, err := circuitsIn(w)
		if err != nil {
			return err
		}
		srs, _, err := srsIn.read(w)
		if err != nil {
			return err
		}
		if err := durable.MkdirAll(filepath.Dir(*out)); err != nil {
			return err
		}
		r, err := ceremony.NewPhase2(*out, *name, srs, circuits)
		if err != nil {
			return err
		}
		if err := durable.SyncDir(filepath.Dir(*out)); err != nil {
			return err
		}
		fmt.Fprintf(w, "Wrote %s to %s\n  sha256 %x: announce it, with the SRS's and each circuit's\n", describe(r.Info), *out, r.Hash)
		return nil
	}
}

// renameKeys renames phase2-seal's complete seal to -keys: os.Rename, but
// for a test that makes it fail.
var renameKeys = os.Rename

// phase2Seal replays a protocol's Phase 2 and writes its keys, and a record
// of what it sealed (ceremony-seal.json in the keys directory).
func phase2Seal(fs *flag.FlagSet) func([]string, io.Writer) error {
	name := fs.String("ceremony", "", "the ceremony's name, as phase2-new was given it")
	srsIn := srsFlags(fs, true)
	r1cs, circuitsIn := circuitsFlags(fs)
	chain := chainFlags(fs, srsIn.rehearsal)
	srsIn.keyIn = chain.keyIn // -phase1's reseal checks Phase 1's signatures with -key, as the seal does Phase 2's
	beacon := beaconFlags(fs, srsIn.rehearsal)
	keys := fs.String("keys", "", "a new directory to write the keys into, at their manifest paths or as <Name>PK.key and <Name>VK.key, "+
		"with their record: they appear in it together")
	return func(args []string, w io.Writer) (err error) {
		if *name == "" || !srsIn.given() || *r1cs == "" || *keys == "" {
			return fmt.Errorf("%w: phase2-seal takes -ceremony, -srs with -srs-sha256 (or -phase1 with -phase1-head, -phase1-drand and -phase1-close-at), -r1cs, "+
				"-transcript, -head, -include, the beacon (-drand with -close-at) and -keys (a rehearsal, -rehearsal: the contributions as files, no -include, "+
				"-unverified-beacon)", errUsage)
		}
		if err := emptyGiven(fs, "head", "include", "srs-sha256", "phase1-head", "close-at", "phase1-close-at"); err != nil {
			return err
		}
		if err := beacon.usage(); err != nil {
			return err
		}
		// Before -phase1's reseal of Phase 1, which can take hours.
		if _, _, _, err := chain.usage(args); err != nil {
			return err
		}
		circuits, err := circuitsIn(w)
		if err != nil {
			return err
		}
		// Every output, before the SRS (-phase1 reseals Phase 1) and the
		// replay (audit I8): -keys a new directory, and no two outputs
		// landing on one another.
		if err := keysCollide(circuits); err != nil {
			return err
		}
		// -keys as one path for everything below, the directory above it
		// included: a link before a ".." would otherwise put them apart.
		keysPath := filepath.Clean(*keys)
		if err := mustBeNew(keysPath); err != nil {
			return fmt.Errorf("-keys is a new directory, which the keys and their record appear in together: %w", err)
		}
		// Before reading the SRS, which with -phase1 reseals Phase 1, and
		// the replay; the SRS is checked before the chain or the beacon, so
		// a wrong one is refused before either is fetched. The chain's own
		// checks (its signatures, -include among its files) come after the
		// SRS, and so after a -phase1 reseal; its flags were checked above.
		parent := filepath.Dir(keysPath)
		if err := outputDir(parent); err != nil {
			return err
		}
		// The keys and their record are written into a new directory
		// beside -keys, made now, before the hours below, and it renamed to
		// -keys once whole: a deployment, or a crash, sees every key with
		// its record, or none (audit I8, I19; the remediation review, other
		// table).
		partial, err := os.MkdirTemp(parent, "."+filepath.Base(keysPath)+".partial-")
		if err != nil {
			return err
		}
		// Removed, whole, on any failure before the seal is complete:
		// nothing was put in -keys, whatever the error says of the
		// directory it was written in. A complete seal is kept.
		kept := false
		defer func() {
			if !kept {
				if rerr := os.RemoveAll(partial); rerr != nil {
					err = errors.Join(err, fmt.Errorf("removing %s, an unfinished seal: %w (delete it)", partial, rerr))
				}
			}
		}()
		discarded := func(err error) error {
			return fmt.Errorf("nothing was put in -keys: the seal, written beside it, is not complete (%w)", err)
		}
		// Readable by the operator alone while it is written: a mirror of
		// the directory above sees no key without its record (the second
		// review, 16). Published whole, below, once the record is in it.
		// Its name in the directory above on disk now, before the hours
		// below: a complete seal kept in it (should its rename fail) lasts.
		if err := durable.SyncDir(parent); err != nil {
			return discarded(err)
		}
		srs, _, err := srsIn.read(w)
		if err != nil {
			return err
		}
		c, err := chain.read(args, w)
		if err != nil {
			return err
		}
		b, rec, err := beacon.read(w, c)
		if err != nil {
			return err
		}
		// SealPhase2 returns the keys it sealed with what failed after every
		// one was in place (a sync, a name to remove): the seal is then
		// complete once its record is, and kept, not removed.
		sealed, sealErr := ceremony.SealPhase2(partial, *name, srs, circuits, b.Value, c.sealed())
		if sealErr != nil && len(sealed.Keys) != len(circuits) {
			return discarded(sealErr)
		}
		phase1 := sealed.Phase1
		// The SRS's sha256 and provenance are those of the bytes the seal
		// read: it refuses any file but the one pinned.
		record := sealRecord{Kind: "keys", Ceremony: *name, Head: c.head, Contributions: len(c.paths), Beacon: rec, Included: c.included(), Rehearsal: *srsIn.rehearsal,
			SRS: hex.EncodeToString(srs.SHA256[:]), Phase1: &phase1Record{
				Head: hex.EncodeToString(phase1.Head[:]), Contributions: phase1.Contributions,
				DrandRound: phase1.Beacon.DrandRound, CloseAt: phase1.Beacon.CloseAt, Unverified: phase1.Beacon.DrandRound == 0,
			}}
		// The record is made from what the seal read and wrote, in hand,
		// not from reading the keys back after they are in place (audit I8).
		for i, ci := range circuits {
			k := sealed.Keys[i]
			record.Circuits = append(record.Circuits, circuitRecord{Name: ci.Name, PK: ci.PK, VK: ci.VK,
				R1CS: hex.EncodeToString(k.R1CS[:]), PKHash: hex.EncodeToString(k.PK[:]), VKHash: hex.EncodeToString(k.VK[:])})
		}
		rerr := writeRecord(filepath.Join(partial, phase2SealFile), record)
		if rerr != nil && !errors.Is(rerr, errRecordInPlace) {
			return discarded(errors.Join(sealErr, rerr))
		}
		// The seal is complete: kept from here on, for the operator to move
		// into place should anything below fail.
		kept = true
		// Readable by all now, whatever the umask made of its directories:
		// a service account reads the keys through every one of them.
		if err := publishTree(partial); err != nil {
			return fmt.Errorf("the seal is complete in %s, but could not be made readable by all (%w): make its directories 0755 and its "+
				"files 0644, then move it to -keys whole, with nothing at -keys then", partial, errors.Join(err, sealErr, rerr))
		}
		const move = "check it (and delete any file the error names as left over), then move it to -keys whole, with nothing at -keys then"
		if err := errors.Join(sealErr, rerr); err != nil {
			return fmt.Errorf("the seal is complete in %s, but: %w: %s", partial, err, move)
		}
		// A rename refuses a directory there with anything in it (one made
		// meanwhile), and fails on a file held open on Windows.
		if err := renameKeys(partial, keysPath); err != nil {
			return fmt.Errorf("the seal is complete in %s, but could not be renamed to -keys (%w): %s", partial, err, move)
		}
		if err := durable.SyncDir(parent); err != nil {
			return fmt.Errorf("the seal is complete in %s, but its name in the directory above may not be on disk yet: %w "+
				"(sync, then check it is there)", keysPath, err)
		}
		fmt.Fprintf(w, "Wrote, from %d contributions, into %s, together:\n", len(c.paths), keysPath)
		for _, ci := range circuits {
			fmt.Fprintf(w, "  %-24s %s  %s\n", ci.Name, ci.PK, ci.VK)
		}
		fmt.Fprintf(w, "and their record, %s.\n", filepath.Join(keysPath, phase2SealFile))
		if !*srsIn.rehearsal {
			fmt.Fprintln(w, "Before deploying them, check them with verify-keys against both seals' approved records.")
		}
		return nil
	}
}

// info describes a state file.
func info(fs *flag.FlagSet) func([]string, io.Writer) error {
	return func(args []string, w io.Writer) error {
		if len(args) != 1 {
			return fmt.Errorf("%w: info takes one state file", errUsage)
		}
		i, err := ceremony.Inspect(args[0])
		if err != nil {
			return err
		}
		fmt.Fprintf(w, "%s\n  sha256 %x\n", describe(i), i.Hash)
		fmt.Fprint(w, provenance(i))
		return nil
	}
}

// describe says in a line what a state file holds. A Phase 2's names come
// from the file, which a coordinator may have made: decoding refuses any
// but plain ones, which no terminal acts on (audit M3).
func describe(i ceremony.Info) string {
	switch i.Kind {
	case ceremony.KindPhase1:
		return fmt.Sprintf("Phase 1 for circuits of up to %d constraints, after %d contributions", i.N, i.Index)
	case ceremony.KindPhase2:
		return fmt.Sprintf("%s Phase 2 (%s), after %d contributions", i.Ceremony, strings.Join(i.Circuits, ", "), i.Index)
	case ceremony.KindSRS:
		return fmt.Sprintf("the SRS for circuits of up to %d constraints, sealed from %d contributions", i.N, i.Index)
	}
	return i.Kind.String()
}
