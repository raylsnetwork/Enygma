package proverhttp

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRequireJSON(t *testing.T) {
	for _, tc := range []struct {
		contentType string
		pass        bool
	}{
		{"application/json", true},
		{"Application/JSON; charset=utf-8", true},
		{" application/json ;charset=UTF-8", true},
		{"", false},
		{"text/plain", false},
		{"text/plain;charset=UTF-8", false},
		{"application/x-www-form-urlencoded", false},
		{"multipart/form-data; boundary=x", false},
		{"application/jsonp", false},
		{"text/plain; application/json", false},
	} {
		req := httptest.NewRequest(http.MethodPost, "/proof/x", strings.NewReader("{}"))
		if tc.contentType != "" {
			req.Header.Set("Content-Type", tc.contentType)
		}
		w := httptest.NewRecorder()
		pass := RequireJSON(w, req)
		if pass != tc.pass {
			t.Errorf("Content-Type %q: passed %v, want %v", tc.contentType, pass, tc.pass)
			continue
		}
		if pass {
			if w.Body.Len() != 0 {
				t.Errorf("Content-Type %q: passed but wrote %d %s", tc.contentType, w.Code, w.Body)
			}
			continue
		}
		if w.Code != http.StatusUnsupportedMediaType || w.Body.String() != `{"error":"`+NotJSON+`"}` {
			t.Errorf("Content-Type %q: got %d %s, want 415 and the NotJSON error", tc.contentType, w.Code, w.Body)
		}
	}
}
