package main

import (
	"bufio"
	"cmp"
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	neturl "net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/crypto/acme/autocert"
	"golang.org/x/net/netutil"
	"golang.org/x/term"

	"enygma_ceremony/ceremony"
	"enygma_ceremony/coordinator"
	"enygma_ceremony/drand"
	"enygma_ceremony/participant"
	"enygma_ceremony/transcript"
)

// join takes a participant through a coordinated phase: the one command a
// participant runs, when their program was not built for the ceremony.
func join(fs *flag.FlagSet) func([]string, io.Writer) error {
	url := fs.String("url", defaultURL, "the coordinator's address")
	githubApp := fs.String("github-app", defaultGitHubApp, "the client ID of the ceremony's GitHub app, as announced: a GitHub phase naming another is refused (the one this program was built for, if any)")
	signKey := keyFlag(fs, "sign-key", "the key the coordinator signs its acceptances with, as announced: a coordinator naming another, or an acceptance not signed with it, is refused")
	srsPin := fs.String("srs-sha256", "", "a rehearsal's Phase 2: the sha256 of the SRS announced for it, in place of Hermez's import, which the program takes otherwise; a state handed over that is not a Phase 2 on that SRS is refused before any randomness is drawn")
	round := fs.Uint64("drand", 0, "the drand round announced for the phase: a coordinator signing for another round, or an acceptance of another, is refused")
	name := fs.String("name", "", "the name the transcript shows for you (default: asked in a terminal, else anonymous)")
	mine := fs.String("mine", "", "the sha256 an earlier run printed for your contribution, when the coordinator says you have contributed already")
	maxState := fs.Int64("max-state", ceremony.DefaultMaxState, "the most to download as one state, in bytes: raise it only for a ceremony announced as larger than 2^18")
	maxBytes := fs.Int64("max-bytes", transcript.DefaultMaxBytes, "the most to download to verify the Phase 2 history, in bytes")
	return func(args []string, w io.Writer) error {
		if *url == "" || len(args) != 0 || *maxState < 1 || *maxBytes < 1 {
			return fmt.Errorf("%w: join takes -url, a positive -max-state and a positive -max-bytes", errUsage)
		}
		if err := emptyGiven(fs, "srs-sha256", "mine"); err != nil {
			return err
		}
		key, err := signKey()
		if err != nil {
			return err
		}
		pin, err := sha256List(*srsPin)
		if err != nil || len(pin) > 1 {
			return fmt.Errorf("%w: -srs-sha256 is one sha256", errUsage)
		}
		receipts, err := sha256List(*mine)
		if err != nil || len(receipts) > 1 {
			return fmt.Errorf("%w: -mine is one sha256", errUsage)
		}
		if *round != 0 && key == nil {
			return fmt.Errorf("%w: -drand takes the key announced (-sign-key, or the one this program was built for)", errUsage)
		}
		c := &participant.Client{URL: *url, Name: *name, MaxState: *maxState, MaxBytes: *maxBytes, GitHubApp: *githubApp, SignKey: key, Round: *round}
		if len(receipts) == 1 {
			c.Mine = hex.EncodeToString(receipts[0][:])
		}
		if len(pin) == 1 {
			c.SRS = &pin[0]
			fmt.Fprint(w, rehearsalSRS(pin[0]))
		} else {
			hermez := pinnedSRS
			c.Phase2SRS = &hermez
		}
		if len(pin) == 0 || pin[0] == pinnedSRS {
			start := pinnedPhase2Start
			c.Phase2Start = &start
		}
		if isTerminal(os.Stdin) {
			c.AskName = askName(bufio.NewReader(os.Stdin), w)
		}
		fmt.Fprint(w, addressWarning(*url))
		return joinAndReport(c, w)
	}
}

// joinDefault is what the program does run with no command: join the
// coordinator it was built for. Started from a desktop rather than a shell,
// it asks for a name and keeps its window open until Enter, so the
// participant can read the sha256 to publish.
func joinDefault(stdout, stderr io.Writer) int {
	interactive := isTerminal(os.Stdin)
	in := bufio.NewReader(os.Stdin)
	hermez := pinnedSRS
	start := pinnedPhase2Start
	c := &participant.Client{URL: defaultURL, GitHubApp: defaultGitHubApp, Phase2SRS: &hermez, Phase2Start: &start}
	if interactive {
		c.AskName = askName(in, stdout)
	}
	code := 0
	key, err := builtKey()
	if err == nil {
		c.SignKey = key
		err = joinAndReport(c, stdout)
	}
	if err != nil {
		printError(stderr, "rayls-ceremony", err)
		code = 1
	}
	if interactive {
		fmt.Fprint(stdout, "\nPress Enter to close.")
		if _, err := in.ReadString('\n'); err != nil {
			return code
		}
	}
	return code
}

// askName asks the participant, on w, for the name an open phase shows for
// them, and reads it from in.
func askName(in *bufio.Reader, w io.Writer) func() string {
	return func() string {
		fmt.Fprint(w, "Name to show in the transcript (press Enter to stay anonymous): ")
		line, err := in.ReadString('\n')
		if err != nil {
			return ""
		}
		return strings.TrimSpace(line)
	}
}

// joinAndReport runs c until it has contributed, and tells the participant
// what to publish.
func joinAndReport(c *participant.Client, w io.Writer) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	c.HTTP, c.Out = participant.HTTPClient(), w
	c.Contribute = contributeInChild(ctx) // the randomness never lives in this process
	// The child is started only from the file read here (programFile): one
	// this program cannot read stops it now, not at its turn.
	if _, err := selfHash(); err != nil {
		return fmt.Errorf("this program cannot read its own file, which it contributes from and checks: %w", err)
	}
	fmt.Fprint(w, selfDescription())
	fmt.Fprintf(w, "Joining the Enygma setup ceremony at %s.\nLeave this running until it says you are done; it waits for your turn by itself.\n", c.URL)
	r, err := c.Run(ctx)
	if err != nil {
		return err
	}
	if r.Already {
		fmt.Fprintf(w, "The coordinator reports contribution %d with the sha256 you supplied, %x\n", r.Index, r.SHA256)
		fmt.Fprint(w, checkAdvice(r.SHA256, r.Of.Kind, c.SignKey))
		return nil
	}
	fmt.Fprintf(w, "\nThe coordinator accepted your contribution as number %d.\n", r.Index)
	switch r.Of.Kind {
	case ceremony.KindPhase1:
		fmt.Fprintf(w, "  to Phase 1 for circuits of up to %d constraints\n", r.Of.N)
	case ceremony.KindPhase2:
		// Whose keys depends on the SRS it builds on (audit H1).
		fmt.Fprintf(w, "  to %s's Phase 2 on the SRS of sha256 %x: check it is the one announced\n", r.Of.Ceremony, r.Of.SRS)
	}
	fmt.Fprintf(w, "  on top of sha256 %x\n", r.Prev)
	fmt.Fprintf(w, "  your contribution sha256 %x  <- publish this yourself, where the coordinator has no say\n", r.SHA256)
	fmt.Fprint(w, checkAdvice(r.SHA256, r.Of.Kind, c.SignKey))
	return nil
}

// checkAdvice says what a contribution of sha256 mine, to a phase of kind
// (0 when not known), needs to count, and how its contributor checks it
// (audit H2): the program knows only what the coordinator said, which it
// can say to one participant alone, and so does any check that asks the
// coordinator.
func checkAdvice(mine [32]byte, kind ceremony.Kind, key ed25519.PublicKey) string {
	phase2 := " -ceremony <the announced name> -srs <the SRS> -srs-sha256 <its announced sha256> -r1cs <the circuits>"
	also, note := "", ""
	switch kind {
	case ceremony.KindPhase2:
		also = phase2
	case ceremony.KindPhase1:
		also = " -size <the announced size>"
	default:
		note = "  (for a Phase 2, with" + phase2 + ")\n"
	}
	signature := " -key <the announced public key> -drand <the announced round>"
	if key != nil {
		signature = fmt.Sprintf(" -key %x -drand <the round announced for the phase> -accepted <a file holding the signed acceptance above>", []byte(key))
	} else {
		note += "  If the announcement explicitly calls the phase unsigned, replace -key and -drand with -unsigned.\n"
	}
	return "That is the coordinator's word, which it could give you alone. Your contribution counts only if it is in the\n" +
		"chain that ends at the head announced at the close. Then check that, from a copy of the phase the coordinator\n" +
		"does not serve to you alone:\n" +
		fmt.Sprintf("  rayls-ceremony verify -static <the phase's published copy> -dir <a new directory> -head <the announced head>%s%s -mine %x\n", also, signature, mine) + note
}

// isTerminal reports whether f is a terminal, as when the program was started
// from a desktop or a shell, not from a script.
func isTerminal(f *os.File) bool { return term.IsTerminal(int(f.Fd())) }

