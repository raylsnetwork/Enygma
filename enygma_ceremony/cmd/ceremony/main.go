// Command ceremony runs Enygma's multi-party Groth16 setup (package
// enygma_ceremony/ceremony). Run with no arguments, a build made for a
// ceremony (make ceremony-dist CEREMONY_URL=…) joins that ceremony's
// coordinator and contributes: all a participant does. The coordinator runs
// the rest, and anyone can check the transcript and rerun the seals.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"enygma_ceremony/ceremony"
	"enygma_ceremony/coordinator"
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

// versionCmd prints the commit this program was built from.
func versionCmd(*flag.FlagSet) func([]string, io.Writer) error {
	return func(args []string, w io.Writer) error {
		if len(args) != 0 {
			return fmt.Errorf("%w: version takes no arguments", errUsage)
		}
		v := coordinator.Version()
		if v == "" {
			v = "unknown: no commit stamped (go run, -buildvcs=false, or outside a git clone)"
		}
		fmt.Fprintf(w, "ceremony, commit %s\n", v)
		if defaultURL != "" {
			fmt.Fprintf(w, "built for the coordinator at %s\n", defaultURL)
		}
		if defaultGitHubApp != "" {
			fmt.Fprintf(w, "built for the GitHub app %s\n", defaultGitHubApp)
		}
		if defaultSignKey != "" {
			fmt.Fprintf(w, "built for the signing key %s\n", defaultSignKey)
		}
		return nil
	}
}
