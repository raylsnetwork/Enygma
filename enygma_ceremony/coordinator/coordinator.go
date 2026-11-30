// Package coordinator runs one phase of a ceremony as a service. Participants
// queue; each in turn downloads the latest state, contributes on their own
// machine (package participant does it for them), and uploads the next state,
// which the coordinator checks with ceremony.Check before anyone builds on it.
//
// Anyone may queue: a participant's program registers itself (AuthOpen, the
// default), or signs in with GitHub (AuthGitHub). Each admitted identity
// contributes once: a GitHub account once, and in an open phase each
// registration, which is an identity of its own. A queued participant who
// goes quiet keeps their place for a while (Config.Away) but is passed over if they are
// not asking when their turn comes (Config.Presence); a turn holder who runs
// out of time (Config.Turn) loses the turn. So no one stalls the queue for
// longer than a turn.
//
// The phase's directory is its transcript (package transcript), and a
// restarted coordinator carries on from it. The coordinator also serves a
// page anyone can follow the phase on. It serves no participant code:
// participants run the program from the ceremony's GitHub release
// (Config.ReleaseURL), or built from source, so the coordinator never
// chooses the code that draws their randomness.
package coordinator

import (
	"cmp"
	"crypto/ed25519"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	mrand "math/rand/v2"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"slices"
	"sync"
	"time"

	"enygma_ceremony/ceremony"
	"enygma_ceremony/drand"
	"enygma_ceremony/internal/durable"
	"enygma_ceremony/transcript"
)

// Auth is how a coordinator admits participants.
type Auth string

const (
	// AuthOpen admits anyone: the participant's program registers itself,
	// under a name of the participant's choosing.
	AuthOpen Auth = "open"
	// AuthGitHub admits anyone signed in with a GitHub account older than
	// Config.GitHubMinAge, once per account, under its login.
	AuthGitHub Auth = "github"
)

