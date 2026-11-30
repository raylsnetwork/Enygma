package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/crypto/acme/autocert"

	"enygma_ceremony/ceremony"
	"enygma_ceremony/coordinator"
	"enygma_ceremony/transcript"
)

// coordinate runs a phase as a service until interrupted. On the first
// interrupt it hands out no more turns and waits for the one under way; on
// the second it stops at once.
func coordinate(fs *flag.FlagSet) func([]string, io.Writer) error {
	dir := fs.String("dir", "", "the phase's directory, holding state-0 from phase1-new or phase2-new")
	auth := fs.String("auth", string(coordinator.AuthOpen), "how anyone joins: open (with the link alone) or github (signed in with GitHub)")
	githubClientID := fs.String("github-client-id", "", "-auth github: the client ID of a GitHub OAuth app with the device flow enabled")
	githubSecretFile := fs.String("github-client-secret-file", "", "-auth github: a file holding the app's client secret, with which the coordinator admits only the app's own tokens")
	githubMinAge := fs.Duration("github-min-age", 30*24*time.Hour, "-auth github: how old a GitHub account must be")
	maxPerAddress := fs.Int("max-per-address", 3, "participants from one network address queued, or holding the turn, at once: at least 1 (-no-address-limit lifts the bound)")
	noAddressLimit := fs.Bool("no-address-limit", false, "no bound on the participants from one network address: lifts -max-per-address, -max-per-network, -max-contributions-per-address, and the 16 registrations one address holds at once")
	ipv6Prefix := fs.Int("ipv6-prefix", 64, "how many leading bits of an IPv6 address count as one network address, for the limits")
	fairPrefix4 := fs.Int("fair-prefix4", 0, "how many leading bits of an IPv4 address make the network turns are shared out by: a free turn goes to the earliest queued from a network drawn at random among those given the fewest (24 when 0)")
	fairPrefix6 := fs.Int("fair-prefix6", 0, "how many leading bits of an IPv6 address make the network turns are shared out by (48, or -ipv6-prefix when that is fewer, when 0)")
	uploadWithin := fs.Duration("upload-within", 0, "how long the turn holder has, from first starting to download the state, to start uploading (45m, or -turn when shorter, when 0): at most -turn; raise both for a large state and slow participants")
	denyFile := fs.String("deny-file", "", "networks this phase takes no part from, one address or CIDR a line (# comments): re-read on SIGHUP")
	maxPerNetwork := fs.Int("max-per-network", 10, "participants from one network (-fair-prefix4, -fair-prefix6) queued at once: at least 1 (-no-address-limit lifts the bound)")
	maxQueue := fs.Int("max-queue", 1000, "participants queued at once, from everywhere")
	maxTurns := fs.Int("max-turns", 3, "turns one identity is given without contributing")
	maxContributions := fs.Int("max-contributions", 1000, "contributions the phase takes in all; each is a state file kept for the phase's life")
	maxContributionsPerAddress := fs.Int("max-contributions-per-address", 10, "contributions the phase takes from one network address (-no-address-limit lifts the bound)")
	minFreeMiB := fs.Int64("min-free-mib", 1024, "MiB of disk space under -dir to keep free, besides room for another state: below it, no turns are given")
	maxSessions := fs.Int("max-sessions", 10000, "registrations kept at once, and network addresses whose registrations are counted")
	listen := fs.String("listen", "", "the address to serve on: with -tls-cert, :443 by default; behind a TLS proxy (-trusted-proxy) or with -insecure-http, 127.0.0.1:8080 by default; not with -acme-domain, which serves on :443 and :80")
	acmeDomain := fs.String("acme-domain", "", "serve HTTPS on :443 for this host name, with a certificate from Let's Encrypt (port 80 must reach this machine too)")
	acmeCache := fs.String("acme-cache", "", "-acme-domain: the directory keeping the certificate and the ACME account key, an absolute path (default: acme-cache beside -dir)")
	acmeEmail := fs.String("acme-email", "", "-acme-domain: an address for Let's Encrypt to write to about the certificate")
	trustedProxy := fs.String("trusted-proxy", "", "behind a TLS proxy of your own: its addresses or CIDRs, comma-separated. "+
		"Serves it plain HTTP, and takes the address of a request from it as the last it put in X-Forwarded-For; "+
		"from anywhere else, the connection's address")
	insecureHTTP := fs.Bool("insecure-http", false, "serve plain HTTP with no TLS in front: for tests and rehearsals on this machine only, since participants' tokens, and the page, travel in clear")
	turn := fs.Duration("turn", 60*time.Minute, "a participant's time to download, contribute and upload: about 2 minutes at 2^18 on a laptop, room for a slow one "+
		"(not given, a phase started again takes the turn it was run with)")
	turnPresence := fs.Duration("turn-presence", 2*time.Minute, "how long the turn holder's program may go silent before the turn passes on: at least twice -poll, so a program still asking hears of its turn")
	presence := fs.Duration("presence", 30*time.Second, "how recently a queued participant must have asked to be given the turn")
	away := fs.Duration("away", 10*time.Minute, "how long a queued participant may go quiet and keep their place")
	poll := fs.Duration("poll", 5*time.Second, "how often queued participants ask")
	closeAt := fs.String("close-at", "", "when to stop handing out turns, RFC 3339 (2026-12-01T15:00:00Z); a phase closed at its time stays closed. "+
		"The last turn may run -turn past it: announce the drand round ceremony beacon -close-at … -turn … names, and give it as -drand")
	drandRound := fs.Uint64("drand", 0, "with -close-at, the drand quicknet round announced as the beacon: refused unless out after the close, a -turn, "+
		coordinator.CheckBudget.String()+" to check the last upload and "+coordinator.AnnounceMargin.String()+" to announce the head; no contribution is "+
		"committed less than "+coordinator.AnnounceMargin.String()+" before it. The phase's directory keeps the close and the round "+
		"(a coordinator started on it again with neither takes them), and its closed marker the round, which the seal takes and no other")
	signKeyIn := signingKeyFlag(fs)
	srsIn := srsFlags(fs, false) // Phase 2: the SRS it started from, to check state-0 before serving (with -r1cs)
	r1cs, circuitsIn := circuitsFlags(fs)
	notice := fs.String("notice", "", "a message for participants, shown on the page and by their program")
	releaseURL := fs.String("release-url", "", "the ceremony's GitHub release (https://github.com/<owner>/<repo>/releases/tag/<tag>), where participants get the program; the page links to it")
	cert := fs.String("tls-cert", "", "a TLS certificate, to serve HTTPS on -listen (with -tls-key)")
	key := fs.String("tls-key", "", "the certificate's key")
	return func(args []string, w io.Writer) error {
		if err := supported(); err != nil { // before a Phase 2's start is checked, which takes minutes
			return err
		}
		if err := emptyGiven(fs, "close-at", "srs-sha256"); err != nil {
			return err
		}
		// SIGHUP re-reads -deny-file, so an operator denies a network that
		// holds the queue without a restart, which would empty the queue
		// (audit H3). It never stops the coordinator, from the first moment:
		// a reload as it starts would otherwise end it, and systemd would
		// not start it again. Without -deny-file, there is nothing to
		// re-read.
		reloads := make(chan os.Signal, 1)
		reloadSignals(reloads)
		defer signal.Stop(reloads)
		if *dir == "" || len(args) != 0 || (*cert == "") != (*key == "") {
			return fmt.Errorf("%w: coordinate takes -dir, and -tls-cert with -tls-key", errUsage)
		}
		// A limit of 0, or less, would quietly be no limit (audit R-061).
		switch {
		case *maxPerAddress < 1, *maxPerNetwork < 1:
			return fmt.Errorf("%w: -max-per-address and -max-per-network are at least 1 (-no-address-limit lifts the bounds)", errUsage)
		case *turn <= 0: // zero would be the default of 60 minutes, which beacon does not know (audit I13)
			return fmt.Errorf("%w: -turn is more than zero", errUsage)
		case *drandRound != 0 && *closeAt == "":
			return fmt.Errorf("%w: -drand takes -close-at, the close it is announced for", errUsage)
		case *closeAt != "" && *drandRound == 0 && !*srsIn.rehearsal:
			// A close with no round announced cuts no contribution off before
			// a round, so a late check could settle the head after the one
			// chosen (audit L12, rerun against the remediation).
			return fmt.Errorf("%w: -close-at takes -drand, the beacon round announced for it, which ceremony beacon names "+
				"(a rehearsal with no round: -rehearsal)", errUsage)
		case *githubMinAge <= 0, *maxQueue < 1, *maxTurns < 1, *ipv6Prefix < 1, *ipv6Prefix > 128:
			return fmt.Errorf("%w: -github-min-age, -max-queue and -max-turns are positive, and -ipv6-prefix from 1 to 128", errUsage)
		case *maxContributions < 1, *maxContributionsPerAddress < 1, *minFreeMiB < 1, *maxSessions < 1:
			return fmt.Errorf("%w: -max-contributions, -max-contributions-per-address, -min-free-mib and -max-sessions are positive", errUsage)
		}
		// The secret is read from a file, never given on the command line,
		// where any user of the machine could read it.
		var githubSecret string
		if *githubSecretFile != "" {
			data, err := os.ReadFile(*githubSecretFile)
			if err != nil {
				return err
			}
			githubSecret = strings.TrimSpace(string(data))
		}
		if coordinator.Auth(*auth) == coordinator.AuthGitHub && githubSecret == "" {
			return fmt.Errorf("%w: -auth github takes -github-client-secret-file, a file holding the OAuth app's client secret", errUsage)
		}
		proxies, err := parseProxies(*trustedProxy)
		if err != nil {
			return fmt.Errorf("%w: -trusted-proxy: %v", errUsage, err)
		}
		var deny []netip.Prefix
		if *denyFile != "" {
			if deny, err = readDenyFile(*denyFile); err != nil {
				return fmt.Errorf("-deny-file: %w", err)
			}
		}
		// Participants are served over TLS, or the operator says otherwise
		// (audit R-006): over plain http the page, the session and GitHub
		// tokens, and the uploads are anyone's on the way.
		modes := 0
		for _, on := range []bool{*acmeDomain != "", *cert != "", len(proxies) > 0, *insecureHTTP} {
			if on {
				modes++
			}
		}
		if modes != 1 {
			return fmt.Errorf("%w: coordinate serves participants over TLS: give one of -acme-domain, -tls-cert with -tls-key, "+
				"-trusted-proxy (a TLS proxy of your own in front), or -insecure-http (tests on this machine only)", errUsage)
		}
		switch {
		case *acmeDomain != "" && *listen != "":
			return fmt.Errorf("%w: -listen does not go with -acme-domain, which serves on :443 and :80", errUsage)
		case *listen != "":
		case *cert != "":
			*listen = ":443"
		default: // behind a proxy, or plain http: this machine only, unless told otherwise
			*listen = "127.0.0.1:8080"
		}
		if *acmeDomain != "" {
			if *acmeCache == "" {
				abs, err := filepath.Abs(*dir)
				if err != nil {
					return err
				}
				*acmeCache = filepath.Join(filepath.Dir(abs), "acme-cache")
			}
			if !filepath.IsAbs(*acmeCache) {
				return fmt.Errorf("%w: -acme-cache must be an absolute path: it holds the TLS and ACME account keys", errUsage)
			}
		}
		var closes time.Time
		if *closeAt != "" {
			var err error
			if closes, err = parseClose(*closeAt); err != nil {
				return fmt.Errorf("%w: -close-at: %v", errUsage, err)
			}
		}
		// The start is what every contribution builds on: checked before
		// anyone does (audit R-060), from the SRS announced (H1).
		if err := srsIn.checkFlags(fs); err != nil {
			return err
		}
		if srsIn.given() != (*r1cs != "") {
			return fmt.Errorf("%w: -srs goes with -r1cs", errUsage)
		}
		var (
			p2     *transcript.Phase2Start
			phase1 *ceremony.Provenance
		)
		if srsIn.given() {
			circuits, err := circuitsIn(w)
			if err != nil {
				return err
			}
			srs, info, err := srsIn.read(w)
			if err != nil {
				return err
			}
			p2, phase1 = &transcript.Phase2Start{SRS: srs, Circuits: circuits}, info.Phase1
		}
		switch err := transcript.CheckStart(*dir, p2, w); {
		case errors.Is(err, transcript.ErrStartNotChecked) && !*srsIn.rehearsal:
			return fmt.Errorf("this Phase 2's start is not checked: give the SRS announced (-srs, -srs-sha256) and the circuits (-r1cs) "+
				"to check it before serving it (or, for a rehearsal, -rehearsal): %w", err)
		case errors.Is(err, transcript.ErrStartNotChecked):
			fmt.Fprintln(w, "REHEARSAL: this Phase 2's start is not checked against the SRS announced and the circuits: fit for a rehearsal only.")
		case err != nil:
			return err
		}
		// The SRS's sha256 the close's advice may give: only one given here,
		// and checked; else the announced one is the operator's to give.
		announcedSRS := ""
		if srsIn.given() {
			announcedSRS = strings.ToLower(*srsIn.sha256)
		}
		signKey, err := signKeyIn(w)
		if err != nil {
			return err
		}
		logger := log.New(w, "", log.LstdFlags)
		c, err := coordinator.New(coordinator.Config{
			Dir: *dir, Auth: coordinator.Auth(*auth),
			GitHubClientID: *githubClientID, GitHubClientSecret: githubSecret, GitHubMinAge: *githubMinAge,
			MaxPerAddress: *maxPerAddress, NoAddressLimit: *noAddressLimit, TrustedProxies: proxies, Deny: deny,
			IPv6Prefix: *ipv6Prefix, MaxQueue: *maxQueue, MaxTurns: *maxTurns,
			MaxContributions: *maxContributions, MaxContributionsPerAddress: *maxContributionsPerAddress,
			MinFree: *minFreeMiB << 20, MaxSessions: *maxSessions,
			Turn: turnGiven(fs, *turn), TurnPresence: *turnPresence, Presence: *presence, Away: *away, Poll: *poll,
			FairPrefix4: *fairPrefix4, FairPrefix6: *fairPrefix6, UploadWithin: *uploadWithin, MaxPerNetwork: *maxPerNetwork,
			CloseAt: closes, DrandRound: *drandRound, Notice: *notice, ReleaseURL: *releaseURL, Phase1: phase1, Log: logger,
			SignKey: signKey,
		})
		if err != nil {
			return err
		}
		if *closeAt != "" && *drandRound == 0 {
			fmt.Fprintln(w, "REHEARSAL: this phase closes with no drand round announced, so no contribution is cut off before one: fit for a rehearsal only.")
		}
		handler := c.Handler()
		// Behind a proxy of the operator's own, the proxy serves participants
		// over TLS, and browsers are told to come back over HTTPS too (audit
		// L21).
		if *acmeDomain != "" || *cert != "" || len(proxies) > 0 {
			handler = strictTransport(handler)
		}
		// Every request, and every answer, has a deadline: a slow or stalled
		// client holds a handler only so long (audit R-011). The handlers that
		// need longer give themselves it: an upload until its turn ends, a
		// state sent at a minimum pace, an answer after a long check.
		srv := &http.Server{
			Addr:              *listen,
			Handler:           handler,
			ReadHeaderTimeout: 10 * time.Second,
			ReadTimeout:       time.Minute,
			WriteTimeout:      2 * time.Minute,
			// A connection idle this long is closed: kept open, it holds one
			// of its source's maxPerSource (audit M13).
			IdleTimeout:    30 * time.Second,
			MaxHeaderBytes: 64 << 10, // ample for this protocol's headers (audit R-018)
			HTTP2: &http.HTTP2Config{
				MaxConcurrentStreams: 8,           // this protocol has a few requests in flight per participant (audit M14)
				WriteByteTimeout:     time.Minute, // a connection whose reader has stopped reading is closed
				SendPingTimeout:      time.Minute,
				PingTimeout:          15 * time.Second,
			},
			ErrorLog: logger,
		}
		// The stop signals are taken before anything is served (SIGHUP, at
		// the start): an interrupt as it starts serving is handled as any
		// other.
		sigs := make(chan os.Signal, 2)
		stopSignals(sigs)
		defer signal.Stop(sigs)
		if len(deny) > 0 {
			logger.Printf("denying %d networks (%s): send SIGHUP to re-read it", len(deny), *denyFile)
		}
		reload := func() {
			if *denyFile == "" {
				logger.Printf("SIGHUP: no -deny-file to re-read")
				return
			}
			networks, err := readDenyFile(*denyFile)
			if err != nil {
				logger.Printf("SIGHUP: -deny-file: %v; denying the same networks as before", err)
				return
			}
			if len(networks) == 0 {
				logger.Printf("WARNING: SIGHUP: -deny-file names no networks: none is denied now (replace the file whole, as with mv, so a reload never reads it half-written)")
			}
			c.Deny(networks) // which logs
		}
		// Connections are counted per source as the coordinator counts
		// participants, by address, but for the trusted proxies, through
		// which everyone comes.
		sources := func(ln net.Listener) net.Listener { return limitPerSource(ln, proxies, *ipv6Prefix, logger) }
		served := make(chan error, 2)
		var redirect *http.Server
		switch {
		case *acmeDomain != "":
			m := &autocert.Manager{
				Prompt:     autocert.AcceptTOS,
				HostPolicy: autocert.HostWhitelist(*acmeDomain),
				Cache:      autocert.DirCache(*acmeCache),
				Email:      *acmeEmail,
			}
			srv.Addr, srv.TLSConfig = ":443", m.TLSConfig()
			// Port 80 answers Let's Encrypt's challenges and sends everyone else to HTTPS.
			redirect = &http.Server{Addr: ":80", Handler: m.HTTPHandler(nil), ReadHeaderTimeout: 10 * time.Second,
				ReadTimeout: 30 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: time.Minute, ErrorLog: logger}
			go func() { served <- serve(redirect, false, "", "", sources) }()
			go func() { served <- serve(srv, true, "", "", sources) }()
			logger.Printf("serving https://%s/ (and :80 for certificates), keeping the certificate in %s", *acmeDomain, *acmeCache)
		case *cert != "":
			go func() { served <- serve(srv, true, *cert, *key, sources) }()
			// On the standard port, port 80 sends whoever arrives there to HTTPS (audit R-024).
			if host, port, err := net.SplitHostPort(*listen); err == nil && port == "443" {
				redirect = &http.Server{Addr: net.JoinHostPort(host, "80"), Handler: http.HandlerFunc(toHTTPS),
					ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 30 * time.Second,
					IdleTimeout: time.Minute, ErrorLog: logger}
				go func() { served <- serve(redirect, false, "", "", sources) }()
			}
			logger.Printf("serving HTTPS on %s", *listen)
		case len(proxies) > 0:
			go func() { served <- serve(srv, false, "", "", sources) }()
			logger.Printf("serving plain HTTP on %s, to the TLS proxy in front of it (%s)", *listen, *trustedProxy)
		default:
			go func() { served <- serve(srv, false, "", "", sources) }()
			logger.Printf("serving plain HTTP on %s, with no TLS: for tests on this machine only", *listen)
		}
		// A phase closed at its time stays closed: started again, the
		// coordinator serves its transcript, read-only, for anyone to check.
		closedAtStart := c.Closed()
		if closedAtStart {
			logger.Printf("phase in %s: closed, after %d contributions; serving its transcript, read-only, until interrupted",
				*dir, len(c.States()))
		} else {
			logger.Printf("phase in %s: %d contributions so far; participants are admitted %s; interrupt to stop",
				*dir, len(c.States()), *auth)
		}

		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		interrupted := false
	serving: // until an interrupt, or the scheduled close
		for {
			select {
			case err := <-served:
				return err
			case <-sigs:
				interrupted = true
				break serving
			case <-reloads:
				reload()
			case <-tick.C:
				if !closedAtStart && c.Closed() {
					break serving
				}
			}
		}
		// An interrupt stops the coordinator, to restart it or to end the
		// phase by hand, and the phase is not closed: queued participants
		// keep waiting, and their programs join the coordinator started next.
		if interrupted {
			c.Stop()
			logger.Printf("stopping: no new turns; waiting for the one under way (interrupt again to stop now)")
		} else {
			logger.Printf("waiting for the turn under way, if any (interrupt to stop now)") // advance logged the close
		}
		// The head, published before the beacon round is out, binds the seal
		// to this chain: nothing can be added after, or left off the end
		// (audit R-003, R-004). report prints it, with what to do; cutOff,
		// printed at the cut-off, a turn still under way.
		report := func(cutOff bool) error {
			// Final as read: no commit lands after it (Freeze), a check
			// under way refused as it ends, though the clock go back or
			// the server's shutdown time out (the second review, 2).
			head, contributions := c.Freeze()
			if n := c.MissedPublication(); n != 0 {
				return fmt.Errorf("state %d has no confirmed publication before the beacon cutoff. Do not announce or seal this phase. Run the phase again from a new start with a new round", n)
			}
			start, err := ceremony.Inspect(transcript.Path(*dir, 0))
			if err != nil {
				return err
			}
			if late := c.Late(); late > 0 {
				were := fmt.Sprintf("%d contributions were", late)
				if late == 1 {
					were = "1 contribution was"
				}
				fmt.Fprintf(w, "%s checked, or saved, too near the beacon round to be added, and refused: none is in the transcript. "+
					"A contributor lined up and refused so is in the phase only if it is run again (append is refused too).\n", were)
			}
			if n := c.Unsynced(); n != 0 {
				return fmt.Errorf("publication of state %d is unconfirmed. Do not announce or seal now. Check the filesystem, then restart the coordinator for recovery. If timely publication cannot be confirmed for a scheduled phase, run the phase again from a fresh start with a new round", n)
			}
			if cutOff {
				fmt.Fprintf(w, "The contribution cutoff has passed, %s before the beacon round. The head below is final. Any upload still being checked cannot be added.\n", coordinator.AnnounceMargin)
			}
			// A head announced once its beacon is out binds nothing (the
			// remediation review, §3): say when it comes out, or that it is
			// out. Whether the head was announced in time, at this close or
			// at an earlier stop, only the announcement shows.
			advice, out := closeAdvice(c.Round(), c.Closed(), contributions, now())
			fmt.Fprint(w, advice)
			check := "Before you announce it"
			if out {
				check = "If it was announced in time, check it all the same"
			}
			verifyFlags, sealKey := signingFlags(signKey, c.SignRound())
			fmt.Fprintf(w, "  head sha256 %s (contribution %d)\n"+
				"%s: find every contributor you lined up for this phase in this chain (audit H2, H3);\n"+
				"this replays nothing, each contribution checked as it came in, and reads every state once:\n"+
				"  ceremony verify -dir %s -entries -head %s %s%s -mine <their published receipts, comma-separated>\n"+
				"If one is missing, announce nothing and seal nothing: see the README, on running a ceremony.\n"+
				"Then, before sealing, check the whole chain (about 45 s a contribution at 2^18):\n"+
				"  ceremony verify -dir %s -head %s %s%s -mine <their published receipts, comma-separated>\n"+
				"and seal, with the round you announced and their receipts:\n"+
				"  ceremony %s%s -transcript %s -head %s -include <their receipts> -drand <round> -close-at <the close>\n",
				head, contributions, check, *dir, head, quickFlags(start), verifyFlags, *dir, head, phaseFlags(start, announcedSRS), verifyFlags,
				sealCommand(start, announcedSRS), sealKey, *dir, head)
			return nil
		}
		busy, hurried, reported, printed := c.Busy(), false, false, false
	wait:
		for c.Busy() {
			// Past the cut-off before the beacon round, the turn under way
			// adds nothing (its upload is refused when its check ends), so the
			// head is final: printed now, not after a check that may run past
			// the round; the coordinator serves on until the turn ends, its
			// participant told to publish nothing (the remediation review, §3).
			if !reported && !printed && c.CutOff() {
				reported, printed = true, true
				logger.Printf("past the cut-off, %s before the beacon round: the head is final; "+
					"serving until the turn ends, for its participant to hear so (interrupt to stop now)", coordinator.AnnounceMargin)
				// Failed, it is printed again at the end; the turn's
				// participant hears of their refusal all the same.
				if err := report(true); err != nil {
					logger.Printf("printing the head at the cut-off: %v", err)
					reported = false
				}
			}
			select {
			case <-sigs:
				hurried = true
				break wait
			case <-reloads: // a network denied loses the last turn too
				reload()
			case <-tick.C:
			}
		}
		// The program whose upload ended the last turn reads the transcript
		// back after its reply: answered still, read-only, for a moment
		// (audit L5), when a turn was under way or a contribution was just
		// accepted, unless told to stop at once, or the head was printed at
		// the cut-off (the turn's contribution refused, nothing to read back).
		recent := false
		if t, err := transcript.Load(*dir); err == nil && len(t.Contributions) > 0 {
			recent = time.Since(t.Contributions[len(t.Contributions)-1].At) < readGrace
		}
		if !hurried && !reported && (busy || recent) {
			logger.Printf("serving the transcript, read-only, for %s (interrupt to stop now)", readGrace)
			select {
			case <-sigs:
			case <-time.After(readGrace):
			}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		for _, s := range []*http.Server{srv, redirect} {
			if s == nil {
				continue
			}
			if err := s.Shutdown(ctx); err != nil {
				logger.Printf("shutting down: %v", err)
			}
		}
		if reported {
			return nil
		}
		return report(false)
	}
}

// turnGiven is -turn as given to coordinate, or zero when it was not: a
// phase started again then takes the turn it was run with (its schedule),
// or the default.
func turnGiven(fs *flag.FlagSet, turn time.Duration) time.Duration {
	if !flagGiven(fs, "turn") {
		return 0
	}
	return turn
}

// supported is coordinator.Supported, which coordinate and append ask
// first: a test of the refusal sets it.
var supported = coordinator.Supported

// readGrace is how long coordinate answers, read-only, after its last turn,
// for the program that made it to read the transcript back.
var readGrace = 30 * time.Second

// stopSignals has c told of the signals that stop a coordinator: Ctrl-C, or
// a systemd stop. Tests send their own.
var stopSignals = func(c chan<- os.Signal) { signal.Notify(c, os.Interrupt, syscall.SIGTERM) }

// reloadSignals has c told of the signal that re-reads -deny-file: SIGHUP,
// as for a systemd reload. Tests send their own.
var reloadSignals = func(c chan<- os.Signal) { signal.Notify(c, syscall.SIGHUP) }
