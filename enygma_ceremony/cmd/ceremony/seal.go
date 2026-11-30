package main

import (
	"crypto/ed25519"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"enygma_ceremony/ceremony"
	"enygma_ceremony/coordinator"
	"enygma_ceremony/transcript"
)

// chain lists a seal's contributions, in order.
type chain struct {
	paths   []string
	head    string     // the sha256 of the last, as announced
	include [][32]byte // receipts that must be among them (-include)
	last    time.Time  // when the last was accepted, as its entry says; zero for files given by hand
	closes  time.Time  // when the phase closed, as its closed marker says; zero when none
	round   uint64     // the drand round the phase closed with, as its closed marker says; zero when none
	signed  uint64     // the drand round its contributions are signed for (ADR 0009); zero when they are not
	// scheduled and scheduledRound are the close and the round the phase was
	// run to, as its schedule says (coordinator.ScheduleFile); zero when it
	// has none: a phase stopped before its close has no marker.
	scheduled      time.Time
	scheduledRound uint64
}

// sealed is c as the library seals it: up to its head, with its receipts.
func (c chain) sealed() ceremony.Chain {
	sc := ceremony.Chain{Paths: c.paths, Include: c.include}
	_, _ = hex.Decode(sc.Head[:], []byte(c.head)) // checked by chainFlags
	return sc
}

// included is c's -include, in hex, for a seal's record.
func (c chain) included() []string {
	var out []string
	for _, r := range c.include {
		out = append(out, hex.EncodeToString(r[:]))
	}
	return out
}

// chainFlags declares a seal's -transcript and -head and returns what reads
// the chain to seal (audit R-003): the contributions of the transcript in
// -transcript, or the files given, in order, which must end at -head, the
// head announced at the close. A seal of a chain cut short would leave out
// every contribution after its end.
//
// A seal is of the transcript, whose entries carry the drand round the phase
// was run with, its closed marker and, signed, the coordinator's signatures,
// which a key known (-key, or the one the program was built for) checks;
// and it names the receipts of the contributors lined up (-include). Only a
// rehearsal (-rehearsal) seals files given alone, which carry none of that,
// or a chain no receipt is required in (the remediation review, §2).
func chainFlags(fs *flag.FlagSet, rehearsal *bool) *chainChoice {
	keyIn, unsigned := verificationKey(fs, rehearsal)
	return &chainChoice{
		dir:  fs.String("transcript", "", "the phase's transcript directory (as verify downloads it): its contributions, in order"),
		head: fs.String("head", "", "the sha256 of the phase's last contribution, as announced at the close: what is sealed must end there"),
		include: fs.String("include", "", "the receipts (sha256s, comma-separated) of contributors lined up for the phase, as they published them: each must be in the chain sealed; "+
			"at least one, but in a rehearsal"),
		keyIn:     keyIn,
		unsigned:  unsigned,
		rehearsal: rehearsal,
	}
}

// chainChoice is a seal's chain, as its flags give it.
type chainChoice struct {
	dir, head, include  *string
	keyIn               func() (ed25519.PublicKey, error)
	rehearsal, unsigned *bool
}

// usage checks the chain's flags, and args, the contributions given as
// files, as a call's own error: before anything slow, such as the reseal of
// Phase 1 phase2-seal -phase1 makes.
func (cc *chainChoice) usage(args []string) (head string, receipts [][32]byte, key ed25519.PublicKey, err error) {
	head = strings.ToLower(*cc.head)
	if b, err := hex.DecodeString(head); err != nil || len(b) != 32 {
		return "", nil, nil, fmt.Errorf("%w: -head is the sha256 of the last contribution, as announced at the close", errUsage)
	}
	if (*cc.dir == "") == (len(args) == 0) {
		return "", nil, nil, fmt.Errorf("%w: give -transcript (or, for a rehearsal, the contributions in order), not both", errUsage)
	}
	if receipts, err = sha256List(*cc.include); err != nil {
		return "", nil, nil, fmt.Errorf("%w: -include: %v", errUsage, err)
	}
	if key, err = cc.keyIn(); err != nil {
		return "", nil, nil, err
	}
	switch {
	case len(args) > 0 && !*cc.rehearsal:
		return "", nil, nil, fmt.Errorf("%w: contributions given as files carry no round, close or signature: seal the phase's -transcript (or, for a rehearsal, -rehearsal)", errUsage)
	case len(args) > 0 && key != nil:
		return "", nil, nil, fmt.Errorf("%w: contributions given as files carry no signature to check with -key: seal the phase's -transcript (or give -key '')", errUsage)
	case len(receipts) == 0 && !*cc.rehearsal:
		return "", nil, nil, fmt.Errorf("%w: -include: give the published receipts of the contributors lined up for this phase: a chain without them is one nobody you trust contributed to (or, for a rehearsal, -rehearsal)", errUsage)
	}
	return head, receipts, key, nil
}