// Config is how a coordinator runs a phase. Zero durations take the defaults
// noted.
type Config struct {
	// Dir holds the phase: state-0, and every contribution accepted so far.
	Dir string
	// Auth is how participants are admitted; AuthOpen when empty.
	Auth Auth
	// GitHubClientID is the GitHub OAuth app participants sign in to, for
	// AuthGitHub. It needs the device flow enabled. GitHubClientSecret is
	// the app's client secret: with it the coordinator asks GitHub whether a
	// participant's token is the app's, and admits no other (audit R-022).
	GitHubClientID     string
	GitHubClientSecret string
	// GitHubMinAge is how old a GitHub account must be, for AuthGitHub (30
	// days when zero).
	GitHubMinAge time.Duration
	// GitHubAPI is GitHub's API, for AuthGitHub (https://api.github.com).
	GitHubAPI string
	// MaxPerAddress bounds how many participants from one network address
	// may be queued or holding the turn at once (3 when zero); NoAddressLimit
	// lifts the bound, MaxContributionsPerAddress, MaxPerNetwork, and the
	// registrations one address holds at once (maxSessionsPerAddress), for a
	// phase whose participants all come from one address.
	MaxPerAddress  int
	NoAddressLimit bool
	// TrustedProxies are the reverse proxies whose X-Forwarded-For says where
	// a request comes from: a request from one of them comes from the last
	// address it added. Any other request comes from its connection's
	// address, whatever it says.
	TrustedProxies []netip.Prefix
	// IPv6Prefix is how many leading bits of an IPv6 address count as one
	// network address for the limits (64 when zero): one host is given a
	// whole /64, and could otherwise use a new address for every request.
	IPv6Prefix int
	// FairPrefix4 and FairPrefix6 are how many leading bits of an address
	// make the network turns are shared out by (24, and 48 or IPv6Prefix
	// when that is fewer, when zero): a free turn goes to the earliest
	// queued from a network drawn at random among those given the fewest
	// turns (draw; audit H3). A home or a server is given a whole IPv6 /56
	// or /48, or many IPv4 addresses in one /24, and could otherwise queue
	// ahead of everyone from each.
	FairPrefix4, FairPrefix6 int
	// DrandRound is the drand quicknet round announced as the phase's
	// beacon (audit L12), with CloseAt: New refuses one out sooner than
	// CloseAt plus Turn plus BeaconMargin, so every turn, its upload
	// checked, ends before it, the head announced too; and the closed
	// marker records it, for the seal to hold to. Zero, with CloseAt zero
	// too, takes the phase's schedule (ScheduleFile), if it has one.
	DrandRound uint64
	// SignKey, when not nil, signs every contribution accepted, in its entry
	// (transcript.Sign; ADR 0009), with the phase's drand round: DrandRound,
	// or the round its signed entries hold, which its closed marker, if it
	// has one, must hold too, or else its closed marker's. A phase is
	// signed from its first contribution or not at all, with one key and one
	// round: New refuses a directory that holds otherwise. Its public half is
	// announced, and the participant's program takes no other.
	SignKey ed25519.PrivateKey
	// Deny is the networks this phase takes no part from (Server.Deny
	// changes it while serving): an operator who sees a network hold the
	// queue denies it here when the firewall cannot, such as behind a proxy
	// of their own (audit H3).
	Deny []netip.Prefix
	// MaxQueue bounds how many participants are queued at once, from
	// everywhere (1000 when zero), and MaxPerNetwork how many from one
	// network (FairPrefix4, FairPrefix6) (10 when zero): one /48 holds tens
	// of thousands of /64s, and could otherwise fill the queue, so nobody
	// else was even drawn (audit H3). A full queue makes room for a network
	// with fewer queued (makeRoom). NoAddressLimit lifts MaxPerNetwork, as
	// it lifts MaxPerAddress.
	MaxQueue, MaxPerNetwork int
	// MaxTurns bounds the turns one identity is given without contributing
	// (3 when zero): one that holds turns without ever contributing would
	// otherwise hold up the queue again and again.
	MaxTurns int
	// MaxContributions bounds the contributions the phase accepts (1000 when
	// zero), and MaxContributionsPerAddress those accepted from one network
	// address (10 when zero; counted since the coordinator started). An open
	// phase's every registration is a new identity, and every contribution a
	// state file kept for the phase's life (audit R-012).
	MaxContributions           int
	MaxContributionsPerAddress int
	// MinFree is the disk space under Dir, besides room for one more state,
	// below which no turn is given (1 GiB when zero) (audit R-012).
	MinFree int64
	// MaxSessions bounds the registrations kept at once, and the network
	// addresses whose registrations are counted (10,000 when zero) (audit R-013).
	MaxSessions int
	// Turn is how long a participant has, from being handed the turn, to
	// finish uploading their contribution (zero takes the schedule's turn
	// when the close and round are the schedule's, else 60 minutes), of
	// which they have
	// UploadWithin from their download to start uploading: room for a slow
	// laptop, since a turn whose holder has gone passes on at TurnPresence.
	Turn time.Duration
	// TurnPresence is how long the turn holder's program may go without
	// a heartbeat before the turn passes on (2 minutes): at least twice Poll,
	// so a queued program hears of its turn in time (audit L3).
	TurnPresence time.Duration
	// UploadWithin is how long the turn holder has, from first starting to
	// download the state, to start uploading their contribution (45
	// minutes, or Turn when shorter, when zero; at most Turn): room for a
	// slow link and a slow laptop,
	// while a program that downloads, or stalls a download, and sends
	// heartbeats but never contributes passes the turn on long before Turn
	// (audit M11). Downloading again does not restart it.
	UploadWithin time.Duration
	// Presence is how recently a queued participant must have asked to be
	// given the turn when it reaches them (30 seconds).
	Presence time.Duration
	// Away is how long a queued participant may go without asking before
	// losing their place, and how long an unused registration lasts (10 minutes).
	Away time.Duration
	// Poll is how often queued participants are told to ask (5 seconds).
	Poll time.Duration
	// CloseAt, when set, is when the phase stops handing out turns; zero,
	// with DrandRound zero too, takes the phase's schedule, if it has one.
	CloseAt time.Time
	// Notice is a message for participants, shown on the page and by their program.
	Notice string
	// ReleaseURL is the ceremony's GitHub release, where participants get
	// the program (https only); the page links to it. The coordinator
	// itself serves no participant code.
	ReleaseURL string
	// Phase1 is, for a Phase 2, what the SRS it starts from was sealed from,
	// as that SRS says (ceremony.Provenance); the page shows it beside the
	// SRS's sha256 for participants to compare with the announcement.
	Phase1 *ceremony.Provenance
	// Log receives what happens: turns given, lost and taken.
	Log *log.Logger

	now func() time.Time // the clock; time.Now unless a test sets it
	// check checks an upload, next, on top of prev: ceremony.Check unless a
	// test sets it.
	check func(prev, next string) error
	// syncDir syncs a directory: durable.SyncDir unless a test sets it.
	syncDir func(dir string) error
	rand    func(n int) int // a number from 0 to n-1, drawn at random: rand.IntN unless a test sets it
	// found runs after participant() finds a registration and lets go of
	// s.mu, where another request may forget it: nothing, unless a test
	// sets it.
	found func()
}

