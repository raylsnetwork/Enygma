package coordinator

import (
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"enygma_ceremony/drand"
	"enygma_ceremony/internal/durable"
)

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

// BeaconMargin is how long, past the close and the last turn, the
// announced drand round (Config.DrandRound) must come out: CheckBudget to
// check the last upload, and AnnounceMargin to announce the head. New
// refuses a round sooner; beacon names the first round after.
const BeaconMargin = CheckBudget + AnnounceMargin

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
