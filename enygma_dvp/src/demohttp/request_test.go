package demohttp

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestCheckPost(t *testing.T) {
	for _, tc := range []struct {
		name, method, target, contentType string
		origins                           []string
		requireJSON                       bool
		want                              int
	}{
		{"same_origin_json", "POST", "http://localhost:9092/run", "application/json; charset=utf-8", []string{"http://localhost:9092"}, true, 200},
		{"same_origin_https", "POST", "https://demo.example/run", "", []string{"https://demo.example"}, false, 200},
		{"cli_without_origin", "POST", "http://127.0.0.1:9092/run", "application/json", nil, true, 200},
		{"post_only", "GET", "http://localhost:9092/run", "", nil, false, 405},
		{"foreign_origin", "POST", "http://localhost:9092/run", "application/json", []string{"http://localhost:9091"}, true, 403},
		{"wrong_scheme", "POST", "http://demo.example/run", "", []string{"https://demo.example"}, false, 403},
		{"opaque_origin", "POST", "http://localhost:9092/run", "", []string{"null"}, false, 403},
		{"multiple_origins", "POST", "http://localhost:9092/run", "", []string{"http://localhost:9092", "http://elsewhere.example"}, false, 403},
		{"non_json", "POST", "http://localhost:9092/run", "text/plain", nil, true, 415},
		{"missing_content_type", "POST", "http://localhost:9092/run", "", nil, true, 415},
		{"malformed_content_type", "POST", "http://localhost:9092/run", "application/json; charset=", nil, true, 415},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.target, nil)
			for _, origin := range tc.origins {
				req.Header.Add("Origin", origin)
			}
			if tc.contentType != "" {
				req.Header.Set("Content-Type", tc.contentType)
			}
			rec := httptest.NewRecorder()
			if accepted := CheckPost(rec, req, tc.requireJSON); accepted != (tc.want == http.StatusOK) || rec.Code != tc.want {
				t.Fatalf("accepted = %t, status = %d, want %d", accepted, rec.Code, tc.want)
			}
		})
	}
}

func TestLoopbackAuthority(t *testing.T) {
	for _, tc := range []struct {
		listen, want string
		valid        bool
	}{
		{"127.0.0.1:9092", "127.0.0.1:9092", true},
		{"[0:0:0:0:0:0:0:1]:9092", "[::1]:9092", true},
		{"localhost:9092", "", false},
		{"0.0.0.0:9092", "", false},
		{"192.0.2.1:9092", "", false},
	} {
		t.Run(tc.listen, func(t *testing.T) {
			got, err := LoopbackAuthority(tc.listen)
			if (err == nil) != tc.valid || got != tc.want {
				t.Fatalf("LoopbackAuthority() = %q, %v; want %q, valid %t", got, err, tc.want, tc.valid)
			}
		})
	}
}

func TestRequireAuthorityRejectsReboundHost(t *testing.T) {
	h := RequireAuthority("127.0.0.1:9092", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	for _, tc := range []struct {
		host string
		want int
	}{
		{"127.0.0.1:9092", http.StatusNoContent},
		{"attacker.example:9092", http.StatusMisdirectedRequest},
		{"localhost:9092", http.StatusMisdirectedRequest},
		{"", http.StatusMisdirectedRequest},
	} {
		req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:9092/events", nil)
		req.Host = tc.host
		req.Header.Set("Origin", "http://"+tc.host)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != tc.want {
			t.Errorf("Host %q: status = %d, want %d", tc.host, rec.Code, tc.want)
		}
	}
}

func TestAuthorizedCapabilitySources(t *testing.T) {
	const authority, capability = "127.0.0.1:9092", "launch-capability"

	cookieRec := httptest.NewRecorder()
	SetCapabilityCookie(cookieRec, httptest.NewRequest(http.MethodGet, "http://"+authority+"/", nil), authority, capability)
	cookies := cookieRec.Result().Cookies()
	if len(cookies) != 1 || !cookies[0].HttpOnly || cookies[0].SameSite != http.SameSiteStrictMode {
		t.Fatalf("capability cookie = %#v, want one HttpOnly Strict cookie", cookies)
	}

	for _, tc := range []struct {
		name       string
		host       string
		header     string
		cookie     *http.Cookie
		capability string
		want       int
	}{
		{"header", authority, capability, nil, capability, http.StatusOK},
		{"cookie", authority, "", cookies[0], capability, http.StatusOK},
		{"missing", authority, "", nil, capability, http.StatusUnauthorized},
		{"wrong", authority, "wrong", nil, capability, http.StatusUnauthorized},
		{"empty_server_capability", authority, "", nil, "", http.StatusUnauthorized},
		{"rebound_host", "attacker.example:9092", capability, nil, capability, http.StatusMisdirectedRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "http://"+authority+"/events", nil)
			req.Host = tc.host
			req.Header.Set(CapabilityHeader, tc.header)
			if tc.cookie != nil {
				req.AddCookie(tc.cookie)
			}
			rec := httptest.NewRecorder()
			accepted := CheckAuthorized(rec, req, authority, tc.capability)
			if accepted != (tc.want == http.StatusOK) || rec.Code != tc.want {
				t.Fatalf("accepted = %t, status = %d, want %d", accepted, rec.Code, tc.want)
			}
		})
	}
}

func TestAuthorizedPostUsesTrustedAuthority(t *testing.T) {
	const authority, capability = "127.0.0.1:9092", "launch-capability"
	for _, tc := range []struct {
		name, host, origin string
		want               int
	}{
		{"same_origin", authority, "http://" + authority, http.StatusOK},
		{"foreign_origin", authority, "http://attacker.example:9092", http.StatusForbidden},
		{"rebound_pair", "attacker.example:9092", "http://attacker.example:9092", http.StatusMisdirectedRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "http://"+authority+"/run", nil)
			req.Host = tc.host
			req.Header.Set("Origin", tc.origin)
			req.Header.Set(CapabilityHeader, capability)
			rec := httptest.NewRecorder()
			accepted := CheckAuthorizedPost(rec, req, authority, capability, false)
			if accepted != (tc.want == http.StatusOK) || rec.Code != tc.want {
				t.Fatalf("accepted = %t, status = %d, want %d", accepted, rec.Code, tc.want)
			}
		})
	}
}
