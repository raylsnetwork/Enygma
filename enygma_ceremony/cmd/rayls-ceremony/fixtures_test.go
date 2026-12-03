package main

import (
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"path/filepath"

	"enygma_ceremony/ceremony"
	"enygma_ceremony/internal/durable"
)

var fixtureCLI = ceremonyCLI{fixtureFlags: func(fs *flag.FlagSet, opts *fixtureOptions) {
	fs.BoolVar(&opts.rehearsal, "rehearsal", false, "allow fixture inputs")
	if fs.Name() == "phase1-seal" || fs.Name() == "phase2-seal" {
		fs.StringVar(&opts.beacon, "unverified-beacon", "", "fixture beacon in hex")
	}
}}

var fixtureCommands = func() map[string]command {
	commands := fixtureCLI.commands()
	commands["phase1-new"] = phase1New
	commands["phase1-seal"] = phase1Seal
	return commands
}()

func runFixtureCLI(args []string, stdout, stderr io.Writer) int {
	return fixtureCLI.runCommands(fixtureCommands, args, stdout, stderr)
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

// phase1Seal replays Phase 1 and writes the SRS, and beside it a record of
// what it sealed (<out>.json).
func phase1Seal(fs *flag.FlagSet) func([]string, io.Writer) error {
	opts := fixtureCLI.options(fs)
	chain := chainFlags(fs, &opts.rehearsal, true)
	beacon := beaconFlags(fs, opts)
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
		record := sealRecord{Kind: "srs", Head: c.head, Contributions: len(c.paths), Beacon: rec, SRS: hex.EncodeToString(r.Hash[:]), Included: c.included(), Rehearsal: opts.rehearsal}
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
