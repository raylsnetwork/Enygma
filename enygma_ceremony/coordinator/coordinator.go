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
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	mrand "math/rand/v2"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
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
	// lifts the bound, MaxContributionsPerAddress, MaxPerNetwork,
	// MaxContributionsPerNetwork, and the registrations one address holds at
	// once (maxSessionsPerAddress), for a phase whose participants all come
	// from one address.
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
	// CloseAt plus BeaconMargin, so every turn, its upload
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
	// zero), MaxContributionsPerAddress those accepted from one network
	// address (10 when zero), and MaxContributionsPerNetwork those accepted
	// from one network (FairPrefix4, FairPrefix6) (10 when zero); each
	// counted since the coordinator started. An open phase's every
	// registration is a new identity, and every contribution a state file
	// kept for the phase's life (audit R-012). A network is one ticket in the
	// draw but holds hundreds of addresses (a home's IPv6 /56 holds 256
	// /64s): counted by address alone, one host could take every turn nobody
	// else is asking for, until the phase has taken MaxContributions and
	// answers everyone else closed (audit CER-2). Counted by network too,
	// that takes MaxContributions / MaxContributionsPerNetwork networks.
	MaxContributions           int
	MaxContributionsPerAddress int
	MaxContributionsPerNetwork int
	// MinFree is the disk space under Dir, besides room for one more state,
	// below which no turn is given (1 GiB when zero) (audit R-012).
	MinFree int64
	// CheckMemory is the most address space a contribution check worker may
	// use (DefaultCheckMemory when zero). The worker is killed after
	// CheckTime too, so an upload cannot keep the coordinator's memory or
	// its only contribution turn without end. Raise this for an announced
	// state larger than ceremony.DefaultMaxState only after sizing the host.
	CheckMemory int64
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
	// CloseAt is the submission deadline, taken from the saved schedule if omitted.
	CloseAt time.Time
	// RequireSchedule requires a deadline and derives its quicknet round
	// when the operator has not supplied one.
	RequireSchedule bool
	// Notice is a message for participants, shown on the page and by their program.
	Notice string
	// ReleaseURL is the ceremony's GitHub release, where participants get
	// the program (https only); the page links to it. The coordinator
	// itself serves no participant code.
	ReleaseURL string
	// Origin is, for a Phase 2, where the SRS it starts from has its powers,
	// as that SRS says: a Phase 1 sealed, or a powers of tau imported (ADR
	// 0010). The page shows it beside the SRS's sha256 for participants to
	// compare with the announcement.
	Origin ceremony.Origin
	// Protocols are the protocols whose circuits a Phase 2 of several
	// covers (ADR 0011), as -r1cs gave them; none for one protocol's, and
	// none for a rehearsal's start served unchecked, without -r1cs. The
	// page names them.
	Protocols []string
	// Log receives what happens: turns given, lost and taken.
	Log *log.Logger

	now func() time.Time // the clock; time.Now unless a test sets it
	// check checks an upload, next, on top of prev: ceremony.Check in a
	// bounded worker unless a test sets it.
	check func(prev, next string) error
	// syncDir syncs a directory: durable.SyncDir unless a test sets it.
	syncDir func(dir string) error
	rand    func(n int) int // a number from 0 to n-1, drawn at random: rand.IntN unless a test sets it
	// found runs after participant() finds a registration and lets go of
	// s.mu, where another request may forget it: nothing, unless a test
	// sets it.
	found func()
}

// Answers to a participant asking for their turn (Reply.Status).
const (
	Queued = "queued" // wait, and ask again after Reply.Poll seconds
	Go     = "go"     // your turn: download the state, contribute, upload by Reply.Deadline
	Done   = "done"   // your contribution is in the transcript
	Closed = "closed" // the phase takes no more contributions
	// Unconfirmed: your contribution is in place, but the coordinator could
	// not confirm publication completed, so it returns no acceptance: publish
	// its sha256 yourself, and check after the close (the remediation
	// review, §6).
	Unconfirmed = "unconfirmed"
	// MissedCutoff: publication was not confirmed before the announcement cutoff.
	MissedCutoff = "missed-cutoff"
)

// ClientConfig tells a participant's program how to join (GET /v1/config).
type ClientConfig struct {
	Auth           Auth    `json:"auth"`
	GitHubClientID string  `json:"github_client_id,omitzero"`
	Notice         string  `json:"notice,omitzero"`
	Heartbeat      float64 `json:"heartbeat,omitzero"`   // seconds between the turn holder's heartbeats
	SignKey        string  `json:"sign_key,omitzero"`    // the public half of the key it signs acceptances with, in hex (Config.SignKey)
	DrandRound     uint64  `json:"drand_round,omitzero"` // the drand round each signature names; zero when it signs nothing
}

// Registration asks to join an open or GitHub phase (POST /v1/register).
type Registration struct {
	Name        string `json:"name,omitzero"`         // AuthOpen: the name shown; "anonymous" when empty
	GitHubToken string `json:"github_token,omitzero"` // AuthGitHub: a token from GitHub's device flow, used once
}

// Session is a registered participant's token, for the requests that take one.
type Session struct {
	Token       string `json:"token"`
	Participant string `json:"participant"` // the name the transcript will show
	Identity    string `json:"identity"`    // the public identity the transcript will show
}

// Reply answers a participant asking for their turn.
type Reply struct {
	Status   string    `json:"status"`
	Position int       `json:"position,omitzero"` // Queued: a rough rank, 1 being next, were turns given to the fewest served, then in the order queued (Server.place)
	Draw     int       `json:"draw,omitzero"`     // Queued: how many networks, yours among them, the next turn is drawn among; zero when networks served fewer come first
	Wait     float64   `json:"wait,omitzero"`     // Queued: an estimate of the seconds until your turn
	Index    uint32    `json:"index,omitzero"`    // Go: the latest state's; Done, Unconfirmed: your contribution's
	SHA256   string    `json:"sha256,omitzero"`   // Go: the latest state's; Done, Unconfirmed: your contribution's
	Deadline time.Time `json:"deadline,omitzero"` // Go: by when the upload must have started (UploadWithin of the download, or the turn's end)
	Poll     float64   `json:"poll,omitzero"`     // Queued: seconds until you ask again
	Notice   string    `json:"notice,omitzero"`   // Closed
	// Done: the phase (transcript.Phase), and your contribution's entry,
	// signed when the coordinator signs (Config.SignKey), its signature
	// naming that phase.
	Phase string            `json:"phase,omitzero"`
	Entry *transcript.Entry `json:"entry,omitzero"`
}

// Status is what anyone may see of the phase (GET /v1/status).
type Status struct {
	Phase         string   `json:"phase"`
	Ceremony      string   `json:"ceremony,omitzero"`
	Domain        uint64   `json:"domain,omitzero"`
	Circuits      []string `json:"circuits,omitzero"`
	R1CS          []string `json:"r1cs_sha256,omitzero"` // Phase 2: each circuit's constraint system's sha256, in order
	SRS           string   `json:"srs_sha256,omitzero"`  // Phase 2: the SRS it starts from (audit H1)
	Phase1        *Phase1  `json:"phase1,omitzero"`      // Phase 2: what that SRS says it was sealed from
	Import        *Import  `json:"import,omitzero"`      // Phase 2: what that SRS says it was imported from (ADR 0010)
	Protocols     []string `json:"protocols,omitzero"`   // Phase 2 of several protocols: theirs (ADR 0011)
	Auth          Auth     `json:"auth"`
	Contributions int      `json:"contributions"`
	Latest        string   `json:"latest"`
	Queue         int      `json:"queue"`
	Contributing  string   `json:"contributing,omitzero"`
	AverageTurn   float64  `json:"average_turn,omitzero"`  // seconds, over the last few turns
	AverageCheck  float64  `json:"average_check,omitzero"` // seconds the coordinator takes to check an upload, over the last few
	// Wasted counts the turns this coordinator handed out that ended without
	// a contribution: many, with an average turn near Config.Turn, is the
	// queue held by programs that do not contribute (audit H3, M11).
	Wasted     int       `json:"turns_without_contribution"`
	Closed     bool      `json:"closed"`
	CloseAt    time.Time `json:"close_at,omitzero"`
	Notice     string    `json:"notice,omitzero"`
	ReleaseURL string    `json:"release_url,omitzero"` // where participants get the program (Config.ReleaseURL)
	Version    string    `json:"version,omitzero"`     // the commit the coordinator was built from
	SignKey    string    `json:"sign_key,omitzero"`    // the public half of the key it signs acceptances with (Config.SignKey)
	DrandRound uint64    `json:"drand_round,omitzero"` // the round its signatures name, when it signs
	// Paused: a contribution was put in place but could not be synced, so
	// no turn is handed out until the coordinator is started again.
	Paused bool `json:"paused,omitzero"`
}

// registrationsPerHour bounds the registrations one network address makes
// in an hour, so an open phase's sessions cannot be made without end.
const registrationsPerHour = 100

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
	// address since this coordinator started (Config.MaxContributionsPerAddress),
	// and contributedFromNetwork from each network (participant.network,
	// Config.MaxContributionsPerNetwork).
	contributedFrom        map[string]int
	contributedFromNetwork map[string]int
	// warnedNetworks holds the networks whose share of the phase's
	// contributions has been warned of, and warnedFull is the phase's
	// nearing MaxContributions warned of (watchContributions): each once
	// since this coordinator started.
	warnedNetworks map[string]bool
	warnedFull     bool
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

// participant is who a request comes from.
type participant struct {
	name     string     // shown in the transcript
	identity identity   // what contributes once
	addr     string     // the network address the request came from, as the limits count it (address)
	network  string     // the wider network it is in, as turns are shared out (network)
	ip       netip.Addr // the address itself, as Deny matches it: set by participant on each request with the session's token
	key      [32]byte   // its session's key (the sha256 of its token), for touch; zero before it has one
}

// identity is what a participant is admitted as, and contributes once as:
// github:<user id>, or in an open phase open:<random>, a value of the
// registration's own. The transcript publishes it (transcript.Entry), so it
// is never a sessionToken, of which it is a type apart (audit R-074).
type identity string

// sessionToken is a registration's bearer secret (Session.Token): the
// participant's alone. The coordinator keeps only its sha256.
type sessionToken string

// session is a registered participant of an open or GitHub phase.
type session struct {
	p    participant
	seen time.Time // their last request
}

// waiter is a queued participant.
type waiter struct {
	p    participant
	seen time.Time // when they last asked for their turn
}

