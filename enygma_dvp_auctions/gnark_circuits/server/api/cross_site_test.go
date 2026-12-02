package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"enygma_dvp_auctions/gnark_circuits/server/config"

	"enygma_gnark_shared/proverhttp"
)

// TestEveryRouteRefusesCrossSitePosts sends every route what
// fetch(url, {method: "POST", mode: "no-cors", body}) sends from a page on
// another site: a text/plain body, so no preflight, and that site's Origin.
// Each answers 415 before its handler reads the body.
func TestEveryRouteRefusesCrossSitePosts(t *testing.T) {
	r := NewServer(&config.Config{})
	routes := r.Routes()
	if len(routes) == 0 {
		t.Fatal("the server has no routes")
	}
	for _, route := range routes {
		req := httptest.NewRequest(http.MethodPost, route.Path, strings.NewReader("{}"))
		req.Header.Set("Content-Type", "text/plain;charset=UTF-8")
		req.Header.Set("Origin", "https://attacker.example")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != http.StatusUnsupportedMediaType || !strings.Contains(w.Body.String(), proverhttp.NotJSON) {
			t.Errorf("%s: got %d %s, want 415", route.Path, w.Code, w.Body)
		}
	}
}
