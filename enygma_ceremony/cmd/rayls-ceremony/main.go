// Command rayls-ceremony runs Enygma's multi-party Groth16 setup (package
// enygma_ceremony/ceremony). Run with no arguments, a build made for a
// ceremony (make ceremony-dist CEREMONY_URL=…) joins that ceremony's
// coordinator and contributes: all a participant does. The coordinator runs
// the rest, and anyone can check the transcript and rerun the seals.
package main

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"enygma_ceremony/ceremony"
	"enygma_ceremony/internal/durable"
	"enygma_ceremony/internal/termsafe"
	"enygma_ceremony/transcript"
)

const usage = `usage: rayls-ceremony [<command> [flags]]

participant
  (no command)                            join the ceremony this program was built for, and contribute
  join        [-url URL] [-github-app ID] [-sign-key KEY] [-srs-sha256 SHA256] [-name NAME] [-mine SHA256] [-max-bytes N]
                                          join a coordinator, contribute on your turn, upload
  contribute  -in STATE -out STATE [-transcript DIR] [-prev SHA256] [-srs-sha256 SHA256] [-max-bytes N]
                                          add your randomness to a state handed to you by hand

anyone
  verify      [(-url URL | -static URL) [-sync] | -entries] -dir DIR [-head SHA256] [-mine SHA256,...]
              [-key KEY [-drand N] [-accepted FILE] [-evidence FILE]] [-size N | -ceremony NAME]
              [-srs SRS (-srs-sha256 SHA256 | -ptau FILE) -r1cs DIR]
                                          check a phase's transcript: downloaded into DIR, or DIR as it is
  verify-keys -ceremony NAME -srs SRS -r1cs DIR -keys DIR -srs-record-sha256 SHA256 -phase2-seal-sha256 SHA256
                                          check installed keys against independently approved records
  check-evidence -key KEY FILE            check evidence verify found (EQUIVOCATION, LEFT OUT) with the key
  check       -prev STATE -next STATE     verify one contribution
  info        STATE                       describe a state file
  version                                 the commit this program was built from

coordinator
  coordinate  -dir DIR [-listen ADDR | -acme-domain HOST] …
                                          run a phase from DIR/state-0 for anyone with its address
                                          (rayls-ceremony coordinate -h)
  srs-import  -ptau FILE -out SRS         import the SRS from Hermez's powers of tau, and write its record
  phase1-new  -size N -out STATE          a rehearsal's own Phase 1, for circuits of up to N constraints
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
  phase2-seal -ceremony NAME -srs SRS (-srs-sha256 SHA256 | -ptau FILE)
              -r1cs DIR [-circuits A,B] -head SHA256 -include SHA256,... -transcript DIR [-key KEY] BEACON -keys DIR
                                          replay Phase 2 up to the announced head, apply the beacon,
                                          write the keys and their record

  BEACON is -drand ROUND -close-at TIME (the round announced, out after the close and the last
  contribution).
  An SRS is given with the sha256 announced for it (-srs-sha256), or, to verify and phase2-seal,
  with the powers of tau it was imported from (-ptau): the file is imported again, and must give
  the same SRS.
  -rehearsal, for tests and rehearsals only, takes what only a rehearsal may: an SRS imported from
  a powers of tau not Hermez's, or sealed from a Phase 1 of its own, a beacon nothing checks
  (-unverified-beacon HEX), a seal with no -include or of contributions given as files (STATE...),
  a Phase 2 served with its start unchecked, a phase closing with no drand round.
`

