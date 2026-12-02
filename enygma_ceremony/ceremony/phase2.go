package ceremony

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/consensys/gnark/backend/groth16/bn254/mpcsetup"
	cs "github.com/consensys/gnark/constraint/bn254"

	"enygma_ceremony/internal/durable"
)

// Circuit is one circuit of a Phase 2 ceremony.
type Circuit struct {
	// Name names the circuit in the ceremony's states: <Protocol>.<its name>
	// in a Phase 2 of several protocols.
	Name string
	// Protocol is the protocol it is of, in a Phase 2 of several protocols
	// (ADR 0011); "" in one of a protocol's circuits alone.
	Protocol string
	// R1CS is the path of its compiled constraint system, as gnark's WriteTo writes it.
	R1CS string
	// PK and VK are where its proving and verifying keys are sealed, relative
	// to the keys directory: <Name>PK.key and <Name>VK.key unless the
	// circuits' directory has a key manifest (CircuitsIn), and in a Phase 2
	// of several protocols inside <Protocol>/.
	PK, VK string
}

// ManifestFile is the key manifest a directory of circuits may hold: a JSON
// object mapping a circuit's name to {"pk": path, "vk": path}, the paths
// its keys are sealed at, relative to the keys directory. A protocol's
// export_r1cs writes it from the paths its gnark server loads keys from,
// so the sealed keys directory has the server's own layout.
const ManifestFile = "keys.json"

// CircuitsIn lists the circuits of dir, sorted by name: a protocol's, as
// its export_r1cs writes them (protocolCircuits), or, when dir holds no
// .r1cs file, every protocol's of a Phase 2 of several (ADR 0011), each in
// a directory of dir named for the protocol. Those are <protocol>.<name>,
// their keys sealed inside <protocol>/, and no constraint system may be
// two protocols' circuit. dir is a directory's path, never a pattern: a
// name holding '[' or '*' lists that directory (audit I10).
func CircuitsIn(dir string) ([]Circuit, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	if slices.ContainsFunc(entries, isR1CS) {
		return protocolCircuits(dir, entries)
	}
	var circuits []Circuit
	for _, e := range entries {
		protocol, sub := e.Name(), filepath.Join(dir, e.Name())
		// A directory, or a link to one: a protocol, which no file name
		// leaves out.
		if fi, err := os.Stat(sub); err != nil && e.Type()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("%q: a link to nothing, a protocol's directory perhaps left out: %w", sub, err)
		} else if err != nil {
			return nil, err
		} else if !fi.IsDir() {
			continue
		}
		// No '.': a circuit's name, <protocol>.<name>, then says which
		// protocol it is of, and no two circuits share one.
		if checkName("protocol", protocol) != nil || strings.Contains(protocol, ".") {
			return nil, fmt.Errorf("%q: a protocol's directory is named for it, letters, digits, '_' and '-', starting with a letter or digit, at most %d bytes", sub, maxName)
		}
		inner, err := os.ReadDir(sub)
		if err != nil {
			return nil, err
		}
		own, err := protocolCircuits(sub, inner)
		if err != nil {
			return nil, err
		}
		for _, c := range own {
			c.Protocol, c.Name = protocol, protocol+"."+c.Name
			if err := checkName("circuit", c.Name); err != nil {
				return nil, fmt.Errorf("%q: %w", c.R1CS, err)
			}
			// In slash form on every system, as the record keeps them.
			c.PK, c.VK = path.Join(protocol, filepath.ToSlash(c.PK)), path.Join(protocol, filepath.ToSlash(c.VK))
			circuits = append(circuits, c)
		}
	}
	if len(circuits) == 0 {
		return nil, fmt.Errorf("no .r1cs files in %s, nor a protocol's directory of them", dir)
	}
	slices.SortFunc(circuits, func(a, b Circuit) int { return strings.Compare(a.Name, b.Name) })
	// A circuit two protocols export would be sealed twice, with keys of
	// its own each time: one protocol's export takes in another's circuit
	// (DvP's leaves out retail's, whose keys it loads).
	seen := map[[32]byte]Circuit{}
	for _, c := range circuits {
		h, err := hashFile(c.R1CS)
		if err != nil {
			return nil, err
		}
		if other, ok := seen[h]; ok && other.Protocol != c.Protocol {
			return nil, fmt.Errorf("%s and %s are the same constraint system (sha256 %x): a circuit is one protocol's, whose export alone gives it", other.R1CS, c.R1CS, h)
		}
		seen[h] = c
	}
	return circuits, nil
}

