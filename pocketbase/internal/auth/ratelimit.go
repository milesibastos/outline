package auth

import (
	"strings"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/security"

	"github.com/milesibastos/outline/pocketbase/internal/cache"
)

// rateLimitUserTTL is how long RateLimitIdentifiers remembers the user of a
// session token (RateLimiter.TOKEN_CACHE_TTL_SECONDS).
const rateLimitUserTTL = time.Hour

// rateLimitUsers holds the user of each session token RateLimitIdentifiers
// has verified, by the token's hash, so that sign-out can forget one.
var rateLimitUsers = cache.New()

// RateLimitIdentifiers returns the keys of api.DefaultRateLimit, as
// getRateLimiterIdentifiers in the Node server's rateLimiter middleware.
//
// A session token counts against its user, so that users behind one address
// do not share an allowance; its user is remembered for an hour, or until
// the session signs out, so the token is verified once. An API key or OAuth
// access token counts against the request's address and then the
// credential, as one credential may be used from many addresses, and it is
// not verified yet: a forged one must not get a fresh allowance. Any other
// request, or one whose token does not verify, counts against its address.
func RateLimitIdentifiers(cfg Config) func(e *core.RequestEvent) []string {
	// As getUserForJWT, the token is verified without the request's host:
	// when cloud hosted, the session cookie also reaches the base domain's
	// other hosts, where the workspace's session is refused, and the token
	// must count against its user on the workspace's host all the same.
	verify := cfg
	verify.CloudHosted = false
	return func(e *core.RequestEvent) []string {
		ip := e.RealIP()
		token, _, err := requestToken(e)
		switch {
		case err != nil || token == "":
			return []string{ip}
		case strings.HasPrefix(token, OAuthAccessTokenPrefix) || isAPIKey(token):
			return []string{ip, CredentialRateLimitKey(token)}
		}

		// A token that does not verify is remembered for a minute, so that
		// replaying it does not cost a lookup per request.
		userID, _, _ := cache.GetOrSetTTL(rateLimitUsers, rateLimitTokenKey(token), func() (string, time.Duration, bool, error) {
			s, err := UserForToken(e.App, verify, token, "")
			if err != nil {
				return "", time.Minute, true, nil
			}
			return s.User.Id, rateLimitUserTTL, true, nil
		})
		if userID == "" {
			return []string{ip}
		}
		return []string{userID}
	}
}

// CredentialRateLimitKey is RateLimiter.identifierForCredential: the key of
// an API key or OAuth access token, which holds a hash of the credential so
// that the credential itself is not kept.
func CredentialRateLimitKey(token string) string {
	return "cred:" + security.SHA256(token)
}

// forgetRateLimitToken is RateLimiter.clearCachedToken: once its session
// signs out, a token counts against the request's address again, rather
// than against the user whose allowance a revoked token could use up.
func forgetRateLimitToken(token string) {
	rateLimitUsers.Remove(rateLimitTokenKey(token))
}

// rateLimitTokenKey is the key a session token's user is remembered by.
func rateLimitTokenKey(token string) string {
	return security.SHA256(token)
}