// verify checks a phase's transcript from end to end: one downloaded from a
// coordinator into DIR (checking each step as it arrives), or DIR as it is.
// With -entries it replays nothing: it checks DIR's entries and the states'
// sha256s only, the check at the close of the coordinator's own directory.
func verify(fs *flag.FlagSet) func([]string, io.Writer) error {
	url := fs.String("url", "", "the coordinator to download the transcript from; without it (or -static), DIR is checked as it is")
	static := fs.String("static", "", "in place of -url: a copy of the phase's directory published at this address, which the coordinator does not serve")
	dir := fs.String("dir", "", "the directory to download the transcript into, or holding it")
	head := fs.String("head", "", "the sha256 of the phase's last contribution, as announced at the close: the chain checked must end there")
	var receipts [][32]byte
	fs.Func("mine", "a contribution's sha256 to find in the chain, as its contributor published it (yours, or one you trust); repeat it, or separate them with commas", func(v string) error {
		// Given with nothing in it (an unset shell variable), it would look
		// for nobody (the second review, 21).
		if strings.TrimSpace(v) == "" {
			return errors.New("given with nothing in it (an unset shell variable?): give the receipts, or leave it out")
		}
		items, err := sha256List(v)
		if err != nil {
			return err
		}
		receipts = append(receipts, items...)
		return nil
	})
	sync := fs.Bool("sync", false, "-url, -static: let the download move aside states and entries in DIR that the host now contradicts, and those past its end (without it, a DIR holding anything else is refused)")
	maxBytes := fs.Int64("max-bytes", transcript.DefaultMaxBytes, "-url, -static: the most to download in all")
	maxState := fs.Int64("max-state", ceremony.DefaultMaxState, "-url, -static: the most to download as one state, in bytes")
	size := fs.Uint64("size", 0, "a Phase 1: the domain size announced; anything else is refused")
	name := fs.String("ceremony", "", "a Phase 2: its name as announced, enygma for retail and institutional payments' circuits (ADR 0011); anything else is refused")
	srsIn := srsFlags(fs, true)
	r1cs, circuitsIn := circuitsFlags(fs)
	keyIn, unsigned := verificationKey(fs, srsIn.rehearsal)
	announcedRound := fs.Uint64("drand", 0, "with -key: the drand round announced for the phase, which every contribution must be signed for")
	var accepted []string
	fs.Func("accepted", "with -key: an acceptance as the participant's program printed it (the line, or a file holding it), to find in the chain checked; "+
		"another signed contribution in its place is equivocation, and one the chain ends before, a contribution accepted and left out; repeat it for more", func(v string) error {
		accepted = append(accepted, v)
		return nil
	})
	entries := fs.Bool("entries", false, "DIR as it is: check its entries make a chain to -head and each state has the sha256 its entry gives, replaying no contribution: "+
		"the check at the close of the coordinator's own directory, whose contributions it checked as they came in; verify without it any other, and before sealing")
	evidence := fs.String("evidence", "", "with -key: on EQUIVOCATION or LEFT OUT, write the evidence, whole, to this new file too (it is printed whole, as one line of JSON, either way)")
	verifyChain := func(args []string, w io.Writer) error {
		// withEvidence is the proof of a signed pair among the entries read,
		// whatever else is wrong with them: a step that is not one, an
		// entry malformed or damaged, a chain not ending at the head (the
		// second review, 3 and 8); nil when none. It takes the acceptances
		// of the phase checked and the round announced, as checkAccepted
		// does.
		withEvidence := func(t transcript.Transcript, key ed25519.PublicKey, acceptances []transcript.Acceptance, failed error) error {
			phase := ""
			if start, err := ceremony.Inspect(transcript.Path(*dir, 0)); err == nil {
				phase = transcript.Phase(start)
			}
			if proof := equivocation(t.RecordsRead(failed), key, acceptances, phase, *announcedRound); proof != nil {
				fmt.Fprintf(w, "NOT VERIFIED: %v\n", failed)
				return proof
			}
			var cached *transcript.ProofError
			if errors.As(failed, &cached) && *announcedRound != 0 && cached.Proof.Round != *announcedRound {
				return fmt.Errorf("NOT VERIFIED: the saved and served records conflict for drand round %d, outside the announced round %d; the saved copy was kept", cached.Proof.Round, *announcedRound)
			}
			return failed
		}
		if *dir == "" || len(args) != 0 || srsIn.given() != (*r1cs != "") || *maxState < 1 || *maxBytes < 1 || (*size != 0 && *name != "") || (*url != "" && *static != "") {
			return fmt.Errorf("%w: verify takes -dir, at most one of -url and -static, -srs (with -srs-sha256, or -ptau) and -r1cs for a Phase 2, "+
				"at most one of -size and -ceremony, and positive limits", errUsage)
		}
		if *entries {
			var other []string
			fs.Visit(func(f *flag.Flag) {
				switch f.Name {
				case "entries", "dir", "head", "mine", "size", "ceremony", "key", "unsigned", "accepted", "drand", "evidence", "rehearsal":
				default:
					other = append(other, "-"+f.Name)
				}
			})
			if len(other) > 0 {
				return fmt.Errorf("%w: verify -entries checks DIR as it is, replaying nothing: it takes -dir, -head, -mine, -key or -unsigned, -accepted, -drand, -rehearsal, and -size or -ceremony, not %s",
					errUsage, strings.Join(other, ", "))
			}
		}
		if err := emptyGiven(fs, "head", "srs-sha256", "ptau", "url", "static"); err != nil {
			return err
		}
		if err := srsIn.checkFlags(fs); err != nil {
			return err
		}
		key, err := keyIn()
		if err != nil {
			return err
		}
		if (len(accepted) > 0 || *announcedRound != 0 || *evidence != "") && key == nil {
			return fmt.Errorf("%w: -accepted, -drand and -evidence take -key, the key announced", errUsage)
		}
		var acceptances []transcript.Acceptance
		for _, a := range accepted {
			acc, err := transcript.ReadAcceptance(a)
			if err != nil {
				return fmt.Errorf("-accepted: %w", err)
			}
			if err := acc.Entry.CheckSig(key, acc.Phase); err != nil {
				return fmt.Errorf("-accepted: %w: it is no acceptance by the coordinator announced", err)
			}
			acceptances = append(acceptances, acc)
		}
		announced, err := sha256List(*head)
		if err != nil || len(announced) > 1 {
			return fmt.Errorf("%w: -head is the sha256 of the last contribution, as announced at the close", errUsage)
		}
		var p2 *transcript.Phase2Start
		if srsIn.given() {
			circuits, err := circuitsIn(w)
			if err != nil {
				return err
			}
			srs, _, err := srsIn.read(w)
			if err != nil {
				return err
			}
			p2 = &transcript.Phase2Start{SRS: srs, Circuits: circuits}
		}
		var t transcript.Transcript
		if from := *url + *static; from != "" {
			fmt.Fprintf(w, "Downloading the transcript from %s into %s, checking each step as it arrives.\n", publicAddress(from), *dir)
			opt := transcript.FetchOptions{Static: *static != "", Sync: *sync, Check: true, MaxBytes: *maxBytes, MaxState: *maxState, Key: key}
			client := participant.HTTPClient()
			if opt.Static {
				client = staticClient()
			}
			if t, err = transcript.Fetch(context.Background(), client, from, *dir, w, opt); err != nil {
				return withEvidence(t, key, acceptances, err)
			}
			err = transcript.CheckStart(*dir, p2, w)
		} else if *entries {
			t, err = transcript.LoadHashed(*dir)
		} else {
			t, err = transcript.CheckWith(*dir, p2, w)
		}
		if err != nil && !errors.Is(err, transcript.ErrStartNotChecked) {
			return withEvidence(t, key, acceptances, err)
		}
		// What was checked must be the phase asked for (audit I3): a host can
		// serve any phase, and a Phase 2's name comes from its own state-0.
		start, ierr := ceremony.Inspect(transcript.Path(*dir, 0))
		switch {
		case ierr != nil:
			return ierr
		case start.Kind == ceremony.KindPhase1 && p2 != nil:
			return fmt.Errorf("this is a Phase 1, which starts from no SRS: -srs and -r1cs are for a Phase 2")
		case *size != 0 && (start.Kind != ceremony.KindPhase1 || start.N != *size):
			return fmt.Errorf("this is %s, not Phase 1 for circuits of up to %d constraints", phaseOf(start), *size)
		case *name != "" && (start.Kind != ceremony.KindPhase2 || start.Ceremony != *name):
			return fmt.Errorf("this is %s, not %s's Phase 2", phaseOf(start), *name)
		}
		// A contribution counts only in the chain that ends at the announced
		// head (audit H2): a host can serve each reader a chain of its own,
		// every one valid from the real start, and hold a reader's
		// contribution in theirs alone.
		ending := ""
		if len(announced) == 1 {
			if latest := t.Latest(); latest != hex.EncodeToString(announced[0][:]) {
				return withEvidence(t, key, acceptances, fmt.Errorf("the chain checked ends at sha256 %s, not at the announced head %x: it is not the "+
					"chain announced, whatever it holds", latest, announced[0]))
			}
			ending = ", the announced head"
		}
		// Receipts or acceptances found in a chain no head names are found
		// in the chain this host served, which may not be the one announced:
		// no verdict on them (the remediation review, other table).
		unheaded := len(announced) == 0 && (len(receipts) > 0 || len(acceptances) > 0)
		if key == nil && (!*srsIn.rehearsal || *unsigned) {
			if err := checkUnsigned(t); err != nil {
				return fmt.Errorf("NOT VERIFIED: %w", err)
			}
		}
		signed := ""
		if key != nil {
			phase := transcript.Phase(start)
			round, serr := transcript.CheckSigned(t, key, phase)
			switch {
			case serr != nil:
				// A pair the key signed is evidence whatever else the chain
				// holds: an entry damaged elsewhere does not keep it from its
				// reader (the second review, 8). What is in the chain, and
				// what is left out, take the chain signed whole.
				if proof := equivocation(t.Contributions, key, acceptances, phase, *announcedRound); proof != nil {
					fmt.Fprintf(w, "NOT SIGNED: %v\n", serr)
					return proof
				}
				return fmt.Errorf("NOT SIGNED: %w", serr)
			case *announcedRound != 0 && len(t.Contributions) > 0 && round != *announcedRound:
				return fmt.Errorf("NOT SIGNED for the round announced: every contribution in the chain checked is signed for drand round %d, not %d: "+
					"it is not the run of the phase announced", round, *announcedRound)
			case *announcedRound != 0:
				round = *announcedRound
			}
			headed := ""
			if len(announced) == 1 {
				headed = hex.EncodeToString(announced[0][:])
			}
			if acceptanceErr := checkAccepted(t, key, phase, round, headed, acceptances, w); acceptanceErr != nil {
				var claim *transcript.ProofError
				if errors.As(acceptanceErr, &claim) && claim.Proof.Verdict == transcript.VerdictLeftOut {
					if err != nil {
						return withEvidence(t, key, acceptances, fmt.Errorf("NOT VERIFIED: an omission requires the phase start to be checked: %w", err))
					}
					if *entries {
						fmt.Fprintln(w, "This omission check used -entries on the coordinator's directory. It checked the entry links and state hashes. Independent confirmation requires a full replay from the announced start.")
					}
				}
				return acceptanceErr
			}
			signed = fmt.Sprintf(", each signed with the key %x", []byte(key))
			if round != 0 {
				signed += fmt.Sprintf(" for drand round %d", round)
			}
		}
		var missing []string
		for _, r := range receipts {
			h := hex.EncodeToString(r[:])
			e, ok := t.Find(h)
			if !ok {
				missing = append(missing, h)
				continue
			}
			fmt.Fprintf(w, "Contribution %d is sha256 %s. The coordinator accepted it at %s and attributes it to %q%s.\n", e.Index, h, e.At.Format(time.RFC3339), e.Participant, e.Account())
		}
		if len(missing) > 0 {
			return fmt.Errorf("not in the chain checked: %s", strings.Join(missing, ", "))
		}
		// The seal holds the beacon round to be out after the last entry's
		// time: a chain whose times it cannot hold to, it refuses, so verify
		// says so before the head is announced; after the signatures and
		// the acceptances, whose evidence a coordinator could otherwise keep
		// from its reader by one entry's time.
		if terr := entryTimes(t); terr != nil {
			return fmt.Errorf("NOT VERIFIED: no seal takes this chain: %w", terr)
		}
		// Nor with the round announced, out at or before the last
		// contribution's time: the seal's own check, offline (the second
		// review, 7).
		if n := len(t.Contributions); *announcedRound != 0 && n > 0 {
			out, terr := drand.Time(*announcedRound)
			if terr != nil {
				return fmt.Errorf("NOT VERIFIED: -drand: %w", terr)
			}
			if last := t.Contributions[n-1].At; !out.After(last) {
				return fmt.Errorf("NOT VERIFIED: no seal takes this chain with drand round %d: it came out at %s, not after the last contribution, "+
					"accepted at %s", *announcedRound, out.UTC().Format(time.RFC3339), last.UTC().Format(time.RFC3339Nano))
			}
		}
		if err != nil {
			return fmt.Errorf("NOT VERIFIED: %d contributions, each a valid step on top of the one before it, but %w", len(t.Contributions), err)
		}
		if unheaded {
			return errors.New("NOT VERIFIED: without -head, the chain checked is the one this host served, which may not be the one announced: " +
				"give -head <the head announced at the close>")
		}
		if *entries {
			fmt.Fprintf(w, "ENTRIES OK: %s: %d contributions, each entry on the one before it%s and each state the sha256 its entry gives; latest sha256 %s%s. "+
				"Neither the start nor any contribution was checked here: that each is a valid step holds only if this is the coordinator's own directory, "+
				"which checked each as it came in. "+
				"Verify without -entries any other directory, and before sealing.\n",
				phaseOf(start), len(t.Contributions), signed, t.Latest(), ending)
			return nil
		}
		fmt.Fprintf(w, "OK: %s: the start, and %d contributions, each a valid step on top of the one before it%s; latest sha256 %s%s\n",
			phaseOf(start), len(t.Contributions), signed, t.Latest(), ending)
		return nil
	}
	return func(args []string, w io.Writer) error {
		err := verifyChain(args, w)
		var proof *transcript.ProofError
		if !errors.As(err, &proof) {
			return err
		}
		return publishProof(proof, w, *evidence)
	}
}