// turn is a participant's turn.
type turn struct {
	p                 participant
	started, deadline time.Time
	seen              time.Time // their program's last heartbeat
	downloaded        time.Time // when their program first started downloading the state; zero until then
	uploading         bool      // their upload is coming in or being checked; it ends the turn either way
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
	if cfg.CheckMemory == 0 {
		cfg.CheckMemory = DefaultCheckMemory
	}
	if cfg.CheckMemory < 0 {
		return nil, errors.New("coordinator: CheckMemory must be positive")
	}
	if cfg.check == nil {
		cfg.check = checkInWorker(CheckTime, cfg.CheckMemory)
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
	if cfg.RequireSchedule && cfg.DrandRound == 0 {
		switch {
		case cfg.CloseAt.IsZero():
			return nil, errors.New("coordinator: give -close-at for a new run")
		case cfg.CloseAt.Equal(sched.closes):
			cfg.DrandRound = sched.round
		default:
			if cfg.DrandRound, err = BeaconRound(cfg.CloseAt); err != nil {
				return nil, fmt.Errorf("coordinator: %w", err)
			}
		}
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
		{"MaxContributionsPerNetwork", &cfg.MaxContributionsPerNetwork, 10},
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
		if earliest := cfg.CloseAt.Add(BeaconMargin); !beaconAt.After(earliest) {
			return nil, fmt.Errorf("coordinator: drand round %d is out at %s, before or at the submission deadline plus %s (%s); "+
				"announce a later round (rayls-ceremony beacon -close-at)",
				cfg.DrandRound, beaconAt.UTC().Format(time.RFC3339), BeaconMargin, earliest.UTC().Format(time.RFC3339))
		}
	}
	s := &Server{
		cfg: cfg, deny: slices.Clone(cfg.Deny), done: map[identity]int{}, sessions: map[[32]byte]*session{},
		githubAsking: map[string]int{}, githubRefusedFrom: map[string]int{},
		byAddr:     map[string]map[[32]byte]bool{},
		registered: map[string]registrations{}, turnEnded: map[[32]byte]time.Time{}, turnsGiven: map[identity]int{}, turnsByNetwork: map[string]int{},
		downloading: map[string]bool{}, contributedFrom: map[string]int{}, contributedFromNetwork: map[string]int{},
		warnedNetworks: map[string]bool{},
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
		cfg.Log.Printf("submission deadline %s. Beacon uses drand quicknet round %d",
			cfg.CloseAt.UTC().Format(time.RFC3339), cfg.DrandRound)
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

// MaxTurn is the longest turn: a day, room for any laptop, and short
// enough that a turn and BeaconMargin added never overflow.
const MaxTurn = 24 * time.Hour

// CheckBudget is the time kept, between the end of the last turn and the
// announced drand round, to check the last upload; AnnounceMargin, the time
// kept after the last contribution is committed for the head to be
// announced before the round is out (the remediation review, §3). A
// contribution is committed only while AnnounceMargin is left (sealable).
const (
	CheckBudget    = 5 * time.Minute
	AnnounceMargin = 5 * time.Minute
)

// BeaconMargin is how long, past the submission deadline, the
// announced drand round (Config.DrandRound) must come out: CheckBudget to
// check the last upload, and AnnounceMargin to announce the head. New
// refuses a round sooner; beacon names the first round after.
const BeaconMargin = CheckBudget + AnnounceMargin

// BeaconRound returns the first quicknet round after the deadline and margin.
func BeaconRound(deadline time.Time) (uint64, error) {
	return drand.RoundAt(deadline.Add(BeaconMargin).Add(time.Nanosecond))
}

// ClosedWith is when the phase in dir closed, and the drand round it closed
// with, as its closed marker records them (ClosedFile, Config.DrandRound):
// zero when it has no marker, or one naming no round. The seal holds to
// both.
func ClosedWith(dir string) (closes time.Time, round uint64, err error) {
	path := filepath.Join(dir, ClosedFile)
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return time.Time{}, 0, nil
	}
	if err != nil {
		return time.Time{}, 0, err
	}
	lines := strings.Split(string(data), "\n")
	if closes, err = time.Parse(time.RFC3339, strings.TrimSpace(lines[0])); err != nil {
		return time.Time{}, 0, fmt.Errorf("%s names no close: %q", path, lines[0])
	}
	for _, line := range lines[1:] {
		if r, ok := strings.CutPrefix(line, "drand "); ok {
			round, err = strconv.ParseUint(strings.TrimSpace(r), 10, 64)
			if err != nil || round == 0 {
				return time.Time{}, 0, fmt.Errorf("%s names no drand round: %q", path, line)
			}
		}
	}
	return closes, round, nil
}

// ScheduleFile, in a phase's directory, records the close, drand round and
// turn a phase is served with (Config.CloseAt, DrandRound, Turn), as
// ClosedFile does, with a line "turn <duration>": a coordinator started on
// it again, or append, takes them where none is given, and once the phase
// has a contribution, or has closed, keeps to them (the remediation review,
// §3).
const ScheduleFile = "schedule"

// schedule is a phase's ScheduleFile.
type schedule struct {
	closes time.Time
	round  uint64
	turn   time.Duration
}

// same reports whether sc and o are the same schedule.
func (sc schedule) same(o schedule) bool {
	return sc.round == o.round && sc.closes.Equal(o.closes) && sc.turn == o.turn
}

// readSchedule reads dir's ScheduleFile; zero when it has none.
func readSchedule(dir string) (schedule, error) {
	path := filepath.Join(dir, ScheduleFile)
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return schedule{}, nil
	}
	if err != nil {
		return schedule{}, err
	}
	lines := strings.Split(string(data), "\n")
	var sc schedule
	if sc.closes, err = time.Parse(time.RFC3339Nano, strings.TrimSpace(lines[0])); err != nil {
		return schedule{}, fmt.Errorf("%s names no close: %q", path, lines[0])
	}
	for _, line := range lines[1:] {
		if r, ok := strings.CutPrefix(line, "drand "); ok {
			sc.round, err = strconv.ParseUint(strings.TrimSpace(r), 10, 64)
		} else if d, ok := strings.CutPrefix(line, "turn "); ok {
			sc.turn, err = time.ParseDuration(strings.TrimSpace(d))
		}
		if err != nil {
			return schedule{}, fmt.Errorf("%s: %q: %w", path, line, err)
		}
	}
	if sc.round == 0 || sc.turn <= 0 {
		return schedule{}, fmt.Errorf("%s names no drand round, or no turn", path)
	}
	return sc, nil
}

// ScheduledWith returns the close and the drand round of the schedule the
// phase in dir was run to (ScheduleFile); zero when it has none. A seal
// holds a phase stopped before its close to them, as it holds a closed one
// to its marker (the second review, 5).
func ScheduledWith(dir string) (time.Time, uint64, error) {
	sc, err := readSchedule(dir)
	return sc.closes, sc.round, err
}

// writeSchedule writes dir's ScheduleFile, whole (durable.WriteFile).
func writeSchedule(dir string, closes time.Time, round uint64, turn time.Duration) error {
	return durable.WriteFile(dir, ScheduleFile, fmt.Appendf(nil, "%s\ndrand %d\nturn %s\n", closes.UTC().Format(time.RFC3339Nano), round, turn))
}

// ClosedFile, in a phase's directory, marks a phase that has closed at its
// scheduled time (Config.CloseAt): a coordinator started on it again serves
// it closed, whatever its own CloseAt. An interrupted phase (Stop) is not
// marked, nor is one closed by Close: started again, it carries on.
const ClosedFile = "closed"

// advance closes the phase at its time, ends a turn past its time, drops
// queued participants away too long, forgets unused registrations, and hands
// a free turn to the queued participant still asking that draw picks. s.mu
// is held.
func (s *Server) advance(now time.Time) {
	if !s.closed && !s.cfg.CloseAt.IsZero() && !now.Before(s.cfg.CloseAt) {
		s.cfg.Log.Printf("closed, as scheduled: submission deadline reached")
		s.closed = true
		mark := []byte(s.cfg.CloseAt.UTC().Format(time.RFC3339) + "\n")
		if s.cfg.DrandRound != 0 {
			mark = fmt.Appendf(mark, "drand %d\n", s.cfg.DrandRound)
		}
		if err := durable.WriteFile(s.cfg.Dir, ClosedFile, mark); err != nil {
			// The marker may be missing, or not last a crash: without it the
			// seal holds -drand to no round. Say so loudly.
			s.cfg.Log.Printf("WARNING: marking the phase closed, with its beacon round: %v; check that %s holds the close and the round "+
				"before sealing: without it, the seal does not hold -drand to the round", err, ClosedFile)
		}
	}
	if t := s.turn; t != nil && !t.uploading {
		why := ""
		switch {
		case now.After(t.deadline), now.Equal(s.cfg.CloseAt):
			why = "turn ran out"
		case now.Sub(t.seen) > s.cfg.TurnPresence:
			why = "program stopped answering during their turn"
		case t.downloaded.IsZero() && now.Sub(t.started) > s.cfg.TurnPresence:
			// Heartbeats show a program is there, not that it is
			// contributing: one that does not even fetch the state holds
			// the queue up for nothing (audit R-019).
			why = "program did not start downloading the state"
		case !t.downloaded.IsZero() && now.Sub(t.downloaded) > s.cfg.UploadWithin:
			// Nor does one that fetches it, or stalls fetching it, and
			// never uploads (audit M11).
			why = fmt.Sprintf("program did not upload within %s of starting to download the state", s.cfg.UploadWithin)
		}
		if why != "" {
			s.endTurn(why)
		}
	}
	kept := s.queue[:0]
	for _, w := range s.queue {
		if now.Sub(w.seen) <= s.cfg.Away {
			kept = append(kept, w)
		} else {
			s.cfg.Log.Printf("%s stopped asking and left the queue", w.p.name)
		}
	}
	s.queue = kept
	if now.Sub(s.lastSweep) >= sweepEvery || now.Before(s.lastSweep) {
		s.lastSweep = now
		s.sweep(now)
	}
	// The turn goes to a queued participant still asking, drawn as draw
	// says. One not asking just now (a laptop asleep, a background tab
	// throttled) is passed over but keeps their place, as long as Away
	// allows (audit R-020).
	if s.turn == nil && !s.closed && !s.stopping && !s.final && s.unsynced == 0 && len(s.queue) > 0 && !s.full() && s.diskRoom() {
		if i := s.draw(now); i >= 0 {
			w := s.queue[i]
			s.queue = slices.Delete(s.queue, i, i+1)
			deadline := now.Add(s.cfg.Turn)
			if closes := s.cfg.CloseAt; !closes.IsZero() && closes.Before(deadline) {
				deadline = closes
			}
			s.turn = &turn{p: w.p, started: now, seen: now, deadline: deadline}
			s.cfg.Log.Printf("%s's turn (from %s, network %s, given %d turns), on top of state %d, until %s",
				w.p.name, w.p.addr, w.p.network, s.served(w.p), s.latest.index, s.turn.deadline.Format(time.TimeOnly))
			// Charged as drawn, used or not (audit H3, R-019): a turn whose
			// holder never comes back holds the queue up for TurnPresence,
			// and costs them as one they took. TurnPresence is at least
			// twice Poll, so a program still asking always hears of it.
			s.turnsGiven[w.p.identity]++
			s.turnsByNetwork[w.p.network]++
		}
	}
}

// endTurn ends the turn under way, without a contribution, for why, and
// counts it so (Status.Wasted). s.mu is held.
func (s *Server) endTurn(why string) {
	t := s.turn
	s.turn = nil
	s.turnEnded[t.p.key] = s.cfg.now()
	s.cfg.Log.Printf("%s's %s (from %s)", t.p.name, why, t.p.addr)
	s.wasted++
}

// uploadBy is when t's holder must have started uploading: UploadWithin
// from their first download (or from now, before it), and no later than
// the turn's deadline. s.mu is held.
func (s *Server) uploadBy(t *turn, now time.Time) time.Time {
	from := t.downloaded
	if from.IsZero() {
		from = now
	}
	if by := from.Add(s.cfg.UploadWithin); by.Before(t.deadline) {
		return by
	}
	return t.deadline
}

// draw picks the queued participant still asking that a free turn goes to,
// or -1 when there is none: the earliest from a network drawn at random
// among the networks whose participants (or, in a GitHub phase, accounts)
// have been given the fewest turns (audit H3). First come, first served,
// as it was, gave every turn of a phase to whoever queued many entries at
// its opening, from as few as a household's addresses: the queue is open
// to anyone, and its order was a race. Now each network served moves
// behind every network not yet served, and among those the draw is
// random, so queueing first wins nothing: to keep a participant from a
// network not yet served out with probability 1 - e over T turns, someone
// needs about T/e networks. One from a network served already waits
// behind every network not yet served, so someone with a fresh network
// for every turn can keep them waiting: a seal's -include, and a lined-up
// contributor's contribution by hand, are what then keep the phase sound.
// s.mu is held.
func (s *Server) draw(now time.Time) int {
	// The draw is among networks, not entries: a network's many entries
	// are one ticket, so to win more draws someone needs more networks,
	// not more addresses in one. Within the network drawn, its earliest
	// entry goes.
	least, picks, seen := math.MaxInt, []int(nil), map[string]bool{}
	for i, w := range s.queue {
		if now.Sub(w.seen) > s.cfg.Presence || s.spent(w.p) != "" {
			continue
		}
		switch n := s.served(w.p); {
		case n < least:
			least, picks, seen = n, []int{i}, map[string]bool{w.p.network: true}
		case n == least && !seen[w.p.network]:
			picks, seen[w.p.network] = append(picks, i), true
		}
	}
	if len(picks) == 0 {
		return -1
	}
	return picks[s.cfg.rand(len(picks))]
}

// served is how many turns p's network, or p (a GitHub account, whose turns
// count wherever it asks from), has been given. s.mu is held.
func (s *Server) served(p participant) int {
	return max(s.turnsByNetwork[p.network], s.turnsGiven[p.identity])
}

// sweepEvery is how often advance forgets unused registrations, and the
// addresses with no registration in the last hour: a sweep reads them all,
// so it is not made on every request (audit R-013). An unused registration
// is also refused when it is next used (participant), sweep or not.
const sweepEvery = 10 * time.Second

// sweep forgets unused registrations, addresses with no registration in
// the last hour, and turns ended longer than a turn's length ago
// (turnEnded); and, once a minute, logs the registrations refused
// (logRefusals). s.mu is held.
func (s *Server) sweep(now time.Time) {
	// A queued participant's registration is asked with as their place is
	// kept, and advance forgets places unasked for Away before it sweeps.
	for k, sess := range s.sessions {
		if now.Sub(sess.seen) > s.cfg.Away && !s.turnKeeps(sess, now) {
			s.forgetSession(k)
		}
	}
	for a, r := range s.registered {
		if now.Sub(r.times[len(r.times)-1]) >= time.Hour {
			delete(s.registered, a)
		}
	}
	for k, ended := range s.turnEnded {
		if now.Sub(ended) > s.cfg.Turn {
			delete(s.turnEnded, k)
		}
	}
	if now.Sub(s.lastRefusalLog) >= time.Minute {
		s.lastRefusalLog = now
		s.logRefusals()
	}
}

// full reports whether the phase has taken Config.MaxContributions. s.mu is held.
func (s *Server) full() bool { return len(s.entries) >= s.cfg.MaxContributions }

// spent says why the phase takes no more contributions from p: its network
// address has made Config.MaxContributionsPerAddress (audit R-012), or its
// network Config.MaxContributionsPerNetwork (audit CER-2); "" when it takes
// more. NoAddressLimit lifts both, with the other bounds on an address and
// a network. s.mu is held.
func (s *Server) spent(p participant) string {
	switch {
	case s.cfg.NoAddressLimit:
		return ""
	case s.contributedFrom[p.addr] >= s.cfg.MaxContributionsPerAddress:
		return fmt.Sprintf("%d contributions have come from your network address: this phase takes no more from it", s.cfg.MaxContributionsPerAddress)
	case s.contributedFromNetwork[p.network] >= s.cfg.MaxContributionsPerNetwork:
		return fmt.Sprintf("%d contributions have come from your network: this phase takes no more from it", s.cfg.MaxContributionsPerNetwork)
	}
	return ""
}

// networkShareFloor and networkShareWarn: watchContributions warns of a
// network that has made at least networkShareFloor contributions, more than
// 1/networkShareWarn of the phase's; and of a phase within a tenth of
// Config.MaxContributions.
const (
	networkShareFloor = 10
	networkShareWarn  = 4
)

// watchContributions logs a warning, once since this coordinator started,
// when one of networks holds a large share of the phase's contributions, and
// when the phase nears Config.MaxContributions, after which it answers
// every participant closed: what an operator watching the log looks for
// when one party spends the phase's contributions (audit CER-2). s.mu is
// held.
func (s *Server) watchContributions(networks ...string) {
	n := len(s.entries)
	for _, network := range networks {
		c := s.contributedFromNetwork[network]
		if !s.warnedNetworks[network] && c >= networkShareFloor && c*networkShareWarn > n {
			s.warnedNetworks[network] = true
			s.cfg.Log.Printf("WARNING: network %s has made %d of the phase's %d contributions: if it is one party's, deny it (-deny-file)", network, c, n)
		}
	}
	if near := s.cfg.MaxContributions - s.cfg.MaxContributions/10; !s.warnedFull && n >= near {
		s.warnedFull = true
		s.cfg.Log.Printf("WARNING: the phase has taken %d of the %d contributions it takes (-max-contributions): at %d it gives no more turns, "+
			"and answers every participant closed, lined-up contributors too", n, s.cfg.MaxContributions, s.cfg.MaxContributions)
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

// diskRoom reports whether the disk under Dir has room for two more states
// the size of the latest (the upload coming in, and a margin for one larger)
// and Config.MinFree besides; when it has not, no turn is given until it has
// (audit R-012). s.mu is held.
func (s *Server) diskRoom() bool {
	free, ok := freeSpace(s.cfg.Dir)
	short := ok && free < uint64(s.cfg.MinFree)+2*uint64(max(s.latest.size, 0))
	if short != s.diskShort {
		s.diskShort = short
		if short {
			s.cfg.Log.Printf("WARNING: %d MiB free under %s: no turns until there is room for two more states and %d MiB besides",
				free>>20, s.cfg.Dir, s.cfg.MinFree>>20)
		} else {
			s.cfg.Log.Printf("disk space under %s is back: turns resume", s.cfg.Dir)
		}
	}
	return !short
}

// expired reports whether a registration has gone unused for longer than
// Config.Away, and is not kept for a turn (turnKeeps). One queued is asked
// with as their place is kept: unused that long, their place has lapsed
// too. s.mu is held.
func (s *Server) expired(sess *session, now time.Time) bool {
	return now.Sub(sess.seen) > s.cfg.Away && !s.turnKeeps(sess, now)
}

// turnKeeps reports whether sess holds the turn, whose holder may be quiet
// for as long as TurnPresence allows, longer than Away; or held a turn that
// ended without a contribution within a turn's length of now (turnEnded),
// whose holder may still be computing, so their upload is told the turn
// passed on (unless a full table forgets it for a newcomer from another
// network: sessionRoom). Only that one registration: not every one of its
// identity. s.mu is held.
func (s *Server) turnKeeps(sess *session, now time.Time) bool {
	if s.turn != nil && s.turn.p.key == sess.p.key {
		return true
	}
	ended, ok := s.turnEnded[sess.p.key]
	return ok && now.Sub(ended) <= s.cfg.Turn
}

// holds reports whether p holds the turn. s.mu is held.
func (s *Server) holds(p participant) bool { return s.turn != nil && s.turn.p.identity == p.identity }

// queued reports whether p is queued. s.mu is held.
func (s *Server) queued(p participant) bool {
	return slices.ContainsFunc(s.queue, func(w waiter) bool { return w.p.identity == p.identity })
}

// Handler serves the phase:
//
//	GET  /                  the phase's page: follow the phase, and where to get the program
//	GET  /v1/config         how to join (ClientConfig)
//	POST /v1/register       join the phase (Registration -> Session)
//	POST /v1/turn           a participant asks for their turn (Reply)
//	POST /v1/heartbeat      the turn holder's program says it is still at it
//	GET  /v1/state          the turn holder downloads the latest state
//	PUT  /v1/contribution   the turn holder uploads their contribution
//	GET  /v1/status         the phase at a glance (Status)
//	GET  /v1/transcript     every accepted contribution (transcript.Transcript)
//	GET  /v1/states/{i}     state i's file, for anyone checking
//
// /v1/turn, /v1/heartbeat, /v1/state and /v1/contribution take
// "Authorization: Bearer <token>", the Session's token. Those and
// /v1/register refuse a network denied (Deny); the rest answer anyone.
func (s *Server) Handler() http.Handler {
	s.mu.Lock()
	s.serving = true
	s.mu.Unlock()
	// Every answer has replyTime to be written, set before a handler takes
	// s.mu: over HTTP/2, setting it waits on the connection, which must not
	// hold up the coordinator. A handler that needs longer sets its own.
	within := func(h http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			answerWithin(w, replyTime)
			h(w, r)
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", within(s.handlePage))
	mux.HandleFunc("GET /v1/config", within(s.handleConfig))
	mux.HandleFunc("POST /v1/register", within(s.admit(s.handleRegister)))
	mux.HandleFunc("POST /v1/turn", within(s.admit(s.handleTurn)))
	mux.HandleFunc("POST /v1/heartbeat", within(s.admit(s.handleHeartbeat)))
	mux.HandleFunc("GET /v1/state", within(s.admit(s.handleState)))
	mux.HandleFunc("PUT /v1/contribution", within(s.admit(s.handleContribution)))
	mux.HandleFunc("GET /v1/status", within(s.handleStatus))
	mux.HandleFunc("GET /v1/transcript", within(s.handleTranscript))
	mux.HandleFunc("GET /v1/states/{index}", within(s.handleStates))
	return mux
}

// address is the network address r comes from, as the limits count it: its
// connection's, or, from a trusted proxy (Config.TrustedProxies), the last
// address that proxy added to X-Forwarded-For. It is always an IP address,
// parsed, never the header's text, and an IPv6 address counts as its
// Config.IPv6Prefix (audit R-016, R-017, R-018).
func (s *Server) address(r *http.Request) string {
	addr, _ := s.source(r)
	return addr
}

// source is where r comes from: its address, as address says, and its
// network, the wider prefix turns are shared out by (Config.FairPrefix4,
// Config.FairPrefix6).
func (s *Server) source(r *http.Request) (addr, network string) {
	ip := s.from(r)
	if !ip.IsValid() {
		return "unknown", "unknown"
	}
	addr, network = ip.String(), ip.String()
	bits := s.cfg.FairPrefix4
	if ip.Is6() {
		if p, err := ip.Prefix(s.cfg.IPv6Prefix); err == nil {
			addr = p.String()
		}
		bits = s.cfg.FairPrefix6
	}
	if p, err := ip.Prefix(bits); err == nil {
		network = p.String()
	}
	return addr, network
}

// admit refuses a request from a network denied (Deny) with 403, and hands
// the rest to next.
func (s *Server) admit(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		p := participant{ip: s.from(r)}
		if !s.denied(p.ip) {
			s.mu.Unlock()
			next(w, r)
			return
		}
		// One registered, who has come to the network denied since: their
		// place, or their turn, goes as Deny's would have. One who has
		// contributed is told so (handleTurn), as before the deny.
		if token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok {
			if sess, ok := s.sessions[sha256.Sum256([]byte(token))]; ok && !s.expired(sess, s.cfg.now()) {
				if _, done := s.done[sess.p.identity]; done {
					s.mu.Unlock()
					next(w, r)
					return
				}
				p.name, p.identity = sess.p.name, sess.p.identity
			}
		}
		s.refuseDenied(w, p)
		s.mu.Unlock()
	}
}

// denied reports whether ip is in a network denied (Deny). s.mu is held.
func (s *Server) denied(ip netip.Addr) bool {
	for _, p := range s.deny {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}

// Deny makes networks the phase takes no part from, in place of those
// denied before: their queued participants leave the queue, a turn held
// from one of them ends (or, its upload coming in, has its upload refused
// before it is committed), and their requests to take part are refused
// from now on. It reports how many left the queue.
func (s *Server) Deny(networks []netip.Prefix) (dropped int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.deny = slices.Clone(networks)
	before := len(s.queue)
	s.queue = slices.DeleteFunc(s.queue, func(w waiter) bool { return s.denied(w.p.ip) })
	dropped = before - len(s.queue)
	// A turn whose upload is coming in is left to it: the upload is
	// refused before it is committed (handleContribution).
	if s.turn != nil && !s.turn.uploading && s.denied(s.turn.p.ip) {
		s.endTurn("turn ended: its network is denied")
	}
	s.cfg.Log.Printf("denying %d networks: %d queued participants from them left the queue", len(s.deny), dropped)
	s.advance(s.cfg.now())
	return dropped
}

// from is the IP address r comes from: its connection's, or, from a trusted
// proxy (Config.TrustedProxies), the last address that proxy added to
// X-Forwarded-For. Not valid when the connection's is no address.
func (s *Server) from(r *http.Request) netip.Addr {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return netip.Addr{}
	}
	ip = ip.Unmap().WithZone("")
	if s.trusted(ip) {
		if fwd := r.Header.Values("X-Forwarded-For"); len(fwd) > 0 {
			hops := strings.Split(fwd[len(fwd)-1], ",")
			// What is not an address leaves the proxy's own: all such
			// requests then count as one, which fails closed.
			if a, err := netip.ParseAddr(strings.TrimSpace(hops[len(hops)-1])); err == nil {
				ip = a.Unmap().WithZone("")
			}
		}
	}
	return ip
}

// trusted reports whether ip is one of Config.TrustedProxies.
func (s *Server) trusted(ip netip.Addr) bool {
	for _, p := range s.cfg.TrustedProxies {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}

// participant returns who the request's session token belongs to, or answers 401.
func (s *Server) participant(w http.ResponseWriter, r *http.Request) (participant, bool) {
	if token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok {
		h := sha256.Sum256([]byte(token))
		s.mu.Lock()
		now := s.cfg.now()
		sess, ok := s.sessions[h]
		if ok && s.expired(sess, now) {
			s.forgetSession(h)
			ok = false
		}
		var p participant
		if ok {
			// Kept alive by what shows participation (touch), not by any
			// request: a refused heartbeat kept a session for nothing (audit M12).
			addr, network := s.source(r)
			if addr != sess.p.addr { // byAddr follows it
				s.unindexSession(h, sess.p.addr)
				s.indexSession(h, addr)
			}
			sess.p.addr, sess.p.network = addr, network
			sess.p.ip = s.from(r)
			sess.p.key = h
			p = sess.p // a copy: another request with this token may change sess.p once unlocked
		}
		s.mu.Unlock()
		if ok {
			if s.cfg.found != nil {
				s.cfg.found()
			}
			return p, true
		}
	}
	s.fail(w, http.StatusUnauthorized, "no registration with this token")
	return participant{}, false
}

// touch marks p's session used now: p asked for their turn, or did as its
// holder. s.mu is held.
func (s *Server) touch(p participant, now time.Time) {
	if sess := s.sessions[p.key]; sess != nil {
		sess.seen = now
	}
}

// handleConfig tells a participant's program how to join.
func (s *Server) handleConfig(w http.ResponseWriter, _ *http.Request) {
	s.reply(w, ClientConfig{
		Auth: s.cfg.Auth, GitHubClientID: s.cfg.GitHubClientID, Notice: s.cfg.Notice,
		Heartbeat: s.heartbeat().Seconds(), SignKey: s.signKey(), DrandRound: s.signRound,
	})
}

// signKey is the public half of the key s signs with, in hex; empty when it
// signs nothing.
func (s *Server) signKey() string {
	if s.cfg.SignKey == nil {
		return ""
	}
	return hex.EncodeToString(s.cfg.SignKey.Public().(ed25519.PublicKey))
}

// heartbeat is how often the turn holder's program is to say it is still at
// it: three times in every TurnPresence, and at least every 10 seconds, so a
// short TurnPresence does not pass every turn on.
func (s *Server) heartbeat() time.Duration {
	return min(max(s.cfg.TurnPresence/3, 10*time.Millisecond), 10*time.Second)
}

// handleRegister admits a participant and gives them a session token. A
// registration counts against its address's hourly limit, so it must come
// from a participant's program, not from a page elsewhere that makes its
// visitors' browsers post (audit R-021): a JSON content type needs a
// preflight no other site's page gets past, and a browser saying the request
// is cross-site is refused.
func (s *Server) handleRegister(w http.ResponseWriter, r *http.Request) {
	if mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mt != "application/json" {
		s.fail(w, http.StatusUnsupportedMediaType, "want a JSON registration (Content-Type: application/json)")
		return
	}
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" && site != "none" {
		s.fail(w, http.StatusForbidden, "registrations come from a participant's program, not from another site")
		return
	}
	if origin := r.Header.Get("Origin"); origin != "" {
		if u, err := url.Parse(origin); err != nil || u.Host != r.Host {
			s.fail(w, http.StatusForbidden, "registrations come from a participant's program, not from another site")
			return
		}
	}
	var reg Registration
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<12)).Decode(&reg); err != nil {
		s.fail(w, http.StatusBadRequest, "want a JSON registration")
		return
	}
	addr, network := s.source(r)
	now := s.cfg.now()
	s.mu.Lock()
	var held time.Duration
	if s.cfg.Auth == AuthGitHub {
		// GitHub sign-ins held back are refused before the registration
		// counts or the registrations are looked through: a retry as told
		// costs its address nothing (audit M6).
		held = s.githubWaitFor(now, network)
	}
	allowed := held > 0 || s.allowRegistration(addr, network, now)
	s.mu.Unlock()
	if held > 0 {
		s.githubHeld(w, addr, held)
		return
	}
	if !allowed {
		s.refused("too many registrations from one network address", addr)
		w.Header().Set("Retry-After", "600")
		s.fail(w, http.StatusTooManyRequests, fmt.Sprintf("at most %d registrations an hour from one network address", registrationsPerHour))
		return
	}
	// Room is looked for before GitHub is asked, forgetting nothing yet: a
	// registration refused for want of it costs GitHub nothing. It counts
	// against its address's hour, as every registration does, which bounds
	// how often one address has the registrations looked through.
	s.mu.Lock()
	why := s.sessionRoom(participant{addr: addr, network: network}, now, false)
	s.mu.Unlock()
	if why != "" {
		s.refusedRoom(w, why, addr)
		return
	}
	var p participant
	switch s.cfg.Auth {
	case AuthOpen:
		name, err := OpenName(reg.Name)
		if err != nil {
			s.fail(w, http.StatusBadRequest, err.Error())
			return
		}
		p = participant{name: name, identity: identity("open:" + randomToken()), addr: addr, network: network}
	case AuthGitHub:
		account, err := s.githubUser(r.Context(), reg.GitHubToken, network)
		var busy busyError
		switch {
		case errors.Is(err, errGitHubTokenForm):
			s.fail(w, http.StatusBadRequest, "want a GitHub OAuth app's token (gho_), as the ceremony's program signs in for")
			return
		case errors.Is(err, errGitHubToken):
			s.fail(w, http.StatusUnauthorized, "GitHub did not accept the sign-in as one with this coordinator's app")
			return
		case errors.As(err, &busy):
			s.githubHeld(w, addr, busy.wait)
			return
		case err != nil:
			s.cfg.Log.Printf("asking GitHub who signed in: %v", err)
			s.fail(w, http.StatusBadGateway, "GitHub could not be asked who signed in; try again")
			return
		case account.Created.Add(s.cfg.GitHubMinAge).After(now):
			s.fail(w, http.StatusForbidden, fmt.Sprintf("GitHub accounts younger than %s cannot contribute", s.cfg.GitHubMinAge))
			return
		}
		p = participant{name: account.Login, identity: identity(fmt.Sprintf("github:%d", account.ID)), addr: addr, network: network}
	}
	token := sessionToken(randomToken())
	p.key = sha256.Sum256([]byte(token))
	s.mu.Lock()
	now = s.cfg.now() // after GitHub's answer, which may have taken a while
	why = s.sessionRoom(p, now, true)
	if why == "" { // else room went since it was looked for
		s.addSession(p.key, &session{p: p, seen: now})
	}
	s.mu.Unlock()
	if why != "" {
		s.refusedRoom(w, why, addr)
		return
	}
	s.cfg.Log.Printf("%s registered (%s), from %s", p.name, p.identity, p.addr)
	s.reply(w, Session{Token: string(token), Participant: p.name, Identity: string(p.identity)})
}

// githubHeld answers a registration from addr refused because GitHub
// sign-ins are held back, to try again in wait.
func (s *Server) githubHeld(w http.ResponseWriter, addr string, wait time.Duration) {
	s.refused("GitHub sign-ins held back", addr)
	w.Header().Set("Retry-After", strconv.Itoa(max(1, int(math.Ceil(wait.Seconds())))))
	s.fail(w, http.StatusServiceUnavailable, "too many GitHub sign-ins at once; try again shortly")
}

// refusedRoom answers a registration from addr refused for want of room,
// for why, to try again in roomRetry. It counted, as every registration
// does (allowRegistration).
func (s *Server) refusedRoom(w http.ResponseWriter, why, addr string) {
	s.refused(why, addr)
	w.Header().Set("Retry-After", strconv.Itoa(int(roomRetry/time.Second)))
	s.fail(w, http.StatusServiceUnavailable, why+"; try again shortly")
}

// roomRetry is when a registration refused for want of room is told to try
// again: room comes as registrations go unused (Away), and each try counts
// against its address's hour.
const roomRetry = 2 * time.Minute

// allowRegistration counts a registration from addr, in network, now,
// unless addr has made registrationsPerHour in the last hour; each counts,
// whatever comes of it. The addresses it counts are a cache: full
// (MaxSessions), it forgets the one registered from longest ago of the
// network counting the most, rather than refuse every new address (audit
// M12): one who cycles addresses forgets their own. s.mu is held.
func (s *Server) allowRegistration(addr, network string, now time.Time) bool {
	recent := slices.DeleteFunc(s.registered[addr].times, func(t time.Time) bool { return now.Sub(t) >= time.Hour })
	if len(recent) >= registrationsPerHour {
		s.registered[addr] = registrations{network: network, times: recent}
		return false
	}
	if _, known := s.registered[addr]; !known && len(s.registered) >= s.cfg.MaxSessions {
		s.forgetRegistered(now)
	}
	s.registered[addr] = registrations{network: network, times: append(recent, now)} // addresses with none left in the hour go at the next sweep
	return true
}

// forgetRegistered forgets, of the addresses allowRegistration counts, the
// one registered from longest ago of the network counting the most. s.mu is
// held.
func (s *Server) forgetRegistered(now time.Time) {
	byNetwork := map[string]int{}
	for _, r := range s.registered {
		byNetwork[r.network]++
	}
	most, crowded := 0, ""
	for n, c := range byNetwork {
		if c > most || c == most && n < crowded {
			most, crowded = c, n
		}
	}
	oldest, at := "", now
	for a, r := range s.registered {
		if r.network != crowded {
			continue
		}
		if last := r.times[len(r.times)-1]; oldest == "" || last.Before(at) {
			oldest, at = a, last
		}
	}
	delete(s.registered, oldest)
}

// registrations are an address's registrations in the last hour, never
// none (the sweep forgets an address with none), and the network it is in
// (allowRegistration).
type registrations struct {
	network string
	times   []time.Time
}

// maxSessionsPerAddress bounds the registrations one network address holds
// at once, or twice MaxPerAddress when that is more: a participant's program
// has one; a household, a few (audit M12). NoAddressLimit lifts it.
const maxSessionsPerAddress = 16

// sessionRoom looks for room for a registration of p now, and forgets a
// registration to make it when forget is set; it returns "" if there is
// room, or why not. p's address keeps maxSessionsPerAddress, and the
// coordinator MaxSessions, each making room rather than refuse everyone new
// (audit M12), by forgetting a registration that neither queued a
// participant nor holds the turn (free). Of p's address: its idlest, and
// only one not asked with within Presence, so the programs behind one
// shared address do not forget each other while they ask; that frees room
// in the coordinator's too. Of the coordinator's, full: the idlest not
// asked with within Presence of the network holding the most, so whoever
// fills the table forgets their own first; else the idlest not asked with
// within Presence anywhere; else the idlest of the network holding the
// most; else, for p from another network than its, the idlest kept only
// by a turn that ended without a contribution (turnKeeps), whose late
// upload is then answered as a stranger's, not told the turn passed on: a
// table filled with ended turns would otherwise refuse every newcomer (the
// remediation review, other table: H3, M12). Only a full table is looked
// through whole: p's address, through its own registrations (byAddr). s.mu
// is held.
func (s *Server) sessionRoom(p participant, now time.Time, forget bool) string {
	held := s.heldSessions()
	free := func(sess *session) bool { return !held[sess.p.key] && !s.turnKeeps(sess, now) }
	quiet := func(sess *session) bool { return now.Sub(sess.seen) > s.cfg.Presence }
	take := func(from map[[32]byte]bool, match func(*session) bool) bool {
		k, ok := s.idlest(from, match)
		if ok && forget {
			s.forgetSession(k)
		}
		return ok
	}
	perAddress := max(maxSessionsPerAddress, 2*s.cfg.MaxPerAddress)
	if !s.cfg.NoAddressLimit && len(s.byAddr[p.addr]) >= perAddress {
		if !take(s.byAddr[p.addr], func(sess *session) bool { return free(sess) && quiet(sess) }) {
			return fmt.Sprintf("your network address holds %d registrations, all in use, as many as it may", perAddress)
		}
		return ""
	}
	if len(s.sessions) < s.cfg.MaxSessions {
		return ""
	}
	byNetwork := map[string]int{}
	for _, sess := range s.sessions {
		if free(sess) {
			byNetwork[sess.p.network]++
		}
	}
	most, network := 0, ""
	for n, c := range byNetwork {
		if c > most || c == most && n < network {
			most, network = c, n
		}
	}
	crowded := func(sess *session) bool { return sess.p.network == network && free(sess) }
	if most > 0 && (take(nil, func(sess *session) bool { return crowded(sess) && quiet(sess) }) ||
		take(nil, func(sess *session) bool { return free(sess) && quiet(sess) }) ||
		take(nil, crowded)) {
		return ""
	}
	endedTurn := func(sess *session) bool {
		return !held[sess.p.key] && (s.turn == nil || s.turn.p.key != sess.p.key) && sess.p.network != p.network
	}
	if take(nil, endedTurn) {
		return ""
	}
	return "the coordinator holds as many registrations as it takes, none it can forget for yours"
}

// heldSessions are the keys of the registrations that queued a participant:
// each one's own, not every registration of its identity, which one account
// could open by the thousand (audit M12). turnKeeps keeps the turn's. s.mu
// is held.
func (s *Server) heldSessions() map[[32]byte]bool {
	held := make(map[[32]byte]bool, len(s.queue))
	for _, w := range s.queue {
		held[w.p.key] = true
	}
	return held
}

// idlest returns the key of the registration among from (every one, when
// from is nil) which match used longest ago, and whether there is one. s.mu
// is held.
func (s *Server) idlest(from map[[32]byte]bool, match func(*session) bool) ([32]byte, bool) {
	var idlest [32]byte
	var at time.Time
	found := false
	consider := func(k [32]byte, sess *session) {
		if match(sess) && (!found || sess.seen.Before(at)) {
			idlest, at, found = k, sess.seen, true
		}
	}
	if from == nil {
		for k, sess := range s.sessions {
			consider(k, sess)
		}
	} else {
		for k := range from {
			consider(k, s.sessions[k])
		}
	}
	return idlest, found
}

// addSession adds a registration with key k, and forgetSession forgets
// one: each keeps byAddr with the table. s.mu is held.
func (s *Server) addSession(k [32]byte, sess *session) {
	s.sessions[k] = sess
	s.indexSession(k, sess.p.addr)
}

func (s *Server) forgetSession(k [32]byte) {
	if sess, ok := s.sessions[k]; ok {
		delete(s.sessions, k)
		s.unindexSession(k, sess.p.addr)
	}
}

// indexSession and unindexSession add k to, and take it from, byAddr under
// addr. s.mu is held.
func (s *Server) indexSession(k [32]byte, addr string) {
	if s.byAddr[addr] == nil {
		s.byAddr[addr] = map[[32]byte]bool{}
	}
	s.byAddr[addr][k] = true
}

func (s *Server) unindexSession(k [32]byte, addr string) {
	if m := s.byAddr[addr]; m != nil {
		delete(m, k)
		if len(m) == 0 {
			delete(s.byAddr, addr)
		}
	}
}

// refused counts a registration refused for why, from source, for the log
// (logRefusals). s.mu is not held.
func (s *Server) refused(why, source string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.refusals == nil {
		s.refusals = map[string]*refusalCount{}
	}
	r := s.refusals[why]
	if r == nil {
		r = &refusalCount{since: s.cfg.now()}
		s.refusals[why] = r
	}
	r.n++
	r.last = source
}

// logRefusals logs the registrations refused since it last did, a line for
// each reason, with how many, since when, and the last source (audit M12).
// The sweep calls it once a minute. s.mu is held.
func (s *Server) logRefusals() {
	for why, r := range s.refusals {
		s.cfg.Log.Printf("refused %d registrations since %s: %s (the last from %s)", r.n, r.since.UTC().Format(time.TimeOnly), why, r.last)
		delete(s.refusals, why)
	}
}

// refusalCount is how many registrations were refused for one reason since
// they were last logged, from when, and the last one's source.
type refusalCount struct {
	n     int
	since time.Time
	last  string
}

// handleTurn queues the participant, or answers that their turn has come,
// their contribution is in, or the phase is closed.
func (s *Server) handleTurn(w http.ResponseWriter, r *http.Request) {
	p, ok := s.participant(w, r)
	if !ok {
		return
	}
	now := s.cfg.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if i, ok := s.done[p.identity]; ok {
		e := s.entries[i]
		if e.Index == s.completing || e.Index == s.unsynced {
			s.reply(w, Reply{Status: Queued, Poll: s.cfg.Poll.Seconds()})
			return
		}
		if e.Index == s.missed {
			s.reply(w, Reply{Status: MissedCutoff, Index: e.Index, SHA256: e.SHA256})
			return
		}
		s.reply(w, Reply{Status: Done, Index: e.Index, SHA256: e.SHA256, Phase: s.phase, Entry: &e})
		return
	}
	if s.missed != 0 {
		s.reply(w, Reply{Status: Closed, Notice: errMissedCutoff.Error()})
		return
	}
	s.advance(now)
	if !s.stillKnown(w, p) { // after advance, whose sweep may have forgotten it too
		return
	}
	if s.refuseDenied(w, p) {
		return
	}
	if !s.holds(p) {
		switch {
		case s.closed:
			s.reply(w, Reply{Status: Closed, Notice: s.cfg.Notice})
			return
		case s.full(): // audit R-012
			s.reply(w, Reply{Status: Closed, Notice: fmt.Sprintf("this phase has taken the %d contributions it takes", s.cfg.MaxContributions)})
			return
		case s.spent(p) != "": // audit R-012, CER-2
			s.queue = slices.DeleteFunc(s.queue, func(w waiter) bool { return w.p.identity == p.identity })
			s.fail(w, http.StatusForbidden, s.spent(p))
			return
		}
		if !s.queued(p) {
			retry := strconv.Itoa(int(math.Ceil(s.cfg.Poll.Seconds())))
			if s.turnsGiven[p.identity] >= s.cfg.MaxTurns { // audit R-019
				s.fail(w, http.StatusForbidden, fmt.Sprintf(
					"you have been given %d turns without contributing: this phase gives you no more", s.cfg.MaxTurns))
				return
			}
			s.touch(p, now) // waiting for room is asking for a turn too
			switch {
			case !s.room(p.addr):
				w.Header().Set("Retry-After", retry)
				s.fail(w, http.StatusTooManyRequests, fmt.Sprintf(
					"%d participants from your network address are queued already; you will be queued when one of them is done", s.cfg.MaxPerAddress))
				return
			case !s.networkRoom(p.network):
				w.Header().Set("Retry-After", retry)
				s.fail(w, http.StatusTooManyRequests, fmt.Sprintf(
					"%d participants from your network are queued already; you will be queued when one of them is done", s.cfg.MaxPerNetwork))
				return
			case len(s.queue) >= s.cfg.MaxQueue && !s.makeRoom(p.network, now):
				w.Header().Set("Retry-After", retry)
				s.fail(w, http.StatusTooManyRequests, fmt.Sprintf(
					"the queue is full, at %d; you will be queued when there is room", s.cfg.MaxQueue))
				return
			}
		}
		if i := slices.IndexFunc(s.queue, func(q waiter) bool { return q.p.identity == p.identity }); i >= 0 &&
			(s.queue[i].p.addr != p.addr && !s.room(p.addr) ||
				s.queue[i].p.network != p.network && !s.networkRoom(p.network)) {
			// A place held from one address is kept alive from another
			// only if that one, and its network, has room: otherwise one
			// request from each address borrowed parks entries there for
			// good, counted where they were queued (audit L2), and moving
			// entries from one network to another queues a network past
			// MaxPerNetwork.
			s.touch(p, now) // asking, from here, keeps their registration, if not their place
			w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(s.cfg.Poll.Seconds()))))
			s.fail(w, http.StatusTooManyRequests, fmt.Sprintf(
				"your place in the queue is held from the address you were queued from: this one, or its network, has as many queued as it may, so asking from here does not keep it, and it lapses %s after you last asked from there",
				s.cfg.Away))
			return
		}
		s.touch(p, now) // asking keeps it, should the place in the queue be lost
		s.seen(p, now)
		s.advance(now)
	}
	if s.holds(p) {
		s.holderAsked(p, now)
		t := s.turn
		t.seen = now // asking for it shows the holder is there, as a heartbeat does
		// The deadline told is the one that counts: the upload must start by
		// UploadWithin of the download, which comes next.
		s.reply(w, Reply{Status: Go, Index: s.latest.index, SHA256: hex.EncodeToString(s.latest.hash[:]), Deadline: s.uploadBy(t, now)})
		return
	}
	if position, draw := s.place(p, now); position > 0 {
		s.reply(w, Reply{Status: Queued, Position: position, Draw: draw, Wait: float64(position) * s.averageTurn().Seconds(), Poll: s.cfg.Poll.Seconds()})
		return
	}
	panic("unreachable: a participant who asked is neither queued nor holding the turn")
}

