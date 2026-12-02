package participant

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"enygma_ceremony/ceremony"
	"enygma_ceremony/coordinator"
	"enygma_ceremony/internal/testcircuits"
	"enygma_ceremony/internal/testptau"
	"enygma_ceremony/transcript"
)

// The public history and the offered state have to meet before the
// contribution callback, which is where the CLI starts its secret-holding
// child. Verify that neither the callback nor the upload happens on failure.
func TestAncestryBeforeContribution(t *testing.T) {
	dir := t.TempDir()
	path := func(name string) string { return filepath.Join(dir, name) }
	if err := testptau.New(6, 7, 11, 13, 2).Write(path("powers")); err != nil {
		t.Fatal(err)
	}
	srs, err := ceremony.ImportPTAU(path("srs"), path("powers"), true)
	if err != nil {
		t.Fatal(err)
	}
	if err := testcircuits.WriteCircuit(dir, "Cubic", &testcircuits.Cubic{}); err != nil {
		t.Fatal(err)
	}
	circuits, err := ceremony.CircuitsIn(dir)
	if err != nil {
		t.Fatal(err)
	}
	genesis, err := ceremony.NewPhase2(path("start"), "test", ceremony.SRS{Path: path("srs"), SHA256: srs.Hash, Rehearsal: true}, circuits)
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range [][2]string{{"start", "first"}, {"first", "second"}, {"start", "sibling"}} {
		if _, err := ceremony.Contribute(path(step[0]), path(step[1])); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("queue handoff retains completed checks", func(t *testing.T) {
		busy := make(chan struct{})
		mux := http.NewServeMux()
		mux.HandleFunc("/v1/status", func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprintf(w, `{"srs_sha256":"%x","contributions":1}`, srs.Hash)
		})
		mux.HandleFunc("/v1/states/0", func(w http.ResponseWriter, r *http.Request) { http.ServeFile(w, r, path("start")) })
		mux.HandleFunc("/v1/states/1", func(w http.ResponseWriter, r *http.Request) {
			close(busy)
			<-r.Context().Done()
		})
		server := httptest.NewServer(mux)
		defer server.Close()
		c := Client{HTTP: server.Client(), URL: server.URL, Phase2SRS: &srs.Hash,
			prefix: ceremony.NewPhase2Prefix(genesis.Hash), prefixBytes: transcript.DefaultMaxBytes}
		stop := c.followPhase2WhileQueued(context.Background())
		select {
		case <-busy:
		case <-time.After(5 * time.Second):
			_ = stop()
			t.Fatal("queue worker did not start the next state")
		}
		if err := stop(); err != nil || !c.prefix.Matches(genesis.Info) {
			t.Fatalf("queue handoff: next index %d, error %v", c.prefix.NextIndex(), err)
		}
	})
	for _, tc := range []struct {
		name, intermediate, offered string
		index                       uint32
		cached, retry, expired      bool
		want                        int32
	}{
		{name: "checked prefix", intermediate: "first", offered: "second", index: 2, want: 1},
		{name: "interrupted history download", intermediate: "first", offered: "second", index: 2, retry: true, want: 1},
		{name: "unrelated intermediate", intermediate: "sibling", offered: "second", index: 2},
		{name: "different offered head", intermediate: "first", offered: "sibling", index: 1, cached: true},
		{name: "expired turn at verified head", intermediate: "first", offered: "first", index: 1, cached: true, expired: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var uploads, firstRequests atomic.Int32
			mux := http.NewServeMux()
			srv := httptest.NewServer(mux)
			defer srv.Close()
			for route, file := range map[string]string{"/v1/states/0": "start", "/v1/states/1": tc.intermediate, "/v1/state": tc.offered} {
				mux.HandleFunc(route, func(w http.ResponseWriter, r *http.Request) {
					if route == "/v1/states/1" && tc.retry && firstRequests.Add(1) == 1 {
						w.Header().Set("Content-Length", "2")
						_, _ = w.Write([]byte{1})
						return
					}
					http.ServeFile(w, r, path(file))
				})
			}
			mux.HandleFunc("/v1/contribution", func(w http.ResponseWriter, r *http.Request) {
				uploads.Add(1)
				http.Error(w, "test ends at upload", http.StatusForbidden)
			})
			var calls int32
			c := Client{HTTP: srv.Client(), URL: srv.URL, Out: io.Discard, Heartbeat: -1,
				Patience: time.Minute, pause: func(ctx context.Context, _ time.Duration) error { return ctx.Err() },
				Phase2Start: &genesis.Hash, Phase2SRS: &srs.Hash, prefix: ceremony.NewPhase2Prefix(genesis.Hash),
				prefixBytes: transcript.DefaultMaxBytes,
				Contribute: func(r io.Reader, n int64, w io.Writer, report func(ceremony.Progress)) (ceremony.Receipt, error) {
					calls++
					return ceremony.ContributeWithProgress(r, n, w, report)
				},
			}
			if tc.cached {
				for _, file := range []string{"start", "first"} {
					data, err := os.ReadFile(path(file))
					if err != nil {
						t.Fatal(err)
					}
					if err := c.prefix.Advance(bytes.NewReader(data), int64(len(data))); err != nil {
						t.Fatal(err)
					}
				}
			}
			data, err := os.ReadFile(path(tc.offered))
			if err != nil {
				t.Fatal(err)
			}
			turn := coordinator.Reply{Index: tc.index, SHA256: fmt.Sprintf("%x", sha256.Sum256(data))}
			if tc.expired {
				turn.Deadline = time.Now().Add(-time.Second)
			}
			_, err = c.contribute(context.Background(), turn)
			if err == nil || calls != tc.want || uploads.Load() != tc.want {
				t.Fatalf("contribute calls %d, uploads %d, error %v; want %d of each", calls, uploads.Load(), err, tc.want)
			}
			if tc.expired && !errors.Is(err, errTurnLost) {
				t.Fatalf("expired turn: got %v, want a retryable lost turn", err)
			}
			if tc.retry && firstRequests.Load() != 2 {
				t.Fatalf("retried state requested %d times, want 2", firstRequests.Load())
			}
		})
	}
}
