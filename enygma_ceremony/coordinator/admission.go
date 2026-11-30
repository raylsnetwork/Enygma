package coordinator

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// registrationsPerHour bounds the registrations one network address makes
// in an hour, so an open phase's sessions cannot be made without end.
const registrationsPerHour = 100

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
		name := "anonymous"
		if strings.TrimSpace(reg.Name) != "" {
			var err error
			if name, err = cleanName(reg.Name); err != nil {
				s.fail(w, http.StatusBadRequest, err.Error())
				return
			}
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
	s.reply(w, Session{Token: string(token), Participant: p.name})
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

// randomToken returns 160 random bits, base32.
func randomToken() string {
	b := make([]byte, 20)
	if _, err := rand.Read(b); err != nil {
		panic(err) // crypto/rand does not fail on supported systems
	}
	return strings.ToLower(base32.StdEncoding.EncodeToString(b))
}