// place is where queued participant p stands as turns are drawn (draw):
// position counts those still asking who would come first were turns given
// to the fewest served, then in the order queued, p included: a rough rank
// (a network served fewer turns has its turns before p's, one per turn,
// not one per entry), and the draw decides. draw counts the networks, p's
// among them, the next turn is drawn among when p's network is among them,
// none being served fewer turns; otherwise zero. Both zero when p is not
// queued. s.mu is held.
func (s *Server) place(p participant, now time.Time) (position, draw int) {
	me := slices.IndexFunc(s.queue, func(w waiter) bool { return w.p.identity == p.identity })
	if me < 0 {
		return 0, 0
	}
	mine, networks, behind := s.served(s.queue[me].p), map[string]bool{}, false
	for i, w := range s.queue {
		if now.Sub(w.seen) > s.cfg.Presence || s.spent(w.p) != "" { // as draw passes them over
			continue
		}
		n := s.served(w.p)
		if n < mine || n == mine && i <= me {
			position++
		}
		if n < mine {
			behind = true
		}
		if n == mine && !networks[w.p.network] {
			networks[w.p.network] = true
			draw++
		}
	}
	if behind {
		draw = 0 // networks served fewer turns are drawn first
	}
	return position, draw
}

// handleHeartbeat keeps the turn of a holder whose program is still at it.
// Unlike asking for a turn, it never queues: a heartbeat sent on after the
// turn has passed on, by a program still contributing, is answered 409, as
// its upload will be, and leaves the participant out of the queue until
// they ask.
func (s *Server) handleHeartbeat(w http.ResponseWriter, r *http.Request) {
	p, ok := s.participant(w, r)
	if !ok {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if t := s.holder(w, p); t != nil {
		t.seen = s.cfg.now()
		w.WriteHeader(http.StatusNoContent)
	}
}

// room reports whether one more participant from addr may be queued. s.mu is held.
func (s *Server) room(addr string) bool {
	return s.cfg.NoAddressLimit || s.fromAddress(addr) < s.cfg.MaxPerAddress
}

// makeRoom makes room in a full queue for one from network, when network
// has at least two fewer queued than the network with the most: that
// network's latest entry not asking of late (Presence), or else its latest,
// leaves the queue, and may queue again when there is room. First come,
// first queued, let whoever filled the queue at a phase's opening, from
// MaxQueue/MaxPerNetwork networks, keep everyone else out of the draw,
// taking each place freed before an honest program asked again (audit
// H3): now a full queue holds as many networks as it can. s.mu is held.
func (s *Server) makeRoom(network string, now time.Time) bool {
	counts := map[string]int{}
	for _, w := range s.queue {
		counts[w.p.network]++
	}
	most := 0
	for _, n := range counts {
		most = max(most, n)
	}
	if counts[network]+1 >= most {
		return false
	}
	leaving := -1
	for i := len(s.queue) - 1; i >= 0; i-- {
		if w := s.queue[i]; counts[w.p.network] == most {
			if leaving < 0 || now.Sub(w.seen) > s.cfg.Presence && now.Sub(s.queue[leaving].seen) <= s.cfg.Presence {
				leaving = i
			}
		}
	}
	w := s.queue[leaving]
	s.cfg.Log.Printf("the queue is full: %s (from %s, network %s, %d of it queued) leaves it, for one from a network with fewer",
		w.p.name, w.p.addr, w.p.network, most)
	s.queue = slices.Delete(s.queue, leaving, leaving+1)
	return true
}

// networkRoom reports whether one more participant from network may be
// queued. s.mu is held.
func (s *Server) networkRoom(network string) bool {
	if s.cfg.NoAddressLimit {
		return true
	}
	n := 0
	for _, w := range s.queue {
		if w.p.network == network {
			n++
		}
	}
	return n < s.cfg.MaxPerNetwork
}

// fromAddress counts the participants from addr queued or holding the turn. s.mu is held.
func (s *Server) fromAddress(addr string) int {
	n := 0
	for _, w := range s.queue {
		if w.p.addr == addr {
			n++
		}
	}
	if s.turn != nil && s.turn.p.addr == addr {
		n++
	}
	return n
}

// seen marks p as having asked now, queueing them last if they weren't
// queued. A queued participant asking from another address is counted
// there from now on: handleTurn has checked it has room (audit R-015, L2).
// s.mu is held.
func (s *Server) seen(p participant, now time.Time) {
	for i := range s.queue {
		if s.queue[i].p.identity == p.identity {
			s.queue[i].seen = now
			s.queue[i].p.addr, s.queue[i].p.network, s.queue[i].p.ip = p.addr, p.network, p.ip
			s.queue[i].p.key = p.key // the registration it now keeps alive
			return
		}
	}
	s.queue = append(s.queue, waiter{p: p, seen: now})
	s.cfg.Log.Printf("%s joined the queue, at %d (from %s, network %s)", p.name, len(s.queue), p.addr, p.network)
}

// averageTurn is the mean length of the last few accepted turns. Before this
// coordinator has seen any (after a restart), it is the mean time between the
// transcript's last few contributions, leaving out gaps longer than a turn
// lasts: those held time with no turn under way, such as a night nobody
// asked. Zero before there is a gap to go by. s.mu is held.
func (s *Server) averageTurn() time.Duration {
	times := s.turnTimes
	if len(times) == 0 {
		recent := s.entries[max(len(s.entries)-11, 0):]
		for i := 1; i < len(recent); i++ {
			if gap := recent[i].At.Sub(recent[i-1].At); gap <= s.cfg.Turn {
				times = append(times, gap)
			}
		}
	}
	return mean(times)
}

// mean is the mean of ds; zero when there are none.
func mean(ds []time.Duration) time.Duration {
	if len(ds) == 0 {
		return 0
	}
	var sum time.Duration
	for _, d := range ds {
		sum += d
	}
	return sum / time.Duration(len(ds))
}

// holder returns the turn when p holds it, and otherwise answers 409; from
// a network denied, it answers 403 (refuseDenied). The turn keeps the
// address it was given to (turn.p.addr, audit L1), and takes p's own as
// Deny matches it. s.mu is held.
func (s *Server) holder(w http.ResponseWriter, p participant) *turn {
	s.advance(s.cfg.now())
	switch {
	case !s.stillKnown(w, p): // after advance, whose sweep may have forgotten it too
		return nil
	case s.refuseDenied(w, p):
		return nil
	case !s.holds(p):
		s.fail(w, http.StatusConflict, "it is not your turn")
		return nil
	}
	s.holderAsked(p, s.cfg.now())
	return s.turn
}

// stillKnown answers 401 to p, and reports false, when p's registration was
// forgotten since participant() found it: by another request before s.mu
// was taken again, or by the sweep in advance. One forgotten is neither
// queued nor given the turn. s.mu is held.
func (s *Server) stillKnown(w http.ResponseWriter, p participant) bool {
	if _, ok := s.sessions[p.key]; ok {
		return true
	}
	s.fail(w, http.StatusUnauthorized, "no registration with this token")
	return false
}

// holderAsked records a request the turn's holder p made: it keeps their
// registration alive, and the turn follows the address and the
// registration they asked from (turnKeeps). s.mu is held.
func (s *Server) holderAsked(p participant, now time.Time) {
	s.touch(p, now)
	s.turn.p.ip, s.turn.p.key = p.ip, p.key
}

// refuseDenied answers 403 to p when p asks from a network denied,
// dropping p's place in the queue and ending a turn p holds whose upload
// is not coming in (as Deny does), and reports whether it did. s.mu is
// held.
func (s *Server) refuseDenied(w http.ResponseWriter, p participant) bool {
	if !s.denied(p.ip) {
		return false
	}
	if p.identity != "" {
		s.queue = slices.DeleteFunc(s.queue, func(q waiter) bool { return q.p.identity == p.identity })
		if s.holds(p) && !s.turn.uploading {
			s.endTurn("turn ended: its network is denied")
			s.advance(s.cfg.now())
		}
	}
	s.fail(w, http.StatusForbidden, "this phase takes no part from your network: its organizers have denied it")
	return true
}

// handleState sends the turn holder the latest state.
func (s *Server) handleState(w http.ResponseWriter, r *http.Request) {
	// Only a download counts as one: a HEAD request, which the GET route
	// also takes, sends nothing (audit M11).
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		s.fail(w, http.StatusMethodNotAllowed, "the state is downloaded with GET")
		return
	}
	p, ok := s.participant(w, r)
	if !ok {
		return
	}
	s.mu.Lock()
	t := s.holder(w, p)
	latest := s.latest
	var deadline time.Time
	if t != nil {
		// UploadWithin runs from the first download, which no later one, or
		// one stalled, restarts (audit M11).
		if t.downloaded.IsZero() {
			t.downloaded = s.cfg.now()
		}
		deadline = s.uploadBy(t, s.cfg.now())
	}
	s.mu.Unlock()
	if t == nil {
		return
	}
	w.Header().Set("X-Ceremony-Index", strconv.FormatUint(uint64(latest.index), 10))
	w.Header().Set("X-Ceremony-Sha256", hex.EncodeToString(latest.hash[:]))
	if err := s.sendFile(w, s.path(latest.index), deadline); err != nil {
		s.cfg.Log.Printf("sending %s state %d: %v", p.name, latest.index, err)
	}
}

