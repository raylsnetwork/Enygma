package coordinator

import (
	"encoding/hex"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strconv"
	"time"

	"enygma_ceremony/internal/durable"
)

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

// advance closes the phase at its time, ends a turn past its time, drops
// queued participants away too long, forgets unused registrations, and hands
// a free turn to the queued participant still asking that draw picks. s.mu
// is held.
func (s *Server) advance(now time.Time) {
	if !s.closed && !s.cfg.CloseAt.IsZero() && !now.Before(s.cfg.CloseAt) {
		s.cfg.Log.Printf("closed, as scheduled: no new turns")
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
		case now.After(t.deadline):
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
			s.turn = &turn{p: w.p, started: now, seen: now, deadline: now.Add(s.cfg.Turn)}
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
		if now.Sub(w.seen) > s.cfg.Presence || s.addressDone(w.p.addr) {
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

// full reports whether the phase has taken Config.MaxContributions. s.mu is held.
func (s *Server) full() bool { return len(s.entries) >= s.cfg.MaxContributions }

// addressDone reports whether addr has made Config.MaxContributionsPerAddress
// contributions, which NoAddressLimit lifts with the other bound on an
// address. s.mu is held.
func (s *Server) addressDone(addr string) bool {
	return !s.cfg.NoAddressLimit && s.contributedFrom[addr] >= s.cfg.MaxContributionsPerAddress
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

// holds reports whether p holds the turn. s.mu is held.
func (s *Server) holds(p participant) bool { return s.turn != nil && s.turn.p.identity == p.identity }

// queued reports whether p is queued. s.mu is held.
func (s *Server) queued(p participant) bool {
	return slices.ContainsFunc(s.queue, func(w waiter) bool { return w.p.identity == p.identity })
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
		case s.addressDone(p.addr): // audit R-012
			s.queue = slices.DeleteFunc(s.queue, func(w waiter) bool { return w.p.identity == p.identity })
			s.fail(w, http.StatusForbidden, fmt.Sprintf(
				"%d contributions have come from your network address: this phase takes no more from it", s.cfg.MaxContributionsPerAddress))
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
		if now.Sub(w.seen) > s.cfg.Presence || s.addressDone(w.p.addr) { // as draw passes them over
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

// holderAsked records a request the turn's holder p made: it keeps their
// registration alive, and the turn follows the address and the
// registration they asked from (turnKeeps). s.mu is held.
func (s *Server) holderAsked(p participant, now time.Time) {
	s.touch(p, now)
	s.turn.p.ip, s.turn.p.key = p.ip, p.key
}
