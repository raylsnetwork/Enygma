package main

import (
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"enygma_ceremony/drand"
	"enygma_ceremony/transcript"
)

// TestAddressWarning (audit L17): a program built for a coordinator warns
// when asked to join another address.
func TestAddressWarning(t *testing.T) {
	saved := defaultURL
	t.Cleanup(func() { defaultURL = saved })
	defaultURL = "https://ceremony.example.org"
	if got := addressWarning("https://ceremony.example.org"); got != "" {
		t.Errorf("the address built for: %q, want no warning", got)
	}
	for _, other := range []string{"https://ceremony.example.com", "https://ceremony.example.org:8443", "http://ceremony.example.org"} {
		if got := addressWarning(other); !strings.Contains(got, "join only an address the ceremony announced") {
			t.Errorf("%s: %q, want a warning", other, got)
		}
	}
	for _, same := range []string{"ceremony.example.org", "https://ceremony.example.org/", "https://Ceremony.Example.org", "https://ceremony.example.org:443"} {
		if got := addressWarning(same); got != "" {
			t.Errorf("%s, the address built for written otherwise: %q, want no warning", same, got)
		}
	}
	defaultURL = ""
	if got := addressWarning("https://anywhere.example"); got != "" {
		t.Errorf("built for no address: %q, want no warning", got)
	}
}

// TestGitHubID (audit L17): a GitHub contributor is named with the account's
// id, which a login, renamed or taken later, is not.
func TestGitHubID(t *testing.T) {
	if got := (transcript.Entry{Identity: "github:583231"}).Account(); got != ", GitHub account #583231" {
		t.Errorf("github:583231: %q", got)
	}
	for _, other := range []string{"open:abc", "github:", "github:1, accepted\nOK: forged", "github:12a"} {
		if got := (transcript.Entry{Identity: other}).Account(); got != "" {
			t.Errorf("%q: %q, want nothing", other, got)
		}
	}
}

// TestVersionNamesTheApp: version says the GitHub app the program was built
// for, and the one SRS it takes a Phase 2 on.
func TestVersionNamesTheApp(t *testing.T) {
	saved := defaultGitHubApp
	t.Cleanup(func() { defaultGitHubApp = saved })
	defaultGitHubApp = "Ov23.ceremony"
	if code, stdout, stderr := runCommand("version"); code != 0 || !strings.Contains(stdout, "built for the GitHub app Ov23.ceremony") ||
		!strings.Contains(stdout, "takes a Phase 2 only on the SRS of sha256 982e90fd0f409044177224475beda58bccafc278232e0083f432e41830ffcef9") {
		t.Fatalf("version: %d\n%s%s", code, stdout, stderr)
	}
}

// TestSealTakesTheRoundAnnounced (audit L12): a phase that closed with a
// drand round, as its closed marker says, is sealed with that round alone.
func TestSealTakesTheRoundAnnounced(t *testing.T) {
	round, closeAt, unverified := uint64(456), "2026-12-01T14:00:00Z", ""
	b := &beaconChoice{round: &round, closeAt: &closeAt, unverified: &unverified}
	if _, _, err := b.read(io.Discard, chain{round: 123}); err == nil || !strings.Contains(err.Error(), "seal with -drand 123") {
		t.Fatalf("another round than the one the phase closed with: %v, want it refused", err)
	}
	closed := time.Date(2026, 12, 1, 15, 0, 0, 0, time.UTC)
	if _, _, err := b.read(io.Discard, chain{round: 456, closes: closed}); err == nil || !strings.Contains(err.Error(), "seal with -close-at 2026-12-01T15:00:00Z") {
		t.Fatalf("another close than the one the phase closed at: %v, want it refused", err)
	}
	// A round quicknet never has is refused before anything is fetched.
	far := drand.MaxRound + 1
	b.round = &far
	if _, _, err := b.read(io.Discard, chain{}); !errors.Is(err, drand.ErrRound) {
		t.Fatalf("a round past MaxRound: %v, want drand.ErrRound", err)
	}
}