// Server coordinates one phase.
type Server struct {
	cfg      Config
	start    ceremony.Info // state-0
	phase    string        // the phase, as each signature names it (transcript.Phase)
	round    uint64        // the phase's beacon round: DrandRound, its closed marker's, or its signed entries'; zero when none
	unsynced uint32        // index whose publication or journal cleanup failed; no later turn is handed out
	missed   uint32        // publication without a confirmed pre-cutoff completion; the phase cannot be sealed
	late     int           // contributions refused as too near the round to be sealed (sealable)
	// cutAt is when the phase was first seen past its cut-off (sealable);
	// zero before. Past it once, it stays so: a clock set back after opens
	// it to no contribution (the second review, 2). s.mu is held.
	cutAt time.Time
	// final is the transcript made final in this run (Freeze): nothing more
	// is committed to it. s.mu is held.
	final     bool
	signRound uint64 // the drand round each signature names (Config.SignKey)

	// writer serializes commits and Release. Always take it before mu. A
	// final housekeeping sync can release mu so readers can announce the
	// already durable head without letting another writer touch the journal.
	writer     sync.Mutex
	completing uint32 // current published index awaiting durable removal of its decision
	mu         sync.Mutex
	entries    []transcript.Entry // entries[i] is state-(i+1)
	latest     state              // the state the next contribution builds on
	done       map[identity]int   // identity -> their entry
	sessions   map[[32]byte]*session
	byAddr     map[string]map[[32]byte]bool // the keys of sessions, by their address (addSession)
	registered map[string]registrations     // address -> its registrations in the last hour
	queue      []waiter                     // in the order queued; turns are drawn (draw)
	turn       *turn                        // nil when no one holds the turn
	turnsGiven map[identity]int             // identity -> turns given it, while it has not contributed
	// turnsByNetwork counts the turns given each network (participant.network)
	// since this coordinator started, contributed or not: turns go first to
	// the networks given fewest (draw, audit H3).
	turnsByNetwork map[string]int
	wasted         int             // turns given that ended without a contribution (Status.Wasted)
	turnTimes      []time.Duration // the last few accepted turns' lengths
	checkTimes     []time.Duration // how long the last few uploads took to check
	closed         bool            // the phase takes no more contributions: Close, or Config.CloseAt
	// stopping is the coordinator about to stop (Stop, Release): it hands out
	// no more turns, but the phase is not closed, and the queue waits for the
	// coordinator started next.
	stopping bool
	// downloading holds the network addresses with a public download of a
	// state under way: one each, publicDownloads in all.
	downloading map[string]bool
	// contributedFrom counts the contributions accepted from each network
	// address since this coordinator started (Config.MaxContributionsPerAddress).
	contributedFrom map[string]int
	// lastSweep is when advance last forgot unused registrations and
	// addresses: at most every sweepEvery, not on every request (audit R-013).
	lastSweep      time.Time
	diskShort      bool                     // turns are held back for want of disk space (Config.MinFree)
	deny           []netip.Prefix           // Config.Deny, as Deny last set it
	refusals       map[string]*refusalCount // registrations refused, by why, since last logged (refused)
	turnEnded      map[[32]byte]time.Time   // when each turn that ended without a contribution ended, by the key of the registration that held it, for a turn's length (turnKeeps)
	lastRefusalLog time.Time                // when logRefusals last ran
	// transcriptJSON is the transcript as /v1/transcript answers it,
	// encoded once until the next contribution (handleTranscript); nil
	// until then.
	transcriptJSON []byte
	serving        bool     // Handler was called: the server takes uploads, and Append is refused
	lock           *os.File // holds Dir's lock (LockFile) while the server lives
	// githubMinute and githubAsked count the registrations asked of GitHub
	// in the current minute (githubLookups).
	githubMinute      time.Time
	githubAsked       int
	githubRefusedFrom map[string]int // this minute's tokens GitHub refused, by network (githubLookup)
	githubAsking      map[string]int // lookups under way, by network (githubLookup)
	githubUntil       time.Time      // GitHub is asked nothing before (githubWait)
}

