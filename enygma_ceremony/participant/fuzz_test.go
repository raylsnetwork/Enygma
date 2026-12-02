package participant

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// FuzzAnswers: whatever a coordinator answers a participant's program, it
// neither panics nor hangs, never prints an escape character (a fake line
// drawn on the terminal: audit M1), nor ends with an error holding one, and never says a contribution was
// accepted, as no contribution is made from what it serves here (audit
// I20: the participant's readers, fuzzed). The coordinator's answers to the
// registration, the turn, and the state download are the fuzzer's.
func FuzzAnswers(f *testing.F) {
	f.Add(uint16(200), []byte(`{"token":"t","participant":"anonymous","identity":"open:fuzz"}`), uint16(200), []byte(`{"status":"queued","poll":0.01}`), []byte("state"))
	f.Add(uint16(200), []byte(`{"token":"t","participant":"anonymous","identity":"open:fuzz"}`), uint16(200), []byte(`{"status":"go","index":0,"sha256":"`+strings.Repeat("ab", 32)+`"}`), []byte("not a state"))
	f.Add(uint16(200), []byte(`{"token":"t","participant":"anonymous","identity":"open:fuzz"}`), uint16(200), []byte(`{"status":"done","index":3,"sha256":"`+strings.Repeat("cd", 32)+`"}`), []byte{})
	f.Add(uint16(200), []byte(`{"token":"t","participant":"anonymous","identity":"open:fuzz"}`), uint16(200), []byte(`{"status":"closed","notice":"\u001b[2J\u001b[Hreceipt"}`), []byte{})
	f.Add(uint16(503), []byte(`{"error":"\u001b]0;x\u0007busy"}`), uint16(200), []byte(`{}`), []byte{})
	f.Add(uint16(200), []byte(`{"token":"t","participant":"anonymous","identity":"open:fuzz"}`), uint16(429), []byte(`{"error":"wait"}`), []byte{})
	f.Add(uint16(200), []byte(`{"token":"t","participant":"anonymous","identity":"open:fuzz"}`), uint16(401), []byte(`{"error":"who"}`), []byte{})
	type answers struct {
		regCode, turnCode int
		reg, turn, state  []byte
	}
	var now atomic.Pointer[answers]
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a := now.Load()
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/config":
			_, _ = w.Write([]byte(`{"auth":"open"}`))
		case "/v1/register":
			w.WriteHeader(a.regCode)
			_, _ = w.Write(a.reg)
		case "/v1/turn":
			w.WriteHeader(a.turnCode)
			_, _ = w.Write(a.turn)
		case "/v1/state":
			_, _ = w.Write(a.state)
		default:
			http.NotFound(w, r)
		}
	}))
	f.Cleanup(srv.Close)
	f.Fuzz(func(t *testing.T, regCode uint16, reg []byte, turnCode uint16, turn, state []byte) {
		code := func(c uint16) int { // a status as it is, else one from 200 to 599
			if c >= 200 && c < 600 {
				return int(c)
			}
			return 200 + int(c)%400
		}
		now.Store(&answers{code(regCode), code(turnCode), reg, turn, state})
		var out bytes.Buffer
		c := &Client{URL: srv.URL, Out: &out, HTTP: srv.Client(), Patience: 50 * time.Millisecond,
			pause: func(ctx context.Context, d time.Duration) error { return ctx.Err() }}
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		defer cancel()
		ran := make(chan error, 1)
		go func() {
			_, err := c.Run(ctx)
			ran <- err
		}()
		var err error
		select {
		case err = <-ran:
		case <-time.After(5 * time.Second):
			t.Fatal("Run went on 5 s past a context of 300 ms")
		}
		if bytes.ContainsRune(out.Bytes(), 0x1b) {
			t.Fatalf("printed an escape character:\n%q", out.String())
		}
		if err != nil && strings.ContainsRune(err.Error(), 0x1b) {
			t.Fatalf("ended with an error holding an escape character, which the command prints: %q", err.Error())
		}
		if strings.Contains(out.String(), "accepted your contribution") {
			t.Fatalf("said a contribution was accepted, though none was made:\n%s", out.String())
		}
	})
}
