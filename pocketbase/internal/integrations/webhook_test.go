package integrations_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/integrations"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

// A plain check compares the signature with the secret itself, as GitLab's
// webhook token is.
func TestValidateWebhookPlain(t *testing.T) {
	app := testutil.App(t)
	app.OnServe().BindFunc(func(se *core.ServeEvent) error {
		se.Router.POST("/hook", func(e *core.RequestEvent) error { return e.NoContent(http.StatusAccepted) }).Bind(
			integrations.ValidateWebhook(integrations.WebhookCheck{
				Plain:     true,
				SecretKey: func(e *core.RequestEvent) (string, error) { return e.Request.URL.Query().Get("key"), nil },
				Signature: func(e *core.RequestEvent) string { return e.Request.Header.Get("X-Token") },
			}))
		return se.Next()
	})
	handler := testutil.Handler(t, app)
	for _, tc := range []struct {
		key, token string
		status     int
	}{
		{"secret", "secret", http.StatusAccepted},
		{"secret", "other", http.StatusUnauthorized},
		{"", "secret", http.StatusUnauthorized},
		{"secret", "", http.StatusUnauthorized},
	} {
		req := httptest.NewRequest(http.MethodPost, "/hook?key="+tc.key, strings.NewReader("{}"))
		if tc.token != "" {
			req.Header.Set("X-Token", tc.token)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != tc.status {
			t.Errorf("key %q token %q: %d, want %d", tc.key, tc.token, rec.Code, tc.status)
		}
	}
}