// state is one state file of the phase.
type state struct {
	index uint32
	hash  [32]byte
	size  int64
}

// New opens the phase in cfg.Dir, carrying on after its latest accepted
// contribution. It locks the directory (LockFile) until Release, or until
// the Server is garbage collected.
func New(cfg Config) (_ *Server, err error) {
	if err := Supported(); err != nil {
		return nil, err
	}
	if cfg.SignKey != nil && len(cfg.SignKey) != ed25519.PrivateKeySize {
		return nil, errors.New("coordinator: invalid Ed25519 private signing key length")
	}
	if cfg.now == nil {
		cfg.now = time.Now
	}
	if cfg.check == nil {
		cfg.check = ceremony.Check
	}
	if cfg.syncDir == nil {
		cfg.syncDir = durable.SyncDir
	}
	// One coordinator to a phase: a second would clear the first's uploads
	// in progress, and the two would race to commit (audit R-043). Taken
	// first, so the schedule read is the one this run writes over.
	lock, err := lockDir(cfg.Dir)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			unlockDir(lock)
		}
	}()
	// Sync names left by an interrupted writer before attempting recovery.
	// A sync that succeeds now does
	// not show an earlier failed one reached the disk: the operator checks
	// the filesystem first (the runbook; the remediation review, §6).
	if err := cfg.syncDir(cfg.Dir); err != nil {
		return nil, fmt.Errorf("coordinator: syncing %s: %w", cfg.Dir, err)
	}
	// The closed marker and an SRS record the close in whole seconds: a
	// close given finer would match neither (the second review, 6).
	if cfg.CloseAt.Nanosecond() != 0 {
		return nil, fmt.Errorf("coordinator: CloseAt is %s: a close is in whole seconds, as the closed marker and the SRS record it",
			cfg.CloseAt.UTC().Format(time.RFC3339Nano))
	}
	// A phase run to a schedule keeps it (ScheduleFile): started again, or
	// opened by append, it takes the close, round and turn it was started
	// with where none is given (the remediation review, §3).
	sched, err := readSchedule(cfg.Dir)
	if err != nil {
		return nil, err
	}
	// A schedule an earlier build kept with a close finer than a second is
	// carried on by no run: no closed marker or SRS can record it. Given
	// another, a phase with no contribution yet replaces it (below).
	fineSchedule := func(do string) error {
		return fmt.Errorf("coordinator: the phase's schedule (%s) names a close finer than a second, %s, which an earlier build took and "+
			"no closed marker or SRS can record, so no seal of it would hold: %s", ScheduleFile, sched.closes.UTC().Format(time.RFC3339Nano), do)
	}
	if sched.round != 0 && cfg.DrandRound == 0 && cfg.CloseAt.IsZero() {
		if sched.closes.Nanosecond() != 0 {
			return nil, fineSchedule("start it with a schedule of your own, a close in whole seconds and its drand round (-close-at, -drand), " +
				"which replaces it, the phase having no contribution yet; or, had it one, run the phase again, from a new start")
		}
		cfg.CloseAt, cfg.DrandRound = sched.closes, sched.round
	}
	// Its turn goes with it: taken only when the schedule is (as given, or
	// kept), not by a run that replaces it.
	if sched.round != 0 && cfg.Turn == 0 && cfg.DrandRound == sched.round && cfg.CloseAt.Equal(sched.closes) {
		cfg.Turn = sched.turn
	}
	if cfg.rand == nil {
		cfg.rand = mrand.IntN // seeded from the operating system's randomness: nobody knows the draw ahead
	}
	if cfg.GitHubAPI == "" {
		cfg.GitHubAPI = "https://api.github.com"
	}
	if cfg.Log == nil {
		cfg.Log = log.New(io.Discard, "", 0)
	}
	// Zero takes the default; a negative value is a mistake, not a way to
	// turn a limit off (audit R-059, R-061).
	for _, d := range []struct {
		name string
		v    *time.Duration
		def  time.Duration
	}{
		{"Turn", &cfg.Turn, 60 * time.Minute}, {"TurnPresence", &cfg.TurnPresence, 2 * time.Minute},
		{"Presence", &cfg.Presence, 30 * time.Second}, {"Away", &cfg.Away, 10 * time.Minute},
		{"Poll", &cfg.Poll, 5 * time.Second}, {"GitHubMinAge", &cfg.GitHubMinAge, 30 * 24 * time.Hour},
		{"UploadWithin", &cfg.UploadWithin, -1},
	} {
		switch {
		case *d.v < 0:
			return nil, fmt.Errorf("coordinator: %s is %s, negative", d.name, *d.v)
		case *d.v == 0:
			*d.v = d.def
		}
	}
	for _, n := range []struct {
		name string
		v    *int
		def  int
	}{
		{"MaxPerAddress", &cfg.MaxPerAddress, 3}, {"IPv6Prefix", &cfg.IPv6Prefix, 64},
		{"FairPrefix4", &cfg.FairPrefix4, 24}, {"FairPrefix6", &cfg.FairPrefix6, -1},
		{"MaxQueue", &cfg.MaxQueue, 1000}, {"MaxPerNetwork", &cfg.MaxPerNetwork, 10}, {"MaxTurns", &cfg.MaxTurns, 3},
		{"MaxContributions", &cfg.MaxContributions, 1000}, {"MaxContributionsPerAddress", &cfg.MaxContributionsPerAddress, 10},
		{"MaxSessions", &cfg.MaxSessions, 10000},
	} {
		switch {
		case *n.v < 0:
			return nil, fmt.Errorf("coordinator: %s is %d, negative", n.name, *n.v)
		case *n.v == 0:
			*n.v = n.def
		}
	}
	if cfg.UploadWithin == -1 {
		cfg.UploadWithin = min(45*time.Minute, cfg.Turn)
	}
	if cfg.FairPrefix6 == -1 {
		// No wider a network than an address, for an operator who counts
		// addresses by wider prefixes than /48 (-ipv6-prefix).
		cfg.FairPrefix6 = min(48, cfg.IPv6Prefix)
	}
	switch {
	case cfg.MinFree < 0:
		return nil, fmt.Errorf("coordinator: MinFree is %d, negative", cfg.MinFree)
	case cfg.MinFree == 0:
		cfg.MinFree = 1 << 30
	}
	switch {
	case cfg.IPv6Prefix > 128:
		return nil, fmt.Errorf("coordinator: IPv6Prefix is %d, more bits than an IPv6 address has", cfg.IPv6Prefix)
	case cfg.FairPrefix4 > 32:
		return nil, fmt.Errorf("coordinator: FairPrefix4 is %d, more bits than an IPv4 address has", cfg.FairPrefix4)
	case cfg.FairPrefix6 > cfg.IPv6Prefix:
		return nil, fmt.Errorf("coordinator: FairPrefix6 (%d) is narrower than IPv6Prefix (%d): turns are shared by networks no smaller than an address", cfg.FairPrefix6, cfg.IPv6Prefix)
	case cfg.Turn > MaxTurn:
		return nil, fmt.Errorf("coordinator: Turn (%s) is longer than %s", cfg.Turn, MaxTurn)
	case cfg.UploadWithin > cfg.Turn:
		return nil, fmt.Errorf("coordinator: UploadWithin (%s) is longer than Turn (%s)", cfg.UploadWithin, cfg.Turn)
	case cfg.TurnPresence < 2*cfg.Poll:
		return nil, fmt.Errorf("coordinator: TurnPresence (%s) is less than twice Poll (%s): a queued program, asking every Poll, could lose turns it never heard of (audit L3)", cfg.TurnPresence, cfg.Poll)
	case cfg.Presence < 2*cfg.Poll:
		return nil, fmt.Errorf("coordinator: Presence (%s) is less than twice Poll (%s): queued participants, asking every Poll, would be passed over", cfg.Presence, cfg.Poll)
	case cfg.Away < cfg.Presence:
		return nil, fmt.Errorf("coordinator: Away (%s) is less than Presence (%s)", cfg.Away, cfg.Presence)
	}
	switch cfg.Auth {
	case "":
		cfg.Auth = AuthOpen
	case AuthOpen:
	case AuthGitHub:
		if cfg.GitHubClientID == "" {
			return nil, errors.New("coordinator: GitHub sign-in needs the OAuth app's client ID")
		}
		if cfg.GitHubClientSecret == "" {
			return nil, errors.New("coordinator: GitHub sign-in needs the OAuth app's client secret, to admit only the app's tokens")
		}
	default:
		return nil, fmt.Errorf("coordinator: Auth is %q, want %s or %s", cfg.Auth, AuthOpen, AuthGitHub)
	}
	if cfg.DrandRound != 0 && cfg.CloseAt.IsZero() {
		return nil, errors.New("coordinator: DrandRound, the beacon's round, takes CloseAt, the close it is announced for")
	}

	if cfg.ReleaseURL != "" {
		// The page makes it a link: an https address, nothing else.
		if u, err := url.Parse(cfg.ReleaseURL); err != nil || u.Scheme != "https" || u.Host == "" {
			return nil, fmt.Errorf("coordinator: ReleaseURL %q is not an https address", cfg.ReleaseURL)
		}
	}
	if cfg.DrandRound != 0 {
		beaconAt, err := drand.Time(cfg.DrandRound)
		if err != nil {
			return nil, fmt.Errorf("coordinator: DrandRound: %w", err)
		}
		// No turn is handed out after the close, so the last ends by
		// CloseAt plus Turn; its upload is checked within CheckBudget, and
		// the head announced within AnnounceMargin (audit L12; the
		// remediation review, §3): every contribution is settled, and the
		// head announced, before the round is out.
		if earliest := cfg.CloseAt.Add(cfg.Turn + BeaconMargin); !beaconAt.After(earliest) {
			return nil, fmt.Errorf("coordinator: drand round %d is out at %s, not after the close plus a turn plus %s (%s): "+
				"the last turn could end as the beacon is known; announce a later round (ceremony beacon -close-at -turn)",
				cfg.DrandRound, beaconAt.UTC().Format(time.RFC3339), BeaconMargin, earliest.UTC().Format(time.RFC3339))
		}
	}
	s := &Server{
		cfg: cfg, deny: slices.Clone(cfg.Deny), done: map[identity]int{}, sessions: map[[32]byte]*session{},
		githubAsking: map[string]int{}, githubRefusedFrom: map[string]int{},
		byAddr:     map[string]map[[32]byte]bool{},
		registered: map[string]registrations{}, turnEnded: map[[32]byte]time.Time{}, turnsGiven: map[identity]int{}, turnsByNetwork: map[string]int{},
		downloading: map[string]bool{}, contributedFrom: map[string]int{},
	}
	s.lock = lock
	if s.start, err = ceremony.Inspect(s.path(0)); err != nil {
		return nil, err
	}
	if s.start.Kind != ceremony.KindPhase1 && s.start.Kind != ceremony.KindPhase2 {
		return nil, fmt.Errorf("%s holds a %s, not the start of a phase", s.path(0), s.start.Kind)
	}
	if s.start.Index != 0 {
		return nil, fmt.Errorf("%s is contribution %d, not the start of a phase", s.path(0), s.start.Index)
	}
	s.phase = transcript.Phase(s.start)
	if err := s.recoverPublication(); err != nil {
		return nil, fmt.Errorf("coordinator: recovering the pending publication: %w", err)
	}
	t, err := transcript.Load(cfg.Dir)
	if err != nil {
		return nil, err
	}
	// A commit cut short before its journal can leave a state without an
	// entry. Older coordinators could leave an entry without its state.
	// After recovery, neither orphan is a contribution:
	// each is set aside, before a commit would put its own in that place.
	next := s.path(uint32(len(t.Contributions)) + 1)
	for _, f := range []string{next, next + ".json"} {
		switch _, err := os.Lstat(f); {
		case err == nil:
			to, err := moveAside(cfg.Dir, f)
			if err != nil {
				return nil, fmt.Errorf("coordinator: setting %s aside, after the chain: %w", f, err)
			}
			cfg.Log.Printf("WARNING: %s, after the chain, is no contribution (a commit cut short): kept aside as %s, in no transcript", f, to)
		case !errors.Is(err, os.ErrNotExist):
			return nil, err
		}
	}
	for i, e := range t.Contributions {
		s.done[identity(e.Identity)] = i
	}
	s.entries = t.Contributions
	s.latest.index = uint32(len(s.entries))
	if s.latest.hash, s.latest.size, err = transcript.HashFile(s.path(s.latest.index)); err != nil {
		return nil, err
	}
	if got := hex.EncodeToString(s.latest.hash[:]); got != t.Latest() {
		return nil, fmt.Errorf("%s has sha256 %s, its entry says %s", s.path(s.latest.index), got, t.Latest())
	}
	// A phase closed at its time stays closed (ClosedFile), with the round
	// it closed with.
	switch _, err := os.Stat(filepath.Join(cfg.Dir, ClosedFile)); {
	case err == nil:
		s.closed = true
		_, round, err := ClosedWith(cfg.Dir)
		if err != nil {
			return nil, err
		}
		if cfg.DrandRound != 0 && round != 0 && cfg.DrandRound != round {
			return nil, fmt.Errorf("coordinator: the phase closed with drand round %d as its beacon (%s), not %d", round, ClosedFile, cfg.DrandRound)
		}
	case !errors.Is(err, os.ErrNotExist):
		return nil, err
	}
	// The schedule binds once the phase has a contribution, or has closed:
	// before, one given otherwise replaces it, as a schedule corrected
	// before anyone took part.
	bound := len(t.Contributions) > 0 || s.closed
	if sched.round != 0 && bound && sched.closes.Nanosecond() != 0 {
		return nil, fineSchedule("run the phase again, from a new start, with a close in whole seconds")
	}
	given := schedule{closes: cfg.CloseAt, round: cfg.DrandRound, turn: cfg.Turn}
	if sched.round != 0 && bound && !sched.same(given) {
		return nil, fmt.Errorf("coordinator: the phase was started to close at %s with drand round %d and turns of %s (%s), not at %s with %d "+
			"and %s: start it with those (or with none of -close-at, -drand and -turn) to carry it on; a phase run to another schedule "+
			"is run again, in a new directory from a new start, and announced again",
			sched.closes.UTC().Format(time.RFC3339Nano), sched.round, sched.turn, ScheduleFile,
			cfg.CloseAt.UTC().Format(time.RFC3339Nano), cfg.DrandRound, cfg.Turn)
	}
	if err := s.checkSigned(t); err != nil {
		return nil, err
	}
	_, closedRound, err := ClosedWith(cfg.Dir)
	if err != nil {
		return nil, err
	}
	s.round = cmp.Or(cfg.DrandRound, closedRound, s.signRound)
	// An upload interrupted by a stop is not part of the phase, nor is an
	// entry staged for it. Uploads and entries are staged where only the
	// coordinator reads them (add).
	if err := os.RemoveAll(filepath.Join(cfg.Dir, "incoming")); err != nil {
		return nil, err
	}
	if err := os.Mkdir(filepath.Join(cfg.Dir, "incoming"), 0o700); err != nil {
		return nil, err
	}
	// The schedule, last, as nothing else here can fail: carried on, written
	// as given, or removed, and said so. A start that fails after New (at
	// coordinate's port) keeps the schedule it was given, before it binds.
	switch {
	case sched.round != 0 && sched.same(given):
		cfg.Log.Printf("phase in %s: carrying on to its schedule (%s): to close at %s with drand round %d, turns of %s",
			cfg.Dir, ScheduleFile, sched.closes.UTC().Format(time.RFC3339Nano), sched.round, sched.turn)
	case cfg.DrandRound != 0 && (sched.round == 0 || !bound):
		if sched.round != 0 {
			cfg.Log.Printf("WARNING: phase in %s: its schedule (%s), to close at %s with drand round %d and turns of %s, is replaced, as the "+
				"phase has no contribution yet, by the one given: to close at %s with drand round %d and turns of %s; announce that one",
				cfg.Dir, ScheduleFile, sched.closes.UTC().Format(time.RFC3339Nano), sched.round, sched.turn,
				cfg.CloseAt.UTC().Format(time.RFC3339Nano), cfg.DrandRound, cfg.Turn)
		}
		if err := writeSchedule(cfg.Dir, cfg.CloseAt, cfg.DrandRound, cfg.Turn); err != nil {
			return nil, err
		}
	case sched.round != 0 && !bound && cfg.DrandRound == 0:
		// Replaced, before it binds, by a schedule with no round: none kept.
		cfg.Log.Printf("WARNING: phase in %s: its schedule (%s), to close at %s with drand round %d, is removed, as the phase has no "+
			"contribution yet: started with no drand round, it cuts no contribution off before one", cfg.Dir, ScheduleFile,
			sched.closes.UTC().Format(time.RFC3339Nano), sched.round)
		if err := os.Remove(filepath.Join(cfg.Dir, ScheduleFile)); err != nil {
			return nil, err
		}
		if err := durable.SyncDir(cfg.Dir); err != nil {
			return nil, err
		}
	}
	return s, nil
}

