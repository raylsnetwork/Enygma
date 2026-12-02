package main

import (
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"enygma_ceremony/ceremony"
	"enygma_ceremony/coordinator"
	"enygma_ceremony/drand"
	"enygma_ceremony/internal/durable"
	"enygma_ceremony/transcript"
)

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

// chain lists a seal's contributions, in order.
type chain struct {
	paths     []string
	digests   [][32]byte // the sha256 each one's entry gives
	noEntries bool       // the contributions were given as files, with no entries
	head      string     // the sha256 of the last, as announced
	include   [][32]byte // receipts that must be among them (-include)
	last      time.Time  // when the last was accepted, as its entry says; zero for files given by hand
	closes    time.Time  // when the phase closed, as its closed marker says; zero when none
	round     uint64     // the drand round the phase closed with, as its closed marker says; zero when none
	signed    uint64     // the drand round its contributions are signed for (ADR 0009); zero when they are not
	// scheduled and scheduledRound are the close and the round the phase was
	// run to, as its schedule says (coordinator.ScheduleFile); zero when it
	// has none: a phase stopped before its close has no marker.
	scheduled      time.Time
	scheduledRound uint64
}

// sealed is c as the library seals it: up to its head, with its receipts.
func (c chain) sealed() ceremony.Chain {
	sc := ceremony.Chain{Paths: c.paths, Include: c.include, Digests: c.digests, NoEntries: c.noEntries}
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
		c, err = checkChain(chain{paths: args, head: h, noEntries: true}, w)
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
		// The seal holds each file, as it reads it to replay, to the sha256
		// its entry gives (audit 2026-12-01).
		var d [32]byte
		_, _ = hex.Decode(d[:], []byte(e.SHA256)) // a sha256 in hex, as Load checked
		c.paths = append(c.paths, transcript.Path(dir, e.Index))
		c.digests = append(c.digests, d)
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

// beaconRecord is how a seal's beacon was chosen.
type beaconRecord struct {
	DrandRound uint64    `json:"drand_round,omitzero"`
	DrandAt    time.Time `json:"drand_at,omitzero"`
	CloseAt    time.Time `json:"close_at,omitzero"`
	Unverified bool      `json:"unverified,omitzero"` // chosen by whoever sealed: keys fit for tests only
	Beacon     string    `json:"beacon"`              // hex
}

// beaconChoice is a seal's beacon flags.
type beaconChoice struct {
	round      *uint64
	closeAt    *string
	unverified *string
	rehearsal  *bool // a beacon nothing checks is a rehearsal's
}

// beaconFlags declares a seal's beacon flags (audit R-005): -drand, a drand
// round announced before the close, which must come out after both -close-at
// and the last contribution, and is fetched and checked against drand's key;
// or, for tests and rehearsals only, -unverified-beacon, which nothing checks,
// said loudly and recorded as such. A beacon whoever seals could choose, or
// one known before the last contribution, would let them pick the keys.
func beaconFlags(fs *flag.FlagSet, rehearsal *bool) *beaconChoice {
	return &beaconChoice{
		rehearsal:  rehearsal,
		round:      fs.Uint64("drand", 0, "the drand quicknet round announced as the beacon: it must come out after -close-at and after the last contribution"),
		closeAt:    fs.String("close-at", "", "-drand: when the phase closed, as announced, RFC 3339"),
		unverified: fs.String("unverified-beacon", "", "a beacon in hex that nothing checks, for tests and rehearsals only (with -rehearsal): the seal's record says so"),
	}
}

// usage checks that the beacon is given one way, as a call's own error.
func (b *beaconChoice) usage() error {
	switch {
	case (*b.unverified == "") == (*b.round == 0):
		return fmt.Errorf("%w: give the beacon as -drand (with -close-at) or -unverified-beacon, not both", errUsage)
	case *b.round != 0 && *b.closeAt == "":
		return fmt.Errorf("%w: -drand takes -close-at, the close as announced", errUsage)
	case *b.unverified != "" && !*b.rehearsal:
		return fmt.Errorf("%w: -unverified-beacon is a rehearsal's beacon, which nothing checks: give -rehearsal, or the announced -drand and -close-at", errUsage)
	}
	if *b.closeAt != "" {
		if _, err := parseClose(*b.closeAt); err != nil {
			return fmt.Errorf("%w: -close-at: %v", errUsage, err)
		}
	}
	return nil
}

// read returns the beacon for c: after its last contribution, and, when
// it closed with a drand round (its closed marker), that round and no
// other, with the close the marker records.
func (b *beaconChoice) read(w io.Writer, c chain) (ceremony.Beacon, beaconRecord, error) {
	if err := b.usage(); err != nil {
		return ceremony.Beacon{}, beaconRecord{}, err
	}
	var closes time.Time
	if *b.round != 0 {
		var err error
		if closes, err = parseClose(*b.closeAt); err != nil {
			return ceremony.Beacon{}, beaconRecord{}, fmt.Errorf("%w: -close-at: %v", errUsage, err)
		}
	}
	if err := c.holdsTo(*b.round, closes, "seal with"); err != nil {
		return ceremony.Beacon{}, beaconRecord{}, err
	}
	last := c.last
	if *b.round == 0 {
		beacon, err := hex.DecodeString(*b.unverified)
		if err != nil {
			return ceremony.Beacon{}, beaconRecord{}, fmt.Errorf("%w: -unverified-beacon: %v", errUsage, err)
		}
		return unverifiedBeacon(w, beacon)
	}
	return drandBeacon(w, *b.round, closes, last)
}

// holdsTo checks that a seal of c with drand round (zero for a beacon not
// from drand) and the close closes (zero with it) holds to what c's
// directory records: the round and close of its closed marker, of its
// schedule, and the round its contributions are signed for. how says what
// to do instead.
func (c chain) holdsTo(round uint64, closes time.Time, how string) error {
	switch {
	case c.round != 0 && round != c.round:
		return fmt.Errorf("the phase closed with drand round %d as its beacon (its closed marker says so): %s -drand %d", c.round, how, c.round)
	case c.signed != 0 && round != c.signed:
		return fmt.Errorf("the phase's contributions are signed for drand round %d, the round it was run with: %s -drand %d", c.signed, how, c.signed)
	case c.scheduledRound != 0 && round != c.scheduledRound:
		return fmt.Errorf("the phase was run to drand round %d as its beacon (its schedule says so): %s -drand %d", c.scheduledRound, how, c.scheduledRound)
	case round != 0 && !c.closes.IsZero() && !closes.Equal(c.closes):
		return fmt.Errorf("the phase closed at %s (its closed marker says so), not %s: %s -close-at %s",
			c.closes.UTC().Format(time.RFC3339), closes.UTC().Format(time.RFC3339), how, c.closes.UTC().Format(time.RFC3339))
	case round != 0 && !c.scheduled.IsZero() && !closes.Equal(c.scheduled):
		return fmt.Errorf("the phase was run to close at %s (its schedule says so), not %s: %s -close-at %s",
			c.scheduled.UTC().Format(time.RFC3339), closes.UTC().Format(time.RFC3339), how, c.scheduled.UTC().Format(time.RFC3339))
	}
	return nil
}

// parseClose reads a close as announced: RFC 3339, in whole seconds, as
// the closed marker and an SRS record it (the second review, 6).
func parseClose(s string) (time.Time, error) {
	t, err := time.Parse(time.RFC3339, s)
	if err == nil && t.Nanosecond() != 0 {
		err = fmt.Errorf("%s is finer than a second: a close is in whole seconds", s)
	}
	return t, err
}

// unverifiedBeacon is beacon, which nothing checks, said loudly.
func unverifiedBeacon(w io.Writer, beacon []byte) (ceremony.Beacon, beaconRecord, error) {
	if len(beacon) < ceremony.MinBeacon {
		return ceremony.Beacon{}, beaconRecord{}, fmt.Errorf("%w: %d bytes", ceremony.ErrBeacon, len(beacon))
	}
	fmt.Fprintln(w, "WARNING: -unverified-beacon: nothing checks this beacon, so whoever chose it may have chosen the keys."+
		" They are fit for tests and rehearsals only, and their record says so.")
	return ceremony.Beacon{Value: beacon}, beaconRecord{Unverified: true, Beacon: hex.EncodeToString(beacon)}, nil
}

// drandBeacon fetches drand quicknet's round, checked against its key, for
// a phase that closed at closes and whose last contribution was accepted at
// last (zero when unknown): the round must come out after both.
func drandBeacon(w io.Writer, round uint64, closes, last time.Time) (ceremony.Beacon, beaconRecord, error) {
	out, err := drand.Time(round)
	if err != nil {
		return ceremony.Beacon{}, beaconRecord{}, err
	}
	if !out.After(closes) {
		return ceremony.Beacon{}, beaconRecord{}, fmt.Errorf("drand round %d came out at %s, not after the close at %s: "+
			"a beacon known before the close could have been chosen", round, out.UTC().Format(time.RFC3339), closes.UTC().Format(time.RFC3339))
	}
	if !out.After(last) {
		return ceremony.Beacon{}, beaconRecord{}, fmt.Errorf("drand round %d came out at %s, not after the last contribution, accepted at %s",
			round, out.UTC().Format(time.RFC3339), last.UTC().Format(time.RFC3339))
	}
	beacon, err := fetchBeacon(round)
	if err != nil {
		return ceremony.Beacon{}, beaconRecord{}, err
	}
	fmt.Fprintf(w, "Beacon: drand quicknet round %d, out at %s, %x\n", round, out.UTC().Format(time.RFC3339), beacon)
	return ceremony.Beacon{Value: beacon[:], DrandRound: round, CloseAt: closes.UTC()}, beaconRecord{
		DrandRound: round, DrandAt: out.UTC(), CloseAt: closes.UTC(), Beacon: hex.EncodeToString(beacon[:]),
	}, nil
}

// fetchBeacon fetches drand quicknet's round, checked against its key: a
// test of a seal that takes a round sets it.
var fetchBeacon = func(round uint64) ([32]byte, error) {
	return drand.Fetch(context.Background(), &http.Client{Timeout: 30 * time.Second}, drand.Relays(), round)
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

// sealRecord is what a seal writes beside what it sealed: which chain, which
// beacon, which circuits and keys, so that anyone resealing can compare.
type sealRecord struct {
	Kind          string          `json:"kind"` // srs or keys
	Ceremony      string          `json:"ceremony,omitzero"`
	Head          string          `json:"head"` // sha256 of the last contribution sealed
	Contributions int             `json:"contributions"`
	Beacon        beaconRecord    `json:"beacon"`
	SRS           string          `json:"srs_sha256"`         // Phase 1: the SRS written; Phase 2: the SRS it started from
	Phase1        *phase1Record   `json:"phase1,omitzero"`    // Phase 2: what that SRS was sealed from (audit H1)
	Included      []string        `json:"included,omitzero"`  // receipts found in the chain sealed (-include)
	Rehearsal     bool            `json:"rehearsal,omitzero"` // sealed with -rehearsal: fit for a rehearsal only, which verify-keys refuses
	Circuits      []circuitRecord `json:"circuits,omitzero"`
	SealedBy      string          `json:"sealed_by,omitzero"` // the commit of the program that sealed
}

// phase1Record is what a Phase 2's SRS was sealed from, as the SRS says.
type phase1Record struct {
	Head          string    `json:"head"`
	Contributions uint32    `json:"contributions"`
	DrandRound    uint64    `json:"drand_round,omitzero"`
	CloseAt       time.Time `json:"close_at,omitzero"`
	Unverified    bool      `json:"unverified,omitzero"` // a rehearsal's: its beacon not from drand
}

// circuitRecord is one circuit of a sealed Phase 2: its constraint system's
// sha256, and its keys' paths and sha256s.
type circuitRecord struct {
	Name   string `json:"name"`
	R1CS   string `json:"r1cs_sha256"`
	PK     string `json:"pk"`
	PKHash string `json:"pk_sha256"`
	VK     string `json:"vk"`
	VKHash string `json:"vk_sha256"`
}

// writeRecord writes r as JSON at path, which must not exist. It is a
// seal's last output, its mark that the seal is done, so it appears whole
// or not at all: written beside path, synced, linked into place (never over
// a file there), and its directory synced (audit I8).
func writeRecord(path string, r sealRecord) error {
	r.SealedBy = coordinator.Version()
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	f, err := durable.CreatePublic(dir, "."+filepath.Base(path)+".")
	if err != nil {
		return err
	}
	_, err = f.Write(append(data, '\n'))
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Link(f.Name(), path)
	}
	// The name written beside goes before the directory is synced: a crash
	// leaves the record, not a second copy of it under another name.
	rerr := os.Remove(f.Name())
	if err != nil {
		return errors.Join(err, rerr)
	}
	switch serr := durable.SyncDir(dir); {
	case serr != nil:
		return fmt.Errorf("%w: %w", errRecordUnsynced, errors.Join(rerr, serr))
	case rerr != nil: // the seal is done; only the name written beside is left
		return fmt.Errorf("%w, and the seal done, but %s, written beside it, is left over: remove it (%w)", errRecordInPlace, f.Name(), rerr)
	}
	return nil
}

// errRecordInPlace is writeRecord's error once the record is in place: what
// failed after (a sync, a name to remove) leaves the seal it ends complete.
// errRecordUnsynced is the one where the record's directory could not be
// synced, so the record may not be on disk yet.
var (
	errRecordInPlace  = errors.New("the record is in place")
	errRecordUnsynced = fmt.Errorf("%w, but its directory could not be synced", errRecordInPlace)
)

// outputDir makes the directory a seal writes into, syncing what it makes,
// and checks it takes hard links and a sync (durable.CheckDir): before the
// hours a seal can take, not after (audit I8).
func outputDir(dir string) error {
	if err := durable.MkdirAll(dir); err != nil {
		return err
	}
	return durable.CheckDir(dir)
}

// keysCollide refuses a Phase 2 seal's outputs that would land on one
// another (the remediation review, other table): two paths one file where
// letter case is not told apart (macOS's and Windows' file systems), a key
// named as the record is, or one output a directory another is written
// under. A key path is printable ASCII, no name in it ending in "." or " ",
// nor holding "~" and a digit: macOS's file systems take two spellings of
// one accented letter as one name, Windows drops a name's trailing dots and
// spaces, and NTFS may give a file a short name such as PAYMEN~1.KEY, so
// with those no comparison here would tell what one file system holds as
// one file. ceremony.CircuitsIn refuses two keys at one path as written.
func keysCollide(circuits []ceremony.Circuit) error {
	paths := []string{phase2SealFile}
	for _, c := range circuits {
		for _, k := range []string{c.PK, c.VK} {
			k = filepath.ToSlash(filepath.Clean(k))
			if strings.IndexFunc(k, func(r rune) bool { return r < 0x20 || r > 0x7e }) >= 0 {
				return fmt.Errorf("%s's key path %q holds a character beyond printable ASCII", c.Name, k)
			}
			for _, name := range strings.Split(k, "/") {
				if strings.HasSuffix(name, ".") || strings.HasSuffix(name, " ") {
					return fmt.Errorf("%s's key path %q has a name ending in a dot or a space, which Windows drops", c.Name, k)
				}
				for i := 0; i+1 < len(name); i++ {
					if name[i] == '~' && name[i+1] >= '0' && name[i+1] <= '9' {
						return fmt.Errorf("%s's key path %q has a name like a Windows short name (~ and a digit), which another file may have", c.Name, k)
					}
				}
			}
			paths = append(paths, k)
		}
	}
	for i, a := range paths {
		for _, b := range paths[i+1:] {
			la, lb := strings.ToLower(a), strings.ToLower(b)
			switch {
			case la == lb:
				return fmt.Errorf("two of the seal's outputs, %s and %s, would be one file where letter case is not told apart", a, b)
			case strings.HasPrefix(lb, la+"/"), strings.HasPrefix(la, lb+"/"):
				return fmt.Errorf("of the seal's outputs %s and %s, one is a directory the other is written under", a, b)
			}
		}
	}
	return nil
}

// mustBeNew refuses if any of a seal's outputs is there already, or cannot
// be checked: before the hours a seal can take, not after (audit I8).
func mustBeNew(paths ...string) error {
	for _, p := range paths {
		if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("%s: an output is there already, or cannot be checked (%v)", p, err)
		}
	}
	return nil
}

// hashHex is the sha256, in hex, of the file at path.
func hashHex(path string) (string, error) {
	h, _, err := transcript.HashFile(path)
	return hex.EncodeToString(h[:]), err
}