// read reads the chain to seal.
func (cc *chainChoice) read(args []string, w io.Writer) (chain, error) {
	h, receipts, key, err := cc.usage(args)
	if err != nil {
		return chain{}, err
	}
	var c chain
	if *cc.dir != "" {
		c, err = loadChain(*cc.dir, h, w, key, *cc.rehearsal && !*cc.unsigned)
	} else {
		c, err = checkChain(chain{paths: args, head: h}, w)
	}
	c.include = receipts
	if err == nil {
		err = earlyIncluded(c)
	}
	if err == nil && len(receipts) == 0 {
		fmt.Fprintln(w, "REHEARSAL: no -include: nothing checks that anyone lined up for this phase is in the chain sealed; fit for a rehearsal only.")
	}
	return c, err
}

// earlyIncluded finds each of c's -include receipts among its files' sha256s
// before a seal fetches its beacon and replays them, which takes hours for
// a large phase: a receipt mistyped, or missing, is said at once. The seal
// checks again on the bytes it replays.
func earlyIncluded(c chain) error {
	if len(c.include) == 0 {
		return nil
	}
	have := map[[32]byte]bool{}
	for _, p := range c.paths {
		h, _, err := transcript.HashFile(p)
		if err != nil {
			return err
		}
		have[h] = true
	}
	for _, r := range c.include {
		if !have[r] {
			return fmt.Errorf("%w: sha256 %x is not one of the %d contributions up to the head", ceremony.ErrNotIncluded, r, len(c.paths))
		}
	}
	return nil
}

// sha256List reads sha256s in hex, comma-separated; "" is none.
func sha256List(s string) ([][32]byte, error) {
	if s == "" {
		return nil, nil
	}
	var out [][32]byte
	for _, f := range strings.Split(s, ",") {
		f = strings.TrimSpace(f)
		if f == "" {
			return nil, errors.New("empty sha256 in list")
		}
		var h [32]byte
		b, err := hex.DecodeString(f)
		if err != nil || len(b) != len(h) {
			return nil, fmt.Errorf("%q is not a sha256", f)
		}
		copy(h[:], b)
		out = append(out, h)
	}
	return out, nil
}