// path is state i's file.
func (s *Server) path(i uint32) string { return transcript.Path(s.cfg.Dir, i) }

// States lists the accepted contributions' files in order: what a seal replays.
func (s *Server) States() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	paths := make([]string, s.latest.index)
	for i := range paths {
		paths[i] = s.path(uint32(i + 1))
	}
	return paths
}

// Release unlocks the phase's directory, for another coordinator to open.
// The Server serves nothing more that changes it, and hands out no more
// turns, as after Stop.
func (s *Server) Release() {
	s.writer.Lock()
	defer s.writer.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stopping = true
	unlockDir(s.lock)
	s.lock = nil
}

// Stop stops handing out turns, for the coordinator to stop or restart: a
// turn under way may still finish. The phase is not closed, so a queued
// participant asking is told to keep waiting, and their program joins the
// coordinator started next by itself; told the phase was closed, it would
// give up.
func (s *Server) Stop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stopping = true
}

// Close closes the phase: it hands out no more turns, and tells everyone who
// asks that the phase takes no more contributions. A turn under way may still
// finish. Only a close at Config.CloseAt is recorded in the directory.
func (s *Server) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
}

// Busy reports whether someone holds the turn.
func (s *Server) Busy() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.advance(s.cfg.now())
	return s.turn != nil
}