// publishProof prints the evidence proof carries on w, whole, as one line
// of JSON, and writes it to path too when given (a new file), and returns
// proof's verdict, short, saying where the evidence is: an error is printed
// on one line cut short, and evidence must reach its reader whole (the
// remediation review, §4).
func publishProof(proof *transcript.ProofError, w io.Writer, path string) error {
	line, err := proof.Proof.Line()
	if err != nil {
		// Never a blank file to publish (the second review, 19).
		return fmt.Errorf("%w; its evidence cannot be written as JSON (%v): keep what verify was given, and tell the organizers", proof, err)
	}
	// What check-evidence will say of it, said here first: evidence that
	// does not prove its verdict alone is not passed off as proof.
	key, err := transcript.ParseKey(proof.Proof.Key)
	if err == nil {
		_, err = proof.Proof.Check(key)
	}
	publish := "publish it"
	if err != nil {
		fmt.Fprintf(w, "The evidence, whole, as one line of JSON, which check-evidence cannot prove alone (%v):\n%s\n", err, line)
		publish = "publish it with the head announced, for others to check the chain at that head themselves"
	} else {
		fmt.Fprintf(w, "The evidence, whole, as one line of JSON, which anyone checks with the key alone "+
			"(rayls-ceremony check-evidence -key <the key announced> FILE):\n%s\n", line)
	}
	where := "printed above, as one line of JSON"
	if path != "" {
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if err == nil {
			_, err = f.WriteString(line + "\n")
			if err = errors.Join(err, f.Close()); err != nil {
				err = errors.Join(err, os.Remove(path)) // no part of it left to publish, nor in the way of the next
			}
		}
		if err != nil {
			return fmt.Errorf("%w; writing the evidence to %s: %v: it is printed above; %s", proof, path, err, publish)
		}
		where += ", and written to " + path
	}
	return fmt.Errorf("%w: the evidence is %s; %s", proof, where, publish)
}

// publicAddress is s, an address verify downloads from, as verify prints
// it: its scheme, host and port alone, as anything more (credentials, a
// path or a query) can be what reaches the host (the second review, 9).
func publicAddress(s string) string {
	u, err := neturl.Parse(s)
	if err != nil || u.Opaque != "" || u.Host == "" {
		return "the address given"
	}
	return (&neturl.URL{Scheme: u.Scheme, Host: u.Host}).String()
}

// checkEvidence checks evidence verify wrote (transcript.Proof) with the
// key announced: each record signed with it, and what the records prove.
func checkEvidence(fs *flag.FlagSet) func([]string, io.Writer) error {
	keyIn := keyFlag(fs, "key", "the key the coordinator signs its acceptances with, as announced")
	return func(args []string, w io.Writer) error {
		key, err := keyIn()
		if err != nil {
			return err
		}
		if len(args) != 1 || key == nil {
			return fmt.Errorf("%w: check-evidence takes -key, the key announced, and the file verify wrote the evidence to", errUsage)
		}
		f, err := os.Open(args[0])
		if err != nil {
			return err
		}
		defer f.Close()
		proof, err := transcript.ReadProof(f)
		if err != nil {
			return fmt.Errorf("%s: %w", args[0], err)
		}
		statement, err := proof.Check(key)
		if statement != "" {
			fmt.Fprintln(w, statement)
		}
		if err != nil {
			return fmt.Errorf("NOT PROVEN: %w", err)
		}
		return nil
	}
}

// staticClient is the HTTP client for a static copy of a phase: the
// program's own (participant.HTTPClient), but following redirects over
// HTTPS (followHTTPS).
func staticClient() *http.Client {
	c := participant.HTTPClient()
	c.CheckRedirect = followHTTPS
	return c
}