// defaultURL is the coordinator this program joins when run with no
// command, set when it is built for a ceremony:
//
//	go build -ldflags "-X main.defaultURL=https://ceremony.example.org" ./cmd/rayls-ceremony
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
	"srs-import":     srsImport,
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
		printError(stderr, "rayls-ceremony "+args[0], err)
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
		fmt.Fprintf(&b, "  %s\n", originOf(i))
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
	prefix := fs.String("transcript", "", "directory containing state-0 through the input state; required after the first turn of the production Phase 2")
	maxBytes := fs.Int64("max-bytes", transcript.DefaultMaxBytes, "maximum total bytes to read from the Phase 2 transcript")
	prev := fs.String("prev", "", "the sha256 the state handed to you must have, such as the latest one a copy of the transcript you checked ends at: any other is refused")
	srsPin := fs.String("srs-sha256", "", "a rehearsal's Phase 2: the sha256 of the SRS announced for it, in place of Hermez's import, which the program takes otherwise; a state that is not a Phase 2 on that SRS is refused before any randomness is drawn")
	return func(args []string, w io.Writer) error {
		if *in == "" || *out == "" || len(args) != 0 {
			return fmt.Errorf("%w: contribute takes -in and -out", errUsage)
		}
		if err := emptyGiven(fs, "prev", "srs-sha256", "transcript"); err != nil {
			return err
		}
		if *maxBytes < 1 {
			return fmt.Errorf("%w: -max-bytes must be positive", errUsage)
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
		// With none given, the SRS the program pins, as join takes it.
		if len(wantSRS) == 0 && info.Kind == ceremony.KindPhase2 && info.SRS != pinnedSRS {
			return fmt.Errorf("%s is %s, not one on the SRS of Hermez's powers of tau, of sha256 %x, that this program takes: not contributing "+
				"(a rehearsal's contributor gives its SRS with -srs-sha256)", *in, describe(info), pinnedSRS)
		}
		if len(wantSRS) == 1 {
			fmt.Fprint(w, rehearsalSRS(wantSRS[0]))
		}
		production := info.Kind == ceremony.KindPhase2 && info.SRS == pinnedSRS
		if *prefix != "" && !production {
			return fmt.Errorf("%w: -transcript checks ancestry from the pinned production Phase 2 opening", errUsage)
		}
		if len(want) == 1 && info.Hash != want[0] {
			return fmt.Errorf("%s has sha256 %x, not the %x given (-prev): not contributing", *in, info.Hash, want[0])
		}
		// Then copied where only this program writes, beside -out, and
		// contributed to there, the copy holding the sha256 described: a
		// file replaced meanwhile changes nothing. The contribution, made
		// there too, appears at -out only once every check has passed (the
		// second review, 10).
		work, err := contributionWork(filepath.Dir(*out))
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
		if production {
			if info.Index > 0 && *prefix == "" {
				return fmt.Errorf("%w: give -transcript <directory containing state-0 through state-%d> to verify this Phase 2 input before contributing", errUsage, info.Index)
			}
			fmt.Fprintf(w, "Verifying the production Phase 2 history through state %d.\n", info.Index)
			if err := transcript.CheckPhase2Prefix(*prefix, info, pinnedPhase2Start, *maxBytes); err != nil {
				return fmt.Errorf("verifying the Phase 2 input: %w", err)
			}
		}
		fmt.Fprintf(w, "%s is %s; compare with the announcement.\n%s", *in, describe(info), provenance(info))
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
		// If hard links are unavailable, copy beside -out, verify and sync
		// the copy, then rename it only if -out is still unused. A crash
		// during copying leaves the checked original and no partial -out.
		if err := link(made, *out); err != nil {
			// The original is the recovery copy if the destination volume
			// cannot publish, or power is lost during the copy.
			if syncErr := errors.Join(durable.SyncDir(work), durable.SyncDir(filepath.Dir(work))); syncErr != nil {
				fmt.Fprintf(w, "WARNING: the private work directory %s could not be synced (%v); a crash may lose the recovery copy.\n", work, syncErr)
			}
			if !errors.Is(err, os.ErrExist) {
				err = publishCopy(made, *out, r.Hash)
			}
			if err != nil {
				keep = true
				return fmt.Errorf("writing %s: %w: work file %s, expected contribution sha256 %x: verify it before handing it over; keep %s until the handoff is verified", *out, err, made, r.Hash, work)
			}
		}
		// In place: a directory that will not sync (some shares) is said,
		// and the receipt printed all the same.
		if err := syncOut(filepath.Dir(*out)); err != nil {
			keep = true
			fmt.Fprintf(w, "WARNING: %s is written, but its directory could not be synced (%v): it may not last a crash. The checked original is kept at %s; verify the handoff before removing %s.\n", *out, err, made, work)
		}
		fmt.Fprintf(w, "Wrote %s to %s\n", describe(r.Info), *out)
		fmt.Fprint(w, provenance(r.Info))
		fmt.Fprintf(w, "  on top of sha256 %x\n", r.In)
		fmt.Fprintf(w, "  your contribution sha256 %x  <- publish this yourself, where the coordinator has no say\n", r.Hash)
		fmt.Fprint(w, checkAdvice(r.Hash, r.Kind, nil))
		return nil
	}
}

// contributionWork keeps the checked original beside the output when the
// volume supports private directories, otherwise in local temporary storage.
func contributionWork(parent string) (string, error) {
	dir, err := privateTemp(parent, ".contribute-")
	if errors.Is(err, errors.ErrUnsupported) {
		return privateTemp(os.TempDir(), ".contribute-")
	}
	return dir, err
}

