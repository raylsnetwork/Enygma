package main

import (
	"context"
	"encoding/hex"
	"flag"
	"fmt"
	"io"
	"net/http"
	"time"

	"enygma_ceremony/ceremony"
	"enygma_ceremony/coordinator"
	"enygma_ceremony/drand"
)

// beacon prints the drand round to announce for a phase's close, or a
// round's beacon. The last turn handed out before the close may run -turn
// past it (audit R-031), and its upload is checked after that, so the round
// to announce is the first out strictly after the close plus -turn plus
// coordinator.BeaconMargin, the time to check the last upload and to
// announce the head (audit L12; the remediation review, §3): no
// contribution can follow it, nor be accepted after it. coordinate -drand
// takes it.
func beacon(fs *flag.FlagSet) func([]string, io.Writer) error {
	closeAt := fs.String("close-at", "", "when the phase closes, RFC 3339 (2026-12-01T15:00:00Z): print the drand round to announce for it")
	turn := fs.Duration("turn", 60*time.Minute, "the phase's -turn, more than zero: the last turn handed out may run this long past the close")
	round := fs.Uint64("round", 0, "a drand round: fetch it, check its signature, and print its randomness as the beacon")
	when := fs.Uint64("when", 0, "a drand round: print when it comes out (or came out), fetching nothing; a head announced after it binds nothing")
	return func(args []string, w io.Writer) error {
		if err := emptyGiven(fs, "close-at"); err != nil {
			return err
		}
		// A zero -turn is coordinate's default of 60 minutes, not none: a
		// round for no turn at all would come out during the last (audit I13).
		given := 0
		for _, g := range []bool{*closeAt != "", *round != 0, *when != 0} {
			if g {
				given++
			}
		}
		turnGiven := false
		fs.Visit(func(f *flag.Flag) { turnGiven = turnGiven || f.Name == "turn" })
		if given != 1 || len(args) != 0 || *closeAt != "" && (*turn <= 0 || *turn > coordinator.MaxTurn) || *closeAt == "" && turnGiven {
			return fmt.Errorf("%w: beacon takes -close-at (and a -turn of more than zero, at most %s), -round or -when (with no -turn)", errUsage, coordinator.MaxTurn)
		}
		if *when != 0 {
			out, err := drand.Time(*when)
			if err != nil {
				return err
			}
			comes := "comes"
			if !time.Now().Before(out) {
				comes = "came"
			}
			fmt.Fprintf(w, "drand quicknet round %d %s out at %s\n", *when, comes, out.UTC().Format(time.RFC3339))
			return nil
		}
		if *closeAt != "" {
			t, err := parseClose(*closeAt)
			if err != nil {
				return fmt.Errorf("%w: -close-at: %v", errUsage, err)
			}
			r, err := drand.RoundAt(t.Add(*turn + coordinator.BeaconMargin).Add(time.Nanosecond)) // strictly after
			if err != nil {
				return err
			}
			out, err := drand.Time(r)
			if err != nil {
				return err
			}
			fmt.Fprintf(w, "drand quicknet round %d, out at %s: the first out after the close, the last turn (%s), %s to check its upload "+
				"and %s to announce the head. Announce it, and pass it to coordinate as -drand.\n", r, out.UTC().Format(time.RFC3339), *turn,
				coordinator.CheckBudget, coordinator.AnnounceMargin)
			return nil
		}
		b, err := drand.Fetch(context.Background(), &http.Client{Timeout: 30 * time.Second}, drand.Relays(), *round)
		if err != nil {
			return err
		}
		fmt.Fprintf(w, "%x\n", b)
		return nil
	}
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