func isR1CS(e os.DirEntry) bool { return !e.IsDir() && strings.HasSuffix(e.Name(), ".r1cs") }

// hashFile is the sha256 of the file at path.
func hashFile(path string) ([32]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return [32]byte{}, err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return [32]byte{}, err
	}
	return [32]byte(h.Sum(nil)), nil
}

// protocolCircuits lists the <Name>.r1cs files among dir's entries as
// circuits, sorted by name, with their key paths from dir's key manifest
// when it has one. The manifest must name exactly the circuits there, each
// at paths of its own. A directory there holding circuits too, or a link
// to one, is refused: a protocol's, or more of this one's, that the
// listing would leave out. A link to a missing target is passed over, as
// any other entry not a circuit, but for one named as a circuit or the key
// manifest, which is refused, as one among protocols' directories is: a
// circuit, the server's key layout or a protocol perhaps left out.
func protocolCircuits(dir string, entries []os.DirEntry) ([]Circuit, error) {
	for _, e := range entries {
		sub := filepath.Join(dir, e.Name())
		fi, err := os.Stat(sub)
		if errors.Is(err, os.ErrNotExist) && e.Type()&os.ModeSymlink != 0 && !strings.HasSuffix(e.Name(), ".r1cs") && e.Name() != ManifestFile {
			continue
		}
		if err != nil {
			return nil, err
		}
		if !fi.IsDir() {
			continue
		}
		inner, err := os.ReadDir(sub)
		if err != nil {
			return nil, err
		}
		if slices.ContainsFunc(inner, isR1CS) {
			return nil, fmt.Errorf("%s holds circuits, and so does %s in it: give a protocol's directory, or a directory of protocols' alone", dir, sub)
		}
	}
	var circuits []Circuit
	for _, e := range entries {
		name, ok := strings.CutSuffix(e.Name(), ".r1cs")
		if !ok || e.IsDir() {
			continue
		}
		p := filepath.Join(dir, e.Name())
		if err := checkName("circuit", name); err != nil {
			return nil, fmt.Errorf("%q: %w", p, err)
		}
		circuits = append(circuits, Circuit{Name: name, R1CS: p, PK: name + "PK.key", VK: name + "VK.key"})
	}
	if len(circuits) == 0 {
		return nil, fmt.Errorf("no .r1cs files in %s", dir)
	}
	// By circuit name, as -circuits is compared: the file names sort
	// otherwise ("Cubic-2.r1cs" before "Cubic.r1cs"; audit I9).
	slices.SortFunc(circuits, func(a, b Circuit) int { return strings.Compare(a.Name, b.Name) })
	data, err := os.ReadFile(filepath.Join(dir, ManifestFile))
	if errors.Is(err, os.ErrNotExist) {
		return circuits, nil
	}
	if err != nil {
		return nil, err
	}
	var manifest map[string]struct{ PK, VK string }
	if err := json.Unmarshal(data, &manifest); err != nil {
		return nil, fmt.Errorf("%s: %w", filepath.Join(dir, ManifestFile), err)
	}
	if len(manifest) != len(circuits) {
		return nil, fmt.Errorf("%s names %d circuits, %s has %d", ManifestFile, len(manifest), dir, len(circuits))
	}
	taken := map[string]string{}
	for i := range circuits {
		c := &circuits[i]
		keys, ok := manifest[c.Name]
		if !ok {
			return nil, fmt.Errorf("%s has no keys for %s", ManifestFile, c.Name)
		}
		for _, p := range []string{keys.PK, keys.VK} {
			if !filepath.IsLocal(p) {
				return nil, fmt.Errorf("%s: %s's key path %q is not inside the keys directory", ManifestFile, c.Name, p)
			}
			if other, ok := taken[filepath.Clean(p)]; ok {
				return nil, fmt.Errorf("%s: %s and %s both seal keys at %s", ManifestFile, other, c.Name, p)
			}
			taken[filepath.Clean(p)] = c.Name
		}
		c.PK, c.VK = keys.PK, keys.VK
	}
	return circuits, nil
}

