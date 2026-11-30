package main

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"flag"
	"fmt"
	"io"
	neturl "net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"golang.org/x/term"

	"enygma_ceremony/ceremony"
	"enygma_ceremony/coordinator"
	"enygma_ceremony/participant"
)

// join takes a participant through a coordinated phase: the one command a
// participant runs, when their program was not built for the ceremony.
func join(fs *flag.FlagSet) func([]string, io.Writer) error {
	url := fs.String("url", defaultURL, "the coordinator's address")
	githubApp := fs.String("github-app", defaultGitHubApp, "the client ID of the ceremony's GitHub app, as announced: a GitHub phase naming another is refused (the one this program was built for, if any)")
	signKey := keyFlag(fs, "sign-key", "the key the coordinator signs its acceptances with, as announced: a coordinator naming another, or an acceptance not signed with it, is refused")
	srsPin := fs.String("srs-sha256", "", "a Phase 2: the sha256 of the SRS announced for it; a state handed over that is not a Phase 2 on that SRS is refused before any randomness is drawn")
	round := fs.Uint64("drand", 0, "the drand round announced for the phase: a coordinator signing for another round, or an acceptance of another, is refused")
	name := fs.String("name", "", "the name the transcript shows for you (default: asked in a terminal, else anonymous)")
	mine := fs.String("mine", "", "the sha256 an earlier run printed for your contribution, when the coordinator says you have contributed already")
	maxState := fs.Int64("max-state", ceremony.DefaultMaxState, "the most to download as one state, in bytes: raise it only for a ceremony announced as larger than 2^18")
	return func(args []string, w io.Writer) error {
		if *url == "" || len(args) != 0 || *maxState < 1 {
			return fmt.Errorf("%w: join takes -url, and a positive -max-state", errUsage)
		}
		if err := emptyGiven(fs, "srs-sha256", "mine"); err != nil {
			return err
		}
		key, err := signKey()
		if err != nil {
			return err
		}
		pin, err := sha256List(*srsPin)
		if err != nil || len(pin) > 1 {
			return fmt.Errorf("%w: -srs-sha256 is one sha256", errUsage)
		}
		receipts, err := sha256List(*mine)
		if err != nil || len(receipts) > 1 {
			return fmt.Errorf("%w: -mine is one sha256", errUsage)
		}
		if *round != 0 && key == nil {
			return fmt.Errorf("%w: -drand takes the key announced (-sign-key, or the one this program was built for)", errUsage)
		}
		c := &participant.Client{URL: *url, Name: *name, MaxState: *maxState, GitHubApp: *githubApp, SignKey: key, Round: *round}
		if len(receipts) == 1 {
			c.Mine = hex.EncodeToString(receipts[0][:])
		}
		if len(pin) == 1 {
			c.SRS = &pin[0]
		}
		if isTerminal(os.Stdin) {
			c.AskName = askName(bufio.NewReader(os.Stdin), w)
		}
		fmt.Fprint(w, addressWarning(*url))
		return joinAndReport(c, w)
	}
}

// joinDefault is what the program does run with no command: join the
// coordinator it was built for. Started from a desktop rather than a shell,
// it asks for a name and keeps its window open until Enter, so the
// participant can read the sha256 to publish.
func joinDefault(stdout, stderr io.Writer) int {
	interactive := isTerminal(os.Stdin)
	in := bufio.NewReader(os.Stdin)
	c := &participant.Client{URL: defaultURL, GitHubApp: defaultGitHubApp}
	if interactive {
		c.AskName = askName(in, stdout)
	}
	code := 0
	key, err := builtKey()
	if err == nil {
		c.SignKey = key
		err = joinAndReport(c, stdout)
	}
	if err != nil {
		printError(stderr, "ceremony", err)
		code = 1
	}
	if interactive {
		fmt.Fprint(stdout, "\nPress Enter to close.")
		if _, err := in.ReadString('\n'); err != nil {
			return code
		}
	}
	return code
}

// askName asks the participant, on w, for the name an open phase shows for
// them, and reads it from in.
func askName(in *bufio.Reader, w io.Writer) func() string {
	return func() string {
		fmt.Fprint(w, "Name to show in the transcript (press Enter to stay anonymous): ")
		line, err := in.ReadString('\n')
		if err != nil {
			return ""
		}
		return strings.TrimSpace(line)
	}
}

