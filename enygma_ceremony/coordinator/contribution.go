package coordinator

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"enygma_ceremony/internal/durable"
	"enygma_ceremony/transcript"
)

// CheckTime is how long an upload's check may take before its answer is
// written: room for the largest Phase 2. The participant's program waits
// for the upload's answer that long, and a minute more.
const CheckTime = 15 * time.Minute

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
	switch {
	case t != nil && t.uploading:
		s.fail(w, http.StatusConflict, "your upload is already coming in")
		t = nil
	case t != nil && (s.addressDone(p.addr) || s.addressDone(t.p.addr)):
		// Both the address the turn was given to and the one uploading
		// count (audit L1): checked on one and charged to the other, a
		// host with two addresses was never counted.
		s.fail(w, http.StatusForbidden, fmt.Sprintf(
			"%d contributions have come from your network address: this phase takes no more from it", s.cfg.MaxContributionsPerAddress))
		s.endTurn("upload refused: its address has made its contributions")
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
	if err := rc.SetReadDeadline(deadline); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return "", [32]byte{}, err
	}
	// Over HTTP/2, the server's WriteTimeout runs on a stream that is only
	// reading, and reset every upload slower than it (audit L8). The write
	// deadline comes replyTime after the read one, so an upload cut short
	// is answered, and one that came in whole goes on to its check.
	if err := rc.SetWriteDeadline(deadline.Add(replyTime)); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return "", [32]byte{}, err
	}
	// A contribution is the size of the state it builds on, but for the
	// challenge each gnark state gains in its first one: 32 bytes per circuit.
	body := http.MaxBytesReader(w, r.Body, prevSize+1<<16)
	return stageContribution(body, filepath.Join(s.cfg.Dir, "incoming"), "upload-")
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
	return stageContribution(src, dir, "by-hand-")
}

// stageContribution saves and hashes src. On success the caller owns the
// synced file and must either commit or remove it.
func stageContribution(src io.Reader, dir, prefix string) (string, [32]byte, error) {
	f, err := durable.CreatePublic(dir, prefix)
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
