package coordinator

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// TestTranscriptFollowsContributions (audit M14): the transcript is encoded
// once and served the same to every request, until a contribution changes
// it.
func TestTranscriptFollowsContributions(t *testing.T) {
	h := open(t, "alice")
	count := func() int {
		t.Helper()
		code, data := h.do("", http.MethodGet, "/v1/transcript", nil)
		var tr struct{ Contributions []json.RawMessage }
		if code != http.StatusOK || json.Unmarshal(data, &tr) != nil {
			t.Fatalf("transcript: %d %s", code, data)
		}
		return len(tr.Contributions)
	}
	if n := count(); n != 0 {
		t.Fatalf("%d contributions, want none", n)
	}
	// A second request takes the same bytes, encoded once.
	cached := func() []byte {
		h.srv.mu.Lock()
		defer h.srv.mu.Unlock()
		return h.srv.transcriptJSON
	}
	first := cached()
	count()
	if again := cached(); len(first) == 0 || len(again) == 0 || &first[0] != &again[0] {
		t.Fatal("the transcript encoded again for a second request, want the same bytes, encoded once")
	}
	wantStatus(t, "alice", h.ask("alice"), Go, 0)
	h.mustContribute("alice")
	if n := count(); n != 1 {
		t.Fatalf("%d contributions after alice's, want 1", n)
	}
}

// TestSlowUploadOverHTTP2 (audit L8): over HTTP/2, an upload slower than
// the server's WriteTimeout, but within its turn, goes in; and one still
// coming in at its turn's end is answered, not reset.
func TestSlowUploadOverHTTP2(t *testing.T) {
	t.Run("in", func(t *testing.T) { slowUploadOverHTTP2(t, false) })
	t.Run("cut short", func(t *testing.T) { slowUploadOverHTTP2(t, true) })
}

func slowUploadOverHTTP2(t *testing.T, cut bool) {
	// Shorter than the upload, as the server's WriteTimeout is: every answer's
	// deadline is replyTime, and the upload's must be its own.
	saved := replyTime
	replyTime = 500 * time.Millisecond
	t.Cleanup(func() { replyTime = saved })
	h := newHarness(t, Config{Auth: AuthOpen})
	ts := httptest.NewUnstartedServer(h.srv.Handler())
	ts.EnableHTTP2 = true
	ts.Config.WriteTimeout = time.Second
	ts.StartTLS()
	defer ts.Close()
	client := ts.Client()
	call := func(method, path, token string, body io.Reader) (*http.Response, []byte) {
		t.Helper()
		req, err := http.NewRequest(method, ts.URL+path, body)
		if err != nil {
			t.Fatal(err)
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		if method == http.MethodPost {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		defer resp.Body.Close()
		data, _ := io.ReadAll(resp.Body)
		return resp, data
	}
	resp, data := call(http.MethodPost, "/v1/register", "", strings.NewReader(`{"name":"slow"}`))
	if resp.ProtoMajor != 2 {
		t.Fatalf("%s, want HTTP/2", resp.Proto)
	}
	var s Session
	if err := json.Unmarshal(data, &s); err != nil {
		t.Fatalf("register: %s", data)
	}
	if _, data := call(http.MethodPost, "/v1/turn", s.Token, nil); !strings.Contains(string(data), `"go"`) {
		t.Fatalf("turn: %s", data)
	}
	_, state := call(http.MethodGet, "/v1/state", s.Token, nil)
	next := h.contribution(state)
	if cut { // the turn has a second left, its holder asking all along
		for d := turnTime - time.Second; d > 0; d -= 20 * time.Second {
			h.tick(min(20*time.Second, d))
			call(http.MethodPost, "/v1/turn", s.Token, nil)
		}
	}
	body, upload := io.Pipe()
	if cut {
		go func() { _, _ = upload.Write(next[:1]) }() // and then nothing, past the turn's end
		defer func() { _ = upload.Close() }()
		if resp, data := call(http.MethodPut, "/v1/contribution", s.Token, body); resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("an upload cut short by its turn's end: %d %s, want its 400", resp.StatusCode, data)
		}
		return
	}
	go func() {
		for i := 0; i < len(next); i += len(next)/4 + 1 { // over about 2 s, twice the WriteTimeout
			_, _ = upload.Write(next[i:min(i+len(next)/4+1, len(next))])
			time.Sleep(500 * time.Millisecond)
		}
		_ = upload.Close()
	}()
	if resp, data := call(http.MethodPut, "/v1/contribution", s.Token, body); resp.StatusCode != http.StatusOK || !strings.Contains(string(data), `"done"`) {
		t.Fatalf("a slow upload over HTTP/2: %d %s", resp.StatusCode, data)
	}
}