// phase2State is Phase 2 after index contributions, for every circuit of one ceremony.
type phase2State struct {
	ceremony string   // the Phase 2's name: enygma for every protocol's circuits (ADR 0011), or one protocol's, e.g. enygma_retail_payments
	srs      [32]byte // sha256 of the SRS file Phase 2 started from
	index    uint32
	circuits []phase2Circuit
}

// phase2Circuit is one circuit's part of a Phase 2 state.
type phase2Circuit struct {
	name string   // the circuit's name: <protocol>.<Name> in a Phase 2 of several protocols
	r1cs [32]byte // sha256 of its compiled constraint system file
	mpc  mpcsetup.Phase2
}

// encode writes the state's body: the ceremony, SRS hash, index, then each
// circuit's name, constraint system hash and gnark Phase 2.
func (s *phase2State) encode(w io.Writer) error {
	if err := putString(w, s.ceremony); err != nil {
		return err
	}
	if err := put(w, s.srs, s.index, uint16(len(s.circuits))); err != nil {
		return err
	}
	for i := range s.circuits {
		c := &s.circuits[i]
		if err := putString(w, c.name); err != nil {
			return err
		}
		if err := put(w, c.r1cs); err != nil {
			return err
		}
		if _, err := c.mpc.WriteTo(w); err != nil {
			return err
		}
	}
	return nil
}

// decode reads a body as encode wrote it.
func (s *phase2State) decode(r *body) error {
	var err error
	if s.ceremony, err = getString(r); err != nil {
		return err
	}
	if err := checkName("ceremony", s.ceremony); err != nil {
		return fmt.Errorf("%w: %v", ErrFormat, err)
	}
	var count uint16
	if err := get(r, &s.srs, &s.index); err != nil {
		return err
	}
	if err := get(r.bounded(), &count); err != nil {
		return err
	}
	if count == 0 {
		// A step of no circuits checks nothing, and seals no key (audit R-034).
		return fmt.Errorf("%w: a Phase 2 of no circuits", ErrFormat)
	}
	// bounded holds the count to 32 bytes a circuit, where each allocates
	// about 576: a circuit takes at least minCircuit in the file (audit R-073).
	if room := max(r.left, 0) / minCircuit; int64(count) > room {
		return fmt.Errorf("%w: %d circuits, where %d bytes are left", ErrFormat, count, r.left)
	}
	s.circuits = make([]phase2Circuit, count)
	for i := range s.circuits {
		c := &s.circuits[i]
		if c.name, err = getString(r); err != nil {
			return err
		}
		if err := checkName("circuit", c.name); err != nil {
			return fmt.Errorf("%w: %v", ErrFormat, err)
		}
		if err := get(r, &c.r1cs); err != nil {
			return err
		}
		if _, err := c.mpc.ReadFrom(r.bounded()); err != nil {
			return fmt.Errorf("%w: circuit %q: %v", ErrFormat, c.name, err)
		}
		// gnark's Contribute panics past 255 commitments, after drawing the
		// randomness (audit R-009), and its seal past maxCommitments (I7):
		// refused here, before anyone contributes.
		if n := len(c.mpc.Parameters.G1.SigmaCKK); n > maxCommitments {
			return fmt.Errorf("%w: circuit %q: %d commitments, more than a Phase 2 can seal (%d)", ErrFormat, c.name, n, maxCommitments)
		}
	}
	return nil
}