// handleContribution takes the turn holder's contribution, checks it on top
// of the latest state, and on success makes it the latest. The turn ends
// either way: a participant whose upload fails may ask again, and queues last.
func (s *Server) handleContribution(w http.ResponseWriter, r *http.Request) {
	p, ok := s.participant(w, r)
	if !ok {
		return
	}
	s.mu.Lock()
	t := s.holder(w, p)
	spent := ""
	if t != nil {
		// Both the address, and network, the turn was given to and the
		// ones uploading count (audit L1, CER-2): checked on one and
		// charged to the other, a host with two addresses was never counted.
		spent = cmp.Or(s.spent(p), s.spent(t.p))
	}
	switch {
	case t != nil && t.uploading:
		s.fail(w, http.StatusConflict, "your upload is already coming in")
		t = nil
	case spent != "":
		s.fail(w, http.StatusForbidden, spent)
		s.endTurn("upload refused: its address, or its network, has made its contributions")
		s.advance(s.cfg.now())
		t = nil
	}
	if t != nil {
		t.uploading = true
	}
	prev := s.latest
	s.mu.Unlock()
	if t == nil {
		return
	}
	accepted := false
	defer func() {
		if !accepted {
			s.mu.Lock()
			if s.turn == t {
				s.endTurn("upload made no contribution")
			}
			s.advance(s.cfg.now())
			s.mu.Unlock()
		}
	}()

	tmp, hash, err := s.receive(w, r, t.deadline, prev.size)
	// The upload took as long as it took; its check, about a minute at 2^18
	// and longer for a large Phase 2, gets time of its own, which no write
	// deadline cuts short, and the answer then its own (audit L8).
	answerWithin(w, CheckTime)
	if err != nil {
		s.cfg.Log.Printf("%s's upload failed: %v", p.name, err)
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			s.fail(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("a contribution is at most %d bytes", tooLarge.Limit))
		} else {
			// What failed, and where, is for the coordinator's log (audit R-040).
			s.fail(w, http.StatusBadRequest, "upload failed: it did not arrive whole by your turn's deadline, or could not be stored")
		}
		return
	}
	defer func() {
		// Gone already when the rename below made it a state.
		if err := os.Remove(tmp); err != nil && !errors.Is(err, os.ErrNotExist) {
			s.cfg.Log.Printf("removing %s: %v", tmp, err)
		}
	}()
	checking := time.Now()
	err = s.cfg.check(s.path(prev.index), tmp)
	checked := time.Since(checking)
	answerWithin(w, time.Minute)
	if err != nil {
		// The reason holds what the upload holds, such as its circuits'
		// names: quoted in the log (audit R-042), and told to the uploader
		// without the coordinator's file names (audit R-040).
		s.cfg.Log.Printf("%s's contribution was refused: %q", p.name, err.Error())
		s.fail(w, http.StatusUnprocessableEntity, "contribution refused: "+refusal(err, tmp, s.path(prev.index)))
		return
	}

	s.writer.Lock()
	defer s.writer.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.cfg.now()
	switch {
	case s.lock == nil: // Released: another coordinator may have the directory now
		s.fail(w, http.StatusServiceUnavailable, "the coordinator is stopping; your contribution was not saved")
		return
	case s.turn != t || s.latest != prev:
		// Nothing ends a turn whose upload is coming in; were one to, its
		// contribution would no longer be on top of the latest, or would
		// take another's turn with it.
		s.cfg.Log.Printf("%s's upload refused: the turn, or the latest state, changed while it came in", p.name)
		s.fail(w, http.StatusConflict, "your turn ended before your contribution was in")
		return
	case s.denied(p.ip): // denied while it came in (Deny)
		s.endTurn("upload refused: its network is denied")
		s.fail(w, http.StatusForbidden, "this phase takes no part from your network: its organizers have denied it")
		return
	}
	e, err := s.add(tmp, hash, prev, transcript.Entry{Participant: p.name, Identity: string(p.identity)})
	switch {
	case errors.Is(err, errLate):
		// Checked, or saved, too near the beacon round: committed, it would
		// leave the phase unsealable, or its head unannounced before the
		// round (the remediation review, §3; the second review, 4).
		s.late++
		s.cfg.Log.Printf("%s's contribution refused: %v", p.name, err)
		s.endTurn("upload refused: too near the beacon round")
		s.fail(w, http.StatusUnprocessableEntity, "contribution refused: it was checked, or saved, too near the phase's beacon round to be "+
			"added, and is in no transcript: publish nothing")
		return
	case errors.Is(err, errMissedCutoff):
		accepted = true
		s.turn = nil
		s.cfg.Log.Printf("Contribution %d, sha256 %s: %v", e.Index, e.SHA256, err)
		s.reply(w, Reply{Status: MissedCutoff, Index: e.Index, SHA256: e.SHA256})
		return
	case errors.Is(err, errFinal):
		s.cfg.Log.Printf("%s's contribution refused: %v", p.name, err)
		s.fail(w, http.StatusServiceUnavailable, "the coordinator is stopping; your contribution was not saved")
		return
	case errors.Is(err, errUncertain):
		// Recovery resolves the index before another contribution can use it.
		accepted = true
		s.turn = nil
		s.cfg.Log.Printf("WARNING: publication of state %d by %s, sha256 %s, could not be confirmed: %v. No acceptance returned. Check the filesystem and restart for recovery. Do not announce or seal an unresolved phase.", e.Index, p.name, e.SHA256, err)
		s.reply(w, Reply{Status: Unconfirmed, Index: e.Index, SHA256: e.SHA256})
		return
	case err != nil:
		s.cfg.Log.Printf("saving %s's contribution: %v", p.name, err)
		s.fail(w, http.StatusInternalServerError, "the coordinator could not save your contribution")
		return
	}
	accepted = true
	// Accepted contributions' checks only: a refused upload often fails in a
	// moment, and would make the next honest participant's estimate short.
	s.checkTimes = append(s.checkTimes, checked)
	if len(s.checkTimes) > 10 {
		s.checkTimes = s.checkTimes[1:]
	}
	s.contributedFrom[t.p.addr]++
	if p.addr != t.p.addr {
		s.contributedFrom[p.addr]++
	}
	s.contributedFromNetwork[t.p.network]++
	if p.network != t.p.network {
		s.contributedFromNetwork[p.network]++
	}
	s.watchContributions(t.p.network, p.network)
	s.turnTimes = append(s.turnTimes, now.Sub(t.started))
	if len(s.turnTimes) > 10 {
		s.turnTimes = s.turnTimes[1:]
	}
	s.turn = nil
	s.cfg.Log.Printf("%s's contribution is state %d, sha256 %s (from %s)", p.name, e.Index, e.SHA256, p.addr)
	s.advance(now)
	s.reply(w, Reply{Status: Done, Index: e.Index, SHA256: e.SHA256, Phase: s.phase, Entry: &e})
}

