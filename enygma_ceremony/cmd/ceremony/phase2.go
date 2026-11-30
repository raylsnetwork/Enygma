package main

import (
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"enygma_ceremony/ceremony"
	"enygma_ceremony/internal/durable"
	"enygma_ceremony/transcript"
)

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

// writeKeyRecord persists the staging bundle's last file before it can be published.
var writeKeyRecord = writeRecord

// phase2Seal replays a protocol's Phase 2 and writes its keys, and a record
// of what it sealed (ceremony-seal.json in the keys directory).
func phase2Seal(fs *flag.FlagSet) func([]string, io.Writer) error {
	name := fs.String("ceremony", "", "the ceremony's name, as phase2-new was given it")
	srsIn := srsFlags(fs, true)
	r1cs, circuitsIn := circuitsFlags(fs)
	chain := chainFlags(fs, srsIn.rehearsal)
	srsIn.unsigned = chain.unsigned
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
		if err := srsIn.checkFlags(fs); err != nil {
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
		rerr := writeKeyRecord(filepath.Join(partial, phase2SealFile), record)
		if rerr != nil && !errors.Is(rerr, errRecordInPlace) {
			return discarded(errors.Join(sealErr, rerr))
		}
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

// circuitsFlags declares -r1cs and -circuits and returns the -r1cs directory
// and what lists the circuits in it (audit R-036). Its key manifest
// (keys.json) names them, or else -circuits must, and every .r1cs file there
// must be one of them: a stray file never becomes a circuit of the keys. It
// prints each circuit, with its constraint system's sha256, to w.
func circuitsFlags(fs *flag.FlagSet) (*string, func(w io.Writer) ([]ceremony.Circuit, error)) {
	r1cs := fs.String("r1cs", "", "the directory of the protocol's <Name>.r1cs files")
	names := fs.String("circuits", "", "the circuits, by name, comma-separated: needed when the -r1cs directory has no keys.json")
	return r1cs, func(w io.Writer) ([]ceremony.Circuit, error) {
		all, err := ceremony.CircuitsIn(*r1cs)
		if err != nil {
			return nil, err
		}
		_, err = os.Stat(filepath.Join(*r1cs, ceremony.ManifestFile))
		manifest := err == nil
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		if *names == "" && !manifest {
			return nil, fmt.Errorf("%w: %s has no %s, so name its circuits with -circuits", errUsage, *r1cs, ceremony.ManifestFile)
		}
		if *names != "" {
			want := strings.Split(*names, ",")
			slices.Sort(want)
			var have []string
			for _, c := range all {
				have = append(have, c.Name)
			}
			if !slices.Equal(want, have) {
				return nil, fmt.Errorf("-circuits names %s, but %s holds %s: they must be the same circuits",
					strings.Join(want, ", "), *r1cs, strings.Join(have, ", "))
			}
		}
		for _, c := range all {
			h, _, err := transcript.HashFile(c.R1CS)
			if err != nil {
				return nil, err
			}
			fmt.Fprintf(w, "circuit %-24s %s, sha256 %x\n", c.Name, c.R1CS, h)
		}
		return all, nil
	}
}