// loadChain lists the contributions of the transcript in dir, which must end
// at head, each signed with key when key is not nil (ADR 0009). A signed
// transcript takes a key, but in a rehearsal: sealed unchecked, a signature
// damaged after verify would go unseen (the second review, 12).
func loadChain(dir, head string, w io.Writer, key ed25519.PublicKey, uncheckedRehearsal bool) (chain, error) {
	if err := coordinator.CheckPublication(dir); err != nil {
		return chain{}, err
	}
	t, err := transcript.Load(dir)
	if err != nil {
		return chain{}, err
	}
	if key == nil && !uncheckedRehearsal {
		if err := checkUnsigned(t); err != nil {
			return chain{}, err
		}
	}
	if key != nil {
		start, err := ceremony.Inspect(transcript.Path(dir, 0))
		if err != nil {
			return chain{}, err
		}
		if _, err := transcript.CheckSigned(t, key, transcript.Phase(start)); err != nil {
			return chain{}, fmt.Errorf("NOT SIGNED: %w", err)
		}
	}
	closes, round, err := coordinator.ClosedWith(dir)
	if err != nil {
		return chain{}, err
	}
	scheduled, scheduledRound, err := coordinator.ScheduledWith(dir)
	if err != nil {
		return chain{}, err
	}
	if scheduled.Nanosecond() != 0 {
		return chain{}, fmt.Errorf("%s's schedule names a close finer than a second, %s, which an earlier build took and no closed marker "+
			"or SRS can record: no seal of it holds; run the phase again, with a close in whole seconds", dir, scheduled.UTC().Format(time.RFC3339Nano))
	}
	if err := entryTimes(t); err != nil {
		return chain{}, err
	}
	c := chain{head: head, closes: closes, round: round, scheduled: scheduled, scheduledRound: scheduledRound}
	for _, e := range t.Contributions {
		c.paths = append(c.paths, transcript.Path(dir, e.Index))
		c.last = e.At
		if e.Index == 1 {
			c.signed = e.Round
		} else if e.Round != c.signed {
			return chain{}, fmt.Errorf("contribution %d is signed for drand round %d, contribution 1 for %d: one run of a phase has one round", e.Index, e.Round, c.signed)
		}
	}
	c, err = checkChain(c, w)
	if err == nil {
		// An entry could have become visible while we read it. An unresolved
		// decision still guards that entry until publication finishes in time.
		err = coordinator.CheckPublication(dir)
	}
	return c, err
}

// entryTimes checks each entry of t names the time it was accepted, none
// before the one before it: the seal holds the beacon round to be out
// after the last, and verify says so before the head is announced (audit
// L12, rerun against the remediation).
func entryTimes(t transcript.Transcript) error {
	var last time.Time
	for _, e := range t.Contributions {
		switch {
		case e.At.IsZero():
			return fmt.Errorf("contribution %d's entry names no time it was accepted, which the beacon round must be out after", e.Index)
		case e.At.Before(last):
			return fmt.Errorf("contribution %d's entry says it was accepted at %s, before contribution %d's %s: out of order",
				e.Index, e.At.UTC().Format(time.RFC3339Nano), e.Index-1, last.UTC().Format(time.RFC3339Nano))
		}
		last = e.At
	}
	return nil
}

// checkChain checks that c ends at its head.
func checkChain(c chain, w io.Writer) (chain, error) {
	if len(c.paths) == 0 {
		return chain{}, errors.New("no contributions to seal")
	}
	got, _, err := transcript.HashFile(c.paths[len(c.paths)-1])
	if err != nil {
		return chain{}, err
	}
	if hex.EncodeToString(got[:]) != c.head {
		return chain{}, fmt.Errorf("the chain ends at sha256 %x, not the announced head %s: sealing it would leave contributions out", got, c.head)
	}
	fmt.Fprintf(w, "Sealing %d contributions, ending at the announced head %s.\n", len(c.paths), c.head)
	return c, nil
}

// emptyGiven refuses a flag of names given with nothing in it, such as an
// unset shell variable: taken as left out, it would check nothing (the
// second review, 10 and 21).
func emptyGiven(fs *flag.FlagSet, names ...string) error {
	var empty []string
	fs.Visit(func(f *flag.Flag) {
		if slices.Contains(names, f.Name) && strings.TrimSpace(f.Value.String()) == "" {
			empty = append(empty, "-"+f.Name)
		}
	})
	if len(empty) > 0 {
		return fmt.Errorf("%w: %s given with nothing in it (an unset shell variable?): give it its value, or leave it out", errUsage, strings.Join(empty, ", "))
	}
	return nil
}

// srsChoice is a Phase 2 command's SRS flags.
type srsChoice struct {
	path, sha256, phase1, phase1Head, phase1CloseAt *string
	phase1Drand                                     *uint64
	rehearsal                                       *bool
	// keyIn is the key a -phase1 reseal checks Phase 1's signatures with,
	// unless -phase1-key gives another (phase1Key): the command's -key (the
	// second review, 12).
	keyIn                    func() (ed25519.PublicKey, error)
	phase1Key                *string
	unsigned, phase1Unsigned *bool
	fs                       *flag.FlagSet
}

