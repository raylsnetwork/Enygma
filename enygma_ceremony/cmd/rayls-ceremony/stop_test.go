package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"enygma_ceremony/coordinator"
	"enygma_ceremony/drand"
)

// TestCoordinateStops: an interrupt stops the coordinator but does not close
// its phase. A queued participant who asks meanwhile is told to keep waiting,
// so that their program joins the coordinator started next, rather than give
// up on a phase it was told is closed; and on stopping, the coordinator says
// the phase carries on.
func TestCoordinateStops(t *testing.T) {
	needsCoordinator(t)
	dir := t.TempDir()
	if code, stdout, stderr := runCommand("phase1-new", "-size", "8", "-out", filepath.Join(dir, "state-0")); code != 0 {
		t.Fatalf("phase1-new: %d\n%s%s", code, stdout, stderr)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}

	signals := make(chan chan<- os.Signal, 1)
	notify := stopSignals
	stopSignals = func(c chan<- os.Signal) { signals <- c }
	t.Cleanup(func() { stopSignals = notify })

	var out lockedBuffer
	exited := make(chan int, 1)
	go func() {
		exited <- runFixtureCLI([]string{"coordinate", "-dir", dir, "-insecure-http", "-listen", addr}, &out, &out)
	}()
	var interrupt chan<- os.Signal
	select {
	case interrupt = <-signals:
	case code := <-exited:
		t.Fatalf("coordinate exited %d before serving:\n%s", code, out.String())
	}
	url := "http://" + addr
	alice, bob := register(t, url, "alice"), register(t, url, "bob")
	if r := askTurn(t, url, alice); r.Status != coordinator.Go {
		t.Fatalf("alice: %+v, want the turn", r)
	}
	if r := askTurn(t, url, bob); r.Status != coordinator.Queued {
		t.Fatalf("bob: %+v, want queued", r)
	}

	interrupt <- os.Interrupt
	for deadline := time.Now().Add(10 * time.Second); !strings.Contains(out.String(), "stopping: no new turns"); {
		if time.Now().After(deadline) {
			t.Fatalf("coordinate never said it was stopping:\n%s", out.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
	if r := askTurn(t, url, bob); r.Status != coordinator.Queued || r.Position != 1 {
		t.Fatalf("bob, while the coordinator stops: %+v, want queued at 1", r)
	}
	interrupt <- os.Interrupt // stop at once, rather than wait for alice's turn
	select {
	case code := <-exited:
		if code != 0 {
			t.Fatalf("coordinate: exit %d\n%s", code, out.String())
		}
	case <-time.After(10 * time.Second): // not readGrace's 30 s
		t.Fatalf("coordinate did not stop at once on a second interrupt:\n%s", out.String())
	}
	if !strings.Contains(out.String(), "Stopped after 0 contributions. The phase is not closed") {
		t.Fatalf("coordinate printed\n%s\nwant it to say the phase carries on", out.String())
	}
}

// TestCoordinateAfterTheRound: a closed phase served again once its beacon
// round is out says, at its stop, that a head announced now binds nothing,
// and to check the head only as one announced before; never to announce it
// (the remediation review, §3).
func TestCoordinateAfterTheRound(t *testing.T) {
	needsCoordinator(t)
	dir := t.TempDir()
	if code, stdout, stderr := runCommand("phase1-new", "-size", "8", "-out", filepath.Join(dir, "state-0")); code != 0 {
		t.Fatalf("phase1-new: %d\n%s%s", code, stdout, stderr)
	}
	round, err := drand.RoundAt(time.Now().Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	closes := time.Now().Add(-3 * time.Hour).UTC().Format(time.RFC3339)
	if err := os.WriteFile(filepath.Join(dir, coordinator.ClosedFile), fmt.Appendf(nil, "%s\ndrand %d\n", closes, round), 0o644); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	signals := make(chan chan<- os.Signal, 1)
	notify := stopSignals
	stopSignals = func(c chan<- os.Signal) { signals <- c }
	t.Cleanup(func() { stopSignals = notify })

	var out lockedBuffer
	exited := make(chan int, 1)
	go func() {
		exited <- runFixtureCLI([]string{"coordinate", "-dir", dir, "-insecure-http", "-listen", addr}, &out, &out)
	}()
	select {
	case interrupt := <-signals:
		interrupt <- os.Interrupt
	case code := <-exited:
		t.Fatalf("coordinate exited %d before serving:\n%s", code, out.String())
	}
	select {
	case code := <-exited:
		if code != 0 {
			t.Fatalf("coordinate: exit %d\n%s", code, out.String())
		}
	case <-time.After(30 * time.Second):
		t.Fatalf("coordinate did not stop:\n%s", out.String())
	}
	got := out.String()
	for _, want := range []string{"a head announced now binds nothing", "If it was announced in time, check it all the same: find every contributor"} {
		if !strings.Contains(got, want) {
			t.Errorf("coordinate printed\n%s\nwant %q in it", got, want)
		}
	}
	if strings.Contains(got, "Announce the head now") || strings.Contains(got, "Before you announce it") {
		t.Errorf("coordinate, its round out, says to announce the head:\n%s", got)
	}
}

// register registers name with the coordinator at url and returns its session token.
func register(t *testing.T, url, name string) string {
	t.Helper()
	var s coordinator.Session
	post(t, url, "/v1/register", "", `{"name":"`+name+`"}`, &s)
	return s.Token
}

// askTurn asks the coordinator at url for token's turn.
func askTurn(t *testing.T, url, token string) coordinator.Reply {
	t.Helper()
	var r coordinator.Reply
	post(t, url, "/v1/turn", token, "", &r)
	return r
}

// noKeepAlive closes each connection after its request, so that none is
// left for the stopping coordinator to wait on.
var noKeepAlive = &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}

// post posts body to url+path, with token as its bearer when given, and
// decodes the JSON reply into v. It tries again while nothing answers: the
// coordinator may not be listening yet.
func post(t *testing.T, url, path, token, body string, v any) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		req, err := http.NewRequest(http.MethodPost, url+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := noKeepAlive.Do(req)
		if err != nil {
			if time.Now().After(deadline) {
				t.Fatal(err)
			}
			time.Sleep(10 * time.Millisecond)
			continue
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			msg, _ := io.ReadAll(resp.Body)
			t.Fatalf("POST %s: %s %s", path, resp.Status, msg)
		}
		if err := json.NewDecoder(resp.Body).Decode(v); err != nil {
			t.Fatalf("POST %s: %v", path, err)
		}
		return
	}
}

// lockedBuffer is a bytes.Buffer that a command's goroutines and a test can share.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// TestCoordinateAnswersAfterItStops (audit L5, H2): stopped while a turn
// is under way, or just after a contribution, coordinate still serves the
// transcript for a moment, read-only, so the program that made the last
// contribution can read it back; stopped with neither, it stops at once.
// It tells the operator
// to check the contributors lined up are in the chain before announcing
// its head, and to seal with their receipts.
func TestCoordinateAnswersAfterItStops(t *testing.T) {
	needsCoordinator(t)
	for _, c := range []struct{ turnUnderWay, contributed, signed bool }{{true, false, false}, {false, true, false}, {false, false, false}, {false, true, true}} {
		turnUnderWay := c.turnUnderWay
		dir := t.TempDir()
		if code, stdout, stderr := runCommand("phase1-new", "-size", "8", "-out", filepath.Join(dir, "state-0")); code != 0 {
			t.Fatalf("phase1-new: %d\n%s%s", code, stdout, stderr)
		}
		coordinate, joinArgs, phaseFlags := []string{"coordinate", "-dir", dir, "-insecure-http", "-turn", "2s"}, []string(nil), " -size 8 -unsigned"
		sealKey := " -unsigned"
		if c.signed { // signing each acceptance, for a round an hour away (ADR 0009)
			keyFile := filepath.Join(t.TempDir(), "sign.key")
			code, stdout, stderr := runCommand("signing-key", "-out", keyFile)
			if code != 0 {
				t.Fatalf("signing-key: %d\n%s%s", code, stdout, stderr)
			}
			pub := strings.Fields(stdout)[len(strings.Fields(stdout))-1]
			closeAt := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
			round, err := drand.RoundAt(closeAt.Add(2*time.Second + coordinator.BeaconMargin + time.Minute))
			if err != nil {
				t.Fatal(err)
			}
			coordinate = append(coordinate, "-sign-key", keyFile, "-close-at", closeAt.Format(time.RFC3339), "-drand", fmt.Sprint(round))
			joinArgs, phaseFlags = []string{"-sign-key", pub}, fmt.Sprintf(" -size 8 -key %s -drand %d", pub, round)
			sealKey = " -key " + pub
		}
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		addr := ln.Addr().String()
		if err := ln.Close(); err != nil {
			t.Fatal(err)
		}
		signals := make(chan chan<- os.Signal, 1)
		notify, grace := stopSignals, readGrace
		stopSignals, readGrace = func(c chan<- os.Signal) { signals <- c }, 3*time.Second
		t.Cleanup(func() { stopSignals, readGrace = notify, grace })

		var out lockedBuffer
		exited := make(chan int, 1)
		go func() {
			exited <- runFixtureCLI(append(coordinate, "-listen", addr), &out, &out)
		}()
		var interrupt chan<- os.Signal
		select {
		case interrupt = <-signals:
		case code := <-exited:
			t.Fatalf("coordinate exited %d before serving:\n%s", code, out.String())
		}
		url := "http://" + addr
		if turnUnderWay {
			if r := askTurn(t, url, register(t, url, "alice")); r.Status != coordinator.Go {
				t.Fatalf("alice: %+v, want the turn", r)
			}
		}
		if c.contributed {
			var joined lockedBuffer
			if code := runFixtureCLI(append([]string{"join", "-url", url, "-name", "bob"}, joinArgs...), &joined, &joined); code != 0 {
				t.Fatalf("bob's join: %d\n%s", code, joined.String())
			}
		}
		interrupt <- os.Interrupt
		if !turnUnderWay && !c.contributed {
			select {
			case <-exited:
			case <-time.After(2 * time.Second):
				t.Fatalf("coordinate, stopped with no turn under way, did not stop at once:\n%s", out.String())
			}
			if strings.Contains(out.String(), "read-only, for") {
				t.Fatalf("coordinate served on with no turn under way:\n%s", out.String())
			}
			continue
		}
		for deadline := time.Now().Add(10 * time.Second); !strings.Contains(out.String(), "read-only, for"); {
			if time.Now().After(deadline) {
				t.Fatalf("coordinate never said it serves on, read-only:\n%s", out.String())
			}
			time.Sleep(10 * time.Millisecond)
		}
		resp, err := http.Get(url + "/v1/transcript")
		if err != nil {
			t.Fatalf("the transcript, while coordinate serves on: %v", err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("the transcript, while coordinate serves on: %d", resp.StatusCode)
		}
		if code := <-exited; code != 0 {
			t.Fatalf("coordinate: exit %d\n%s", code, out.String())
		}
		if !strings.Contains(out.String(), "-entries -head") || !strings.Contains(out.String(), "before sealing, check the whole chain") ||
			strings.Count(out.String(), phaseFlags+" -mine <their published receipts") != 2 ||
			!strings.Contains(out.String(), "-include <their receipts>") ||
			// A signed phase's seal checks its signatures (the second review, 12).
			!strings.Contains(out.String(), "phase1-seal -out <the SRS to write>"+sealKey+" -transcript") {
			t.Fatalf("coordinate printed\n%s\nwant the quick look for the contributors lined up, the whole check, each naming the phase, and -include", out.String())
		}
	}
}