// maxName is the longest a Phase 2's ceremony or circuit name may be.
const maxName = 64

// checkName refuses a ceremony or circuit name (what says which) that is not
// plain: letters, digits, '_', '.' and '-', starting with a letter or a
// digit, at most maxName bytes. Every name of Enygma's protocols and
// circuits is one. A Phase 2's names come from its state file, which a
// coordinator may have made: they are printed, logged, and put in file
// paths and in the commands the coordinator prints, so a plain name is one
// no terminal or shell acts on (audit M2, M3).
func checkName(what, name string) error {
	ok := name != "" && len(name) <= maxName
	for i := 0; ok && i < len(name); i++ {
		switch b := name[i]; {
		case 'a' <= b && b <= 'z', 'A' <= b && b <= 'Z', '0' <= b && b <= '9':
		case (b == '_' || b == '.' || b == '-') && i > 0:
		default:
			ok = false
		}
	}
	if !ok {
		return fmt.Errorf("a %s name must be letters, digits, '_', '.' and '-', starting with a letter or digit, at most %d bytes: not %q", what, maxName, name)
	}
	return nil
}

// maxCommitments is the most commitments a circuit's Phase 2 may hold. gnark
// tells each one's proof apart by a byte (255), but its Phase 2 seal draws
// 1 + commitments field elements from the beacon with RFC 9380's
// expand_message, which gives at most 170: past 169 commitments the seal
// panics, after the whole phase has run (audit I7).
const maxCommitments = 169

// minCircuit is the fewest bytes a circuit takes in a Phase 2 file: its [δ]₂
// (64) and δ's update proof (32 and 64) alone, compressed.
const minCircuit = 160

// info describes the state, whose file has sha256 h.
func (s *phase2State) info(h [32]byte) Info {
	names := make([]string, len(s.circuits))
	r1cs := make([][32]byte, len(s.circuits))
	for i, c := range s.circuits {
		names[i], r1cs[i] = c.name, c.r1cs
	}
	return Info{Kind: KindPhase2, Index: s.index, Ceremony: s.ceremony, Circuits: names, R1CS: r1cs, SRS: s.srs, Hash: h}
}

// checkPhase2Step checks that next is one valid contribution on top of prev.
func checkPhase2Step(prev, next *phase2State) error {
	if err := sameCeremony(prev, next); err != nil {
		return err
	}
	if next.index != prev.index+1 {
		return fmt.Errorf("%w: contribution %d on top of state %d", ErrIndex, next.index, prev.index)
	}
	for i := range prev.circuits {
		// As in checkPhase1Step: a contribution with no challenge passes
		// gnark's Verify, which fills it in, and would fail the next one's seal.
		if len(next.circuits[i].mpc.Challenge) == 0 {
			return fmt.Errorf("%w: circuit %q: it does not name the state it builds on (no challenge)",
				ErrInvalidContribution, prev.circuits[i].name)
		}
		if err := prev.circuits[i].mpc.Verify(&next.circuits[i].mpc); err != nil {
			return fmt.Errorf("%w: circuit %q: %v", ErrInvalidContribution, prev.circuits[i].name, err)
		}
	}
	return nil
}

// sameCeremony checks that b is a state of a's ceremony: the same name, SRS,
// and circuits in the same order.
func sameCeremony(a, b *phase2State) error {
	if b.ceremony != a.ceremony {
		return fmt.Errorf("%w: ceremony %q, want %q", ErrMismatch, b.ceremony, a.ceremony)
	}
	if b.srs != a.srs {
		return fmt.Errorf("%w: started from SRS %x, want %x", ErrMismatch, b.srs, a.srs)
	}
	if !slices.EqualFunc(a.circuits, b.circuits, sameCircuit) {
		return fmt.Errorf("%w: circuits %s, want %s", ErrMismatch, circuitList(b), circuitList(a))
	}
	return nil
}

// sameCircuit reports whether two circuit entries name the same constraint system.
func sameCircuit(a, b phase2Circuit) bool { return a.name == b.name && a.r1cs == b.r1cs }