// srsFlags declares a Phase 2 command's SRS flags (audit H1): -srs, the SRS
// file, and -srs-sha256, the sha256 announced for it, which the file must
// have: any file decodes as an SRS, including one made from a τ, α and β
// someone kept, and a Phase 2 is only as sound as the Phase 1 its SRS seals.
// With reseal, -phase1 may stand in for -srs-sha256: the Phase 1 transcript
// to reseal as the SRS says it was sealed, which must give the same file,
// with -phase1-head, Phase 1's head as announced, which the SRS must say it
// was sealed up to: any transcript reseals to the SRS sealed from it, and
// the one that counts is the announced one, and with -phase1-drand and
// -phase1-close-at, its round and close as announced, which the SRS must
// say it was sealed with: a transcript reseals as well with another round
// (the remediation review, §2). -rehearsal takes a rehearsal's SRS, sealed
// with a beacon not from drand, and is the command's own: what else it takes
// in a rehearsal, it says.
func srsFlags(fs *flag.FlagSet, reseal bool) *srsChoice {
	c := &srsChoice{
		path:   fs.String("srs", "", "the SRS Phase 2 starts from, as phase1-seal wrote it"),
		sha256: fs.String("srs-sha256", "", "the SRS's sha256, as announced: the SRS must be that file"),
		rehearsal: fs.Bool("rehearsal", false, "a rehearsal, fit for nothing else: take an SRS sealed with a beacon not from drand; a seal also takes contributions as files, "+
			"no -include and -unverified-beacon, and coordinate serves a Phase 2 whose start it cannot check (no -srs or -r1cs), "+
			"or closes with no drand round (-close-at with no -drand)"),
	}
	if reseal {
		c.phase1 = fs.String("phase1", "", "in place of -srs-sha256: Phase 1's transcript directory, resealed as the SRS says it was sealed; the SRS must be that seal")
		c.phase1Head = fs.String("phase1-head", "", "with -phase1: Phase 1's head as announced, which the SRS must have been sealed up to")
		c.phase1Drand = fs.Uint64("phase1-drand", 0, "with -phase1: Phase 1's drand round as announced, which the SRS must have been sealed with")
		c.phase1CloseAt = fs.String("phase1-close-at", "", "with -phase1: Phase 1's close as announced, RFC 3339, which the SRS must have been sealed with")
		c.phase1Key = fs.String("phase1-key", "", "with -phase1: the key Phase 1 was signed with, as announced, when it differs from -key; every contribution resealed must be signed with it")
		c.phase1Unsigned = fs.Bool("phase1-unsigned", false, "with -phase1: Phase 1 was announced as unsigned, independently of Phase 2")
		c.fs = fs
	}
	return c
}

// given reports whether -srs was given.
func (c *srsChoice) given() bool { return *c.path != "" }

// Without an SRS, a pin or a requested Phase 1 reseal would be silently unused.
func (c *srsChoice) checkFlags(fs *flag.FlagSet) error {
	if !c.given() && flagGiven(fs, "srs-sha256", "phase1", "phase1-head", "phase1-drand", "phase1-close-at", "phase1-key", "phase1-unsigned") {
		return fmt.Errorf("%w: SRS pins and Phase 1 reseal options require -srs", errUsage)
	}
	if c.phase1 != nil && *c.phase1 == "" && flagGiven(fs, "phase1-head", "phase1-drand", "phase1-close-at", "phase1-key", "phase1-unsigned") {
		return fmt.Errorf("%w: Phase 1's key, head, round and close go with -phase1", errUsage)
	}
	return nil
}