// followHTTPS lets a static host redirect, as release downloads and object
// storage do, over HTTPS only and at most 10 times. A coordinator never
// redirects (participant.HTTPClient refuses it); the copy's files are
// checked against their sha256s wherever they come from.
func followHTTPS(req *http.Request, via []*http.Request) error {
	if req.URL.Scheme != "https" {
		return transcript.ErrInsecureRedirect
	}
	if len(via) >= 10 {
		return transcript.ErrTooManyRedirects
	}
	// Go sets Referer from the previous URL, including any private path
	// and query. Authentication supplied to the original origin may be
	// reused only there, even across redirects to related hosts or ports.
	req.Header.Del("Referer")
	if len(via) == 0 {
		return nil
	}
	origin := via[0].URL
	if origin.Scheme != "https" || !strings.EqualFold(origin.Hostname(), req.URL.Hostname()) || cmp.Or(origin.Port(), "443") != cmp.Or(req.URL.Port(), "443") {
		for _, name := range []string{"Authorization", "Proxy-Authorization", "Cookie", "Cookie2", "WWW-Authenticate", "Proxy-Authenticate"} {
			req.Header.Del(name)
		}
	}
	return nil
}

// phaseFlags are the flags with which verify checks the phase that start
// begins, as announced: its domain, or its protocol, SRS and circuits.
func phaseFlags(start ceremony.Info, srs string) string {
	if start.Kind == ceremony.KindPhase2 {
		return fmt.Sprintf("-ceremony %s -srs <the SRS> -srs-sha256 %s -r1cs <r1cs dir>", start.Ceremony, announcedSHA256(srs))
	}
	return fmt.Sprintf("-size %d", start.N)
}

// equivocation finds two independently signed statements for the same
// index, phase and round, wherever the records appeared in the input.
// The phase and round filters match checkAccepted when available.
func equivocation(records []transcript.Entry, key ed25519.PublicKey, acceptances []transcript.Acceptance, phase string, round uint64) *transcript.ProofError {
	if key == nil {
		return nil
	}
	for _, a := range acceptances {
		e := a.Entry
		if phase != "" && a.Phase != phase || round != 0 && e.Round != round {
			continue
		}
		for _, other := range records {
			if other.Index == e.Index && transcript.Equivocation(key, a.Phase, e, other) {
				return transcript.Equivocated(key, a.Phase, e, other, "the acceptance and the other signed record")
			}
		}
	}
	return nil
}

// checkAccepted finds each acceptance in t, a chain of phase whose every
// entry is signed with key for drand round (ADR 0009; zero when t holds
// none and no round was announced). An acceptance of this run of the phase
// that t holds otherwise is equivocation: two contributions the coordinator
// signed as one. One the announced chain (t ends at the announced head,
// headed; "" when none was given) ends before, holding no contribution of
// its sha256, is a contribution the coordinator accepted and left out;
// holding one, the coordinator signed two numbers for one contribution,
// which is in. Each of the first two is proof against it, a
// transcript.ProofError, printed whole for anyone to check with the key
// (and a LEFT OUT against an independently replayed chain).
func checkAccepted(t transcript.Transcript, key ed25519.PublicKey, phase string, round uint64, headed string, acceptances []transcript.Acceptance, w io.Writer) error {
	for _, a := range acceptances {
		e := a.Entry
		switch {
		case a.Phase != phase:
			return fmt.Errorf("-accepted: contribution %d's acceptance is of another phase (%q), not this one (%q)", e.Index, a.Phase, phase)
		case round != 0 && e.Round != round:
			return fmt.Errorf("-accepted: contribution %d's acceptance is of the run of this phase with drand round %d, not this one, with %d: "+
				"it says nothing of this chain, unless the organizers announced no run with round %d", e.Index, e.Round, round, e.Round)
		case int(e.Index) > len(t.Contributions) && headed == "":
			return fmt.Errorf("-accepted: the chain checked ends at contribution %d, before contribution %d: give -head <the head announced>, "+
				"so that it is the chain announced that is checked", len(t.Contributions), e.Index)
		case int(e.Index) > len(t.Contributions) && round == 0:
			return errors.New("-accepted: the chain checked holds no contribution, and no -drand names the round announced: " +
				"give -drand <the round announced>, which tells this run of the phase from any other")
		case int(e.Index) > len(t.Contributions):
			// Its bytes are in the chain under another number: not left
			// out, but signed with two numbers (the second review, 3).
			if in, ok := t.Find(e.SHA256); ok {
				return fmt.Errorf("-accepted: contribution %d's acceptance, of sha256 %s, names a number past the chain checked, which ends "+
					"at contribution %d; but the chain holds that sha256 as contribution %d: it is in, and the coordinator signed two "+
					"numbers for it:\n%s", e.Index, e.SHA256, len(t.Contributions), in.Index, transcript.Evidence(phase, e, in))
			}
			var last *transcript.Entry
			if n := len(t.Contributions); n > 0 {
				last = &t.Contributions[n-1]
			}
			return transcript.LeftOut(key, a, headed, len(t.Contributions), last)
		case transcript.Equivocation(key, phase, e, t.Contributions[e.Index-1]):
			what := "the acceptance and the other signed record"
			// Its bytes elsewhere in the chain: in, under another number,
			// as well (the second review, 3).
			if in, ok := t.Find(e.SHA256); ok && in.Index != e.Index {
				what += fmt.Sprintf("; the chain holds the sha256 accepted, %s, as contribution %d", e.SHA256, in.Index)
			}
			proof := transcript.Equivocated(key, phase, e, t.Contributions[e.Index-1], what)
			proof.Proof.Head, proof.Proof.Length = headed, len(t.Contributions)
			return proof
		case !transcript.SameEntry(e, t.Contributions[e.Index-1]):
			return fmt.Errorf("-accepted: the chain checked holds another contribution %d than the one accepted:\n%s",
				e.Index, transcript.Evidence(phase, e, t.Contributions[e.Index-1]))
		}
		fmt.Fprintf(w, "Contribution %d is sha256 %s. The coordinator accepted and signed this entry at %s and attributes it to %q%s. It is in the chain checked.\n", e.Index, e.SHA256, e.At.Format(time.RFC3339), e.Participant, e.Account())
	}
	return nil
}

// closeAdvice is what coordinate says at a phase's close or stop, before
// its head: its contributions, and to announce the head before its beacon
// round, with when it comes out and the time left (a stop: that the phase
// carries on, and to announce it if the stop ends it); or, the round out,
// that a head announced now binds nothing, and what stands then (the
// remediation review, §3), out true.
func closeAdvice(round uint64, closed bool, contributions int, now time.Time) (advice string, out bool) {
	n := fmt.Sprintf("%d contributions", contributions)
	if contributions == 1 {
		n = "1 contribution"
	}
	what := "Closed after " + n + "."
	if !closed {
		what = "Stopped after " + n + "."
	}
	at, err := drand.Time(round)
	known := round != 0 && err == nil
	if known && !now.Before(at) {
		return what + fmt.Sprintf(" The beacon, drand round %d, came out at %s: a head announced now binds nothing. The head below stands "+
			"only if it was announced before then, at an earlier close or stop of this phase; if it was not, the close failed: announce "+
			"nothing, seal nothing, and run the phase again, in a new directory from a new start, with a new round.\n",
			round, at.UTC().Format(time.RFC3339)), true
	}
	before := "before the beacon round is out:\n"
	if known {
		before = fmt.Sprintf("before drand round %d, the phase's beacon, comes out at %s (in %s):\n", round, at.UTC().Format(time.RFC3339),
			at.Sub(now).Round(time.Second))
	}
	if closed {
		return what + " Announce the head now, " + before, false
	}
	return what + " The phase is not closed: started again, it carries on.\nIf this stop ends it, announce the head now, " + before, false
}

// turnGiven is -turn as given to coordinate, or zero when it was not: a
// phase started again then takes the turn it was run with (its schedule),
// or the default.
func turnGiven(fs *flag.FlagSet, turn time.Duration) time.Duration {
	given := false
	fs.Visit(func(f *flag.Flag) { given = given || f.Name == "turn" })
	if !given {
		return 0
	}
	return turn
}

// quickFlags are the flags naming the phase that start is the start of, for
// verify -entries, which reads no SRS: -size, or -ceremony.
func quickFlags(start ceremony.Info) string {
	if start.Kind == ceremony.KindPhase2 {
		return "-ceremony " + start.Ceremony
	}
	return fmt.Sprintf("-size %d", start.N)
}

// announcedSHA256 is srs, the SRS's sha256 as given to this command and checked,
// or, when none was, a place for the announced one: never the sha256 the
// phase's own start names, which is what is to be checked (the remediation
// review, §2).
func announcedSHA256(srs string) string {
	if srs == "" {
		return "<the SRS's announced sha256>"
	}
	return srs
}

// phaseOf names the phase that start is the start of.
func phaseOf(start ceremony.Info) string {
	if start.Kind == ceremony.KindPhase2 {
		return fmt.Sprintf("%s's Phase 2, on the SRS of sha256 %x", start.Ceremony, start.SRS)
	}
	return fmt.Sprintf("Phase 1 for circuits of up to %d constraints", start.N)
}