// circuitList prints a state's circuits as "name":hash-prefix, for errors.
// A name is whatever an uploaded state says, so it is quoted (audit R-042).
func circuitList(s *phase2State) string {
	parts := make([]string, len(s.circuits))
	for i, c := range s.circuits {
		parts[i] = fmt.Sprintf("%q:%x", c.name, c.r1cs[:4])
	}
	return "[" + strings.Join(parts, " ") + "]"
}

// sealInput is what sealing a circuit needs besides its last state: its cut
// of the SRS and gnark's evaluations of its constraints there.
type sealInput struct {
	commons *mpcsetup.SrsCommons
	evals   mpcsetup.Phase2Evaluations
}

// SRS is the SRS a Phase 2 starts from: its file, and the sha256 announced
// for it, which the file must have (audit H1). Any file decodes as an SRS,
// including one made from a τ, α and β someone kept, and the keys take α
// and β from it, so a Phase 2 is only as sound as the powers its SRS holds:
// the announced sha256 is the one independent importers of Hermez's powers
// of tau got (ADR 0010). A rehearsal's SRS, any other, is taken only when
// Rehearsal says so.
type SRS struct {
	Path      string
	SHA256    [32]byte
	Rehearsal bool
}

// start computes the start of Phase 2 for ceremony's circuits from the SRS
// at srs.Path. It holds no randomness, so a verifier recomputes it rather
// than trusting a file. gnark evaluates a circuit's constraints one by one,
// so the circuits are started in parallel.
func start(ceremony string, srsIn SRS, circuits []Circuit) (*phase2State, []sealInput, Origin, error) {
	if err := checkName("ceremony", ceremony); err != nil {
		return nil, nil, Origin{}, err
	}
	if len(circuits) == 0 {
		return nil, nil, Origin{}, errors.New("no circuits")
	}
	for _, c := range circuits {
		if err := checkName("circuit", c.Name); err != nil {
			return nil, nil, Origin{}, err
		}
	}
	srs, srsHash, err := readSRS(srsIn.Path)
	if err != nil {
		return nil, nil, Origin{}, err
	}
	if srsHash != srsIn.SHA256 {
		return nil, nil, Origin{}, fmt.Errorf("%w: %s has sha256 %x, and the SRS announced %x", ErrSRS, srsIn.Path, srsHash, srsIn.SHA256)
	}
	if srs.origin.Rehearsal() && !srsIn.Rehearsal {
		why := "was imported from a powers of tau other than Hermez's"
		if srs.origin.Phase1 != nil {
			why = "was sealed from a Phase 1 of the ceremony's own, not imported from Hermez's powers of tau"
		}
		return nil, nil, Origin{}, fmt.Errorf("%w: %s %s, so it is a rehearsal's", ErrSRS, srsIn.Path, why)
	}
	// What an SRS says it was made from is its own word: only the bytes of
	// Hermez's import, which this program pins, start a production Phase 2.
	if srsHash != hermezSRS && !srsIn.Rehearsal {
		return nil, nil, Origin{}, fmt.Errorf("%w: %s, of sha256 %x, says it was imported from Hermez's powers of tau, but is not that import, the SRS of sha256 %x, so it is a rehearsal's",
			ErrSRS, srsIn.Path, srsHash, hermezSRS)
	}
	s := &phase2State{ceremony: ceremony, srs: srsHash, circuits: make([]phase2Circuit, len(circuits))}
	seal := make([]sealInput, len(circuits))
	errs := make([]error, len(circuits))
	var wg sync.WaitGroup
	for i, c := range circuits {
		wg.Go(func() {
			// gnark's Initialize panics on a circuit it cannot set up; that is
			// this circuit's error, not a crash of every circuit's setup.
			defer func() {
				if r := recover(); r != nil {
					errs[i] = fmt.Errorf("circuit %q: %v", c.Name, r)
				}
			}()
			r1cs, h, err := readR1CS(c.R1CS)
			if err != nil {
				errs[i] = err
				return
			}
			commons, err := srs.forCircuit(r1cs)
			if err != nil {
				errs[i] = fmt.Errorf("circuit %q: %w", c.Name, err)
				return
			}
			s.circuits[i].name, s.circuits[i].r1cs = c.Name, h
			seal[i] = sealInput{commons: commons, evals: s.circuits[i].mpc.Initialize(r1cs, commons)}
			if n := len(s.circuits[i].mpc.Parameters.G1.SigmaCKK); n > maxCommitments {
				errs[i] = fmt.Errorf("circuit %q: %d commitments, more than a Phase 2 can seal (%d)", c.Name, n, maxCommitments)
			}
		})
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		return nil, nil, Origin{}, err
	}
	return s, seal, srs.origin, nil
}

