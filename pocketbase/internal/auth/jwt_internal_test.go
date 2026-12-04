package auth

import (
	"testing"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tests"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/security"

	_ "github.com/milesibastos/outline/pocketbase/migrations"
)

// From "should reject a token with an invalid user id" in
// server/utils/jwt.test.ts: a token whose id is not a user id is refused as
// an invalid token, which the callers turn into a sign-in notice, not a
// server error.
func TestTokensWithInvalidUserID(t *testing.T) {
	app, err := tests.NewTestAppWithConfig(core.BaseAppConfig{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.Cleanup)

	for _, id := range []any{map[string]any{"foo": "bar"}, "not-a-uuid", nil} {
		for tokenType, verify := range map[string]func(string) error{
			emailTokenType: func(token string) error {
				_, err := verifyEmailSigninToken(app, token, "127.0.0.1")
				return err
			},
			transferTokenType: func(token string) error {
				_, _, err := verifyTransferToken(app, token)
				return err
			},
		} {
			claims := map[string]any{"type": tokenType}
			if id != nil {
				claims["id"] = id
			}
			token, err := security.NewJWT(claims, "secret", emailTokenMaxAge)
			if err != nil {
				t.Fatal(err)
			}
			err = verify(token)
			if e, ok := err.(*Error); !ok || e.Message != "Invalid token" {
				t.Errorf("%s token with id %v: got %v, want Invalid token", tokenType, id, err)
			}
		}
	}
}
