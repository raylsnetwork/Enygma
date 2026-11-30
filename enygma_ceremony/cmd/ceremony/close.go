package main

import (
	"crypto/ed25519"
	"fmt"
	"time"

	"enygma_ceremony/ceremony"
	"enygma_ceremony/drand"
)

// phaseFlags are the flags with which verify checks the phase that start
// begins, as announced: its domain, or its protocol, SRS and circuits.
func phaseFlags(start ceremony.Info, srs string) string {
	if start.Kind == ceremony.KindPhase2 {
		return fmt.Sprintf("-ceremony %s -srs <the SRS> -srs-sha256 %s -r1cs <r1cs dir>", start.Ceremony, announcedSHA256(srs))
	}
	return fmt.Sprintf("-size %d", start.N)
}

// closeAdvice is what coordinate says at a phase's close or stop, before
// its head: its contributions, and to announce the head before its beacon
// round, with when it comes out and the time left (a stop: that the phase
// carries on, and to announce it if the stop ends it); or, the round out,
// that a head announced now binds nothing, and what stands then (the
// remediation review, §3), out true.
func closeAdvice(round uint64, closed bool, contributions int, now time.Time) (advice string, out bool) {
	n := fmt.Sprintf("%d contributions", contributions)
	if contributions == 1 {
		n = "1 contribution"
	}
	what := "Closed after " + n + "."
	if !closed {
		what = "Stopped after " + n + "."
	}
	at, err := drand.Time(round)
	known := round != 0 && err == nil
	if known && !now.Before(at) {
		return what + fmt.Sprintf(" The beacon, drand round %d, came out at %s: a head announced now binds nothing. The head below stands "+
			"only if it was announced before then, at an earlier close or stop of this phase; if it was not, the close failed: announce "+
			"nothing, seal nothing, and run the phase again, in a new directory from a new start, with a new round.\n",
			round, at.UTC().Format(time.RFC3339)), true
	}
	before := "before the beacon round is out:\n"
	if known {
		before = fmt.Sprintf("before drand round %d, the phase's beacon, comes out at %s (in %s):\n", round, at.UTC().Format(time.RFC3339),
			at.Sub(now).Round(time.Second))
	}
	if closed {
		return what + " Announce the head now, " + before, false
	}
	return what + " The phase is not closed: started again, it carries on.\nIf this stop ends it, announce the head now, " + before, false
}

// quickFlags are the flags naming the phase that start is the start of, for
// verify -entries, which reads no SRS: -size, or -ceremony.
func quickFlags(start ceremony.Info) string {
	if start.Kind == ceremony.KindPhase2 {
		return "-ceremony " + start.Ceremony
	}
	return fmt.Sprintf("-size %d", start.N)
}

// announcedSHA256 is srs, the SRS's sha256 as given to this command and checked,
// or, when none was, a place for the announced one: never the sha256 the
// phase's own start names, which is what is to be checked (the remediation
// review, §2).
func announcedSHA256(srs string) string {
	if srs == "" {
		return "<the SRS's announced sha256>"
	}
	return srs
}

// now is the time coordinate and append tell the beacon round's by: a test
// of a round already out sets it.
var now = time.Now

// sealCommand is the seal command for the phase that start begins, as
// coordinate prints it at the end, before -transcript and the rest: a
// Phase 2's names the SRS by srs, the sha256 given to coordinate and
// checked, or leaves a place for the announced one (announcedSHA256; audit
// H1, the remediation review, §2).
func sealCommand(start ceremony.Info, srs string) string {
	if start.Kind == ceremony.KindPhase2 {
		return fmt.Sprintf("phase2-seal -ceremony %s -srs <the SRS> -srs-sha256 %s -r1cs <r1cs dir> -keys <a new keys dir>", start.Ceremony, announcedSHA256(srs))
	}
	return "phase1-seal -out <the SRS to write>"
}

// signingFlags formats the signature options for the verify and seal commands
// printed after a coordinated phase or a manual append.
func signingFlags(key ed25519.PrivateKey, round uint64) (verify, seal string) {
	if key == nil {
		return " -unsigned", " -unsigned"
	}
	seal = fmt.Sprintf(" -key %x", []byte(key.Public().(ed25519.PublicKey)))
	return fmt.Sprintf("%s -drand %d", seal, round), seal
}
