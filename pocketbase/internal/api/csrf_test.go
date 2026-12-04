package api

import (
	"bytes"
	"encoding/hex"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/router"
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

// The token can come in the _csrf field of a form, as koa-body parses the
// body before verifyCSRFToken, and the route still reads the form's fields.
func TestVerifyCSRFTokenFormField(t *testing.T) {
	raw := []byte("0123456789abcdef")
	token := hex.EncodeToString(raw) + "." + signCSRF(raw, "secret")
	multipartBody := func() (io.Reader, string) {
		var buf bytes.Buffer
		w := multipart.NewWriter(&buf)
		_ = w.WriteField(CSRFFieldName, token)
		_ = w.WriteField("publish", "true")
		f, _ := w.CreateFormFile("file", "a.md")
		_, _ = f.Write([]byte("# Hello"))
		_ = w.Close()
		return &buf, w.FormDataContentType()
	}
	for _, c := range []struct {
		name string
		body func() (io.Reader, string)
	}{
		{"multipart", multipartBody},
		{"urlencoded", func() (io.Reader, string) {
			return strings.NewReader(url.Values{CSRFFieldName: {token}, "publish": {"true"}}.Encode()), "application/x-www-form-urlencoded"
		}},
	} {
		body, contentType := c.body()
		r := httptest.NewRequest(http.MethodPost, "/api/documents.import", body)
		r.Header.Set("Content-Type", contentType)
		r.AddCookie(&http.Cookie{Name: "accessToken", Value: "session"})
		r.AddCookie(&http.Cookie{Name: CSRFCookieName, Value: token})
		e := &core.RequestEvent{Event: router.Event{Response: httptest.NewRecorder(), Request: r}}
		if err := VerifyCSRFToken(e, "secret", "accessToken"); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		b, err := ReadBody(e)
		if err != nil {
			t.Fatalf("%s: ReadBody: %v", c.name, err)
		}
		if got := string(b["publish"]); got != `"true"` {
			t.Errorf("%s: publish = %s, want \"true\"", c.name, got)
		}
	}
}

// A _csrf field in a multipart form is checked like the header: a missing,
// malformed or mismatched token is still refused.
func TestVerifyCSRFTokenFormFieldRefused(t *testing.T) {
	raw := []byte("0123456789abcdef")
	token := hex.EncodeToString(raw) + "." + signCSRF(raw, "secret")
	other := []byte("fedcba9876543210")
	otherToken := hex.EncodeToString(other) + "." + signCSRF(other, "secret")
	for name, field := range map[string]string{
		"missing":    "",
		"malformed":  "not-a-token",
		"mismatched": otherToken,
	} {
		var buf bytes.Buffer
		w := multipart.NewWriter(&buf)
		if field != "" {
			_ = w.WriteField(CSRFFieldName, field)
		}
		f, _ := w.CreateFormFile("file", "a.md")
		_, _ = f.Write([]byte("# Hello"))
		_ = w.Close()
		r := httptest.NewRequest(http.MethodPost, "/api/documents.import", &buf)
		r.Header.Set("Content-Type", w.FormDataContentType())
		r.AddCookie(&http.Cookie{Name: "accessToken", Value: "session"})
		r.AddCookie(&http.Cookie{Name: CSRFCookieName, Value: token})
		e := &core.RequestEvent{Event: router.Event{Response: httptest.NewRecorder(), Request: r}}
		if err := VerifyCSRFToken(e, "secret", "accessToken"); err == nil {
			t.Errorf("%s: expected a CSRF error", name)
		}
	}
}

// A form the check cannot parse is refused, rather than read in part by
// the route, and a token in the query string is not the form's.
func TestVerifyCSRFTokenFormFieldParsing(t *testing.T) {
	raw := []byte("0123456789abcdef")
	token := hex.EncodeToString(raw) + "." + signCSRF(raw, "secret")
	request := func(target, body string) *core.RequestEvent {
		r := httptest.NewRequest(http.MethodPost, target, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.AddCookie(&http.Cookie{Name: "accessToken", Value: "session"})
		r.AddCookie(&http.Cookie{Name: CSRFCookieName, Value: token})
		return &core.RequestEvent{Event: router.Event{Response: httptest.NewRecorder(), Request: r}}
	}

	err := VerifyCSRFToken(request("/api/documents.import", url.Values{CSRFFieldName: {token}}.Encode()+"&title=%zz"), "secret", "accessToken")
	if e, ok := err.(*Error); !ok || e.Status != http.StatusBadRequest {
		t.Fatalf("malformed form: expected an invalid request, got %v", err)
	}
	err = VerifyCSRFToken(request("/api/documents.import?"+CSRFFieldName+"="+url.QueryEscape(token), "title=x"), "secret", "accessToken")
	if e, ok := err.(*Error); !ok || e.ID != "csrf_error" {
		t.Fatalf("query string token: expected a CSRF error, got %v", err)
	}
}