// receive writes the request body to a new file in the incoming directory,
// by deadline and no larger than a state of prevSize may grow in one
// contribution, and returns the file and its sha256.
func (s *Server) receive(w http.ResponseWriter, r *http.Request, deadline time.Time, prevSize int64) (string, [32]byte, error) {
	rc := http.NewResponseController(w)
	wallDeadline := s.wall(deadline)
	if err := rc.SetReadDeadline(wallDeadline); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return "", [32]byte{}, err
	}
	// Over HTTP/2, the server's WriteTimeout runs on a stream that is only
	// reading, and reset every upload slower than it (audit L8). The write
	// deadline comes replyTime after the read one, so an upload cut short
	// is answered, and one that came in whole goes on to its check.
	if err := rc.SetWriteDeadline(wallDeadline.Add(replyTime)); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return "", [32]byte{}, err
	}
	// A contribution is the size of the state it builds on, but for the
	// challenge each gnark state gains in its first one: 32 bytes per circuit.
	body := http.MaxBytesReader(w, r.Body, prevSize+1<<16)
	f, err := durable.CreatePublic(filepath.Join(s.cfg.Dir, "incoming"), "upload-")
	if err != nil {
		return "", [32]byte{}, err
	}
	h := sha256.New()
	_, err = io.Copy(io.MultiWriter(f, h), body)
	if closes := s.cfg.CloseAt; err == nil && !closes.IsZero() && !s.cfg.now().Before(closes) {
		err = os.ErrDeadlineExceeded
	}
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return "", [32]byte{}, errors.Join(err, os.Remove(f.Name()))
	}
	var digest [32]byte
	copy(digest[:], h.Sum(nil))
	return f.Name(), digest, nil
}

