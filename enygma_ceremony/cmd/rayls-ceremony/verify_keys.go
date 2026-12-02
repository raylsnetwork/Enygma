package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"enygma_ceremony/ceremony"
)

const phase2SealFile = "ceremony-seal.json"

// verifyKeys is the release check after independently importing the SRS
// again and replaying Phase 2. The approved digests must come from that
// review, outside the installed bundle.
func verifyKeys(fs *flag.FlagSet) func([]string, io.Writer) error {
	name := fs.String("ceremony", "", "approved protocol name")
	srs := fs.String("srs", "", "the SRS, imported from Hermez's powers of tau, with its record beside it (<srs>.json)")
	r1cs := fs.String("r1cs", "", "fresh export of the release circuits, with keys.json")
	keys := fs.String("keys", "", "installed key directory, with its Phase 2 seal record")
	srsHash := fs.String("srs-record-sha256", "", "approved SHA-256 of the SRS's record")
	phase2Hash := fs.String("phase2-seal-sha256", "", "approved SHA-256 of the Phase 2 seal record")
	return func(args []string, out io.Writer) error {
		if len(args) != 0 || *name == "" || *srs == "" || *r1cs == "" || *keys == "" {
			return fmt.Errorf("%w: give -ceremony, -srs, -r1cs, -keys and both approved records' digests", errUsage)
		}
		if err := verifyInstalledKeys(*name, *srs, *r1cs, *keys, *srsHash, *phase2Hash); err != nil {
			return err
		}
		_, err := fmt.Fprintf(out, "Verified %s's installed circuits and keys against the approved SRS and Phase 2 records.\n", *name)
		return err
	}
}

func verifyInstalledKeys(name, srs, r1cs, keys, srsHash, phase2Hash string) error {
	imported, err := readApprovedSeal(srs+".json", srsHash, "srs")
	if err != nil {
		return err
	}
	phase2, err := readApprovedSeal(filepath.Join(keys, phase2SealFile), phase2Hash, "keys")
	if err != nil {
		return err
	}
	if phase2.Ceremony != name {
		return fmt.Errorf("Phase 2 sealed %q, expected %q", phase2.Ceremony, name)
	}
	if imported.SRS != phase2.SRS {
		return fmt.Errorf("Phase 2 used a different SRS from the approved one")
	}
	// The SRS names the powers of tau it was imported from, and the Phase 2
	// record says so (ADR 0010): it must be the approved import.
	if p := phase2.Import; p == nil || *p != *imported.Import {
		return fmt.Errorf("Phase 2's SRS names another import than the approved SRS's, or none")
	}
	if err := requireFileHash(srs, imported.SRS); err != nil {
		return err
	}

	if _, err := os.Stat(filepath.Join(r1cs, ceremony.ManifestFile)); err != nil {
		return fmt.Errorf("release circuits require the protocol's %s: %w", ceremony.ManifestFile, err)
	}
	circuits, err := ceremony.CircuitsIn(r1cs)
	if err != nil {
		return err
	}
	if len(circuits) != len(phase2.Circuits) {
		return fmt.Errorf("release exports %d circuits, the approved seal has %d", len(circuits), len(phase2.Circuits))
	}
	for i, circuit := range circuits {
		sealed := phase2.Circuits[i]
		if sealed.Name != circuit.Name || sealed.PK != circuit.PK || sealed.VK != circuit.VK {
			return fmt.Errorf("%s: circuit or installed key paths differ from the approved seal", circuit.Name)
		}
		for _, file := range []struct{ path, want string }{
			{circuit.R1CS, sealed.R1CS},
			{filepath.Join(keys, circuit.PK), sealed.PKHash},
			{filepath.Join(keys, circuit.VK), sealed.VKHash},
		} {
			if err := requireFileHash(file.path, file.want); err != nil {
				return err
			}
		}
	}
	return nil
}

// readApprovedSeal reads the record at path, which must have the approved
// sha256 pin and be of kind: an SRS's, of Hermez's powers of tau imported
// (ADR 0010), or a Phase 2 seal's, with contributions and a drand round;
// neither a rehearsal's.
func readApprovedSeal(path, pin, kind string) (sealRecord, error) {
	want, err := hex.DecodeString(pin)
	if err != nil || len(want) != sha256.Size {
		return sealRecord{}, fmt.Errorf("%w: %s needs an approved record SHA-256", errUsage, path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return sealRecord{}, err
	}
	if got := sha256.Sum256(data); got != [sha256.Size]byte(want) {
		return sealRecord{}, fmt.Errorf("%s differs from the approved seal digest", path)
	}
	var record sealRecord
	if err := json.Unmarshal(data, &record); err != nil {
		return sealRecord{}, fmt.Errorf("read %s: %w", path, err)
	}
	if record.Kind != kind {
		return sealRecord{}, fmt.Errorf("%s is a record of kind %q, not %q", path, record.Kind, kind)
	}
	// A rehearsal's record is no production one (the remediation review, §2).
	if record.Rehearsal {
		return sealRecord{}, fmt.Errorf("%s is a rehearsal's seal", path)
	}
	switch kind {
	case "srs":
		if record.Import == nil || *record.Import != *importOf(ceremony.Hermez()) {
			return sealRecord{}, fmt.Errorf("%s is not the record of an SRS imported from Hermez's powers of tau", path)
		}
	case "keys":
		if record.Contributions < 1 || record.Beacon.Unverified || record.Beacon.DrandRound == 0 {
			return sealRecord{}, fmt.Errorf("%s is not a contributed keys seal with a verified drand round", path)
		}
		// A seal that found no contributor lined up in its chain is no
		// production seal (the remediation review, §2).
		if len(record.Included) == 0 {
			return sealRecord{}, fmt.Errorf("%s names no contributor lined up for the phase it sealed (included)", path)
		}
	}
	return record, nil
}

func requireFileHash(path, want string) error {
	got, err := hashHex(path)
	if err != nil {
		return err
	}
	if got != want {
		return fmt.Errorf("%s differs from the file in the approved ceremony seal", path)
	}
	return nil
}