// publishCopy makes a complete copy beside out. Only a no-replace rename
// can make it visible at out, even on a volume that has no hard links.
func publishCopy(from, out string, want [32]byte) error {
	temp := filepath.Join(filepath.Dir(out), ".contribute-publish-"+rand.Text())
	got, err := copyFile(from, temp, 0o644)
	if err != nil {
		return err
	}
	if got != want {
		err = fmt.Errorf("the copy has sha256 %x, not the contribution's", got)
	} else if err = renameContribution(temp, out); err == nil {
		return nil
	}
	return errors.Join(err, os.Remove(temp))
}

// These operations are replaced by tests of failures at each publication step.
var (
	link               = linkContribution
	renameContribution = durable.RenameNew
	syncOut            = durable.SyncDir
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
			describe(r.Info), *out, originOf(r.Info), r.Hash, *out)
		return nil
	}
}

// srsImport writes the SRS every Phase 2 starts from, imported from a
// public powers of tau (ADR 0010), and its record beside it (<out>.json).
func srsImport(fs *flag.FlagSet) func([]string, io.Writer) error {
	hermez := ceremony.Hermez()
	ptau := fs.String("ptau", "", "the powers of tau to import: Hermez's powersOfTau28_hez_final_18.ptau, of sha256 "+hex.EncodeToString(hermez.SHA256[:]))
	out := fs.String("out", "", "where to write the SRS (must not exist; the record goes to <out>.json)")
	rehearsal := fs.Bool("rehearsal", false, "a rehearsal: import a powers of tau not Hermez's; the SRS is fit for a rehearsal only")
	return func(args []string, w io.Writer) error {
		if *ptau == "" || *out == "" || len(args) != 0 {
			return fmt.Errorf("%w: srs-import takes -ptau and -out (a rehearsal, -rehearsal: a powers of tau not Hermez's)", errUsage)
		}
		if err := mustBeNew(*out, *out+".json"); err != nil {
			return err
		}
		if err := outputDir(filepath.Dir(*out)); err != nil {
			return err
		}
		r, err := ceremony.ImportPTAU(*out, *ptau, *rehearsal)
		if err != nil {
			return err
		}
		if err := durable.SyncDir(filepath.Dir(*out)); err != nil { // the SRS's name, as well as its bytes
			return fmt.Errorf("the SRS is in place, but: %w (remove it before importing again)", err)
		}
		// The record, like the SRS, is the same on every import of a file
		// by one build (sealed_by names it): a rehearsal's whenever the file
		// is not Hermez's.
		record := sealRecord{Kind: "srs", SRS: hex.EncodeToString(r.Hash[:]), Import: importOf(*r.Origin.Import), Rehearsal: r.Origin.Rehearsal()}
		if err := writeRecord(*out+".json", record); errors.Is(err, errRecordUnsynced) {
			return fmt.Errorf("%w (remove the import's outputs before importing again)", err)
		} else if err != nil {
			return err
		}
		fmt.Fprintf(w, "Wrote %s to %s\n  %s\n  sha256 %x: announce it, for every Phase 2 to start from\n  and its record to %s.json\n",
			describe(r.Info), *out, originOf(r.Info), r.Hash, *out)
		return nil
	}
}

