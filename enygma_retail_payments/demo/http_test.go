package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/raylsnetwork/enygma_dvp/src/demohttp"
)

const retailTestAuthority = "127.0.0.1:9091"
const retailTestCapability = "retail-launch-capability"

func retailTestServer() *Server {
	return &Server{broker: newBroker(), authority: retailTestAuthority, capability: retailTestCapability}
}

func authorizeRetail(req *http.Request) {
	req.Host = retailTestAuthority
	req.Header.Set(demohttp.CapabilityHeader, retailTestCapability)
}

func TestRetailRunRejectsCrossSitePosts(t *testing.T) {
	srv := retailTestServer()
	// A request that reaches the flow handler gets 409 without running it.
	srv.runLock.Lock()
	defer srv.runLock.Unlock()
	req := httptest.NewRequest(http.MethodPost, "http://"+retailTestAuthority+"/run", nil)
	authorizeRetail(req)
	req.Header.Set("Origin", "http://elsewhere.example")
	rec := httptest.NewRecorder()
	srv.routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", rec.Code)
	}
}

func TestRetailRoutesRejectReboundAuthority(t *testing.T) {
	srv := retailTestServer()
	for _, path := range []string{"/", "/events", "/run"} {
		t.Run(path, func(t *testing.T) {
			method := http.MethodGet
			if path == "/run" {
				method = http.MethodPost
			}
			req := httptest.NewRequest(method, "http://attacker.example:9091"+path, nil)
			req.Host = "attacker.example:9091"
			req.Header.Set("Origin", "http://attacker.example:9091")
			req.Header.Set(demohttp.CapabilityHeader, retailTestCapability)
			rec := httptest.NewRecorder()
			srv.routes().ServeHTTP(rec, req)
			if rec.Code != http.StatusMisdirectedRequest {
				t.Fatalf("status = %d, want 421", rec.Code)
			}
		})
	}
}

func TestRetailSensitiveRoutesRequireCapability(t *testing.T) {
	srv := retailTestServer()
	for _, tc := range []struct {
		method, path string
	}{
		{http.MethodGet, "/events"},
		{http.MethodPost, "/run"},
	} {
		req := httptest.NewRequest(tc.method, "http://"+retailTestAuthority+tc.path, nil)
		req.Host = retailTestAuthority
		rec := httptest.NewRecorder()
		srv.routes().ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s %s: status = %d, want 401", tc.method, tc.path, rec.Code)
		}
	}
}

func TestRetailDashboardCookieAuthorizesNormalFlow(t *testing.T) {
	srv := retailTestServer()
	routes := srv.routes()
	indexReq := httptest.NewRequest(http.MethodGet, "http://"+retailTestAuthority+"/", nil)
	indexReq.Host = retailTestAuthority
	indexRec := httptest.NewRecorder()
	routes.ServeHTTP(indexRec, indexReq)
	cookies := indexRec.Result().Cookies()
	if len(cookies) != 1 || !cookies[0].HttpOnly || cookies[0].SameSite != http.SameSiteStrictMode {
		t.Fatalf("capability cookie = %#v, want one HttpOnly Strict cookie", cookies)
	}
	if strings.Contains(indexRec.Body.String(), retailTestCapability) {
		t.Fatal("dashboard body exposes the capability")
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	eventsReq := httptest.NewRequestWithContext(ctx, http.MethodGet, "http://"+retailTestAuthority+"/events", nil)
	eventsReq.Host = retailTestAuthority
	eventsReq.AddCookie(cookies[0])
	eventsRec := httptest.NewRecorder()
	routes.ServeHTTP(eventsRec, eventsReq)
	if eventsRec.Code != http.StatusOK {
		t.Fatalf("authorized events status = %d, want 200", eventsRec.Code)
	}
	if got := eventsRec.Header().Get("Access-Control-Allow-Origin"); got == "*" {
		t.Fatal("events allow any origin")
	}

	srv.runLock.Lock()
	defer srv.runLock.Unlock()
	runReq := httptest.NewRequest(http.MethodPost, "http://"+retailTestAuthority+"/run", nil)
	runReq.Host = retailTestAuthority
	runReq.Header.Set("Origin", "http://"+retailTestAuthority)
	runReq.AddCookie(cookies[0])
	runRec := httptest.NewRecorder()
	routes.ServeHTTP(runRec, runReq)
	if runRec.Code != http.StatusConflict {
		t.Fatalf("authorized run status = %d, want 409 from the locked flow", runRec.Code)
	}
}