// addressWarning is a warning when url is not the coordinator this program
// was built for: a server of another name could pass a participant's
// GitHub sign-in on as theirs (audit L17).
func addressWarning(url string) string {
	if defaultURL == "" || sameAddress(url, defaultURL) {
		return ""
	}
	return fmt.Sprintf("This program was built for the coordinator at %s, and you asked for %s: join only an address the ceremony announced.\n", defaultURL, url)
}

// sameAddress reports whether a and b name one coordinator, written with or
// without https://, a trailing slash, or its default port, its host in any
// case.
func sameAddress(a, b string) bool {
	norm := func(s string) string {
		s = strings.TrimSpace(s)
		if !strings.Contains(s, "://") {
			s = "https://" + s
		}
		u, err := neturl.Parse(s)
		if err != nil {
			return s
		}
		port := u.Port()
		if port == "" || u.Scheme == "https" && port == "443" || u.Scheme == "http" && port == "80" {
			port = ""
		}
		return strings.ToLower(u.Scheme+"://"+u.Hostname()+":"+port) + strings.TrimSuffix(u.EscapedPath(), "/")
	}
	return norm(a) == norm(b)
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
		fmt.Fprintf(w, "takes a Phase 2 only on the SRS of sha256 %x, Hermez's powers of tau imported (but in a rehearsal)\n", pinnedSRS)
		fmt.Fprintf(w, "checks the enygma Phase 2 from the pinned start of sha256 %x before contributing\n", pinnedPhase2Start)
		return nil
	}
}

// selfDescription says which program is about to draw the participant's
// randomness: the commit it was built from, and its own sha256, to compare
// with the ceremony's announcement (its commit, and each binary's sha256).
// Go stamps the commit into a go build of a clone, never a go run (audit
// I18): one built so says how to build it to compare.
func selfDescription() string {
	v := coordinator.Version()
	if v == "" {
		v = "unknown (no commit stamped: go run, -buildvcs=false, or outside a git clone; build it with go build in a clone of the commit announced, as the release's COMMANDS.txt says, to compare it)"
	}
	s := "This program: commit " + v
	if h, err := selfHash(); err == nil { // the file a contribution's child is started from, checked against it then
		s += fmt.Sprintf(", sha256 %x", h)
	}
	return s + ". Compare them with the ceremony's announcement.\n"
}