// phase2New writes the start of a protocol's Phase 2.
func phase2New(fs *flag.FlagSet) func([]string, io.Writer) error {
	name := fs.String("ceremony", "", "the Phase 2's name, as announced: enygma for retail and institutional payments' circuits (ADR 0011)")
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

// writeKeyRecord persists the staging bundle's last file before it can be published.
var writeKeyRecord = writeRecord

// phase2Seal replays a protocol's Phase 2 and writes its keys, and a record
// of what it sealed (ceremony-seal.json in the keys directory).
func phase2Seal(fs *flag.FlagSet) func([]string, io.Writer) error {
	name := fs.String("ceremony", "", "the ceremony's name, as phase2-new was given it")
	srsIn := srsFlags(fs, true)
	r1cs, circuitsIn := circuitsFlags(fs)
	chain := chainFlags(fs, srsIn.rehearsal)
	beacon := beaconFlags(fs, srsIn.rehearsal)
	keys := fs.String("keys", "", "a new directory to write the keys into, at their manifest paths or as <Name>PK.key and <Name>VK.key, "+
		"with their record: they appear in it together")
	return func(args []string, w io.Writer) (err error) {
		if *name == "" || !srsIn.given() || *r1cs == "" || *keys == "" {
			return fmt.Errorf("%w: phase2-seal takes -ceremony, -srs with -srs-sha256 (or -ptau), -r1cs, "+
				"-transcript, -head, -include, the beacon (-drand with -close-at) and -keys (a rehearsal, -rehearsal: the contributions as files, no -include, "+
				"-unverified-beacon)", errUsage)
		}
		if err := emptyGiven(fs, "head", "include", "srs-sha256", "ptau", "close-at"); err != nil {
			return err
		}
		if err := beacon.usage(); err != nil {
			return err
		}
		if err := srsIn.checkFlags(fs); err != nil {
			return err
		}
		// Before -ptau's import, and the replay.
		if _, _, _, err := chain.usage(args); err != nil {
			return err
		}
		circuits, err := circuitsIn(w)
		if err != nil {
			return err
		}
		// Every output, before the SRS (-ptau imports it again) and the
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
		// Before reading the SRS, which -ptau imports again, and the
		// replay; the SRS is checked before the chain or the beacon, so a
		// wrong one is refused before either is fetched. The chain's own
		// checks (its signatures, -include among its files) come after the
		// SRS; its flags were checked above.
		parent := filepath.Dir(keysPath)
		if err := outputDir(parent); err != nil {
			return err
		}
		// The keys and their record are written into a new directory
		// beside -keys, made now, before the hours below, and it renamed to
		// -keys once whole: a deployment, or a crash, sees every key with
		// its record, or none (audit I8, I19; the remediation review, other
		// table).
		partial, err := privateTemp(parent, "."+filepath.Base(keysPath)+".partial-")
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
		// The SRS's sha256 and origin are those of the bytes the seal read:
		// it refuses any file but the one pinned.
		record := sealRecord{Kind: "keys", Ceremony: *name, Head: c.head, Contributions: len(c.paths), Beacon: rec, Included: c.included(), Rehearsal: *srsIn.rehearsal,
			SRS: hex.EncodeToString(srs.SHA256[:])}
		if phase1 := sealed.Origin.Phase1; phase1 != nil {
			record.Phase1 = &phase1Record{
				Head: hex.EncodeToString(phase1.Head[:]), Contributions: phase1.Contributions,
				DrandRound: phase1.Beacon.DrandRound, CloseAt: phase1.Beacon.CloseAt, Unverified: phase1.Beacon.DrandRound == 0,
			}
		}
		if imported := sealed.Origin.Import; imported != nil {
			record.Import = importOf(*imported)
		}
		// The record is made from what the seal read and wrote, in hand,
		// not from reading the keys back after they are in place (audit I8).
		for i, ci := range circuits {
			k := sealed.Keys[i]
			record.Circuits = append(record.Circuits, circuitRecord{Name: ci.Name, Protocol: ci.Protocol, PK: ci.PK, VK: ci.VK,
				R1CS: hex.EncodeToString(k.R1CS[:]), PKHash: hex.EncodeToString(k.PK[:]), VKHash: hex.EncodeToString(k.VK[:])})
		}
		// Each protocol's folder holds the record too, so it is what that
		// protocol's server installs, keys and record (ADR 0011): written
		// before the one at the root, which marks the seal done.
		var copies error
		for _, p := range protocolsOf(circuits) {
			err := writeRecord(filepath.Join(partial, p, phase2SealFile), record)
			if err != nil && !errors.Is(err, errRecordInPlace) {
				return discarded(errors.Join(sealErr, err))
			}
			copies = errors.Join(copies, err)
		}
		rerr := writeKeyRecord(filepath.Join(partial, phase2SealFile), record)
		if rerr != nil && !errors.Is(rerr, errRecordInPlace) {
			return discarded(errors.Join(sealErr, copies, rerr))
		}
		rerr = errors.Join(copies, rerr)
		// The seal is complete: kept from here on, for the operator to move
		// into place should anything below fail.
		kept = true
		// A failed sync can leave a record that is visible now but absent
		// after restart. Keep the complete working copy private in that case.
		if err := errors.Join(sealErr, rerr); err != nil {
			return fmt.Errorf("the seal is complete in %s but remains private: %w: check the retained keys and record, and ensure they are durably stored before making them readable", partial, err)
		}
		// The record is durable. A service account may read all keys now.
		if err := publishTree(partial); err != nil {
			return fmt.Errorf("the seal is complete in %s, but could not be made readable by all (%w): grant read and directory traversal as described in the README, then move it to -keys whole, with nothing at -keys then", partial, err)
		}
		const move = "check it (and delete any file the error names as left over), then move it to -keys whole, with nothing at -keys then"
		// A failed directory rename leaves the complete bundle for recovery.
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
		if i.Origin.Import != nil {
			return fmt.Sprintf("the SRS for circuits of up to %d constraints, imported", i.N)
		}
		return fmt.Sprintf("the SRS for circuits of up to %d constraints, sealed from %d contributions", i.N, i.Index)
	}
	return i.Kind.String()
}