// readR1CS reads a compiled constraint system and returns it with the
// sha256 of its file.
func readR1CS(path string) (*cs.R1CS, [32]byte, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, [32]byte{}, err
	}
	r1cs := new(cs.R1CS) // empty, as groth16.NewCS makes it; NewR1CS is for gnark's compiler only
	if _, err := r1cs.ReadFrom(bytes.NewReader(data)); err != nil {
		return nil, [32]byte{}, fmt.Errorf("%s: %w", path, err)
	}
	return r1cs, sha256.Sum256(data), nil
}

// NewPhase2 writes the start of ceremony's Phase 2 for circuits to out, from
// the SRS srs names.
func NewPhase2(out, ceremony string, srs SRS, circuits []Circuit) (Receipt, error) {
	s, _, _, err := start(ceremony, srs, circuits)
	if err != nil {
		return Receipt{}, err
	}
	h, err := create(out, KindPhase2, s.encode)
	return Receipt{Info: s.info(h)}, err
}

// SealPhase2 replays ceremony's Phase 2 from its start, recomputed from the
// SRS srs names and the circuits, through chain's contributions in order,
// checking the chain as Chain says and each
// step as Check does; applies the beacon as a last, public contribution; and
// writes each circuit's proving and verifying key into keysDir at its PK
// and VK paths, in the form gnark's ReadFrom loads, never over an existing
// file. It writes and syncs every key before linking their names one at a
// time. A caller publishing all keys together must give it a private
// directory and rename that directory once its seal record is complete,
// as phase2-seal does. It returns the keys it sealed, including when a
// directory sync or cleanup fails after the keys were installed.
func SealPhase2(keysDir, ceremony string, srs SRS, circuits []Circuit, beacon []byte, chain Chain) (Sealed, error) {
	if err := checkBeacon(beacon); err != nil {
		return Sealed{}, err
	}
	if len(chain.Paths) == 0 {
		return Sealed{}, errors.New("no contributions to seal")
	}
	if err := chain.shape(); err != nil {
		return Sealed{}, err
	}
	for _, c := range circuits { // before the hours a seal can take
		for _, p := range []string{c.PK, c.VK} {
			if _, err := os.Lstat(filepath.Join(keysDir, p)); !errors.Is(err, os.ErrNotExist) {
				return Sealed{}, fmt.Errorf("%s: a key is there already, or cannot be checked (%v)", filepath.Join(keysDir, p), err)
			}
		}
	}
	prev, seal, origin, err := start(ceremony, srs, circuits)
	if err != nil {
		return Sealed{}, err
	}
	if err := chain.checkStart(KindPhase2, prev); err != nil {
		return Sealed{}, err
	}
	replayed := make([][32]byte, len(chain.Paths))
	for i, path := range chain.Paths {
		next := new(phase2State)
		if replayed[i], err = open(path, KindPhase2, next); err != nil {
			return Sealed{}, err
		}
		if err := chain.entry(i, replayed[i]); err != nil {
			return Sealed{}, err
		}
		if err := checkPhase2Step(prev, next); err != nil {
			return Sealed{}, fmt.Errorf("contribution %d (%s): %w", i+1, path, err)
		}
		prev = next
	}
	if err := chain.check(replayed); err != nil {
		return Sealed{}, err
	}
	type written struct {
		tmp, path string
	}
	var keys []written
	var placed []string
	undo := func(err error) error {
		for _, k := range keys {
			if rerr := os.Remove(k.tmp); rerr != nil && !errors.Is(rerr, os.ErrNotExist) {
				err = errors.Join(err, rerr)
			}
		}
		for _, p := range placed {
			err = errors.Join(err, os.Remove(p))
		}
		return err
	}
	sealed := Sealed{Origin: origin}
	for i := range prev.circuits {
		c := &prev.circuits[i]
		pk, vk := c.mpc.Seal(seal[i].commons, &seal[i].evals, beacon)
		made := SealedKeys{R1CS: c.r1cs}
		for _, k := range []struct {
			path string
			key  io.WriterTo
			hash *[32]byte
		}{{filepath.Join(keysDir, circuits[i].PK), pk, &made.PK}, {filepath.Join(keysDir, circuits[i].VK), vk, &made.VK}} {
			tmp, h, err := writeKey(k.path, k.key)
			if err != nil {
				return Sealed{}, undo(err)
			}
			*k.hash = h
			keys = append(keys, written{tmp, k.path})
		}
		sealed.Keys = append(sealed.Keys, made)
	}
	for _, k := range keys {
		// Link, not rename: it fails, rather than replace, if a key appeared there meanwhile.
		if err := os.Link(k.tmp, k.path); err != nil {
			return Sealed{}, undo(err)
		}
		placed = append(placed, k.path)
	}
	err = nil
	// Every directory from each key's up to keysDir: writeKey's MkdirAll may
	// have made any of them below keysDir. (phase2-seal's keysDir is a new
	// directory beside -keys, which it renames to -keys once the record is
	// in it too, and syncs the directory above after.)
	dirs := map[string]bool{filepath.Clean(keysDir): true}
	for _, k := range keys {
		if rerr := os.Remove(k.tmp); rerr != nil {
			err = errors.Join(err, fmt.Errorf("%s, written beside a key, is left over: remove it (%w)", k.tmp, rerr))
		}
		for d := filepath.Dir(k.path); ; d = filepath.Dir(d) {
			dirs[d] = true
			if d == filepath.Clean(keysDir) || d == filepath.Dir(d) {
				break
			}
		}
	}
	for dir := range dirs {
		err = errors.Join(err, durable.SyncDir(dir))
	}
	if err != nil {
		return sealed, fmt.Errorf("the keys are written in %s, but: %w", keysDir, err)
	}
	return sealed, nil
}