// Closed reports whether the phase is closed, by Close or at
// Config.CloseAt. A stopping coordinator's phase is not (Stop).
func (s *Server) Closed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.advance(s.cfg.now())
	return s.closed
}

// LockFile, in a phase's directory, is what the coordinator serving it holds
// locked, so that no second one serves it at once (audit R-043).
const LockFile = ".lock"

// unlockDir lets go of a directory's lock, taken by lockDir.
func unlockDir(f *os.File) {
	if f != nil {
		_ = f.Close() // closing the file is what releases the lock
	}
}

// platformSafeguarded is safeguarded, for New to read: a test of the
// refusal sets it.
var platformSafeguarded = safeguarded

// Supported reports whether a coordinator runs here, as New would: coordinate
// and append ask first, before any slow check of a phase's start.
func Supported() error {
	if !platformSafeguarded {
		return fmt.Errorf("coordinate and append run on Linux, macOS, FreeBSD or DragonFly BSD: on %s they could not lock a phase's directory, sync it, or tell its free disk space (audit L20)", runtime.GOOS)
	}
	return nil
}

// Version is the commit this program was built from, as Go stamps it, with
// " (modified)" when the tree had changes; empty when Go stamped none.
func Version() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return ""
	}
	var rev, modified string
	for _, s := range info.Settings {
		switch s.Key {
		case "vcs.revision":
			rev = s.Value
		case "vcs.modified":
			if s.Value == "true" {
				modified = " (modified)"
			}
		}
	}
	if rev == "" {
		return ""
	}
	return rev + modified
}