// coordinate runs a phase as a service until interrupted. On the first
// interrupt it hands out no more turns and waits for the one under way; on
// the second it stops at once.
func coordinate(fs *flag.FlagSet) func([]string, io.Writer) error {
	dir := fs.String("dir", "", "the phase's directory, holding state-0 from phase1-new or phase2-new")
	auth := fs.String("auth", string(coordinator.AuthOpen), "how anyone joins: open (with the link alone) or github (signed in with GitHub)")
	githubClientID := fs.String("github-client-id", "", "-auth github: the client ID of a GitHub OAuth app with the device flow enabled")
	githubSecretFile := fs.String("github-client-secret-file", "", "-auth github: a file holding the app's client secret, with which the coordinator admits only the app's own tokens")
	githubMinAge := fs.Duration("github-min-age", 30*24*time.Hour, "-auth github: how old a GitHub account must be")
	maxPerAddress := fs.Int("max-per-address", 3, "participants from one network address queued, or holding the turn, at once: at least 1 (-no-address-limit lifts the bound)")
	noAddressLimit := fs.Bool("no-address-limit", false, "no bound on the participants from one network address: lifts -max-per-address, -max-per-network, -max-contributions-per-address, -max-contributions-per-network, and the 16 registrations one address holds at once")
	ipv6Prefix := fs.Int("ipv6-prefix", 64, "how many leading bits of an IPv6 address count as one network address, for the limits")
	fairPrefix4 := fs.Int("fair-prefix4", 0, "how many leading bits of an IPv4 address make the network turns are shared out by: a free turn goes to the earliest queued from a network drawn at random among those given the fewest (24 when 0)")
	fairPrefix6 := fs.Int("fair-prefix6", 0, "how many leading bits of an IPv6 address make the network turns are shared out by (48, or -ipv6-prefix when that is fewer, when 0)")
	uploadWithin := fs.Duration("upload-within", 0, "how long the turn holder has, from first starting to download the state, to start uploading (45m, or -turn when shorter, when 0): at most -turn; raise both for a large state and slow participants")
	denyFile := fs.String("deny-file", "", "networks this phase takes no part from, one address or CIDR a line (# comments): re-read on SIGHUP")
	maxPerNetwork := fs.Int("max-per-network", 10, "participants from one network (-fair-prefix4, -fair-prefix6) queued at once: at least 1 (-no-address-limit lifts the bound)")
	maxQueue := fs.Int("max-queue", 1000, "participants queued at once, from everywhere")
	maxTurns := fs.Int("max-turns", 3, "turns one identity is given without contributing")
	maxContributions := fs.Int("max-contributions", 1000, "contributions the phase takes in all; each is a state file kept for the phase's life")
	maxContributionsPerAddress := fs.Int("max-contributions-per-address", 10, "contributions the phase takes from one network address (-no-address-limit lifts the bound)")
	maxContributionsPerNetwork := fs.Int("max-contributions-per-network", 10, "contributions the phase takes from one network (-fair-prefix4, -fair-prefix6): spending -max-contributions takes "+
		"-max-contributions divided by this many networks (-no-address-limit lifts the bound)")
	minFreeMiB := fs.Int64("min-free-mib", 1024, "MiB of disk space under -dir to keep free, besides room for another state: below it, no turns are given")
	maxSessions := fs.Int("max-sessions", 10000, "registrations kept at once, and network addresses whose registrations are counted")
	listen := fs.String("listen", "", "the address to serve on: with -tls-cert, :443 by default; behind a TLS proxy (-trusted-proxy) or with -insecure-http, 127.0.0.1:8080 by default; not with -acme-domain, which serves on :443 and :80")
	acmeDomain := fs.String("acme-domain", "", "serve HTTPS on :443 for this host name, with a certificate from Let's Encrypt (port 80 must reach this machine too)")
	acmeCache := fs.String("acme-cache", "", "-acme-domain: the directory keeping the certificate and the ACME account key, an absolute path (default: acme-cache beside -dir)")
	acmeEmail := fs.String("acme-email", "", "-acme-domain: an address for Let's Encrypt to write to about the certificate")
	trustedProxy := fs.String("trusted-proxy", "", "behind a TLS proxy of your own: its addresses or CIDRs, comma-separated. "+
		"Serves it plain HTTP, and takes the address of a request from it as the last it put in X-Forwarded-For; "+
		"from anywhere else, the connection's address")
	insecureHTTP := fs.Bool("insecure-http", false, "serve plain HTTP with no TLS in front: for tests and rehearsals on this machine only, since participants' tokens, and the page, travel in clear")
	turn := fs.Duration("turn", 60*time.Minute, "a participant's time to download, contribute and upload: about 2 minutes at 2^18 on a laptop, room for a slow one "+
		"(not given, a phase started again takes the turn it was run with)")
	turnPresence := fs.Duration("turn-presence", 2*time.Minute, "how long the turn holder's program may go silent before the turn passes on: at least twice -poll, so a program still asking hears of its turn")
	presence := fs.Duration("presence", 30*time.Second, "how recently a queued participant must have asked to be given the turn")
	away := fs.Duration("away", 10*time.Minute, "how long a queued participant may go quiet and keep their place")
	poll := fs.Duration("poll", 5*time.Second, "how often queued participants ask")
	closeAt := fs.String("close-at", "", "when to stop handing out turns, RFC 3339 (2026-12-01T15:00:00Z); a phase closed at its time stays closed. "+
		"The last turn may run -turn past it: announce the drand round rayls-ceremony beacon -close-at … -turn … names, and give it as -drand")
	drandRound := fs.Uint64("drand", 0, "with -close-at, the drand quicknet round announced as the beacon: refused unless out after the close, a -turn, "+
		coordinator.CheckBudget.String()+" to check the last upload and "+coordinator.AnnounceMargin.String()+" to announce the head; no contribution is "+
		"committed less than "+coordinator.AnnounceMargin.String()+" before it. The phase's directory keeps the close and the round "+
		"(a coordinator started on it again with neither takes them), and its closed marker the round, which the seal takes and no other")
	signKeyIn := signingKeyFlag(fs)
	srsIn := srsFlags(fs, false) // Phase 2: the SRS it started from, to check state-0 before serving (with -r1cs)
	r1cs, circuitsIn := circuitsFlags(fs)
	notice := fs.String("notice", "", "a message for participants, shown on the page and by their program")
	releaseURL := fs.String("release-url", "", "the ceremony's GitHub release (https://github.com/<owner>/<repo>/releases/tag/<tag>), where participants get the program; the page links to it")
	cert := fs.String("tls-cert", "", "a TLS certificate, to serve HTTPS on -listen (with -tls-key)")
	key := fs.String("tls-key", "", "the certificate's key")
	return func(args []string, w io.Writer) error {
		if err := supported(); err != nil { // before a Phase 2's start is checked, which takes minutes
			return err
		}
		if err := emptyGiven(fs, "close-at", "srs-sha256"); err != nil {
			return err
		}
		// SIGHUP re-reads -deny-file, so an operator denies a network that
		// holds the queue without a restart, which would empty the queue
		// (audit H3). It never stops the coordinator, from the first moment:
		// a reload as it starts would otherwise end it, and systemd would
		// not start it again. Without -deny-file, there is nothing to
		// re-read.
		reloads := make(chan os.Signal, 1)
		reloadSignals(reloads)
		defer signal.Stop(reloads)
		if *dir == "" || len(args) != 0 || (*cert == "") != (*key == "") {
			return fmt.Errorf("%w: coordinate takes -dir, and -tls-cert with -tls-key", errUsage)
		}
		// A limit of 0, or less, would quietly be no limit (audit R-061).
		switch {
		case *maxPerAddress < 1, *maxPerNetwork < 1:
			return fmt.Errorf("%w: -max-per-address and -max-per-network are at least 1 (-no-address-limit lifts the bounds)", errUsage)
		case *turn <= 0: // zero would be the default of 60 minutes, which beacon does not know (audit I13)
			return fmt.Errorf("%w: -turn is more than zero", errUsage)
		case *drandRound != 0 && *closeAt == "":
			return fmt.Errorf("%w: -drand takes -close-at, the close it is announced for", errUsage)
		case *closeAt != "" && *drandRound == 0 && !*srsIn.rehearsal:
			// A close with no round announced cuts no contribution off before
			// a round, so a late check could settle the head after the one
			// chosen (audit L12, rerun against the remediation).
			return fmt.Errorf("%w: -close-at takes -drand, the beacon round announced for it, which rayls-ceremony beacon names "+
				"(a rehearsal with no round: -rehearsal)", errUsage)
		case *githubMinAge <= 0, *maxQueue < 1, *maxTurns < 1, *ipv6Prefix < 1, *ipv6Prefix > 128:
			return fmt.Errorf("%w: -github-min-age, -max-queue and -max-turns are positive, and -ipv6-prefix from 1 to 128", errUsage)
		case *maxContributions < 1, *maxContributionsPerAddress < 1, *maxContributionsPerNetwork < 1, *minFreeMiB < 1, *maxSessions < 1:
			return fmt.Errorf("%w: -max-contributions, -max-contributions-per-address, -max-contributions-per-network, -min-free-mib and -max-sessions are positive", errUsage)
		}
		// The secret is read from a file, never given on the command line,
		// where any user of the machine could read it.
		var githubSecret string
		if *githubSecretFile != "" {
			data, err := os.ReadFile(*githubSecretFile)
			if err != nil {
				return err
			}
			githubSecret = strings.TrimSpace(string(data))
		}
		if coordinator.Auth(*auth) == coordinator.AuthGitHub && githubSecret == "" {
			return fmt.Errorf("%w: -auth github takes -github-client-secret-file, a file holding the OAuth app's client secret", errUsage)
		}
		proxies, err := parseProxies(*trustedProxy)
		if err != nil {
			return fmt.Errorf("%w: -trusted-proxy: %v", errUsage, err)
		}
		var deny []netip.Prefix
		if *denyFile != "" {
			if deny, err = readDenyFile(*denyFile); err != nil {
				return fmt.Errorf("-deny-file: %w", err)
			}
		}
		// Participants are served over TLS, or the operator says otherwise
		// (audit R-006): over plain http the page, the session and GitHub
		// tokens, and the uploads are anyone's on the way.
		modes := 0
		for _, on := range []bool{*acmeDomain != "", *cert != "", len(proxies) > 0, *insecureHTTP} {
			if on {
				modes++
			}
		}
		if modes != 1 {
			return fmt.Errorf("%w: coordinate serves participants over TLS: give one of -acme-domain, -tls-cert with -tls-key, "+
				"-trusted-proxy (a TLS proxy of your own in front), or -insecure-http (tests on this machine only)", errUsage)
		}
		switch {
		case *acmeDomain != "" && *listen != "":
			return fmt.Errorf("%w: -listen does not go with -acme-domain, which serves on :443 and :80", errUsage)
		case *listen != "":
		case *cert != "":
			*listen = ":443"
		default: // behind a proxy, or plain http: this machine only, unless told otherwise
			*listen = "127.0.0.1:8080"
		}
		if *acmeDomain != "" {
			if *acmeCache == "" {
				abs, err := filepath.Abs(*dir)
				if err != nil {
					return err
				}
				*acmeCache = filepath.Join(filepath.Dir(abs), "acme-cache")
			}
			if !filepath.IsAbs(*acmeCache) {
				return fmt.Errorf("%w: -acme-cache must be an absolute path: it holds the TLS and ACME account keys", errUsage)
			}
		}
		var closes time.Time
		if *closeAt != "" {
			var err error
			if closes, err = parseClose(*closeAt); err != nil {
				return fmt.Errorf("%w: -close-at: %v", errUsage, err)
			}
		}
		// The start is what every contribution builds on: checked before
		// anyone does (audit R-060), from the SRS announced (H1).
		if err := srsIn.checkFlags(fs); err != nil {
			return err
		}
		if srsIn.given() != (*r1cs != "") {
			return fmt.Errorf("%w: -srs goes with -r1cs", errUsage)
		}
		var (
			p2        *transcript.Phase2Start
			origin    ceremony.Origin
			protocols []string
		)
		if srsIn.given() {
			circuits, err := circuitsIn(w)
			if err != nil {
				return err
			}
			srs, info, err := srsIn.read(w)
			if err != nil {
				return err
			}
			p2, origin, protocols = &transcript.Phase2Start{SRS: srs, Circuits: circuits}, info.Origin, protocolsOf(circuits)
		}
		switch err := transcript.CheckStart(*dir, p2, w); {
		case errors.Is(err, transcript.ErrStartNotChecked) && !*srsIn.rehearsal:
			return fmt.Errorf("this Phase 2's start is not checked: give the SRS announced (-srs, -srs-sha256) and the circuits (-r1cs) "+
				"to check it before serving it (or, for a rehearsal, -rehearsal): %w", err)
		case errors.Is(err, transcript.ErrStartNotChecked):
			fmt.Fprintln(w, "REHEARSAL: this Phase 2's start is not checked against the SRS announced and the circuits: fit for a rehearsal only.")
		case err != nil:
			return err
		}
		// The SRS's sha256 the close's advice may give: only one given here,
		// and checked; else the announced one is the operator's to give.
		announcedSRS := ""
		if srsIn.given() {
			announcedSRS = strings.ToLower(*srsIn.sha256)
		}
		signKey, err := signKeyIn(w)
		if err != nil {
			return err
		}
		logger := log.New(w, "", log.LstdFlags)
		c, err := coordinator.New(coordinator.Config{
			Dir: *dir, Auth: coordinator.Auth(*auth),
			GitHubClientID: *githubClientID, GitHubClientSecret: githubSecret, GitHubMinAge: *githubMinAge,
			MaxPerAddress: *maxPerAddress, NoAddressLimit: *noAddressLimit, TrustedProxies: proxies, Deny: deny,
			IPv6Prefix: *ipv6Prefix, MaxQueue: *maxQueue, MaxTurns: *maxTurns,
			MaxContributions: *maxContributions, MaxContributionsPerAddress: *maxContributionsPerAddress, MaxContributionsPerNetwork: *maxContributionsPerNetwork,
			MinFree: *minFreeMiB << 20, MaxSessions: *maxSessions,
			Turn: turnGiven(fs, *turn), TurnPresence: *turnPresence, Presence: *presence, Away: *away, Poll: *poll,
			FairPrefix4: *fairPrefix4, FairPrefix6: *fairPrefix6, UploadWithin: *uploadWithin, MaxPerNetwork: *maxPerNetwork,
			CloseAt: closes, DrandRound: *drandRound, Notice: *notice, ReleaseURL: *releaseURL, Origin: origin, Protocols: protocols, Log: logger,
			SignKey: signKey,
		})
		if err != nil {
			return err
		}
		if *closeAt != "" && *drandRound == 0 {
			fmt.Fprintln(w, "REHEARSAL: this phase closes with no drand round announced, so no contribution is cut off before one: fit for a rehearsal only.")
		}
		handler := c.Handler()
		// Behind a proxy of the operator's own, the proxy serves participants
		// over TLS, and browsers are told to come back over HTTPS too (audit
		// L21).
		if *acmeDomain != "" || *cert != "" || len(proxies) > 0 {
			handler = strictTransport(handler)
		}
		// Every request, and every answer, has a deadline: a slow or stalled
		// client holds a handler only so long (audit R-011). The handlers that
		// need longer give themselves it: an upload until its turn ends, a
		// state sent at a minimum pace, an answer after a long check.
		srv := &http.Server{
			Addr:              *listen,
			Handler:           handler,
			ReadHeaderTimeout: 10 * time.Second,
			ReadTimeout:       time.Minute,
			WriteTimeout:      2 * time.Minute,
			// A connection idle this long is closed: kept open, it holds one
			// of its source's maxPerSource (audit M13).
			IdleTimeout:    30 * time.Second,
			MaxHeaderBytes: 64 << 10, // ample for this protocol's headers (audit R-018)
			HTTP2: &http.HTTP2Config{
				MaxConcurrentStreams: 8,           // this protocol has a few requests in flight per participant (audit M14)
				WriteByteTimeout:     time.Minute, // a connection whose reader has stopped reading is closed
				SendPingTimeout:      time.Minute,
				PingTimeout:          15 * time.Second,
			},
			ErrorLog: logger,
		}
		// The stop signals are taken before anything is served (SIGHUP, at
		// the start): an interrupt as it starts serving is handled as any
		// other.
		sigs := make(chan os.Signal, 2)
		stopSignals(sigs)
		defer signal.Stop(sigs)
		if len(deny) > 0 {
			logger.Printf("denying %d networks (%s): send SIGHUP to re-read it", len(deny), *denyFile)
		}
		reload := func() {
			if *denyFile == "" {
				logger.Printf("SIGHUP: no -deny-file to re-read")
				return
			}
			networks, err := readDenyFile(*denyFile)
			if err != nil {
				logger.Printf("SIGHUP: -deny-file: %v; denying the same networks as before", err)
				return
			}
			if len(networks) == 0 {
				logger.Printf("WARNING: SIGHUP: -deny-file names no networks: none is denied now (replace the file whole, as with mv, so a reload never reads it half-written)")
			}
			c.Deny(networks) // which logs
		}
		// Connections are counted per source as the coordinator counts
		// participants, by address, but for the trusted proxies, through
		// which everyone comes.
		sources := func(ln net.Listener) net.Listener { return limitPerSource(ln, proxies, *ipv6Prefix, logger) }
		served := make(chan error, 2)
		var redirect *http.Server
		switch {
		case *acmeDomain != "":
			m := &autocert.Manager{
				Prompt:     autocert.AcceptTOS,
				HostPolicy: autocert.HostWhitelist(*acmeDomain),
				Cache:      autocert.DirCache(*acmeCache),
				Email:      *acmeEmail,
			}
			srv.Addr, srv.TLSConfig = ":443", m.TLSConfig()
			// Port 80 answers Let's Encrypt's challenges and sends everyone else to HTTPS.
			redirect = &http.Server{Addr: ":80", Handler: m.HTTPHandler(nil), ReadHeaderTimeout: 10 * time.Second,
				ReadTimeout: 30 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: time.Minute, ErrorLog: logger}
			go func() { served <- serve(redirect, false, "", "", sources) }()
			go func() { served <- serve(srv, true, "", "", sources) }()
			logger.Printf("serving https://%s/ (and :80 for certificates), keeping the certificate in %s", *acmeDomain, *acmeCache)
		case *cert != "":
			go func() { served <- serve(srv, true, *cert, *key, sources) }()
			// On the standard port, port 80 sends whoever arrives there to HTTPS (audit R-024).
			if host, port, err := net.SplitHostPort(*listen); err == nil && port == "443" {
				redirect = &http.Server{Addr: net.JoinHostPort(host, "80"), Handler: http.HandlerFunc(toHTTPS),
					ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 30 * time.Second,
					IdleTimeout: time.Minute, ErrorLog: logger}
				go func() { served <- serve(redirect, false, "", "", sources) }()
			}
			logger.Printf("serving HTTPS on %s", *listen)
		case len(proxies) > 0:
			go func() { served <- serve(srv, false, "", "", sources) }()
			logger.Printf("serving plain HTTP on %s, to the TLS proxy in front of it (%s)", *listen, *trustedProxy)
		default:
			go func() { served <- serve(srv, false, "", "", sources) }()
			logger.Printf("serving plain HTTP on %s, with no TLS: for tests on this machine only", *listen)
		}
		// A phase closed at its time stays closed: started again, the
		// coordinator serves its transcript, read-only, for anyone to check.
		closedAtStart := c.Closed()
		if closedAtStart {
			logger.Printf("phase in %s: closed, after %d contributions; serving its transcript, read-only, until interrupted",
				*dir, len(c.States()))
		} else {
			logger.Printf("phase in %s: %d contributions so far; participants are admitted %s; interrupt to stop",
				*dir, len(c.States()), *auth)
		}

		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		interrupted := false
	serving: // until an interrupt, or the scheduled close
		for {
			select {
			case err := <-served:
				return err
			case <-sigs:
				interrupted = true
				break serving
			case <-reloads:
				reload()
			case <-tick.C:
				if !closedAtStart && c.Closed() {
					break serving
				}
			}
		}
		// An interrupt stops the coordinator, to restart it or to end the
		// phase by hand, and the phase is not closed: queued participants
		// keep waiting, and their programs join the coordinator started next.
		if interrupted {
			c.Stop()
			logger.Printf("stopping: no new turns; waiting for the one under way (interrupt again to stop now)")
		} else {
			logger.Printf("waiting for the turn under way, if any (interrupt to stop now)") // advance logged the close
		}
		// The head, published before the beacon round is out, binds the seal
		// to this chain: nothing can be added after, or left off the end
		// (audit R-003, R-004). report prints it, with what to do; cutOff,
		// printed at the cut-off, a turn still under way.
		report := func(cutOff bool) error {
			// Final as read: no commit lands after it (Freeze), a check
			// under way refused as it ends, though the clock go back or
			// the server's shutdown time out (the second review, 2).
			head, contributions := c.Freeze()
			if n := c.MissedPublication(); n != 0 {
				return fmt.Errorf("state %d has no confirmed publication before the beacon cutoff. Do not announce or seal this phase. Run the phase again from a new start with a new round", n)
			}
			start, err := ceremony.Inspect(transcript.Path(*dir, 0))
			if err != nil {
				return err
			}
			if late := c.Late(); late > 0 {
				were := fmt.Sprintf("%d contributions were", late)
				if late == 1 {
					were = "1 contribution was"
				}
				fmt.Fprintf(w, "%s checked, or saved, too near the beacon round to be added, and refused: none is in the transcript. "+
					"A contributor lined up and refused so is in the phase only if it is run again (append is refused too).\n", were)
			}
			if n := c.Unsynced(); n != 0 {
				return fmt.Errorf("publication of state %d is unconfirmed. Do not announce or seal now. Check the filesystem, then restart the coordinator for recovery. If timely publication cannot be confirmed for a scheduled phase, run the phase again from a fresh start with a new round", n)
			}
			if cutOff {
				fmt.Fprintf(w, "The contribution cutoff has passed, %s before the beacon round. The head below is final. Any upload still being checked cannot be added.\n", coordinator.AnnounceMargin)
			}
			// A head announced once its beacon is out binds nothing (the
			// remediation review, §3): say when it comes out, or that it is
			// out. Whether the head was announced in time, at this close or
			// at an earlier stop, only the announcement shows.
			advice, out := closeAdvice(c.Round(), c.Closed(), contributions, now())
			fmt.Fprint(w, advice)
			check := "Before you announce it"
			if out {
				check = "If it was announced in time, check it all the same"
			}
			signFlags, sealKey := " -unsigned", " -unsigned"
			if signKey != nil {
				signFlags = fmt.Sprintf(" -key %x -drand %d", []byte(signKey.Public().(ed25519.PublicKey)), c.SignRound())
				sealKey = fmt.Sprintf(" -key %x", []byte(signKey.Public().(ed25519.PublicKey)))
			}
			fmt.Fprintf(w, "  head sha256 %s (contribution %d)\n"+
				"%s: find every contributor you lined up for this phase in this chain (audit H2, H3);\n"+
				"this replays nothing, each contribution checked as it came in, and reads every state once:\n"+
				"  rayls-ceremony verify -dir %s -entries -head %s %s%s -mine <their published receipts, comma-separated>\n"+
				"If one is missing, announce nothing and seal nothing: see the README, on running a ceremony.\n"+
				"Then, before sealing, check the whole chain (about 45 s a contribution at 2^18):\n"+
				"  rayls-ceremony verify -dir %s -head %s %s%s -mine <their published receipts, comma-separated>\n"+
				"and seal, with the round you announced and their receipts:\n"+
				"  rayls-ceremony %s%s -transcript %s -head %s -include <their receipts> -drand <round> -close-at <the close>\n",
				head, contributions, check, *dir, head, quickFlags(start), signFlags, *dir, head, phaseFlags(start, announcedSRS), signFlags,
				sealCommand(start, announcedSRS), sealKey, *dir, head)
			return nil
		}
		busy, hurried, reported, printed := c.Busy(), false, false, false
	wait:
		for c.Busy() {
			// Past the cut-off before the beacon round, the turn under way
			// adds nothing (its upload is refused when its check ends), so the
			// head is final: printed now, not after a check that may run past
			// the round; the coordinator serves on until the turn ends, its
			// participant told to publish nothing (the remediation review, §3).
			if !reported && !printed && c.CutOff() {
				reported, printed = true, true
				logger.Printf("past the cut-off, %s before the beacon round: the head is final; "+
					"serving until the turn ends, for its participant to hear so (interrupt to stop now)", coordinator.AnnounceMargin)
				// Failed, it is printed again at the end; the turn's
				// participant hears of their refusal all the same.
				if err := report(true); err != nil {
					logger.Printf("printing the head at the cut-off: %v", err)
					reported = false
				}
			}
			select {
			case <-sigs:
				hurried = true
				break wait
			case <-reloads: // a network denied loses the last turn too
				reload()
			case <-tick.C:
			}
		}
		// The program whose upload ended the last turn reads the transcript
		// back after its reply: answered still, read-only, for a moment
		// (audit L5), when a turn was under way or a contribution was just
		// accepted, unless told to stop at once, or the head was printed at
		// the cut-off (the turn's contribution refused, nothing to read back).
		recent := false
		if t, err := transcript.Load(*dir); err == nil && len(t.Contributions) > 0 {
			recent = time.Since(t.Contributions[len(t.Contributions)-1].At) < readGrace
		}
		if !hurried && !reported && (busy || recent) {
			logger.Printf("serving the transcript, read-only, for %s (interrupt to stop now)", readGrace)
			select {
			case <-sigs:
			case <-time.After(readGrace):
			}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		for _, s := range []*http.Server{srv, redirect} {
			if s == nil {
				continue
			}
			if err := s.Shutdown(ctx); err != nil {
				logger.Printf("shutting down: %v", err)
			}
		}
		if reported {
			return nil
		}
		return report(false)
	}
}

// supported is coordinator.Supported, which coordinate and append ask
// first: a test of the refusal sets it.
var supported = coordinator.Supported

// readGrace is how long coordinate answers, read-only, after its last turn,
// for the program that made it to read the transcript back.
var readGrace = 30 * time.Second

// now is the time coordinate and append tell the beacon round's by: a test
// of a round already out sets it.
var now = time.Now

// sealCommand is the seal command for the phase that start begins, as
// coordinate prints it at the end, before -transcript and the rest: a
// Phase 2's names the SRS by srs, the sha256 given to coordinate and
// checked, or leaves a place for the announced one (announcedSHA256; audit
// H1, the remediation review, §2).
func sealCommand(start ceremony.Info, srs string) string {
	if start.Kind == ceremony.KindPhase2 {
		return fmt.Sprintf("phase2-seal -ceremony %s -srs <the SRS> -srs-sha256 %s -r1cs <r1cs dir> -keys <a new keys dir>", start.Ceremony, announcedSHA256(srs))
	}
	return "phase1-seal -out <the SRS to write>"
}

// parseProxies reads -trusted-proxy: addresses or CIDRs, comma-separated.
func parseProxies(s string) ([]netip.Prefix, error) {
	var proxies []netip.Prefix
	for _, item := range strings.Split(s, ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		if p, err := netip.ParsePrefix(item); err == nil {
			if p.Addr().Is4In6() {
				// Addresses are compared unmapped (Server.from): an IPv4
				// network written as IPv6 is the IPv4 network, and one
				// wider than ::ffff:0:0/96 is no IPv4 network at all.
				if p.Bits() < 96 {
					return nil, fmt.Errorf("%q: an IPv4 network written as IPv6 is ::ffff:a.b.c.d/96 or longer", item)
				}
				p = netip.PrefixFrom(p.Addr().Unmap(), p.Bits()-96)
			}
			if p.Bits() == 0 {
				return nil, fmt.Errorf("%q is every address", item)
			}
			proxies = append(proxies, p.Masked())
			continue
		}
		a, err := netip.ParseAddr(item)
		if err != nil {
			return nil, fmt.Errorf("%q is not an address or a CIDR", item)
		}
		proxies = append(proxies, netip.PrefixFrom(a.Unmap(), a.Unmap().BitLen()))
	}
	return proxies, nil
}

// strictTransport tells browsers to come back over HTTPS only (audit
// R-024): after one visit, a plain-http link or a typed host name can no
// longer be served a hostile page by someone in between.
func strictTransport(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Strict-Transport-Security", "max-age=31536000")
		next.ServeHTTP(w, r)
	})
}