// Append adds the contribution in, made by hand on top of the phase's
// latest state, as its next state, under name: the rescue for a
// contributor lined up who got no turn (ADR 0008), while no coordinator
// serves the directory, whose lock New holds. It checks in as an upload is
// checked, and commits it as one (add), state and then entry; in itself is left
// as it is. Its entry's identity is hand:<the first 16 hex digits of its
// sha256>.
func (s *Server) Append(in, name string) (transcript.Entry, error) {
	name, err := cleanName(name)
	if err != nil {
		return transcript.Entry{}, fmt.Errorf("the contributor's name: %w", err)
	}
	s.writer.Lock()
	defer s.writer.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.lock == nil:
		return transcript.Entry{}, errors.New("the coordinator has released the directory")
	case s.serving:
		return transcript.Entry{}, errors.New("the coordinator is serving the phase: stop it first")
	case s.missed != 0:
		return transcript.Entry{}, errMissedCutoff
	case s.unsynced != 0:
		return transcript.Entry{}, fmt.Errorf("publication of state %d is unresolved: add nothing on top of it until the coordinator is "+
			"started again", s.unsynced)
	}
	// Late already, refused before a copy and a check that can take
	// minutes; looked at again after the check.
	if err := s.sealable(s.cfg.now()); err != nil {
		s.late++
		return transcript.Entry{}, fmt.Errorf("%w: %v: add nothing more to this phase", errLate, err)
	}
	if closes := s.cfg.CloseAt; !closes.IsZero() && (s.closed || !s.cfg.now().Before(closes)) {
		return transcript.Entry{}, errors.New("the submission deadline has passed")
	}
	prev := s.latest
	tmp, hash, err := copyIn(in, filepath.Join(s.cfg.Dir, "incoming"))
	if err != nil {
		return transcript.Entry{}, err
	}
	defer func() {
		// Gone already when commit made it a state.
		if err := os.Remove(tmp); err != nil && !errors.Is(err, os.ErrNotExist) {
			s.cfg.Log.Printf("removing %s: %v", tmp, err)
		}
	}()
	if closes := s.cfg.CloseAt; !closes.IsZero() && !s.cfg.now().Before(closes) {
		return transcript.Entry{}, errors.New("the submission deadline passed while reading the contribution")
	}
	if err := s.cfg.check(s.path(prev.index), tmp); err != nil {
		return transcript.Entry{}, fmt.Errorf("%s is no contribution on top of state %d, the latest: %w", in, prev.index, err)
	}
	// Committed with less than AnnounceMargin left before the phase's beacon
	// round, it would leave the phase unsealable, or its head unannounced
	// before the round (the seal takes only a round out after the last
	// contribution; audit L12): looked at by add after the check, which can
	// take minutes, as an upload's commit is, and after the state is saved.
	sum := hex.EncodeToString(hash[:])
	e, err := s.add(tmp, hash, prev, transcript.Entry{Participant: name, Identity: "hand:" + sum[:16]})
	switch {
	case errors.Is(err, errLate):
		s.late++
		return transcript.Entry{}, fmt.Errorf("%w: add nothing more to this phase", err)
	case errors.Is(err, errMissedCutoff):
		return transcript.Entry{}, fmt.Errorf("state %d, sha256 %s: %w", e.Index, e.SHA256, err)
	case errors.Is(err, errUncertain):
		return transcript.Entry{}, fmt.Errorf("%w: it is state %d, sha256 %s, and no acceptance is printed for it, so its contributor "+
			"publishes that sha256 as their receipt. Announce nothing: check the filesystem (remount it), then start the coordinator "+
			"again for recovery. A scheduled publication whose timely completion cannot be confirmed disqualifies the phase", err, e.Index, e.SHA256)
	case err != nil:
		return transcript.Entry{}, err
	}
	s.cfg.Log.Printf("%s's contribution, added by hand, is state %d, sha256 %s", name, e.Index, e.SHA256)
	return e, nil
}

