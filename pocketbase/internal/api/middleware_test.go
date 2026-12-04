package api

import (
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/hook"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/router"
)

// serve runs a request through handler, ending in final, and returns the
// recorded response.
func serve(r *http.Request, handler *hook.Handler[*core.RequestEvent], final func(e *core.RequestEvent) error) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	e := &core.RequestEvent{App: core.NewBaseApp(core.BaseAppConfig{}), Event: router.Event{Response: w, Request: r}}
	h := &hook.Hook[*core.RequestEvent]{}
	h.Bind(handler)
	_ = h.Trigger(e, final)
	return w
}

// Ports server/middlewares/csrf.test.ts.
func TestAttachCSRFToken(t *testing.T) {
	const secret = "secret"
	setCookie := func(cookie string) string {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		if cookie != "" {
			r.Header.Set("Cookie", cookie)
		}
		w := serve(r, AttachCSRFToken(secret), func(e *core.RequestEvent) error { return e.String(http.StatusOK, "ok") })
		return w.Header().Get("Set-Cookie")
	}
	bundle := func(secret string) string {
		raw := []byte("0123456789abcdef")
		return hex.EncodeToString(raw) + "." + signCSRF(raw, secret)
	}

	t.Run("should set a token when no cookie is present", func(t *testing.T) {
		if got := setCookie(""); !strings.Contains(got, CSRFCookieName+"=") {
			t.Fatalf("Set-Cookie = %q", got)
		}
	})
	t.Run("should keep a valid existing token", func(t *testing.T) {
		if got := setCookie(CSRFCookieName + "=" + bundle(secret)); got != "" {
			t.Fatalf("Set-Cookie = %q, want none", got)
		}
	})
	t.Run("should replace a malformed existing token", func(t *testing.T) {
		token := hex.EncodeToString([]byte("0123456789abcdef")) + "." + strings.Repeat("é", 64)
		if got := setCookie(CSRFCookieName + "=" + token); !strings.Contains(got, CSRFCookieName+"=") || strings.Contains(got, token) {
			t.Fatalf("Set-Cookie = %q", got)
		}
	})
	t.Run("should replace an invalid existing token", func(t *testing.T) {
		token := bundle("wrong-secret")
		if got := setCookie(CSRFCookieName + "=" + token); !strings.Contains(got, CSRFCookieName+"=") || strings.Contains(got, token) {
			t.Fatalf("Set-Cookie = %q", got)
		}
	})
}

func TestClearCSRFCookie(t *testing.T) {
	t.Run("should expire the cookie so a fresh token is minted next request", func(t *testing.T) {
		w := httptest.NewRecorder()
		ClearCSRFCookie(&core.RequestEvent{Event: router.Event{Response: w, Request: httptest.NewRequest(http.MethodGet, "/", nil)}})
		got := w.Header().Get("Set-Cookie")
		if !strings.Contains(got, CSRFCookieName+"=;") || !strings.Contains(got, "Expires=Thu, 01 Jan 1970") {
			t.Fatalf("Set-Cookie = %q", got)
		}
	})
}

// Ports server/routes/api/middlewares/apiErrorHandler.test.ts, on the error
// envelope.
func TestEnvelopeErrors(t *testing.T) {
	run := func(challenge string, err error) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "/api/documents.info", nil)
		return serve(r, Envelope(), func(e *core.RequestEvent) error {
			if challenge != "" {
				e.Response.Header().Set("WWW-Authenticate", challenge)
			}
			return err
		})
	}

	t.Run("should add a Bearer challenge to 401 errors", func(t *testing.T) {
		w := run("", AuthenticationError("Authentication required"))
		if w.Code != http.StatusUnauthorized || w.Header().Get("WWW-Authenticate") != "Bearer" {
			t.Fatalf("got %d with challenge %q", w.Code, w.Header().Get("WWW-Authenticate"))
		}
	})
	t.Run("should keep a challenge already set on the response", func(t *testing.T) {
		w := run(`Basic realm="custom"`, AuthenticationError("Authentication required"))
		if got := w.Header().Values("WWW-Authenticate"); len(got) != 1 || got[0] != `Basic realm="custom"` {
			t.Fatalf("challenges %q", got)
		}
	})
	t.Run("should keep an HTTP error whose message contains not found", func(t *testing.T) {
		w := run("", ValidationError("The specified text was not found in the document"))
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "The specified text was not found in the document") {
			t.Fatalf("got %d %s", w.Code, w.Body)
		}
	})
	t.Run("should change a plain not found error to a 404", func(t *testing.T) {
		for _, err := range []error{errors.New("Not found"), sql.ErrNoRows, fmt.Errorf("read: %w", os.ErrNotExist)} {
			if w := run("", err); w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), `"error":"not_found"`) {
				t.Errorf("%v: got %d %s", err, w.Code, w.Body)
			}
		}
	})
	t.Run("should change a plain authorization error to a 403", func(t *testing.T) {
		if w := run("", errors.New("Authorization error")); w.Code != http.StatusForbidden {
			t.Fatalf("got %d %s", w.Code, w.Body)
		}
	})

	// KnownError also gives the message of an MCP tool's error, which Node
	// reports as it is (errToString).
	t.Run("leaves plain errors to the envelope only", func(t *testing.T) {
		for _, err := range []error{errors.New("Issue 5 not found"), sql.ErrNoRows, errors.New("Authorization error")} {
			if ae := KnownError(err); ae != nil {
				t.Errorf("%v: known as %+v", err, ae)
			}
		}
	})
}

