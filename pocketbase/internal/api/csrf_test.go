package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/router"
)

// Requests that verifyCSRFToken does not protect pass without a token, and a
// cookie session on a route that changes data needs one.
func TestVerifyCSRFTokenSkips(t *testing.T) {
	session := &http.Cookie{Name: "accessToken", Value: "session"}
	for _, c := range []struct {
		name    string
		method  string
		path    string
		cookie  *http.Cookie
		header  string
		wantErr bool
	}{
		{"safe method", http.MethodGet, "/api/documents.update", session, "", false},
		{"read-only API route", http.MethodPost, "/api/documents.list", session, "", false},
		{"Authorization header", http.MethodPost, "/api/documents.update", session, "Bearer token", false},
		{"no session cookie", http.MethodPost, "/api/documents.update", nil, "", false},
		{"empty session cookie", http.MethodPost, "/api/documents.update", &http.Cookie{Name: "accessToken", Value: ""}, "", false},
		{"route that changes data", http.MethodPost, "/api/documents.update", session, "", true},
		{"route outside the API", http.MethodPost, "/auth/documents.list", session, "", true},
	} {
		r := httptest.NewRequest(c.method, c.path, nil)
		if c.cookie != nil {
			r.AddCookie(c.cookie)
		}
		if c.header != "" {
			r.Header.Set("Authorization", c.header)
		}
		e := &core.RequestEvent{Event: router.Event{Response: httptest.NewRecorder(), Request: r}}
		if err := VerifyCSRFToken(e, "secret", "accessToken"); (err != nil) != c.wantErr {
			t.Errorf("%s: got %v, want error %v", c.name, err, c.wantErr)
		}
	}
}
