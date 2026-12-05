package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/raylsnetwork/enygma_dvp/src/demohttp"
)

const shieldTestAuthority = "127.0.0.1:9092"
const shieldTestCapability = "shield-launch-capability"

func shieldTestServer() *server {
	return &server{broker: newBroker(), authority: shieldTestAuthority, capability: shieldTestCapability}
}

func authorizeShield(req *http.Request) {
	req.Host = shieldTestAuthority
	req.Header.Set(demohttp.CapabilityHeader, shieldTestCapability)
}

func TestShieldRoutesRejectCrossSitePosts(t *testing.T) {
	routes := shieldTestServer().routes()
	for _, path := range []string{"/run", "/transfer", "/release"} {
		t.Run(path, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "http://"+shieldTestAuthority+path, strings.NewReader("{"))
			authorizeShield(req)
			req.Header.Set("Origin", "http://elsewhere.example")
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			routes.ServeHTTP(rec, req)
			if rec.Code != http.StatusForbidden {
				t.Fatalf("status = %d, want 403", rec.Code)
			}
		})
	}
}

func TestShieldJSONRoutesRejectPlainText(t *testing.T) {
	routes := shieldTestServer().routes()
	for _, path := range []string{"/run", "/transfer"} {
		t.Run(path, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "http://"+shieldTestAuthority+path, strings.NewReader("{"))
			authorizeShield(req)
			req.Header.Set("Content-Type", "text/plain")
			rec := httptest.NewRecorder()
			routes.ServeHTTP(rec, req)
			if rec.Code != http.StatusUnsupportedMediaType {
				t.Fatalf("status = %d, want 415", rec.Code)
			}
		})
	}
}

func TestShieldRoutesRejectReboundAuthority(t *testing.T) {
	routes := shieldTestServer().routes()
	for _, tc := range []struct {
		method, path string
	}{
		{http.MethodGet, "/"},
		{http.MethodGet, "/protocol"},
		{http.MethodGet, "/events"},
		{http.MethodGet, "/defaults"},
		{http.MethodGet, "/status"},
		{http.MethodPost, "/run"},
		{http.MethodPost, "/transfer"},
		{http.MethodPost, "/release"},
	} {
		t.Run(tc.path, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, "http://attacker.example:9092"+tc.path, nil)
			req.Host = "attacker.example:9092"
			req.Header.Set("Origin", "http://attacker.example:9092")
			req.Header.Set(demohttp.CapabilityHeader, shieldTestCapability)
			rec := httptest.NewRecorder()
			routes.ServeHTTP(rec, req)
			if rec.Code != http.StatusMisdirectedRequest {
				t.Fatalf("status = %d, want 421", rec.Code)
			}
		})
	}
}

func TestShieldSensitiveRoutesRequireCapability(t *testing.T) {
	routes := shieldTestServer().routes()
	for _, tc := range []struct {
		method, path string
	}{
		{http.MethodGet, "/events"},
		{http.MethodGet, "/defaults"},
		{http.MethodGet, "/status"},
		{http.MethodPost, "/run"},
		{http.MethodPost, "/transfer"},
		{http.MethodPost, "/release"},
	} {
		t.Run(tc.path, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, "http://"+shieldTestAuthority+tc.path, nil)
			req.Host = shieldTestAuthority
			rec := httptest.NewRecorder()
			routes.ServeHTTP(rec, req)
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("status = %d, want 401", rec.Code)
			}
		})
	}
}

func TestShieldDashboardCookiePreservesAuthorizedRoutes(t *testing.T) {
	s := shieldTestServer()
	routes := s.routes()
	indexReq := httptest.NewRequest(http.MethodGet, "http://"+shieldTestAuthority+"/", nil)
	indexReq.Host = shieldTestAuthority
	indexRec := httptest.NewRecorder()
	routes.ServeHTTP(indexRec, indexReq)
	cookies := indexRec.Result().Cookies()
	if len(cookies) != 1 || !cookies[0].HttpOnly || cookies[0].SameSite != http.SameSiteStrictMode {
		t.Fatalf("capability cookie = %#v, want one HttpOnly Strict cookie", cookies)
	}
	if strings.Contains(indexRec.Body.String(), shieldTestCapability) {
		t.Fatal("dashboard body exposes the capability")
	}

	for _, path := range []string{"/defaults", "/status"} {
		req := httptest.NewRequest(http.MethodGet, "http://"+shieldTestAuthority+path, nil)
		req.Host = shieldTestAuthority
		req.AddCookie(cookies[0])
		rec := httptest.NewRecorder()
		routes.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Errorf("GET %s: status = %d, want 200", path, rec.Code)
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	eventsReq := httptest.NewRequestWithContext(ctx, http.MethodGet, "http://"+shieldTestAuthority+"/events", nil)
	eventsReq.Host = shieldTestAuthority
	eventsReq.AddCookie(cookies[0])
	eventsRec := httptest.NewRecorder()
	routes.ServeHTTP(eventsRec, eventsReq)
	if eventsRec.Code != http.StatusOK {
		t.Errorf("GET /events: status = %d, want 200", eventsRec.Code)
	}

	for _, tc := range []struct {
		path, body, contentType string
		want                    int
	}{
		{"/run", "{", "application/json", http.StatusBadRequest},
		{"/transfer", "{", "application/json", http.StatusBadRequest},
		{"/release", "", "", http.StatusConflict},
	} {
		req := httptest.NewRequest(http.MethodPost, "http://"+shieldTestAuthority+tc.path, strings.NewReader(tc.body))
		req.Host = shieldTestAuthority
		req.Header.Set("Origin", "http://"+shieldTestAuthority)
		if tc.contentType != "" {
			req.Header.Set("Content-Type", tc.contentType)
		}
		req.AddCookie(cookies[0])
		rec := httptest.NewRecorder()
		routes.ServeHTTP(rec, req)
		if rec.Code != tc.want {
			t.Errorf("POST %s: status = %d, want %d", tc.path, rec.Code, tc.want)
		}
	}
}