// Ports server/errors.test.ts. Go reports no errors to Sentry: the
// errors a request is expected to make are known API errors, and only the
// others are logged, as internal errors.
func TestErrors(t *testing.T) {
	t.Run("InternalError", func(t *testing.T) {
		t.Run("should have status 500", func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "/api/x", nil)
			w := serve(r, Envelope(), func(*core.RequestEvent) error { return errors.New("boom") })
			if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), `"error":"internal_server_error"`) {
				t.Fatalf("got %d %s", w.Code, w.Body)
			}
		})
	})
	t.Run("User input errors", func(t *testing.T) {
		for name, err := range map[string]error{
			"AuthenticationError":      AuthenticationError("Authentication required"),
			"AuthorizationError":       AuthorizationError(),
			"CSRFError":                CSRFError("CSRF token missing"),
			"RateLimitExceededError":   RateLimitExceededError(),
			"InvalidRequestError":      InvalidRequestError("Request invalid"),
			"PaymentRequiredError":     PaymentRequiredError(),
			"NotFoundError":            NotFoundError(),
			"ParamRequiredError":       ParamRequiredError("Required"),
			"ValidationError":          ValidationError("Validation error"),
			"IncorrectEditionError":    IncorrectEditionError("Functionality not available in this edition"),
			"UnprocessableEntityError": UnprocessableEntityError("Cannot process the request"),
		} {
			t.Run(name+" should not be marked for Sentry reporting", func(t *testing.T) {
				if ae := KnownError(err); ae == nil || ae.Status >= 500 {
					t.Fatalf("%v is not a known user error: %+v", err, ae)
				}
			})
		}
	})
}

// Ports server/routes/api/middlewares/pagination.test.ts.
func TestPaginate(t *testing.T) {
	paginate := func(body string) (Pagination, error) {
		r := httptest.NewRequest(http.MethodPost, "/api/users.list", nil)
		b := Body{}
		if body != "" {
			if err := json.Unmarshal([]byte(body), &b); err != nil {
				t.Fatal(err)
			}
		}
		return Paginate(&core.RequestEvent{Event: router.Event{Request: r}}, b)
	}
	invalid := func(t *testing.T, body string) {
		t.Helper()
		var ae *Error
		if _, err := paginate(body); !errors.As(err, &ae) || ae.Status != http.StatusBadRequest {
			t.Fatalf("%s: expected a 400, got %v", body, err)
		}
	}

	t.Run("should allow offset and limit", func(t *testing.T) {
		if p, err := paginate(`{"limit":1,"offset":1}`); err != nil || p.Limit != 1 || p.Offset != 1 {
			t.Fatalf("got %+v, %v", p, err)
		}
	})
	t.Run("should not allow negative limit", func(t *testing.T) { invalid(t, `{"limit":-1}`) })
	t.Run("should not allow non-integer limit", func(t *testing.T) { invalid(t, `{"limit":"blah"}`) })
	t.Run("should not allow negative offset", func(t *testing.T) { invalid(t, `{"offset":-1}`) })
	t.Run("should not allow non-integer offset", func(t *testing.T) { invalid(t, `{"offset":"blah"}`) })
	t.Run("should parse limit and offset as decimal integers", func(t *testing.T) {
		if p, err := paginate(`{"limit":"1e2","offset":"2.9"}`); err != nil || p.Limit != 1 || p.Offset != 2 {
			t.Fatalf("got %+v, %v", p, err)
		}
		if p, err := paginate(`{"limit":1e1,"offset":2.9}`); err != nil || p.Limit != 10 || p.Offset != 2 {
			t.Fatalf("got %+v, %v", p, err)
		}
	})
	t.Run("should not allow hexadecimal limit", func(t *testing.T) { invalid(t, `{"limit":"0x10"}`) })
	t.Run("should not allow non-numeric limit types", func(t *testing.T) {
		invalid(t, `{"limit":true}`)
		invalid(t, `{"limit":{}}`)
	})
	t.Run("caps a huge offset so the next page's offset does not overflow", func(t *testing.T) {
		p, err := paginate(`{"offset":"9223372036854775807"}`)
		if err != nil || strings.Contains(p.NextPath, "offset=-") {
			t.Fatalf("got %+v, %v", p, err)
		}
	})
	t.Run("uses the defaults for unset and falsy values", func(t *testing.T) {
		if p, err := paginate(`{"limit":0,"offset":null}`); err != nil || p.Limit != 25 || p.Offset != 0 {
			t.Fatalf("got %+v, %v", p, err)
		}
	})
}
