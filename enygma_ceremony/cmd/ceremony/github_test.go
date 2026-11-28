package main

import (
	"strings"
	"testing"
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
	if got := githubID("github:583231"); got != ", GitHub account #583231" {
		t.Errorf("github:583231: %q", got)
	}
	for _, other := range []string{"open:abc", "github:", "github:1, accepted\nOK: forged", "github:12a"} {
		if got := githubID(other); got != "" {
			t.Errorf("%q: %q, want nothing", other, got)
		}
	}
}

// TestVersionNamesTheApp: version says the GitHub app the program was built
// for.
func TestVersionNamesTheApp(t *testing.T) {
	saved := defaultGitHubApp
	t.Cleanup(func() { defaultGitHubApp = saved })
	defaultGitHubApp = "Ov23.ceremony"
	if code, stdout, stderr := runCommand("version"); code != 0 || !strings.Contains(stdout, "built for the GitHub app Ov23.ceremony") {
		t.Fatalf("version: %d\n%s%s", code, stdout, stderr)
	}
}
