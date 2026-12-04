package integrations_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/integrations"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

const secretKey = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// Mirrors IntegrationAuthentication.refreshTokenIfNeeded, which has no Node
// tests of its own.
func TestRefreshTokenIfNeeded(t *testing.T) {
	app := testutil.App(t)
	team := testutil.Team(t, app, "Acme")
	save := func(expires time.Time, refresh string) *integrations.Authentication {
		t.Helper()
		data := map[string]any{"service": "gitlab", "teamId": team.Id, "token": "old", "refreshToken": refresh}
		if !expires.IsZero() {
			data["expiresAt"], _ = types.ParseDateTime(expires)
		}
		rec, err := integrations.SaveAuthentication(app, secretKey, data)
		if err != nil {
			t.Fatal(err)
		}
		a, err := integrations.LoadAuthentication(rec, secretKey)
		if err != nil || a.Token != "old" || a.RefreshToken != refresh || a.ClientSecret != "" {
			t.Fatalf("loaded %+v %v", a, err)
		}
		return a
	}
	var calls atomic.Int32
	refresh := func(_ context.Context, refreshToken string) (*integrations.TokenResponse, error) {
		calls.Add(1)
		time.Sleep(20 * time.Millisecond)
		return &integrations.TokenResponse{AccessToken: "new", ExpiresIn: 3600}, nil
	}

	// Tokens without an expiry, far from it, or without a refresh token stay.
	for _, a := range []*integrations.Authentication{save(time.Time{}, "r"), save(time.Now().Add(time.Hour), "r"), save(time.Now(), "")} {
		if got := integrations.RefreshTokenIfNeeded(t.Context(), app, secretKey, a, refresh); got != "old" {
			t.Errorf("token %q", got)
		}
	}
	if calls.Load() != 0 {
		t.Fatalf("refreshed %d times", calls.Load())
	}

	// A token about to expire is refreshed once, however many ask, and
	// keeps its refresh token when the service sends none.
	a := save(time.Now().Add(time.Minute), "r")
	var wg sync.WaitGroup
	for range 5 {
		wg.Go(func() {
			if got := integrations.RefreshTokenIfNeeded(t.Context(), app, secretKey, a, refresh); got != "new" {
				t.Errorf("token %q", got)
			}
		})
	}
	wg.Wait()
	if calls.Load() != 1 {
		t.Errorf("refreshed %d times", calls.Load())
	}
	rec, _ := app.FindRecordById(integrations.AuthenticationsCollection, a.Record.Id)
	stored, _ := integrations.LoadAuthentication(rec, secretKey)
	if stored.Token != "new" || stored.RefreshToken != "r" || !rec.GetDateTime("expiresAt").Time().After(time.Now().Add(50*time.Minute)) {
		t.Errorf("stored %+v %v", stored, rec.GetDateTime("expiresAt"))
	}

	// One already refreshed elsewhere is read again instead.
	if got := integrations.RefreshTokenIfNeeded(t.Context(), app, secretKey, a, refresh); got != "new" || calls.Load() != 1 {
		t.Errorf("stale copy: %q, %d calls", got, calls.Load())
	}

	// A failed refresh keeps the current token.
	b := save(time.Now(), "r")
	got := integrations.RefreshTokenIfNeeded(t.Context(), app, secretKey, b, func(context.Context, string) (*integrations.TokenResponse, error) { return nil, errors.New("boom") })
	if got != "old" {
		t.Errorf("failed refresh %q", got)
	}

	// A token refreshed without an expiry loses the old one, which would
	// otherwise ask for a refresh on every use.
	c := save(time.Now(), "r")
	before := calls.Load()
	noExpiry := func(context.Context, string) (*integrations.TokenResponse, error) {
		calls.Add(1)
		return &integrations.TokenResponse{AccessToken: "forever"}, nil
	}
	for range 2 {
		if got := integrations.RefreshTokenIfNeeded(t.Context(), app, secretKey, c, noExpiry); got != "forever" {
			t.Errorf("token without expiry %q", got)
		}
	}
	rec, _ = app.FindRecordById(integrations.AuthenticationsCollection, c.Record.Id)
	if n := calls.Load() - before; n != 1 || !rec.GetDateTime("expiresAt").IsZero() {
		t.Errorf("refreshed %d times, expires at %v", n, rec.GetDateTime("expiresAt"))
	}
}
