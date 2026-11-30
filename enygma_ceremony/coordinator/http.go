package coordinator

import (
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"time"

	"enygma_ceremony/ceremony"
	"enygma_ceremony/transcript"
)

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

// Phase1 is what a Phase 2's SRS says it was sealed from (Status.Phase1).
type Phase1 struct {
	Head          string    `json:"head"`
	Contributions uint32    `json:"contributions"`
	DrandRound    uint64    `json:"drand_round,omitzero"` // 0: a rehearsal's beacon, not from drand
	CloseAt       time.Time `json:"close_at,omitzero"`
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

// answerWithin gives an answer d to be written from now, whatever the
// server's WriteTimeout: within (replyTime) for most, an upload's check
// its own (CheckTime), then its answer.
func answerWithin(w http.ResponseWriter, d time.Duration) {
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(d)) // not supported: no deadline to move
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
		if p := s.cfg.Phase1; p != nil {
			st.Phase1 = &Phase1{Head: hex.EncodeToString(p.Head[:]), Contributions: p.Contributions, DrandRound: p.Beacon.DrandRound, CloseAt: p.Beacon.CloseAt}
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
		if err := within(deadline); err != nil {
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