// stopSignals has c told of the signals that stop a coordinator: Ctrl-C, or
// a systemd stop. Tests send their own.
var stopSignals = func(c chan<- os.Signal) { signal.Notify(c, os.Interrupt, syscall.SIGTERM) }

// reloadSignals has c told of the signal that re-reads -deny-file: SIGHUP,
// as for a systemd reload. Tests send their own.
var reloadSignals = func(c chan<- os.Signal) { signal.Notify(c, syscall.SIGHUP) }

// maxConnections bounds the connections a coordinator holds open at once
// (audit R-011): past it, new ones wait to be accepted, rather than each
// taking memory and a file of its own without end.
const maxConnections = 4096

// serve serves s on its address, over TLS when tls is set (from certFile and
// keyFile, or s.TLSConfig), holding at most maxConnections at once, and from
// one source at most what sources lets through.
func serve(s *http.Server, tls bool, certFile, keyFile string, sources func(net.Listener) net.Listener) error {
	ln, err := net.Listen("tcp", s.Addr)
	if err != nil {
		return err
	}
	ln = netutil.LimitListener(sources(ln), maxConnections)
	if tls {
		return s.ServeTLS(ln, certFile, keyFile)
	}
	return s.Serve(ln)
}

// toHTTPS sends a plain-http request to the same address over HTTPS.
func toHTTPS(w http.ResponseWriter, r *http.Request) {
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	http.Redirect(w, r, "https://"+host+r.URL.RequestURI(), http.StatusMovedPermanently)
}

