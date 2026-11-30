package main

import (
	"cmp"
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	neturl "net/url"
	"strings"
	"time"

	"enygma_ceremony/ceremony"
	"enygma_ceremony/drand"
	"enygma_ceremony/participant"
	"enygma_ceremony/transcript"
)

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
	name := fs.String("ceremony", "", "a Phase 2: the protocol announced, e.g. enygma_retail_payments; anything else is refused")
	srsIn := srsFlags(fs, true)
	r1cs, circuitsIn := circuitsFlags(fs)
	keyIn, unsigned := verificationKey(fs, srsIn.rehearsal)
	srsIn.unsigned = unsigned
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
	srsIn.keyIn = keyIn // -phase1's reseal checks Phase 1's signatures with -key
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
			return fmt.Errorf("%w: verify takes -dir, at most one of -url and -static, -srs (with -srs-sha256, or -phase1 with -phase1-head, -phase1-drand and "+
				"-phase1-close-at) and -r1cs for a Phase 2, at most one of -size and -ceremony, and positive limits", errUsage)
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
		if err := emptyGiven(fs, "head", "srs-sha256", "phase1-head", "phase1-close-at", "url", "static"); err != nil {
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
			fmt.Fprintf(w, "Contribution %d is sha256 %s, by %q%s, accepted %s.\n", e.Index, h, e.Participant, e.Account(), e.At.Format(time.RFC3339))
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

// phaseOf names the phase that start is the start of.
func phaseOf(start ceremony.Info) string {
	if start.Kind == ceremony.KindPhase2 {
		return fmt.Sprintf("%s's Phase 2, on the SRS of sha256 %x", start.Ceremony, start.SRS)
	}
	return fmt.Sprintf("Phase 1 for circuits of up to %d constraints", start.N)
}
