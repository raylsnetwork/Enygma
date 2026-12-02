package proverhttp

import (
	"net/http"
	"strings"
)

// NotJSON is the error a proving server answers a request that is not
// application/json with.
const NotJSON = "Content-Type must be application/json"

// RequireJSON answers 415 to a request whose Content-Type is not
// application/json (a parameter such as charset may follow) and reports
// whether the request may go on. A page on another site can send a
// text/plain, form or multipart POST to a loopback server without a CORS
// preflight; an application/json one needs the preflight, which the proving
// servers never answer, so that page cannot drive them.
func RequireJSON(w http.ResponseWriter, r *http.Request) bool {
	mediaType, _, _ := strings.Cut(r.Header.Get("Content-Type"), ";")
	if strings.EqualFold(strings.TrimSpace(mediaType), "application/json") {
		return true
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusUnsupportedMediaType)
	_, _ = w.Write([]byte(`{"error":"` + NotJSON + `"}`))
	return false
}