// copyIn copies the file at path to a new file in dir, synced, and returns
// the new file and its sha256.
func copyIn(path, dir string) (string, [32]byte, error) {
	src, err := os.Open(path)
	if err != nil {
		return "", [32]byte{}, err
	}
	defer src.Close()
	f, err := durable.CreatePublic(dir, "by-hand-")
	if err != nil {
		return "", [32]byte{}, err
	}
	h := sha256.New()
	_, err = io.Copy(io.MultiWriter(f, h), src)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return "", [32]byte{}, errors.Join(err, os.Remove(f.Name()))
	}
	var digest [32]byte
	copy(digest[:], h.Sum(nil))
	return f.Name(), digest, nil
}

// checkSigned checks that t, the phase so far, is signed as s signs
// (Config.SignKey): every entry with its key and one round, or, when it
// signs nothing, none. It sets the round s signs with: DrandRound, or that
// of the phase's signed contributions, or that of its closed marker.
func (s *Server) checkSigned(t transcript.Transcript) error {
	if s.cfg.SignKey == nil {
		for _, e := range t.Contributions {
			if e.Sig != "" {
				return fmt.Errorf("coordinator: contribution %d is signed: a phase is signed from its first contribution on, so give the key it signs with", e.Index)
			}
		}
		return nil
	}
	for _, e := range t.Contributions {
		if e.Sig == "" {
			return fmt.Errorf("coordinator: contribution %d is not signed: a phase is signed from its first contribution or not at all", e.Index)
		}
	}
	_, closed, err := ClosedWith(s.cfg.Dir)
	if err != nil {
		return err
	}
	round := s.cfg.DrandRound
	if round == 0 && len(t.Contributions) > 0 {
		round = t.Contributions[0].Round
	}
	if closed != 0 && round != 0 && closed != round {
		return fmt.Errorf("coordinator: the phase closed with drand round %d (%s), and its contributions are signed for %d: one run of a phase has one round", closed, ClosedFile, round)
	}
	if round = cmp.Or(round, closed); round == 0 {
		return errors.New("coordinator: signing takes the phase's drand round, which each signature names, telling this run of the phase from any other: " +
			"coordinate takes it as -drand; append signs with the round of the phase's contributions, or of its closed marker, so it adds none to a phase " +
			"that has neither")
	}
	for _, e := range t.Contributions {
		if e.Round != round {
			return fmt.Errorf("coordinator: contribution %d is signed for drand round %d, not %d: one run of a phase has one round", e.Index, e.Round, round)
		}
		if err := e.CheckSig(s.cfg.SignKey.Public().(ed25519.PublicKey), s.phase); err != nil {
			return fmt.Errorf("coordinator: %w, the one given", err)
		}
	}
	s.signRound = round
	return nil
}

// sealable says whether a contribution committed at now could be sealed
// with the phase's beacon round, its head announced before the round is
// out: AnnounceMargin left before it (the remediation review, §3). Any
// contribution is, for a phase with no round. Once past that cut-off, the
// phase stays past it (cutAt), whatever the clock says after: set back, it
// would open to contributions a phase whose head may have been printed as
// final (the second review, 2). s.mu is held.
func (s *Server) sealable(now time.Time) error {
	if s.round == 0 {
		return nil
	}
	out, err := drand.Time(s.round)
	if err != nil {
		return err
	}
	if s.cutAt.IsZero() && !now.Add(AnnounceMargin).Before(out) {
		s.cutAt = now
	}
	if !s.cutAt.IsZero() {
		return fmt.Errorf("the phase's beacon is drand round %d, out at %s: past its cut-off, %s before it (reached at %s), a contribution "+
			"added now could not be sealed with it, its head announced before it", s.round, out.UTC().Format(time.RFC3339), AnnounceMargin,
			s.cutAt.UTC().Format(time.RFC3339))
	}
	return nil
}

// CutOff reports whether a turn is under way past the phase's cut-off,
// less than AnnounceMargin before its beacon round (sealable): its
// contribution can no longer be added, nor any after it, so the transcript
// is final. Read under the lock a commit holds, a turn whose contribution
// was committed is over. False for a phase with no round, or no turn.
func (s *Server) CutOff() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.cfg.now()
	s.advance(now)
	return s.turn != nil && s.sealable(now) != nil
}

// Freeze makes the phase's transcript final in this run: nothing more is
// committed to it, by an upload or by Append, a check under way refused
// as it ends. It returns the head and the number of contributions, read
// under the lock each commit holds, so none lands after they are read:
// what coordinate prints as the head to announce (the second review, 2).
func (s *Server) Freeze() (head string, contributions int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.final = true
	return hex.EncodeToString(s.latest.hash[:]), len(s.entries)
}

// entryTime is the time an entry is stamped with: now, or the entry
// before's, should the clock have gone back (corrected after a reboot, or
// the phase moved to another host). The times stay in order, as a seal
// holds them to be, which a signature makes it too late to mend after
// (audit L12). s.mu is held.
func (s *Server) entryTime(now time.Time) time.Time {
	if n := len(s.entries); n > 0 && now.Before(s.entries[n-1].At) {
		s.cfg.Log.Printf("WARNING: the clock reads %s, before contribution %d's time, %s: it went back; the next is stamped with that time, "+
			"and the beacon round's cut-off reads the clock as it is: set it right", now.UTC().Format(time.RFC3339Nano), n,
			s.entries[n-1].At.UTC().Format(time.RFC3339Nano))
		return s.entries[n-1].At.UTC()
	}
	return now.UTC()
}

// Unsynced returns the state whose publication or journal cleanup failed.
// It is zero on a healthy run.
func (s *Server) Unsynced() uint32 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.unsynced
}

// Round is the phase's beacon round (Config.DrandRound, its closed marker's,
// or its signed entries'); zero when it has none.
func (s *Server) Round() uint64 { return s.round }

// Late counts the contributions refused as checked too near the phase's
// beacon round (sealable).
func (s *Server) Late() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.late
}

// SignRound is the drand round s signs with (Config.SignKey); zero when it
// signs nothing.
func (s *Server) SignRound() uint64 { return s.signRound }

// sign signs e, when s signs (Config.SignKey): its round, then its
// signature.
func (s *Server) sign(e transcript.Entry) transcript.Entry {
	if s.cfg.SignKey == nil {
		return e
	}
	e.Round = s.signRound
	return transcript.Sign(s.cfg.SignKey, s.phase, e)
}

// add saves the state, saves a recoverable decision, then publishes its
// signed entry. Once the decision is written, its index can never be
// reused. A scheduled publication may clear the decision only after its
// public name is durable and the clock is still before the cutoff.
// The caller holds writer and mu; readers may observe the committed head
// while the journal removal is made durable.
func (s *Server) add(tmp string, hash [32]byte, prev state, e transcript.Entry) (transcript.Entry, error) {
	now := s.cfg.now()
	if err := s.sealable(now); err != nil {
		return transcript.Entry{}, fmt.Errorf("%w: %v", errLate, err)
	}
	switch {
	case s.final:
		return transcript.Entry{}, errFinal
	case s.unsynced != 0:
		return transcript.Entry{}, fmt.Errorf("publication of state %d is unresolved: nothing is added on top of it until the coordinator is "+
			"started again", s.unsynced)
	}
	e.Index, e.SHA256, e.Prev, e.At = prev.index+1, hex.EncodeToString(hash[:]), hex.EncodeToString(prev.hash[:]), s.entryTime(now)
	e = s.sign(e)
	record, err := entryBytes(e)
	if err != nil {
		return transcript.Entry{}, err
	}
	path := s.path(e.Index)
	if err := os.Rename(tmp, path); err != nil {
		return transcript.Entry{}, err
	}
	if err := s.cfg.syncDir(s.cfg.Dir); err != nil {
		s.cfg.Log.Printf("WARNING: the phase's directory could not be synced (%v): check the filesystem (the kernel's log; remount it) "+
			"before more contributions come in", err)
		return transcript.Entry{}, s.setAside(e.Index, fmt.Errorf("syncing its state: %w", err))
	}
	// Saved, but storage slow to sync can have taken it past the cut-off:
	// not added then, as were it checked so late (the second review, 4).
	if err := s.sealable(s.cfg.now()); err != nil {
		return transcript.Entry{}, s.setAside(e.Index, fmt.Errorf("%w: its state was saved only then: %v", errLate, err))
	}
	// Even a failed sync of the private decision may have left it in place.
	// Freeze on every error from here; only recovery may resolve this index.
	if err := s.saveDecision(e, record); err != nil {
		s.unsynced = e.Index
		return e, fmt.Errorf("%w: saving the publication decision: %v", errUncertain, err)
	}
	if err := s.publishFile(path+".json", record, durable.CreatePublic); err != nil {
		s.unsynced = e.Index
		return e, fmt.Errorf("%w: %v", errUncertain, err)
	}
	size := prev.size
	if fi, err := os.Stat(path); err == nil {
		size = fi.Size()
	}
	s.done[identity(e.Identity)] = len(s.entries)
	s.entries = append(s.entries, e)
	s.transcriptJSON = nil
	s.latest = state{index: e.Index, hash: hash, size: size}
	if cutoffErr := s.sealable(s.cfg.now()); cutoffErr != nil {
		s.missed = e.Index
		s.final = true
		return e, fmt.Errorf("%w: %v", errMissedCutoff, cutoffErr)
	}
	// The head can now be announced. Clearing the marker is housekeeping:
	// never hold up Freeze, status or transcript readers on this I/O.
	// Wait for its deletion to be durable before an HTTP reply or poll
	// may say Done, so a subsequent crash cannot resurrect this marker.
	s.completing = e.Index
	s.mu.Unlock()
	if strings.HasPrefix(e.Identity, "hand:") {
		s.cfg.Log.Printf("By-hand state %d is durably published, head sha256 %s. Check the planned contributors. For a scheduled phase, only a head independently announced before the beacon is eligible.", e.Index, e.SHA256)
	}
	err = os.Remove(pendingPath(s.cfg.Dir))
	if err == nil {
		err = s.cfg.syncDir(s.cfg.Dir)
	}
	s.mu.Lock()
	s.completing = 0
	if err != nil {
		s.unsynced = e.Index
		return e, fmt.Errorf("%w: clearing the publication decision: %v", errUncertain, err)
	}
	return e, nil
}

// errLate is add's error for a contribution not added as too near the
// phase's beacon round (sealable): before anything was put in place, or
// once its state was saved, which is then kept aside (UncommittedDir).
var errLate = errors.New("too near the phase's beacon round to be added")