// beacon prints the drand round to announce for a phase's close, or a
// round's beacon. The last turn handed out before the close may run -turn
// past it (audit R-031), and its upload is checked after that, so the round
// to announce is the first out strictly after the close plus -turn plus
// coordinator.BeaconMargin, the time to check the last upload and to
// announce the head (audit L12; the remediation review, §3): no
// contribution can follow it, nor be accepted after it. coordinate -drand
// takes it.
func beacon(fs *flag.FlagSet) func([]string, io.Writer) error {
	closeAt := fs.String("close-at", "", "when the phase closes, RFC 3339 (2026-12-01T15:00:00Z): print the drand round to announce for it")
	turn := fs.Duration("turn", 60*time.Minute, "the phase's -turn, more than zero: the last turn handed out may run this long past the close")
	round := fs.Uint64("round", 0, "a drand round: fetch it, check its signature, and print its randomness as the beacon")
	when := fs.Uint64("when", 0, "a drand round: print when it comes out (or came out), fetching nothing; a head announced after it binds nothing")
	return func(args []string, w io.Writer) error {
		if err := emptyGiven(fs, "close-at"); err != nil {
			return err
		}
		// A zero -turn is coordinate's default of 60 minutes, not none: a
		// round for no turn at all would come out during the last (audit I13).
		given := 0
		for _, g := range []bool{*closeAt != "", *round != 0, *when != 0} {
			if g {
				given++
			}
		}
		turnGiven := false
		fs.Visit(func(f *flag.Flag) { turnGiven = turnGiven || f.Name == "turn" })
		if given != 1 || len(args) != 0 || *closeAt != "" && (*turn <= 0 || *turn > coordinator.MaxTurn) || *closeAt == "" && turnGiven {
			return fmt.Errorf("%w: beacon takes -close-at (and a -turn of more than zero, at most %s), -round or -when (with no -turn)", errUsage, coordinator.MaxTurn)
		}
		if *when != 0 {
			out, err := drand.Time(*when)
			if err != nil {
				return err
			}
			comes := "comes"
			if !time.Now().Before(out) {
				comes = "came"
			}
			fmt.Fprintf(w, "drand quicknet round %d %s out at %s\n", *when, comes, out.UTC().Format(time.RFC3339))
			return nil
		}
		if *closeAt != "" {
			t, err := parseClose(*closeAt)
			if err != nil {
				return fmt.Errorf("%w: -close-at: %v", errUsage, err)
			}
			r, err := drand.RoundAt(t.Add(*turn + coordinator.BeaconMargin).Add(time.Nanosecond)) // strictly after
			if err != nil {
				return err
			}
			out, err := drand.Time(r)
			if err != nil {
				return err
			}
			fmt.Fprintf(w, "drand quicknet round %d, out at %s: the first out after the close, the last turn (%s), %s to check its upload "+
				"and %s to announce the head. Announce it, and pass it to coordinate as -drand.\n", r, out.UTC().Format(time.RFC3339), *turn,
				coordinator.CheckBudget, coordinator.AnnounceMargin)
			return nil
		}
		b, err := drand.Fetch(context.Background(), &http.Client{Timeout: 30 * time.Second}, drand.Relays(), *round)
		if err != nil {
			return err
		}
		fmt.Fprintf(w, "%x\n", b)
		return nil
	}
}
