package main

import (
	"crypto/ed25519"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"enygma_ceremony/transcript"
)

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
			"(ceremony check-evidence -key <the key announced> FILE):\n%s\n", line)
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
		fmt.Fprintf(w, "Contribution %d is sha256 %s, by %q%s, accepted and signed %s: in the chain checked.\n", e.Index, e.SHA256, e.Participant, e.Account(), e.At.Format(time.RFC3339))
	}
	return nil
}