// joinAndReport runs c until it has contributed, and tells the participant
// what to publish.
func joinAndReport(c *participant.Client, w io.Writer) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	c.HTTP, c.Out = participant.HTTPClient(), w
	c.Contribute = contributeInChild(ctx) // the randomness never lives in this process
	// The child is started only from the file read here (programFile): one
	// this program cannot read stops it now, not at its turn.
	if _, err := selfHash(); err != nil {
		return fmt.Errorf("this program cannot read its own file, which it contributes from and checks: %w", err)
	}
	fmt.Fprint(w, selfDescription())
	fmt.Fprintf(w, "Joining the Enygma setup ceremony at %s.\nLeave this running until it says you are done; it waits for your turn by itself.\n", c.URL)
	r, err := c.Run(ctx)
	if err != nil {
		return err
	}
	if r.Already {
		fmt.Fprintf(w, "You have contributed already: contribution %d, sha256 %x\n", r.Index, r.SHA256)
		fmt.Fprint(w, checkAdvice(r.SHA256, r.Of.Kind, c.SignKey))
		return nil
	}
	fmt.Fprintf(w, "\nThe coordinator accepted your contribution as number %d.\n", r.Index)
	switch r.Of.Kind {
	case ceremony.KindPhase1:
		fmt.Fprintf(w, "  to Phase 1 for circuits of up to %d constraints\n", r.Of.N)
	case ceremony.KindPhase2:
		// Whose keys depends on the SRS it builds on (audit H1).
		fmt.Fprintf(w, "  to %s's Phase 2 on the SRS of sha256 %x: check it is the one announced\n", r.Of.Ceremony, r.Of.SRS)
	}
	fmt.Fprintf(w, "  on top of sha256 %x\n", r.Prev)
	fmt.Fprintf(w, "  your contribution sha256 %x  <- publish this yourself, where the coordinator has no say\n", r.SHA256)
	fmt.Fprint(w, checkAdvice(r.SHA256, r.Of.Kind, c.SignKey))
	return nil
}

// checkAdvice says what a contribution of sha256 mine, to a phase of kind
// (0 when not known), needs to count, and how its contributor checks it
// (audit H2): the program knows only what the coordinator said, which it
// can say to one participant alone, and so does any check that asks the
// coordinator.
func checkAdvice(mine [32]byte, kind ceremony.Kind, key ed25519.PublicKey) string {
	phase2 := " -ceremony <the announced protocol> -srs <the SRS> -srs-sha256 <its announced sha256> -r1cs <the circuits>"
	also, note := "", ""
	switch kind {
	case ceremony.KindPhase2:
		also = phase2
	case ceremony.KindPhase1:
		also = " -size <the announced size>"
	default:
		note = "  (for a Phase 2, with" + phase2 + ")\n"
	}
	signature := " -key <the announced public key> -drand <the announced round>"
	if key != nil {
		signature = fmt.Sprintf(" -key %x -drand <the round announced for the phase> -accepted <a file holding the signed acceptance above>", []byte(key))
	} else {
		note += "  If the announcement explicitly calls the phase unsigned, replace -key and -drand with -unsigned.\n"
	}
	return "That is the coordinator's word, which it could give you alone. Your contribution counts only if it is in the\n" +
		"chain that ends at the head announced at the close. Then check that, from a copy of the phase the coordinator\n" +
		"does not serve to you alone:\n" +
		fmt.Sprintf("  ceremony verify -static <the phase's published copy> -dir <a new directory> -head <the announced head>%s%s -mine %x\n", also, signature, mine) + note
}

// isTerminal reports whether f is a terminal, as when the program was started
// from a desktop or a shell, not from a script.
func isTerminal(f *os.File) bool { return term.IsTerminal(int(f.Fd())) }

// addressWarning is a warning when url is not the coordinator this program
// was built for: a server of another name could pass a participant's
// GitHub sign-in on as theirs (audit L17).
func addressWarning(url string) string {
	if defaultURL == "" || sameAddress(url, defaultURL) {
		return ""
	}
	return fmt.Sprintf("This program was built for the coordinator at %s, and you asked for %s: join only an address the ceremony announced.\n", defaultURL, url)
}

// sameAddress reports whether a and b name one coordinator, written with or
// without https://, a trailing slash, or its default port, its host in any
// case.
func sameAddress(a, b string) bool {
	norm := func(s string) string {
		s = strings.TrimSpace(s)
		if !strings.Contains(s, "://") {
			s = "https://" + s
		}
		u, err := neturl.Parse(s)
		if err != nil {
			return s
		}
		port := u.Port()
		if port == "" || u.Scheme == "https" && port == "443" || u.Scheme == "http" && port == "80" {
			port = ""
		}
		return strings.ToLower(u.Scheme+"://"+u.Hostname()+":"+port) + strings.TrimSuffix(u.EscapedPath(), "/")
	}
	return norm(a) == norm(b)
}

// selfDescription says which program is about to draw the participant's
// randomness: the commit it was built from, and its own sha256, to compare
// with the ceremony's announcement (its commit, and each binary's sha256).
// Go stamps the commit into a go build of a clone, never a go run (audit
// I18): one built so says how to build it to compare.
func selfDescription() string {
	v := coordinator.Version()
	if v == "" {
		v = "unknown (no commit stamped: go run, -buildvcs=false, or outside a git clone; build it with go build in a clone of the commit announced, as the release's COMMANDS.txt says, to compare it)"
	}
	s := "This program: commit " + v
	if h, err := selfHash(); err == nil { // the file a contribution's child is started from, checked against it then
		s += fmt.Sprintf(", sha256 %x", h)
	}
	return s + ". Compare them with the ceremony's announcement.\n"
}