// read returns the SRS, pinned to the sha256 announced for it or to the
// seal of the Phase 1 transcript in -phase1, and describes it to w.
func (c *srsChoice) read(w io.Writer) (ceremony.SRS, ceremony.Info, error) {
	phase1, phase1Head := "", ""
	if c.phase1 != nil {
		phase1, phase1Head = *c.phase1, strings.ToLower(*c.phase1Head)
	}
	if *c.path == "" || (*c.sha256 == "") == (phase1 == "") || (phase1 == "") != (phase1Head == "") {
		if c.phase1 != nil {
			return ceremony.SRS{}, ceremony.Info{}, fmt.Errorf("%w: give -srs with its sha256 as announced (-srs-sha256), or with Phase 1's transcript to reseal and its head, round and close as announced (-phase1, -phase1-head, -phase1-drand, -phase1-close-at)", errUsage)
		}
		return ceremony.SRS{}, ceremony.Info{}, fmt.Errorf("%w: give -srs with its sha256 as announced (-srs-sha256)", errUsage)
	}
	info, err := ceremony.Inspect(*c.path)
	if err != nil {
		return ceremony.SRS{}, ceremony.Info{}, err
	}
	if info.Kind != ceremony.KindSRS {
		return ceremony.SRS{}, ceremony.Info{}, fmt.Errorf("%s holds a %s, not an SRS", *c.path, info.Kind)
	}
	fmt.Fprintf(w, "SRS %s: sha256 %x\n  %s\n", *c.path, info.Hash, sealedFrom(*info.Phase1))
	srs := ceremony.SRS{Path: *c.path, Rehearsal: *c.rehearsal}
	if phase1 == "" {
		b, err := hex.DecodeString(*c.sha256)
		if err != nil || len(b) != len(srs.SHA256) {
			return ceremony.SRS{}, ceremony.Info{}, fmt.Errorf("%w: -srs-sha256 is the SRS's sha256, as announced", errUsage)
		}
		copy(srs.SHA256[:], b) // the Phase 2 starts only from a file of this sha256, which start checks on the bytes it reads
		if srs.SHA256 != info.Hash {
			// Said now, before a seal loads its chain and fetches its beacon.
			return ceremony.SRS{}, ceremony.Info{}, fmt.Errorf("%w: %s has sha256 %x, and the SRS announced %x", ceremony.ErrSRS, *c.path, info.Hash, srs.SHA256)
		}
		return srs, info, nil
	}
	if head := hex.EncodeToString(info.Phase1.Head[:]); head != phase1Head {
		return ceremony.SRS{}, ceremony.Info{}, fmt.Errorf("%w: the SRS says it was sealed up to head %s, not the announced %s", ceremony.ErrSRS, head, phase1Head)
	}
	// The round and close it says it was sealed with must be the announced
	// ones: a transcript reseals as well with another genuine round.
	if beacon := info.Phase1.Beacon; beacon.DrandRound != 0 {
		closes, err := parseClose(*c.phase1CloseAt)
		switch {
		case *c.phase1Drand == 0 || *c.phase1CloseAt == "":
			return ceremony.SRS{}, ceremony.Info{}, fmt.Errorf("%w: with -phase1, give Phase 1's drand round and close as announced (-phase1-drand, -phase1-close-at)", errUsage)
		case err != nil:
			return ceremony.SRS{}, ceremony.Info{}, fmt.Errorf("%w: -phase1-close-at: %v", errUsage, err)
		}
		if beacon.DrandRound != *c.phase1Drand || !beacon.CloseAt.Equal(closes) {
			return ceremony.SRS{}, ceremony.Info{}, fmt.Errorf("%w: the SRS says it was sealed with drand round %d for the close at %s, not the announced round %d and close %s",
				ceremony.ErrSRS, beacon.DrandRound, beacon.CloseAt.UTC().Format(time.RFC3339), *c.phase1Drand, closes.UTC().Format(time.RFC3339))
		}
	} else if !*c.rehearsal {
		return ceremony.SRS{}, ceremony.Info{}, fmt.Errorf("%w: the SRS was sealed with a beacon not from drand, a rehearsal's: give -rehearsal", ceremony.ErrSRS)
	} else if *c.phase1Drand != 0 || *c.phase1CloseAt != "" {
		return ceremony.SRS{}, ceremony.Info{}, fmt.Errorf("%w: the SRS was sealed with a beacon not from drand, a rehearsal's: it names no round or close for -phase1-drand or -phase1-close-at to be", ceremony.ErrSRS)
	}
	var key ed25519.PublicKey
	unchecked := *c.rehearsal && !*c.unsigned
	switch {
	case *c.phase1Unsigned:
		if flagGiven(c.fs, "phase1-key") {
			return ceremony.SRS{}, ceremony.Info{}, fmt.Errorf("%w: choose either -phase1-key or -phase1-unsigned", errUsage)
		}
		unchecked = false
	case flagGiven(c.fs, "phase1-key"):
		if key, err = transcript.ParseKey(*c.phase1Key); err != nil {
			return ceremony.SRS{}, ceremony.Info{}, fmt.Errorf("%w: -phase1-key: %v", errUsage, err)
		}
	default:
		if key, err = c.keyIn(); err != nil {
			return ceremony.SRS{}, ceremony.Info{}, err
		}
	}
	resealed, err := resealPhase1(w, phase1, *info.Phase1, key, unchecked)
	if err != nil {
		return ceremony.SRS{}, ceremony.Info{}, err
	}
	if resealed != info.Hash {
		return ceremony.SRS{}, ceremony.Info{}, fmt.Errorf("%w: Phase 1 in %s, resealed as the SRS says it was sealed, gives sha256 %x, not the SRS's %x: the SRS is not that Phase 1's seal",
			ceremony.ErrSRS, phase1, resealed, info.Hash)
	}
	fmt.Fprintf(w, "Resealed Phase 1 from %s: the same SRS.\n", phase1)
	srs.SHA256 = info.Hash
	return srs, info, nil
}