// errFinal is add's error once the phase's transcript is final in this run
// (Freeze).
var errFinal = errors.New("the phase's transcript is final in this run: its head was printed")

// UncommittedDir, in a phase's directory, keeps the states put in place
// that no entry followed (add): saved past the cut-off, their directory not
// synced, or the coordinator stopped while saving them; and a signed entry
// a coordinator from before left with no state. None is in any transcript:
// each is kept for the operator to look at.
const UncommittedDir = "uncommitted"

// publishFile stages a complete file under incoming, then makes its final
// name in the phase directory durable. The journal is private and a public
// entry readable by all (create).
func (s *Server) publishFile(path string, data []byte, create func(string, string) (*os.File, error)) error {
	f, err := create(filepath.Join(s.cfg.Dir, "incoming"), "entry-")
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		return errors.Join(err, os.Remove(f.Name()))
	}
	return s.cfg.syncDir(s.cfg.Dir)
}

// MissedPublication is the index whose timely publication could not be
// established. A nonzero value disqualifies the phase from sealing.
func (s *Server) MissedPublication() uint32 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.missed
}

var errMissedCutoff = errors.New("publication was not confirmed before the beacon cutoff: do not announce or seal this phase. Run it again from a new start with a new round")

// setAside moves state i, put in place by add but not added, why, into
// UncommittedDir, and returns why, saying so. Left in place, it has no
// entry, so no reader takes it, and New sets it aside. s.mu is held.
func (s *Server) setAside(i uint32, why error) error {
	to, err := moveAside(s.cfg.Dir, s.path(i))
	switch {
	case to == "":
		s.cfg.Log.Printf("WARNING: state %d was put in place but not added (%v), and could not be set aside: %v; with no entry, it is in "+
			"no transcript, and the coordinator started next sets it aside", i, why, err)
		return why
	case err != nil:
		s.cfg.Log.Printf("WARNING: state %d was put in place but not added (%v): kept aside as %s, in no transcript, but %v", i, why, to, err)
	default:
		s.cfg.Log.Printf("WARNING: state %d was put in place but not added (%v): kept aside as %s, in no transcript", i, why, to)
	}
	return fmt.Errorf("%w; the state is kept aside, in no transcript", why)
}

// moveAside moves the file at path, in the phase directory dir, into its
// UncommittedDir, the coordinator's alone (an entry an older coordinator
// left there is signed), under a name of its own, and syncs both
// directories. It returns where the file went, "" when it did not move.
func moveAside(dir, path string) (string, error) {
	aside := filepath.Join(dir, UncommittedDir)
	if err := os.MkdirAll(aside, 0o700); err != nil {
		return "", err
	}
	to := filepath.Join(aside, filepath.Base(path)+"."+time.Now().UTC().Format("20060102T150405.000000000Z"))
	if err := os.Rename(path, to); err != nil {
		return "", err
	}
	if err := errors.Join(durable.SyncDir(aside), durable.SyncDir(dir)); err != nil {
		return to, fmt.Errorf("its directories could not be synced: %w", err)
	}
	return to, nil
}

// errUncertain holds the phase for recovery following a publication or
// housekeeping failure. No Done response can be returned for that entry.
var errUncertain = errors.New("the coordinator could not confirm completion of the publication")

// refusal is what an uploader is told of why their contribution was refused:
// ceremony's reason, without the coordinator's file names, and not too long
// to show (audit R-040).
func refusal(err error, paths ...string) string {
	msg := err.Error()
	for _, p := range paths {
		msg = strings.ReplaceAll(msg, p+": ", "")
		msg = strings.ReplaceAll(msg, p, "the file")
	}
	if r := []rune(msg); len(r) > 300 {
		msg = string(r[:300]) + "…"
	}
	return msg
}

// CheckTime is how long an upload's check may take before its answer is
// written: room for the largest Phase 2. The participant's program waits
// for the upload's answer that long, and a minute more.
const CheckTime = 15 * time.Minute

// wall is t, a time on the coordinator's clock (Config.now), as a time on
// the wall clock, which a connection's deadlines are set on: as long from
// time.Now as t is from the coordinator's now. With the default clock it is
// t; with another (a test's, set to a fixed date) a deadline still leaves
// the time the turn allows, rather than having passed, or never coming.
func (s *Server) wall(t time.Time) time.Time {
	return time.Now().Add(t.Sub(s.cfg.now()))
}

// answerWithin gives an answer d to be written from now, whatever the
// server's WriteTimeout: within (replyTime) for most, an upload's check
// its own (CheckTime), then its answer.
func answerWithin(w http.ResponseWriter, d time.Duration) {
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(d)) // not supported: no deadline to move
}

// Phase1 is what a Phase 2's SRS says it was sealed from (Status.Phase1).
type Phase1 struct {
	Head          string    `json:"head"`
	Contributions uint32    `json:"contributions"`
	DrandRound    uint64    `json:"drand_round,omitzero"` // 0: a rehearsal's beacon, not from drand
	CloseAt       time.Time `json:"close_at,omitzero"`
}

// Import is the powers of tau a Phase 2's SRS says it was imported from
// (Status.Import), and whether the SRS is Hermez's import, the one pinned:
// that it says so, and is that import's bytes.
type Import struct {
	SHA256        string `json:"ptau_sha256"`
	BLAKE2b       string `json:"ptau_blake2b"`
	Contributions uint32 `json:"contributions"`
	Hermez        bool   `json:"hermez,omitzero"`
}

// handleStatus answers with the phase at a glance.
func (s *Server) handleStatus(w http.ResponseWriter, _ *http.Request) {
	s.reply(w, s.status())
}

// status is the phase at a glance.
func (s *Server) status() Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.advance(s.cfg.now())
	st := Status{
		Phase:         s.start.Kind.String(),
		Ceremony:      s.start.Ceremony,
		Domain:        s.start.N,
		Circuits:      s.start.Circuits,
		Protocols:     s.cfg.Protocols,
		Auth:          s.cfg.Auth,
		Contributions: len(s.entries),
		Latest:        hex.EncodeToString(s.latest.hash[:]),
		Queue:         len(s.queue),
		AverageTurn:   s.averageTurn().Seconds(),
		AverageCheck:  mean(s.checkTimes).Seconds(),
		Wasted:        s.wasted,
		Closed:        s.closed || s.full() || s.missed != 0,
		CloseAt:       s.cfg.CloseAt,
		Notice:        s.cfg.Notice,
		ReleaseURL:    s.cfg.ReleaseURL,
		Paused:        s.unsynced != 0,
		Version:       Version(),
		SignKey:       s.signKey(),
		DrandRound:    s.signRound,
	}
	if s.missed != 0 {
		st.Notice = errMissedCutoff.Error()
	}
	if s.start.Kind == ceremony.KindPhase2 {
		st.SRS = hex.EncodeToString(s.start.SRS[:])
		for _, h := range s.start.R1CS {
			st.R1CS = append(st.R1CS, hex.EncodeToString(h[:]))
		}
		if p := s.cfg.Origin.Phase1; p != nil {
			st.Phase1 = &Phase1{Head: hex.EncodeToString(p.Head[:]), Contributions: p.Contributions, DrandRound: p.Beacon.DrandRound, CloseAt: p.Beacon.CloseAt}
		}
		if i := s.cfg.Origin.Import; i != nil {
			st.Import = &Import{SHA256: hex.EncodeToString(i.SHA256[:]), BLAKE2b: hex.EncodeToString(i.BLAKE2b[:]), Contributions: i.Contributions, Hermez: *i == ceremony.Hermez() && s.start.SRS == ceremony.HermezSRS()}
		}
	}
	if s.turn != nil {
		st.Contributing = s.turn.p.name
	}
	return st
}

// handleTranscript answers with every accepted contribution: the same
// bytes for every request until the next is accepted. Encoded afresh each
// time, each request held a copy of its own, and a stream whose reader
// never opens its window held it until the answer's deadline: many such
// streams ran the coordinator out of memory (audit M14).
func (s *Server) handleTranscript(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	if s.transcriptJSON == nil {
		t := transcript.Transcript{Start: hex.EncodeToString(s.start.Hash[:]), Contributions: s.entries}
		if t.Contributions == nil {
			t.Contributions = []transcript.Entry{}
		}
		data, err := json.Marshal(t)
		if err != nil {
			s.mu.Unlock()
			s.cfg.Log.Printf("encoding the transcript: %v", err)
			s.fail(w, http.StatusInternalServerError, "the transcript is unavailable")
			return
		}
		s.transcriptJSON = append(data, '\n')
	}
	data := s.transcriptJSON
	s.mu.Unlock()
	answerWithin(w, transcriptTime)
	w.Header().Set("Content-Type", "application/json")
	if _, err := w.Write(data); err != nil {
		s.cfg.Log.Printf("writing the transcript: %v", err)
	}
}

// replyTime and transcriptTime are how long an answer has to be written
// (answerWithin): a reader stalled longer holds a stream for nothing
// (audit M14). A state's download keeps a pace (sendFile) instead.
var (
	replyTime      = 30 * time.Second // a var for tests, which shorten it
	transcriptTime = 2 * time.Minute
)

// publicDownloads bounds the public downloads of states (GET /v1/states/{i})
// at once, from everywhere; a network address has one at a time (audit R-010).
const publicDownloads = 16

// A public download sends a state sendChunk at a time, each within
// sendChunkTime: a reader slower than about 34 KiB/s loses the download, and
// one at a fair pace takes as long as the state needs. A flat deadline let
// one slow reader hold a download slot for 30 minutes (audit R-010).
const (
	sendChunk     = 1 << 20
	sendChunkTime = 30 * time.Second
)

// handleStates sends state i's file, a few downloads at a time and one per
// network address.
func (s *Server) handleStates(w http.ResponseWriter, r *http.Request) {
	i, err := strconv.ParseUint(r.PathValue("index"), 10, 32)
	addr := s.address(r)
	s.mu.Lock()
	latest := s.latest.index
	found := err == nil && i <= uint64(latest)
	busy := s.downloading[addr] || len(s.downloading) >= publicDownloads
	if found && !busy {
		s.downloading[addr] = true
	}
	s.mu.Unlock()
	switch {
	case !found:
		s.fail(w, http.StatusNotFound, fmt.Sprintf("states run from 0 to %d", latest))
		return
	case busy:
		w.Header().Set("Retry-After", "30")
		s.fail(w, http.StatusServiceUnavailable, "too many downloads at once, or one from your network address already; try again shortly")
		return
	}
	defer func() {
		s.mu.Lock()
		delete(s.downloading, addr)
		s.mu.Unlock()
	}()
	if err := s.sendFile(w, s.path(uint32(i)), time.Time{}); err != nil {
		s.cfg.Log.Printf("sending state %d: %v", i, err)
	}
}

// sendFile writes the file at path as the response body: all of it by
// deadline, or with none, each sendChunk within sendChunkTime.
func (s *Server) sendFile(w http.ResponseWriter, path string, deadline time.Time) error {
	f, err := os.Open(path)
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "state unavailable")
		return err
	}
	defer f.Close()
	if fi, err := f.Stat(); err == nil {
		w.Header().Set("Content-Length", strconv.FormatInt(fi.Size(), 10))
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	rc := http.NewResponseController(w)
	within := func(t time.Time) error {
		if err := rc.SetWriteDeadline(t); err != nil && !errors.Is(err, http.ErrNotSupported) {
			return err
		}
		return nil
	}
	if !deadline.IsZero() {
		if err := within(s.wall(deadline)); err != nil {
			return err
		}
		_, err = io.Copy(w, f)
		return err
	}
	buf := make([]byte, sendChunk)
	for {
		n, rerr := io.ReadFull(f, buf)
		if n > 0 {
			if err := within(time.Now().Add(sendChunkTime)); err != nil {
				return err
			}
			if _, err := w.Write(buf[:n]); err != nil {
				return err
			}
		}
		switch rerr {
		case nil:
		case io.EOF, io.ErrUnexpectedEOF:
			return nil
		default:
			return rerr
		}
	}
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

// randomToken returns 160 random bits, base32.
func randomToken() string {
	b := make([]byte, 20)
	if _, err := rand.Read(b); err != nil {
		panic(err) // crypto/rand does not fail on supported systems
	}
	return strings.ToLower(base32.StdEncoding.EncodeToString(b))
}

// reply answers with v as JSON.
func (s *Server) reply(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(v); err != nil {
		s.cfg.Log.Printf("writing a reply: %v", err) // the coordinator's log, as all else (audit R-044)
	}
}

// fail answers with an error status and {"error": msg}. msg is for whoever
// asked: what went wrong on the coordinator's side stays in its log (audit R-040).
func (s *Server) fail(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	if err := json.NewEncoder(w).Encode(map[string]string{"error": msg}); err != nil {
		s.cfg.Log.Printf("writing an error: %v", err)
	}
}
