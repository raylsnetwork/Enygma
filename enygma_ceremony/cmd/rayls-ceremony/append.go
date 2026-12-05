package main

import (
	"crypto/ed25519"
	"flag"
	"fmt"
	"io"
	"log"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"time"

	"enygma_ceremony/ceremony"
	"enygma_ceremony/coordinator"
	"enygma_ceremony/drand"
	"enygma_ceremony/transcript"
)

// signFlags are verify's -key and -drand for an entry e signed with key, for
// its round, or the explicit unsigned mode.
func signFlags(e transcript.Entry, key ed25519.PrivateKey) string {
	if e.Round == 0 {
		return " -unsigned"
	}
	return fmt.Sprintf(" -key %x -drand %d", []byte(key.Public().(ed25519.PublicKey)), e.Round)
}

// sealKeyFlag is a seal's -key for a phase signed with key, or -unsigned for one
// not signed. A seal checks each signature with it as it seals (the second
// review, 12).
func sealKeyFlag(key ed25519.PrivateKey) string {
	if key == nil {
		return " -unsigned"
	}
	return fmt.Sprintf(" -key %x", []byte(key.Public().(ed25519.PublicKey)))
}

// appendCmd adds a contribution made by hand on top of a phase's latest
// state as its next state, with its entry: the rescue for a contributor
// lined up who got no turn (ADR 0008). It takes the phase directory's
// lock, as a coordinator does, so it refuses a directory one is serving.
func (cli ceremonyCLI) appendCmd(fs *flag.FlagSet) func([]string, io.Writer) error {
	dir := fs.String("dir", "", "the phase's directory, which no coordinator is serving")
	in := fs.String("in", "", "the contribution, made with rayls-ceremony contribute on the phase's latest state")
	name := fs.String("name", "", "the contributor's name, as the transcript shows it")
	checkMemory := fs.Int64("check-memory", coordinator.DefaultCheckMemory, "worker address-space budget in bytes (additional address space after startup on macOS)")
	production := cli.fixtureFlags == nil
	signKeyIn := signingKeyFlag(fs, production)
	return func(args []string, w io.Writer) error {
		if err := supported(); err != nil {
			return err
		}
		if *dir == "" || *in == "" || *name == "" || *checkMemory < 1 || len(args) != 0 {
			return fmt.Errorf("%w: append takes -dir, -in, -name and a positive -check-memory", errUsage)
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
		c, err := coordinator.New(coordinator.Config{Dir: *dir, RequireSchedule: production, SignKey: signKey, CheckMemory: *checkMemory, Log: log.New(w, "", 0)})
		if err != nil {
			return err
		}
		defer c.Release()
		start, err := ceremony.Inspect(transcript.Path(*dir, 0)) // before the state is added, which then stands
		if err != nil {
			return err
		}
		if production && (start.Kind != ceremony.KindPhase2 || start.SRS != pinnedSRS) {
			return fmt.Errorf("append requires a Phase 2 transcript on the pinned Hermez SRS")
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
		fmt.Fprintf(w, "Added %s's contribution as state %d of %s, on top of %s:\n"+
			"  head sha256 %s (contribution %d)\n"+
			"Find every contributor you lined up for this phase in this chain, %s:\n"+
			"  rayls-ceremony verify -dir %s -entries -head %s %s%s -mine <their published receipts, comma-separated>\n"+
			"Before sealing, check the whole chain (about 45 s a contribution at 2^18):\n"+
			"  rayls-ceremony verify -dir %s -head %s %s%s -mine <their published receipts, comma-separated>\n"+
			"and seal with their receipts:\n"+
			"  rayls-ceremony %s%s -transcript %s -head %s -include <their receipts> -drand <round> -close-at <the close>\n",
			e.Participant, e.Index, *dir, e.Prev, e.SHA256, e.Index, announce, *dir, e.SHA256, quickFlags(start), signFlags(e, signKey), *dir, e.SHA256, phaseFlags(start, ""), signFlags(e, signKey), sealCommand(start, ""), sealKeyFlag(signKey), *dir, e.SHA256)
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

// readDenyFile reads -deny-file: one address or CIDR a line; blank lines,
// and what follows a #, are left out.
func readDenyFile(path string) ([]netip.Prefix, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var items []string
	for i, line := range strings.Split(string(data), "\n") {
		line, _, _ = strings.Cut(line, "#") // a line left empty is one parseProxies passes over
		if strings.Contains(line, ",") {
			return nil, fmt.Errorf("%s:%d: one address or CIDR a line", path, i+1)
		}
		items = append(items, strings.TrimSpace(line))
	}
	networks, err := parseProxies(strings.Join(items, ","))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return networks, nil
}
