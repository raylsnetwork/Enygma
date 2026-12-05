// Package demohttp contains HTTP request checks shared by the local demos.
package demohttp

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"mime"
	"net"
	"net/http"
)

// CapabilityHeader carries a demo's per-launch capability for non-browser
// clients. Browsers receive the same capability in an HttpOnly cookie.
const CapabilityHeader = "X-Demo-Capability"

const capabilityCookiePrefix = "enygma_demo_capability_"

// NewCapability returns a fresh 256-bit capability for one demo launch.
func NewCapability() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate demo capability: %w", err)
	}
	return hex.EncodeToString(buf), nil
}

// LoopbackAuthority validates a listen address and returns the canonical
// literal loopback authority browsers must use in their Host header.
func LoopbackAuthority(listen string) (string, error) {
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return "", fmt.Errorf("invalid demo listen address %q: %w", listen, err)
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return "", fmt.Errorf("demo listen address %q must use a literal loopback IP", listen)
	}
	if port == "" {
		return "", fmt.Errorf("demo listen address %q has no port", listen)
	}
	return net.JoinHostPort(ip.String(), port), nil
}

// RequireAuthority rejects requests whose Host is not the exact authority the
// loopback listener was configured to serve. In particular, an attacker-owned
// hostname retained across DNS rebinding never reaches a demo route.
func RequireAuthority(authority string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if authority == "" || r.Host != authority {
			http.Error(w, "unexpected Host header", http.StatusMisdirectedRequest)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func capabilityCookieName(authority string) string {
	sum := sha256.Sum256([]byte(authority))
	return capabilityCookiePrefix + hex.EncodeToString(sum[:8])
}

// SetCapabilityCookie gives an authority-validated dashboard the per-launch
// capability without exposing it to page scripts or cross-site requests.
func SetCapabilityCookie(w http.ResponseWriter, r *http.Request, authority, capability string) {
	http.SetCookie(w, &http.Cookie{
		Name:     capabilityCookieName(authority),
		Value:    capability,
		Path:     "/",
		HttpOnly: true,
		Secure:   r.TLS != nil,
		SameSite: http.SameSiteStrictMode,
	})
}

// CheckAuthorized accepts only the configured authority and its per-launch
// capability. CLI callers use CapabilityHeader; browsers use the cookie set
// by the authority-validated dashboard route.
func CheckAuthorized(w http.ResponseWriter, r *http.Request, authority, capability string) bool {
	if authority == "" || r.Host != authority {
		http.Error(w, "unexpected Host header", http.StatusMisdirectedRequest)
		return false
	}
	provided := r.Header.Get(CapabilityHeader)
	if provided == "" {
		if cookie, err := r.Cookie(capabilityCookieName(authority)); err == nil {
			provided = cookie.Value
		}
	}
	if capability == "" || subtle.ConstantTimeCompare([]byte(provided), []byte(capability)) != 1 {
		http.Error(w, "missing or invalid demo capability", http.StatusUnauthorized)
		return false
	}
	return true
}

// CheckAuthorizedPost applies the authority and capability checks before the
// existing POST, trusted-Origin, and optional JSON checks.
func CheckAuthorizedPost(w http.ResponseWriter, r *http.Request, authority, capability string, requireJSON bool) bool {
	if !CheckAuthorized(w, r, authority, capability) {
		return false
	}
	return checkPost(w, r, authority, requireJSON)
}

// CheckPost accepts same-origin browser requests and CLI requests without an
// Origin header. Routes that decode JSON also require an application/json body.
func CheckPost(w http.ResponseWriter, r *http.Request, requireJSON bool) bool {
	return checkPost(w, r, r.Host, requireJSON)
}

func checkPost(w http.ResponseWriter, r *http.Request, authority string, requireJSON bool) bool {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return false
	}

	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	origins := r.Header.Values("Origin")
	if len(origins) > 0 && (len(origins) != 1 || origins[0] != scheme+"://"+authority) {
		http.Error(w, "request must originate from this demo", http.StatusForbidden)
		return false
	}

	if requireJSON {
		mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || mediaType != "application/json" {
			http.Error(w, "Content-Type must be application/json", http.StatusUnsupportedMediaType)
			return false
		}
	}
	return true
}