// sealedFrom says in a line what an SRS was sealed from.
func sealedFrom(p ceremony.Provenance) string {
	beacon := "a beacon not from drand: a rehearsal's"
	if p.Beacon.DrandRound != 0 {
		beacon = fmt.Sprintf("drand round %d, for the close at %s", p.Beacon.DrandRound, p.Beacon.CloseAt.Format(time.RFC3339))
	}
	return fmt.Sprintf("the seal of Phase 1 up to head %x (%d contributions), with %s", p.Head, p.Contributions, beacon)
}

// resealPhase1 reseals the Phase 1 transcript in dir as p says an SRS was
// sealed: up to its head, each signature checked with key, as a seal of it
// checks them, with its beacon (drand's round, fetched and checked again,
// or a rehearsal's, which the Phase 2 then refuses unless told), and
// returns the sha256 of the SRS it gets.
func resealPhase1(w io.Writer, dir string, p ceremony.Provenance, key ed25519.PublicKey, rehearsal bool) ([32]byte, error) {
	c, err := loadChain(dir, hex.EncodeToString(p.Head[:]), w, key, rehearsal)
	if err != nil {
		return [32]byte{}, err
	}
	// As a seal of the directory would (beaconChoice.read): its closed
	// marker, the round its contributions are signed for, and its schedule.
	if err := c.holdsTo(p.Beacon.DrandRound, p.Beacon.CloseAt, "the SRS was not sealed from it with"); err != nil {
		return [32]byte{}, fmt.Errorf("%w: %v", ceremony.ErrSRS, err)
	}
	beacon := ceremony.Beacon{Value: p.Beacon.Value}
	if p.Beacon.DrandRound != 0 {
		if beacon, _, err = drandBeacon(w, p.Beacon.DrandRound, p.Beacon.CloseAt, c.last); err != nil {
			return [32]byte{}, err
		}
	} else {
		fmt.Fprintln(w, "The SRS was sealed with a beacon not from drand, which whoever sealed it chose: a rehearsal's.")
	}
	tmp, err := os.MkdirTemp("", "ceremony-phase1-")
	if err != nil {
		return [32]byte{}, err
	}
	r, err := ceremony.SealPhase1(filepath.Join(tmp, "srs"), beacon, c.sealed())
	return r.Hash, errors.Join(err, os.RemoveAll(tmp))
}