// Sealed is what SealPhase2 sealed: where the SRS says its powers come
// from, and each circuit's files, in the circuits' order.
type Sealed struct {
	Origin Origin
	Keys   []SealedKeys
}

// SealedKeys are the sha256s of one circuit's constraint system, as the
// seal read it, and of its proving and verifying keys, as it wrote them.
type SealedKeys struct{ R1CS, PK, VK [32]byte }

// writeKey writes a gnark key with its WriteTo, the form the gnark servers
// load, to a new file beside path that anyone may read, synced, and returns
// that file's name and the key's sha256. A failed write leaves no file
// behind.
func writeKey(path string, key io.WriterTo) (tmp string, digest [32]byte, err error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", digest, err
	}
	f, err := durable.CreatePublic(filepath.Dir(path), "."+filepath.Base(path)+".")
	if err != nil {
		return "", digest, err
	}
	defer func() {
		if err != nil {
			f.Close()
			err = errors.Join(err, os.Remove(f.Name()))
		}
	}()
	h := sha256.New()
	w := bufio.NewWriterSize(io.MultiWriter(f, h), 1<<20)
	if _, err = key.WriteTo(w); err != nil {
		return "", digest, err
	}
	if err = w.Flush(); err != nil {
		return "", digest, err
	}
	if err = f.Sync(); err != nil {
		return "", digest, err
	}
	copy(digest[:], h.Sum(nil))
	return f.Name(), digest, f.Close()
}
