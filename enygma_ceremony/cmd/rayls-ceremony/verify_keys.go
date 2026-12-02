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
	"slices"
	"strings"

	"enygma_ceremony/ceremony"
)

const phase2SealFile = "ceremony-seal.json"

// pinnedSRS is the one SRS a production Phase 2 starts from, Hermez's
// import (ceremony.HermezSRS): join takes a Phase 2 on no other, and
// verify-keys an SRS record of no other. Tests of toy SRSs replace it.
var pinnedSRS = ceremony.HermezSRS()

var pinnedPhase2Start = ceremony.CanonicalPhase2Start()

// rehearsalSRS warns a participant who gave -srs-sha256 when it names
// another SRS than the one pinned: the program then takes a Phase 2 on it,
// which is sound only as whoever made that SRS, so only a rehearsal's.
func rehearsalSRS(pin [32]byte) string {
	if pin == pinnedSRS {
		return ""
	}
	return fmt.Sprintf("WARNING: -srs-sha256 names the SRS of sha256 %x, not Hermez's powers of tau imported (%x).\n"+
		"Contribute with it only to a rehearsal announced as one: keys from it are only as sound as whoever made it.\n", pin, pinnedSRS)
}

// verifyKeys is the release check after independently importing the SRS
// again and replaying Phase 2. The approved digests must come from that
// review, outside the installed bundle. A Phase 2 of several protocols
// (ADR 0011) is checked one protocol's installed keys at a time
// (-protocol), against that protocol's fresh export.
func verifyKeys(fs *flag.FlagSet) func([]string, io.Writer) error {
	name := fs.String("ceremony", "", "approved name of the Phase 2")
	protocol := fs.String("protocol", "", "the protocol whose keys are installed, when the Phase 2 sealed several protocols' circuits")
	srs := fs.String("srs", "", "the SRS, imported from Hermez's powers of tau, with its record beside it (<srs>.json)")
	r1cs := fs.String("r1cs", "", "fresh export of the protocol's release circuits, with keys.json")
	keys := fs.String("keys", "", "installed key directory, with its Phase 2 seal record")
	srsHash := fs.String("srs-record-sha256", "", "approved SHA-256 of the SRS's record")
	phase2Hash := fs.String("phase2-seal-sha256", "", "approved SHA-256 of the Phase 2 seal record")
	return func(args []string, out io.Writer) error {
		if len(args) != 0 || *name == "" || *srs == "" || *r1cs == "" || *keys == "" {
			return fmt.Errorf("%w: give -ceremony, -srs, -r1cs, -keys and both approved records' digests", errUsage)
		}
		if err := verifyInstalledKeys(*name, *protocol, *srs, *r1cs, *keys, *srsHash, *phase2Hash); err != nil {
			return err
		}
		of := *name
		if *protocol != "" {
			of = *protocol + " in " + *name
		}
		_, err := fmt.Fprintf(out, "Verified %s's installed circuits and keys against the approved SRS and Phase 2 records.\n", of)
		return err
	}
}

func verifyInstalledKeys(name, protocol, srs, r1cs, keys, srsHash, phase2Hash string) error {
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
	approved, err := protocolKeys(phase2.Circuits, protocol)
	if err != nil {
		return err
	}
	if len(circuits) != len(approved) {
		return fmt.Errorf("release exports %d circuits, the approved seal has %d", len(circuits), len(approved))
	}
	for i, circuit := range circuits {
		sealed := approved[i]
		if sealed.Name != circuit.Name || filepath.Clean(sealed.PK) != filepath.Clean(circuit.PK) || filepath.Clean(sealed.VK) != filepath.Clean(circuit.VK) {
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

// protocolKeys is the circuits of sealed that protocol's keys are, named
// and placed as its own export and server name and place them: in a Phase
// 2 of several protocols (ADR 0011), the circuits of protocol, out of
// their <protocol>.<name> and <protocol>/; in one of a protocol's circuits
// alone, every one, with protocol "".
func protocolKeys(sealed []circuitRecord, protocol string) ([]circuitRecord, error) {
	var protocols []string
	for _, c := range sealed {
		if c.Protocol != "" && !slices.Contains(protocols, c.Protocol) {
			protocols = append(protocols, c.Protocol)
		}
	}
	switch {
	case len(protocols) == 0 && protocol == "":
		return sealed, nil
	case len(protocols) == 0:
		return nil, fmt.Errorf("%w: the approved Phase 2 sealed one protocol's circuits, not %s among several: give no -protocol", errUsage, protocol)
	case protocol == "":
		return nil, fmt.Errorf("%w: the approved Phase 2 sealed the circuits of %s: name the protocol installed with -protocol", errUsage, strings.Join(protocols, ", "))
	}
	var own []circuitRecord
	for _, c := range sealed {
		if c.Protocol != protocol {
			continue
		}
		name, ok1 := strings.CutPrefix(c.Name, protocol+".")
		pk, ok2 := strings.CutPrefix(c.PK, protocol+"/")
		vk, ok3 := strings.CutPrefix(c.VK, protocol+"/")
		if !ok1 || !ok2 || !ok3 {
			return nil, fmt.Errorf("the approved Phase 2's circuit %s, of %s, is not named or placed as that protocol's", c.Name, protocol)
		}
		c.Name, c.PK, c.VK = name, pk, vk
		own = append(own, c)
	}
	if len(own) == 0 {
		return nil, fmt.Errorf("the approved Phase 2 sealed no circuit of %s, only of %s", protocol, strings.Join(protocols, ", "))
	}
	return own, nil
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
		// The record's word is not enough: the SRS is that import's bytes.
		if record.SRS != hex.EncodeToString(pinnedSRS[:]) {
			return sealRecord{}, fmt.Errorf("%s names the SRS of sha256 %s, not Hermez's import, of sha256 %x", path, record.SRS, pinnedSRS)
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
