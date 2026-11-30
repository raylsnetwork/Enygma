package main

import (
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"time"

	"enygma_ceremony/ceremony"
	"enygma_ceremony/coordinator"
	"enygma_ceremony/drand"
	"enygma_ceremony/transcript"
)

// appendCmd adds a contribution made by hand on top of a phase's latest
// state as its next state, with its entry: the rescue for a contributor
// lined up who got no turn (ADR 0008). It takes the phase directory's
// lock, as a coordinator does, so it refuses a directory one is serving.
func appendCmd(fs *flag.FlagSet) func([]string, io.Writer) error {
	dir := fs.String("dir", "", "the phase's directory, which no coordinator is serving")
	in := fs.String("in", "", "the contribution, made with ceremony contribute on the phase's latest state")
	name := fs.String("name", "", "the contributor's name, as the transcript shows it")
	signKeyIn := signingKeyFlag(fs)
	return func(args []string, w io.Writer) error {
		if err := supported(); err != nil {
			return err
		}
		if *dir == "" || *in == "" || *name == "" || len(args) != 0 {
			return fmt.Errorf("%w: append takes -dir, -in and -name", errUsage)
		}
		// Opening the directory clears its incoming files, and a state
		// written into it is one the transcript has no entry for.
		switch within, err := inside(*in, *dir); {
		case err != nil:
			return err
		case within:
			return fmt.Errorf("%w: -in is a file inside -dir: write the contribution outside the phase's directory", errUsage)
		}
		signKey, err := signKeyIn(w)
		if err != nil {
			return err
		}
		// Its warnings (a state set aside, an entry synced past the
		// cut-off) are the operator's to read.
		c, err := coordinator.New(coordinator.Config{Dir: *dir, SignKey: signKey, Log: log.New(w, "", 0)})
		if err != nil {
			return err
		}
		defer c.Release()
		start, err := ceremony.Inspect(transcript.Path(*dir, 0)) // before the state is added, which then stands
		if err != nil {
			return err
		}
		e, err := c.Append(*in, *name)
		if err != nil {
			return err
		}
		// The head was durable before the cutoff. Journal cleanup or output
		// may finish later, after a new announcement can no longer bind it.
		announce := "then announce this head before the phase's beacon round is out"
		if round := c.Round(); round != 0 {
			out, err := drand.Time(round)
			if err != nil {
				return err
			}
			reported := now()
			if !reported.Before(out) {
				return fmt.Errorf("added %s's contribution as state %d of %s, head sha256 %s, but drand round %d, the phase's beacon, came out "+
					"at %s: a head announced now binds nothing. Use this head only if it was independently announced before then. Otherwise run the phase again, "+
					"in a new directory from a new start, with a new round", e.Participant, e.Index, *dir, e.SHA256, round, out.UTC().Format(time.RFC3339))
			}
			announce = fmt.Sprintf("then announce this head before drand round %d, the phase's beacon, comes out at %s (in %s)",
				round, out.UTC().Format(time.RFC3339), out.Sub(reported).Round(time.Second))
		}
		verifyFlags, sealKey := signingFlags(signKey, e.Round)
		fmt.Fprintf(w, "Added %s's contribution as state %d of %s, on top of %s:\n"+
			"  head sha256 %s (contribution %d)\n"+
			"Find every contributor you lined up for this phase in this chain, %s:\n"+
			"  ceremony verify -dir %s -entries -head %s %s%s -mine <their published receipts, comma-separated>\n"+
			"Before sealing, check the whole chain (about 45 s a contribution at 2^18):\n"+
			"  ceremony verify -dir %s -head %s %s%s -mine <their published receipts, comma-separated>\n"+
			"and seal with their receipts:\n"+
			"  ceremony %s%s -transcript %s -head %s -include <their receipts> -drand <round> -close-at <the close>\n",
			e.Participant, e.Index, *dir, e.Prev, e.SHA256, e.Index, announce, *dir, e.SHA256, quickFlags(start), verifyFlags, *dir, e.SHA256, phaseFlags(start, ""), verifyFlags, sealCommand(start, ""), sealKey, *dir, e.SHA256)
		if signKey != nil {
			line, err := transcript.Acceptance{Phase: transcript.Phase(start), Entry: e}.Line()
			if err != nil {
				return fmt.Errorf("%s's signed acceptance cannot be written out: %w", e.Participant, err)
			}
			fmt.Fprintf(w, "Give %s their signed acceptance, to keep and check with (verify -accepted, ADR 0009):\n%s\n", e.Participant, line)
		}
		return nil
	}
}

// inside reports whether path, or the file a link at path names, is in
// dir or under it: the directories each is in are compared with dir as
// files, so a link, or a name in another case, does not hide it.
func inside(path, dir string) (bool, error) {
	d, err := os.Stat(dir)
	if err != nil {
		return false, err
	}
	target, err := filepath.EvalSymlinks(path)
	if err != nil {
		return false, err
	}
	for _, p := range []string{path, target} {
		if p, err = filepath.Abs(p); err != nil {
			return false, err
		}
		for cur := filepath.Dir(p); ; cur = filepath.Dir(cur) {
			if fi, err := os.Stat(cur); err == nil && os.SameFile(fi, d) {
				return true, nil
			}
			if filepath.Dir(cur) == cur {
				break
			}
		}
	}
	return false, nil
}
